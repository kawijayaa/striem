package engine

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kawijayaa/striem/internal/table"
	"github.com/kawijayaa/striem/internal/value"
)

type testCatalog map[string]*table.Table

func (c testCatalog) Table(name string) (*table.Table, bool) { t, ok := c[name]; return t, ok }
func (c testCatalog) TableNames() []string {
	var names []string
	for n := range c {
		names = append(names, n)
	}
	return names
}

func ts(text string) value.DatetimeValue {
	d, ok := value.ParseDatetime(text)
	if !ok {
		panic(text)
	}
	return d
}

func fixture() testCatalog {
	cols := []table.Column{
		{Name: "TimeGenerated", Type: value.Datetime},
		{Name: "User", Type: value.String},
		{Name: "Action", Type: value.String},
		{Name: "Bytes", Type: value.Long},
		{Name: "Data", Type: value.Dynamic},
	}
	rows := [][]any{
		{ts("2026-08-04T08:00:00Z"), "alice", "login", int64(100), value.Bag{"ip": "10.0.0.1", "tags": []any{"a", "b"}}},
		{ts("2026-08-04T08:30:00Z"), "bob", "login", int64(200), value.Bag{"ip": "10.0.0.2", "tags": []any{"b"}}},
		{ts("2026-08-04T09:00:00Z"), "alice", "logout", int64(50), value.Bag{"ip": "10.0.0.1"}},
		{ts("2026-08-04T09:15:00Z"), "carol", "login failed", nil, value.Bag{"ip": "192.168.1.5", "n": int64(3)}},
	}
	vectors := make([]table.Vector, len(cols))
	for c := range cols {
		s := make(table.Slice, len(rows))
		for r := range rows {
			s[r] = rows[r][c]
		}
		vectors[c] = s
	}
	return testCatalog{"Logs": &table.Table{Columns: cols, Vectors: vectors, Rows: len(rows)}}
}

// render prints a result as "name:type,..." then one line per row.
func render(r *Result) string {
	var b strings.Builder
	for k, c := range r.Table.Columns {
		if k > 0 {
			b.WriteByte(',')
		}
		b.WriteString(c.Name + ":" + c.Type.String())
	}
	for i := 0; i < r.Table.Rows; i++ {
		b.WriteByte('\n')
		for k, v := range r.Table.Vectors {
			if k > 0 {
				b.WriteByte('|')
			}
			if s, ok := v.Get(i).(string); ok {
				b.WriteString(s)
			} else {
				b.Write(value.AppendJSON(nil, v.Get(i)))
			}
		}
	}
	return b.String()
}

func run(t *testing.T, query string) (string, error) {
	t.Helper()
	now := time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)
	r, err := Run(context.Background(), fixture(), query, Options{Now: now})
	if err != nil {
		return "", err
	}
	return render(r), nil
}

