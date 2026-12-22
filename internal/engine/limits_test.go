package engine

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Each query once crashed the server, exhausted its memory or ran on past
// its deadline. They must now stop by themselves, within the memory a
// worker process gets.
func TestHostileQueries(t *testing.T) {
	k := `let K="` + strings.Repeat("k", 1000) + `"; `
	big := k + `let B=strrep(K,1000); `
	doubling := "let a0=(){1};"
	nested := "i"
	for i := 1; i < 45; i++ {
		doubling += fmt.Sprintf("let a%d=(){a%d()+a%d()};", i, i-1, i-1)
	}
	for range 40 {
		nested = "f(" + nested + ")"
	}
	cases := map[string]struct {
		query string
		// want is part of the error; empty accepts a result or any limit.
		want string
	}{
		"nested scan state":    {`range i from 1 to 9000000 step 1 | scan declare(a:dynamic) with (step s output=last: true => a=pack_array(s.a);)`, ""},
		"nested scan state 2":  {`range i from 1 to 5000 step 1 | scan declare(a:dynamic) with (step s output=last: true => a=pack_array(s.a);)`, "nests too deeply"},
		"scan strings":         {big + `range i from 1 to 100000 step 1 | scan declare(a:string) with (step s: true => a=strcat(i,B);) | count`, "memory"},
		"timespan format":      {`print format_timespan(1h, strrep("d",1048576))`, ""},
		"indexof occurrences":  {`print indexof(strrep("a",1048576),"a",0,-1,1000000)`, ""},
		"indexof unicode":      {`print indexof(strrep("é",524288),"é",0,-1,500000)`, ""},
		"regex repetition":     {`print strrep("ab",500000) matches regex "((a?b?c?d?e?){200}){5}x"`, "repeats too much"},
		"parse-kv open quotes": {`print y=strrep("< ",524288) | parse-kv y as (k:string) with (pair_delimiter=" ", kv_delimiter="=", quote="<>")`, ""},
		"doubling evaluation":  {`let f=(x:long){x+x}; range i from 1 to 1 step 1 | extend y=` + nested, "deadline"},
		"doubling compilation": {doubling + "print a44()", "deadline"},
		"result rows":          {k + `range i from 1 to 1000 step 1 | extend a=strcat(i,strrep(K,1040)) | extend b=strcat(a,1),c=strcat(a,2),d=strcat(a,3),e=strcat(a,4)`, ""},
		"mv-expand rows":       {`let L=repeat(1,1048575); range i from 1 to 2000 step 1 | mv-expand x=L,y=L,z=L,w=L | count`, "memory"},
		"mv-expand strings":    {big + `range i from 1 to 100000 step 1 | mv-expand x=pack_array(strcat(i,B)) | count`, "memory"},
		"large rows":           {big + `range i from 1 to 100000 step 1 | parse strcat(i,"|",B) with a "|" * | count`, "deadline"},
		"joined strings":       {big + `print strcat_array(repeat(B, 5000), ",")`, "4 MiB"},
		"replaced strings":     {big + `print replace_string(B, "k", B)`, "4 MiB"},
		"regex replacement":    {big + `print replace_regex(B, "k", B)`, "4 MiB"},
		"group keys":           {big + `range i from 1 to 100000 step 1 | summarize count() by strcat(i, B)`, "memory"},
		"negative top-hitters": {`print x=1 | top-hitters -1 of x`, "non-negative"},
		"negative top-nested":  {`print x=1 | top-nested -1 of x by count()`, "non-negative"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			runtime.GC()
			// A query meant to run out of memory gets the time to, also on
			// a busy machine.
			deadline := time.Second
			if c.want == "memory" {
				deadline = 5 * time.Second
			}
			ctx, cancel := context.WithTimeout(context.Background(), deadline)
			defer cancel()
			peak := make(chan uint64)
			done := make(chan struct{})
			go func() {
				var top uint64
				for {
					var m runtime.MemStats
					runtime.ReadMemStats(&m)
					top = max(top, m.HeapAlloc)
					select {
					case <-done:
						peak <- top
						return
					case <-time.After(20 * time.Millisecond):
					}
				}
			}()
			started := time.Now()
			_, err := Run(ctx, fixture(), c.query, Options{MaxBytes: 256 << 20, ResultRows: 1000, ResultBytes: 4 << 20})
			took := time.Since(started)
			close(done)
			if top := <-peak; top > 900<<20 {
				t.Errorf("peak heap %d MiB", top>>20)
			}
			if took > deadline+2*time.Second {
				t.Errorf("took %v", took)
			}
			if err != nil && strings.HasPrefix(err.Error(), "internal error") {
				t.Error(err)
			}
			if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("got %v, want an error with %q", err, c.want)
			}
		})
	}
}

