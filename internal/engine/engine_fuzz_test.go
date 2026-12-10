package engine

import (
	"context"
	"strings"
	"testing"
	"time"
)

// FuzzRun checks that no query reaches an internal error: panics are
// recovered by Run and reported as "internal error", which a query must
// never be able to cause.
func FuzzRun(f *testing.F) {
	for _, seed := range []string{
		`Logs | count`,
		`Logs | where User == "alice" | project Action`,
		`Logs | summarize n = count(), b = sum(Bytes) by User | sort by User asc`,
		`Logs | mv-expand tag = Data.tags to typeof(string) | summarize count() by tag`,
		`Logs | parse Action with first " " rest`,
		`let f = (n:long) { n * 2 }; print f(21)`,
		`Logs | join kind=leftouter (datatable(User:string, Team:string)["alice", "red"]) on User`,
		`print bin(datetime(2026-08-05), 7d), datetime_add("month", 1, datetime(2026-01-31))`,
		`range x from 1 to 3 step 1 | summarize sum(x)`,
		`Logs | serialize | extend p = prev(User), rn = row_number()`,
		`Logs | make-series n = count() default = 0 on TimeGenerated step 1h`,
		`Logs | extend j = parse_json(tostring(Data)) | project j.ip, j["tags"][0]`,
		`Logs | summarize arg_max(TimeGenerated, *), make_set(Data.ip), percentiles(Bytes, 5, 95) by User`,
		`print extract("([a-z]+)@", 1, "x@y"), split("a,b", ","), base64_decode_tostring("aGk=")`,
		`Logs | top-nested 2 of User by count()`,
		`Logs | scan with (step s: Action == "login";)`,
		`Logs | evaluate bag_unpack(Data)`,
		`Logs | parse-kv Action as (a:string) with (pair_delimiter=" ", kv_delimiter="=")`,
		`Logs | partition by User (take 1)`,
		`Logs | search "10.0"`,
	} {
		f.Add(seed)
	}
	catalog := fixture()
	now := time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, query string) {
		if len(query) > 2048 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err := Run(ctx, catalog, query, Options{Now: now, MaxCells: 200_000, MaxRows: 100_000, ResultRows: 100})
		if err != nil && strings.HasPrefix(err.Error(), "internal error") {
			t.Fatalf("%q: %v", query, err)
		}
	})
}