func TestQueries(t *testing.T) {
	cases := []struct{ query, want string }{
		{`Logs | count`, "Count:long\n4"},
		{`Logs | where User == "alice" | project Action`, "Action:string\nlogin\nlogout"},
		{`Logs | where Action has "failed" | project User`, "User:string\ncarol"},
		{`Logs | where Action !has "login" | project User`, "User:string\nalice"},
		{`Logs | where Action hasprefix "log" | count`, "Count:long\n4"},
		{`Logs | where User in~ ("ALICE", "Bob") | count`, "Count:long\n3"},
		{`Logs | where Bytes > 60 and Bytes < 150 | project User`, "User:string\nalice"},
		{`Logs | where isnull(Bytes) | project User`, "User:string\ncarol"},
		{`Logs | summarize n = count(), b = sum(Bytes) by User | sort by User asc`, "User:string,n:long,b:long\nalice|2|150\nbob|1|200\ncarol|1|0"},
		{`Logs | summarize count() by bin(TimeGenerated, 1h) | sort by TimeGenerated asc`, "TimeGenerated:datetime,count_:long\n\"2026-08-04T08:00:00Z\"|2\n\"2026-08-04T09:00:00Z\"|2"},
		{`Logs | summarize arg_max(TimeGenerated, *) by User | project User, Action | sort by User asc`, "User:string,Action:string\nalice|logout\nbob|login\ncarol|login failed"},
		{`Logs | summarize dcount(User), make_set(User)`, "dcount_User:long,set_User:dynamic\n3|[\"alice\",\"bob\",\"carol\"]"},
		{`Logs | extend ip = tostring(Data.ip) | where ipv4_is_private(ip) | summarize by ip | sort by ip asc`, "ip:string\n10.0.0.1\n10.0.0.2\n192.168.1.5"},
		{`Logs | project Data.ip | take 1`, "Data_ip:dynamic\n10.0.0.1"},
		{`Logs | mv-expand tag = Data.tags to typeof(string) | where isnotempty(tag) | summarize count() by tag | sort by tag asc`, "tag:string,count_:long\na|1\nb|2"},
		{`Logs | top 2 by Bytes desc | project User`, "User:string\nbob\nalice"},
		{`Logs | sort by Bytes asc | project Bytes`, "Bytes:long\nnull\n50\n100\n200"},
		{`Logs | distinct User | count`, "Count:long\n3"},
		{`Logs | parse Action with first " " rest | where isnotempty(rest) | project first, rest`, "first:string,rest:string\nlogin|failed"},
		{`datatable(t:long, e:string)[1, "in", 2, "x", 3, "x", 4, "in"] | scan with_match_id=m with (step a: e == "in"; step b output=last: e == "x";) | project t, m`, "t:long,m:long\n1|0\n3|0\n4|1"},
		{`datatable(t:long, e:string)[1, "login", 5, "logout"] | scan declare (start:long, d:long) with (step s1 output=none: e == "login" => start = t; step s2: e == "logout" => start = s1.start, d = t - s1.t;) | project start, d`, "start:long,d:long\n1|4"},
		{`print s='a=x n=bad' | parse s with "a=" a " n=" n:long | project a, n`, "a:string,n:long\n|null"},
		{`print s='a=x n=bad' | parse kind=relaxed s with "a=" a " n=" n:long | project a, n`, "a:string,n:long\nx|null"},
		{`print s='id: 7, v=ab' | parse kind=regex s with "(id|key): " n:long ", (v)=" v | project n, v`, "n:long,v:string\n7|ab"},
		{`print s='k=(x y) (j k)="p q" k=z' | parse-kv s as (k:string, ['j k']:string) with (pair_delimiter=' ', kv_delimiter='=', quote='()', quote='"') | project-away s`, "k:string,j k:string\nx y|p q"},
		{`print s='a=1 2 b=3 a=4 5' | parse-kv s as (a:string, b:string) with (pair_delimiter=' ', kv_delimiter='=', greedy=true) | project-away s`, "a:string,b:string\n1 2|3"},
		{`print s='x: "a \\" b" y=2' | parse-kv s as (x:string, y:long) with (escape='\\') | project-away s`, "x:string,y:long\na \" b|2"},
		{`Logs | extend a = 1 | extend b = a + 1 | project b | take 1`, "b:long\n2"},
		{`Logs | project-away Data, TimeGenerated | project-rename Who = User | take 1`, "Who:string,Action:string,Bytes:long\nalice|login|100"},
		{`let f = (n:long) { n * 2 }; print f(21)`, "print_0:long\n42"},
		{`let T = Logs | where User == "bob"; T | join kind=inner (Logs) on User | project User, Action1 | count`, "Count:long\n1"},
		{`Logs | where User == "alice" | join kind=leftouter (datatable(User:string, Team:string)["alice", "red"]) on User | project Team | take 1`, "Team:string\nred"},
		{`Logs | join kind=leftanti (datatable(User:string)["alice"]) on User | count`, "Count:long\n2"},
		{`Logs | lookup (datatable(User:string, Team:string)["bob", "blue"]) on User | where isnotempty(Team) | project User, Team`, "User:string,Team:string\nbob|blue"},
		{`union Logs, (print User = "zed") | count`, "Count:long\n5"},
		{`range x from 1 to 3 step 1 | summarize sum(x)`, "sum_x:long\n6"},
		{`print toscalar(Logs | summarize max(Bytes))`, "print_0:long\n200"},
		{`print a = 7 / 2, b = 7.0 / 2, c = 1 / 0`, "a:long,b:real,c:long\n3|3.5|null"},
		{`print strcat("a", 1, true), iff(1 > 2, "x", "y")`, "print_0:string,print_1:string\na1true|y"},
		{`print datetime_add("month", 1, datetime(2026-01-31))`, "print_0:datetime\n\"2026-02-28T00:00:00Z\""},
		{`print bin(datetime(2026-08-05), 7d)`, "print_0:datetime\n\"2026-07-30T00:00:00Z\""},
		{`print strlen(strrep("", 1000000000000)), strrep("ab", 3, "-")`, "print_0:long,print_1:string\n0|ab-ab-ab"},
		{`print url_encode("a b/c"), url_encode_component("a b")`, "print_0:string,print_1:string\na+b%2fc|a%20b"},
		{`print indexof("héllo wörld", "wö"), indexof("aXbXc", "X", 0, -1, 2), indexof_regex("a1b22", @"\d+", 0, -1, 2), array_index_of(dynamic([1,2,1]), 1, -1)`, "print_0:long,print_1:long,print_2:long,print_3:long\n6|3|3|2"},
		{`print array_sort_asc(dynamic([2,null,1]), dynamic(["b","n","a"]), false)`, "array1_sorted:dynamic,array2_sorted:dynamic\n[null,1,2]|[\"n\",\"a\",\"b\"]"},
		{`Logs | take 1 | extend (s, t) = array_sort_desc(dynamic([1,3]), dynamic(["x","y"])) | project s, t, u = array_sort_asc(dynamic([1]), dynamic([1,2]))`, "s:dynamic,t:dynamic,u:dynamic\n[3,1]|[\"y\",\"x\"]|null"},
		{`print bag_remove_keys(dynamic({"a":{"b":1,"c":2},"x.y":3,"z":4}), dynamic(["$['a'].b", "x.y", "$.z.q"]))`, "print_0:dynamic\n{\"a\":{\"c\":2},\"z\":4}"},
		{`print base64_decode_tostring("YWI"), base64_decode_tostring("YWI="), base64_decode_toarray("YQ")`, "print_0:string,print_1:string,print_2:dynamic\nnull|ab|null"},
		{`print reverse(datetime(2020-01-01 00:00:00.5)), hash_md5(datetime(2020-01-01))`, "print_0:string,print_1:string\nZ0000005.00:00:00T10-10-0202|786c530672d1f8db31fee25ea8a9390b"},
		{`print datetime(2025, 6, 14, 1, 2), datetime(1970-5-12)`, "print_0:datetime,print_1:datetime\n\"2025-06-14T01:02:00Z\"|\"1970-05-12T00:00:00Z\""},
		{`print dynamic({"a": dynamic([1, dynamic({})]), "b": dynamic(null)})`, "print_0:dynamic\n{\"a\":[1,{}],\"b\":null}"},
		{`print extract(@"x(\d+)", 1, "x07", typeof(long)), extract_json("$.a", '{"a":"5"}', typeof(int))`, "print_0:long,print_1:int\n7|5"},
		{`print format_ipv4("10.1.2.3/16", 24), parse_ipv6("::10.0.0.1"), ipv6_compare("::10.0.0.1", "10.0.0.1"), parse_ipv6_mask("10.0.0.255", 120)`, "print_0:string,print_1:string,print_2:long,print_3:string\n10.1.0.0|0000:0000:0000:0000:0000:ffff:0a00:0001|0|0000:0000:0000:0000:0000:ffff:0a00:0000"},
		{`print a = "", b = 1 | extend p = pack_all(), q = pack_all(true)`, "a:string,b:long,p:dynamic,q:dynamic\n|1|{\"a\":\"\",\"b\":1}|{\"b\":1}"},
		{`print around(5, 4, 1), around(2.5, 1, 1), around(datetime(2021-01-01 01:32), datetime(2021-01-01 01:30), 1min)`, "print_0:bool,print_1:bool,print_2:bool\ntrue|false|false"},
		{`print ipv4_range_to_cidr_list("10.0.0.1", "10.0.0.6"), ipv4_range_to_cidr_list("0.0.0.0", "255.255.255.255"), ipv4_range_to_cidr_list("10.0.0.2", "10.0.0.1")`, "print_0:dynamic,print_1:dynamic,print_2:dynamic\n[\"10.0.0.1/32\",\"10.0.0.2/31\",\"10.0.0.4/31\",\"10.0.0.6/32\"]|[\"0.0.0.0/0\"]|null"},
		{`let f = (a:long, b:long) { a - b }; print f(b=1, 5), assert(2 > 1, "never")`, "print_0:long,print_1:bool\n4|true"},
		{`set query_datascope = hotcache; set query_bin_auto_size = 10; range x from 3 to 25 step 7 | summarize count() by bin_auto(x)`, "x:long,count_:long\n0|1\n10|2\n20|1"},
		{`print gettype(dynamic(5)), gettype(5), gettype(dynamic(5000000000))`, "print_0:string,print_1:string,print_2:string\nint|long|long"},
		{`datatable(d:dynamic)[dynamic(1), dynamic("1")] | where d == 1 | count`, "Count:long\n1"},
		{`Logs | summarize arg_min(Bytes, *) by User | where User == "alice" | getschema | project ColumnName`, "ColumnName:string\nUser\nBytes\nTimeGenerated\nAction\nData"},
		{`Logs | summarize percentile(Bytes, 50), percentiles(Bytes, 10, 90)`, "percentile_Bytes_50:long,percentile_Bytes_10:long,percentile_Bytes_90:long\n100|50|200"},
		{`Logs | project strlen(User), toupper(User), abs(Bytes) | take 1`, "strlen_User:long,Column1:string,Bytes:long\n5|ALICE|100"},
		{`Logs | summarize dcount(tostring(Data.ip))`, "dcount_ip:long\n3"},
		{`Logs | summarize count() by tostring(Data.ip) | count`, "Count:long\n3"},
		{`Logs | top 3 by User asc, Bytes desc | project User, Bytes`, "User:string,Bytes:long\nalice|100\nalice|50\nbob|200"},
		{`Logs | search "192.168" | project User`, "User:string\ncarol"},
		{`Logs | serialize | extend prevUser = prev(User), rn = row_number() | project prevUser, rn | take 2`, "prevUser:string,rn:long\n|1\nalice|2"},
		{`Logs | make-series n = count() default = 0 on TimeGenerated from datetime(2026-08-04 08:00) to datetime(2026-08-04 10:00) step 1h`, "n:dynamic,TimeGenerated:dynamic\n[2,2]|[\"2026-08-04T08:00:00Z\",\"2026-08-04T09:00:00Z\"]"},
		{`Logs | where TimeGenerated > ago(1d) | count`, "Count:long\n4"},
		{`range x from 1 to 3 step 1 | extend k = long(null) | summarize arg_max(k, x), arg_min(k, x)`, "k:long,x:long,k1:long,x1:long\nnull|1|null|1"},
		{`Logs | summarize count(Bytes), countif(isnotnull(Bytes)), dcount(Bytes)`, "count_Bytes:long,countif_:long,dcount_Bytes:long\n4|3|3"},
		{`let V1 = view () { print x=1 }; let V2 = view () { print x=2 }; let V3 = () { print x=3 }; union withsource=T V*, Lo* | summarize count() by T | sort by T asc`, "T:string,count_:long\nLogs|4\nV1|1\nV2|1"},
		{`union withsource=T (print x=1 | as A), (print x=2 | as B)`, "T:string,x:long\nA|1\nB|2"},
		{`union (print x=1), (print x=toint(2)), (print x_long=3)`, "x_long1:long,x_int:int,x_long:long\n1|null|null\nnull|2|null\nnull|null|3"},
		{`print d = dynamic({"a":1,"b":"x"}), k = 2 | evaluate bag_unpack(d) : (*, a:long, c:string)`, "k:long,a:long,c:string\n2|1|null"},
		{`Logs | make-series n = count(), one = 1 default = -1 on TimeGenerated from datetime(2026-08-04 08:00) to datetime(2026-08-04 11:00) step 1h | project n, one`, "n:dynamic,one:dynamic\n[2,2,0]|[1,1,-1]"},
		{`range x from 1 to 4 step 1 | summarize percentilesw(x, x, 0, 50, 100), percentilesw_array(x, 5 - x, dynamic([10, 90]))`, "percentile_x_0:long,percentile_x_50:long,percentile_x_100:long,percentile_x:dynamic\n1|3|4|[1,3]"},
		{`Logs | take 1 | project-by-names "A*", dynamic(["User", "Nope", "Action"]), "User"`, "Action:string,User:string\nlogin|alice"},
		{`let F = (n:long) { Logs | project User, Bytes }; print a = column_names_of(F(1)), b = column_names_of(Logs)`, "a:dynamic,b:dynamic\n[\"User\",\"Bytes\"]|[\"TimeGenerated\",\"User\",\"Action\",\"Bytes\",\"Data\"]"},
		{`range x from 1 to 10 step 1 | evaluate rows_near(x == 3 or x == 5 or x == 10, 1, 0) | summarize make_list(x)`, "list_x:dynamic\n[2,3,4,5,9,10]"},
		{`range x from 1 to 10 step 1 | evaluate rows_near(x == 9, 2) | summarize make_list(x)`, "list_x:dynamic\n[7,8,9,10]"},
		{`let L = datatable(net:string, k:string, tag:string)["10.0.0.0/8","a","wide","10.1.0.0/16","a","narrow","10.1.0.0/16","b","other"]; datatable(ip:string, k:string)["10.1.2.3","a","10.2.0.1","a","10.1.2.3","b","11.0.0.1","a"] | evaluate ipv4_lookup(L, ip, net, k, return_unmatched=true)`, "ip:string,k:string,net:string,tag:string\n10.1.2.3|a|10.1.0.0/16|narrow\n10.2.0.1|a|10.0.0.0/8|wide\n10.1.2.3|b|10.1.0.0/16|other\n11.0.0.1|a|null|null"},
		{`datatable(a:long)[1,2] | join kind=leftouter (datatable(a:long)[1] | extend c="x") on a | project a, c`, "a:long,c:string\n1|x\n2|null"},
		{`datatable(a:long)[1] | lookup (datatable(a:long, b:string)[1,"x",1,"y"]) on a`, "a:long,b:string\n1|x\n1|y"},
		{`print has_ipv4("1.2.3.4 5.6.7.8", "5.6.7.8"), has_ipv4("1.2.3.4,5.6.7.8", "5.6.7.8"), has_ipv4("x1.2.3.4", "1.2.3.4"), has_ipv4("1.2.3.4.5", "1.2.3.4")`, "print_0:bool,print_1:bool,print_2:bool,print_3:bool\ntrue|true|false|false"},
		{`range x from 9223372036854775800 to 9223372036854775807 step 5 | extend r = range(x, 9223372036854775807, 5)`, "x:long,r:dynamic\n9223372036854775800|[9223372036854775800,9223372036854775805]\n9223372036854775805|[9223372036854775805]"},
		{`range x from 1 to 5 step 1 | extend r = iff(x % 2 == 0, row_number(), -1), c = iff(x > 2, row_cumsum(x), 0) | where x > 3`, "x:long,r:long,c:long\n4|4|10\n5|-1|15"},
		{`print v = max_of(3, 2.5) | extend t = gettype(v), i = gettype(int(1))`, "v:real,t:string,i:string\n3|real|int"},
		{`print substring("ABCD", -1, 2), substring("abc", 1, 9223372036854775807), substring("abc", 9223372036854775807), substring("abc", -9223372036854775807, 9223372036854775807)`, "print_0:string,print_1:string,print_2:string,print_3:string\nA|bc||"},
		{`print datetime_diff("nanosecond", datetime(2300-01-01), datetime(1900-01-01)), datetime_add("second", 100000000, datetime(2026-01-01)), datetime_add("day", -1, datetime(0001-01-01)), datetime(9999-12-31) + 1d, datetime_diff("week", datetime(2026-08-09), datetime(2026-08-08))`, "print_0:long,print_1:datetime,print_2:datetime,print_3:datetime,print_4:long\nnull|\"2029-03-03T09:46:40Z\"|null|null|1"},
		{`print make_datetime(2020, 2, 30), make_datetime(2020, 1, 1, 25, 0, 0), make_datetime(2020, 2, 29, 23, 59, 59.5)`, "print_0:datetime,print_1:datetime,print_2:datetime\nnull|null|\"2020-02-29T23:59:59.5000000Z\""},
		{`print todatetime("Sat, 8 Nov 2014 15:05:02 EST"), todatetime("08 Nov 14 15:05 PDT"), todatetime("Sat, 8 Nov 2014 15:05:02 XYZ")`, "print_0:datetime,print_1:datetime,print_2:datetime\n\"2014-11-08T20:05:02Z\"|\"2014-11-08T22:05:00Z\"|null"},
		{`print extract_all(@"(?P<k>\w)=(?P<v>\d)", dynamic(["v", "k"]), "a=1 b=2")`, "print_0:dynamic\n[[\"1\",\"a\"],[\"2\",\"b\"]]"},
		{`print int(2147483647) + int(1)`, "print_0:int\n-2147483648"},
		{`print isnan(real(nan)), real(+inf), real(-inf) < 0`, "print_0:bool,print_1:real,print_2:bool\ntrue|\"Infinity\"|true"},
		{`print round(1.234, 400), round(1234.5, -400), round(1234, -400)`, "print_0:real,print_1:real,print_2:long\n1.234|0|0"},
		{`Logs | where * has "failed" | project User`, "User:string\ncarol"},
		{`datatable(V:long)[1,2,3] | scan declare (a:long=0, b:long=7) with (step s1: V==1 => b = 9; step s2: V>1 => a = V;)`, "V:long,a:long,b:long\n1|0|9\n2|2|9\n3|3|9"},
		{`datatable(U:string, W:long)["a",1, "a",long(null), "a",5, "b",2] | top-hitters 2 of U by W`, "U:string,approximate_sum_W:long\na|6\nb|2"},
		{`Logs | where User == "zz" | make-series c=count() on TimeGenerated step 1h by User`, "User:string,c:dynamic,TimeGenerated:dynamic"},
		{`datatable(a:long)[] | summarize variance(a), stdev(a)`, "variance_a:real,stdev_a:real\n0|0"},
		{`print "İstanbul" contains "İstanbul", "İstanbul" has "İst", "x KELVIN" has "kelvin"`, "print_0:bool,print_1:bool,print_2:bool\ntrue|false|true"},
		{`print d = dynamic({"p": "C:\\Windows\\System32", "c": "whoami\npowershell -enc"}) | project a = d has "powershell", b = d contains @"C:\Windows", c = d !contains @"C:\Windows", e = d startswith "C:"`, "a:bool,b:bool,c:bool,e:bool\ntrue|true|false|false"},
		{`print x = 5 | where x<-1 or 2--1 == 3 | count`, "Count:long\n1"},
		{`print "foo—bar" has "foo", "café-x" has "café", "cafés" has "café", "x日本語" has "日本語", gettype(guid(74be27de-1e4e-49d9-b579-fe0b331d3642)), gettype(new_guid())`, "print_0:bool,print_1:bool,print_2:bool,print_3:bool,print_4:string,print_5:string\ntrue|true|false|false|guid|guid"},
		{`print c=array_iff(dynamic([1,0,50]),"yes","no"), a=array_iff(dynamic(["s", null]),1,0)`, "c:dynamic,a:dynamic\n[\"yes\",\"no\",\"yes\"]|[null,null]"},
		{`print bag_set_key(dynamic({"a":{"b":1,"c":2}}), "$.a.b", "x"), bag_set_key(dynamic({}), "$.n.m", 1)`, "print_0:dynamic,print_1:dynamic\n{\"a\":{\"b\":\"x\",\"c\":2}}|{\"n\":{\"m\":1}}"},
		{`print tohex(toint(-256), 8), tohex(1, 20), tohex(-256)`, "print_0:string,print_1:string,print_2:string\nffffff00|0000000000000001|ffffffffffffff00"},
		{`print parse_path(@"\\shared\users\file.txt").RootPath`, "print_0:dynamic\n"},
		{`let A = datatable(h:string, x:long)["h1",200]; let B = datatable(h:string, y:string)["h2","q"]; search in (A, B) x > 100 or y == "q"`, "$table:string,h:string,x:long,y:string\nA|h1|200|null\nB|h2|null|q"},
		{`let A=datatable(h:string,x:long)["h1",200]; let B=datatable(h:string,x:long,y:string)["h2",300,"q"]; find in (A, B) where x > 100`, "source_:string,h:string,x:long,pack_:dynamic\nA|h1|200|{}\nB|h2|300|{\"y\":\"q\"}"},
		{`find "carol" | project User`, "User:string\ncarol"},
		{`datatable(h:string,u:string,n:long)["h1","a",1,"h1","b",5] | summarize take_anyif(u, n>3), c = count() by h`, "h:string,u:string,c:long\nh1|b|2"},
		{`.show tables`, "TableName:string,DatabaseName:string,Folder:string,DocString:string\nLogs|striem||"},
	}
	for _, c := range cases {
		got, err := run(t, c.query)
		if err != nil {
			t.Errorf("%s\n  error: %v", c.query, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s\n  got:  %q\n  want: %q", c.query, got, c.want)
		}
	}
}

func TestErrors(t *testing.T) {
	cases := []struct{ query, contains string }{
		{`Missing | count`, "unknown table"},
		{`Logs | where Nope == 1`, "Nope"},
		{`Logs | project nosuchfn(User)`, "unknown function"},
		{`Logs | where`, ""},
		{`print count()`, "summarize"},
		{`let f = () { f() }; print f()`, ""},
		{`declare query_parameters(x:long); print x`, "not supported"},
		{`print x = 1 | where x matches regex "("`, "regex"},
		{`print dynamic([dynamic 1])`, "unexpected dynamic"},
		{`print x = 1 | where assert(x > 1, "x is small")`, "assertion failed: x is small"},
	}
	for _, c := range cases {
		_, err := run(t, c.query)
		if err == nil {
			t.Errorf("%s: expected an error", c.query)
			continue
		}
		if !strings.Contains(err.Error(), c.contains) {
			t.Errorf("%s: error %q lacks %q", c.query, err, c.contains)
		}
	}
	_, err := run(t, "Logs |\n  where Nope == 1")
	var qe *Error
	if !errors.As(err, &qe) || qe.Span.Line != 2 {
		t.Errorf("error position: %#v", err)
	}
}

func TestLimits(t *testing.T) {
	ctx := context.Background()
	if _, err := Run(ctx, fixture(), `range x from 1 to 5000000 step 1 | summarize make_list(x)`, Options{MaxCells: 1000}); !errors.Is(err, ErrBudget) {
		t.Errorf("budget: %v", err)
	}
	if _, err := Run(ctx, fixture(), `range x from 1 to 3000 step 1 | join kind=inner (range x from 1 to 3000 step 1 | extend k = 1) on $left.x == $right.k`, Options{MaxRows: 100}); err == nil {
		t.Error("row limit")
	}
	// Large computed strings count by their bytes, not as single cells.
	for _, q := range []string{
		`range x from 1 to 3000 step 1 | summarize make_list(strrep(tostring(x), 250000))`,
		`range x from 1 to 3000 step 1 | summarize dcount(strrep(tostring(x), 250000))`,
	} {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		before := m.TotalAlloc
		if _, err := Run(ctx, fixture(), q, Options{MaxBytes: 64 << 20}); !errors.Is(err, ErrBudget) {
			t.Errorf("%s: %v", q, err)
		}
		runtime.ReadMemStats(&m)
		if grew := m.TotalAlloc - before; grew > 256<<20 {
			t.Errorf("%s allocated %d MB", q, grew>>20)
		}
	}
	// A huge computed column is computed on read, not stored, and reads
	// still stop at the deadline.
	short, stop := context.WithTimeout(ctx, 300*time.Millisecond)
	started := time.Now()
	_, err := Run(short, fixture(), `range x from 1 to 100000 step 1 | extend s = strrep(tostring(x), 250000) | summarize max(strlen(s))`, Options{MaxBytes: 64 << 20})
	stop()
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > time.Second {
		t.Errorf("deferred deadline: %v after %v", err, time.Since(started))
	}
	// A large computed column within budget overall is computed on read
	// rather than refused.
	r, err := Run(ctx, fixture(), `range x from 1 to 3000 step 1 | extend s = strrep(tostring(x % 10), 20000) | where s startswith "1" | extend n = strlen(s) | summarize count(), max(n)`, Options{MaxBytes: 64 << 20})
	if err != nil || render(r) != "count_:long,max_n:long\n300|20000" {
		t.Errorf("deferred column: %v %v", err, r)
	}
	// Volatile columns are stored, so reads agree.
	r, err = Run(ctx, fixture(), `range x from 1 to 3000 step 1 | extend s = strcat(new_guid(), strrep("x", 20000)) | where s != "" | summarize dcount(s)`, Options{MaxBytes: 64 << 20})
	if !errors.Is(err, ErrBudget) {
		t.Errorf("volatile column: %v", err)
	}
	expired, cancel := context.WithTimeout(ctx, time.Millisecond)
	defer cancel()
	time.Sleep(2 * time.Millisecond)
	if _, err := Run(expired, fixture(), `range x from 1 to 10000000 step 1 | summarize count() by x % 7`, Options{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("deadline: %v", err)
	}
	// Deep nesting must fail cleanly, not exhaust the stack.
	if _, err := Run(ctx, fixture(), "print "+strings.Repeat("(", 5000)+"1"+strings.Repeat(")", 5000), Options{}); err != nil && !strings.Contains(err.Error(), "deep") && !strings.Contains(err.Error(), "nest") {
		t.Logf("parentheses: %v", err)
	}
	for _, deep := range []string{strings.Repeat("-", 5000) + "1", strings.Repeat("1+", 5000) + "1", strings.Repeat("print x = 1 | ", 3000) + "count"} {
		if _, err := Run(ctx, fixture(), "print "+deep, Options{}); err == nil {
			t.Errorf("%.20s...: expected a depth error", deep)
		}
	}
}

func TestResultRows(t *testing.T) {
	r, err := Run(context.Background(), fixture(), `Logs | project User`, Options{ResultRows: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Rows) != 2 || !r.Truncated || r.Rows[1][0] != "bob" {
		t.Fatalf("rows %v truncated %v", r.Rows, r.Truncated)
	}
}

func TestTimeRange(t *testing.T) {
	r, err := Run(context.Background(), fixture(), `Logs | count`, Options{TimeRange: &TimeRange{Start: ts("2026-08-04T08:30:00Z"), End: ts("2026-08-04T09:15:00Z")}})
	if err != nil {
		t.Fatal(err)
	}
	if got := render(r); got != "Count:long\n2" {
		t.Fatalf("got %q", got)
	}
}