// arg_max(*) reads the picked rows from the input instead of copying them.
func TestPickedRows(t *testing.T) {
	r, err := Run(context.Background(), fixture(), `Logs | summarize arg_max(TimeGenerated, *) by User | project User, Data.ip, TimeGenerated | sort by User asc`, Options{MaxCells: 200})
	if err != nil {
		t.Fatal(err)
	}
	if got := render(r); !strings.Contains(got, `alice|10.0.0.1|"2026-08-04T09:00:00Z"`) {
		t.Error(got)
	}
	for query, want := range map[string]string{
		`Logs | where false | summarize arg_max(TimeGenerated, User)`:                 "TimeGenerated:datetime,User:string\nnull|null",
		`Logs | summarize take_any(strcat(User, "!"), Bytes)`:                         "take_any_0:string,Bytes:long\nalice!|100",
		`Logs | summarize b = take_anyif(User, Bytes == 200)`:                         "b:string\nbob",
		`datatable(a:long,b:string)[long(null),"x"] | summarize arg_max(a, b)`:        "a:long,b:string\nnull|x",
		`Logs | summarize (t, u) = arg_min(TimeGenerated, tolower(User)) | project u`: "u:string\nalice",
	} {
		if got, err := run(t, query); err != nil || got != want {
			t.Errorf("%s\n got %q %v\nwant %q", query, got, err, want)
		}
	}
}

// Results that differed from Kusto's documented ones.
func TestKustoSemantics(t *testing.T) {
	for query, want := range map[string]string{
		`print a=-14 % 12, b=-14 % -12, c=14 % -12, d=-14.5 % 12, e=5 % -1, f=-1h % 25m`:                                           "a:long,b:long,c:long,d:real,e:long,f:timespan\n10|10|2|9.5|0|\"00:15:00\"",
		`datatable(a:long,b:long)[long(null),long(null),1,1,1,long(null)] | where a == b`:                                          "a:long,b:long\n1|1",
		`datatable(a:long,b:long)[long(null),long(null),1,1,1,long(null)] | where a != b`:                                          "a:long,b:long\n1|null",
		`datatable(a:long,b:long)[long(null),long(null)] | project e = isnull(a == b), n = isnull(a != b)`:                         "e:bool,n:bool\ntrue|true",
		`union (print a="x"), (print b=1) | summarize l = make_list(a), s = make_set(a), n = dcount(a)`:                            "l:dynamic,s:dynamic,n:long\n[\"x\",\"\"]|[\"x\",\"\"]|2",
		`print a = toint(3000000000), b = toint(-5)`:                                                                               "a:int,b:int\nnull|-5",
		`print indexof("héllo héllo", "llo", 0, -1, 2), indexof("aaa", "a", 0, -1, 3), indexof("héé", "é", 2), indexof("abc", "")`: "print_0:long,print_1:long,print_2:long,print_3:long\n8|2|2|0",
	} {
		if got, err := run(t, query); err != nil || got != want {
			t.Errorf("%s\n got %q %v\nwant %q", query, got, err, want)
		}
	}
}

// The byte budget covers what cells alone would allow.
func TestCellsCountAsBytes(t *testing.T) {
	_, err := Run(context.Background(), fixture(), `range i from 1 to 9000000 step 1 | extend a=i*2, b=i*3, c=i*5 | count`, Options{MaxBytes: 128 << 20})
	if !errors.Is(err, ErrBudget) {
		t.Errorf("got %v", err)
	}
}

// A range too long for the budget is refused before it is built.
func TestRangeIsChargedFirst(t *testing.T) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := Run(context.Background(), fixture(), `range i from 1 to 15000000 step 1 | count`, Options{MaxBytes: 16 << 20})
	runtime.ReadMemStats(&after)
	if made := (after.TotalAlloc - before.TotalAlloc) >> 20; !errors.Is(err, ErrBudget) || made > 8 {
		t.Errorf("%v after %d MiB", err, made)
	}
}
