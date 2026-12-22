package engine

import "testing"

// Features the documentation corpus does not reach.
func TestUncoveredFeatures(t *testing.T) {
	for query, want := range map[string]string{
		`Logs | where User =~ "ALICE" and Action !~ "LOGOUT" | count`:                                                                                           "Count:long\n1",
		`Logs | project User, Bytes | join kind=inner (datatable(Who:string, Team:string)["bob","blue"]) on $left.User == $right.Who | project User, Who, Team`: "User:string,Who:string,Team:string\nbob|bob|blue",
		`Logs | join kind=rightanti (datatable(Who:string)["bob","zed"]) on $left.User == $right.Who`:                                                           "Who:string\nzed",
		`Logs | extend p = strcat("^", substring(User, 0, 2)) | where User matches regex p | count`:                                                             "Count:long\n4",
		`print replace_regex("john smith", @"(\w+) (\w+)", @"\2, \1 $1")`:                                                                                       "print_0:string\nsmith, john $1",
		`Logs | project User, Action, Bytes | evaluate pivot(Action, sum(Bytes), User) | sort by User asc | project User, login, logout`:                        "User:string,login:long,logout:long\nalice|100|50\nbob|200|0\ncarol|0|0",
		`print a = 1, b = "x" | evaluate narrow()`:                                                                                                              "Row:long,Column:string,Value:string\n0|a|1\n0|b|x",
		`range i from 1 to 100 step 1 | sample 7 | count`:                                                                                                       "Count:long\n7",
		`print punycode_from_string("bücher"), punycode_to_string("bcher-kva")`:                                                                                 "print_0:string,print_1:string\nbcher-kva|bücher",
		`print gzip_decompress_from_base64_string(gzip_compress_to_base64_string("evidence"))`:                                                                  "print_0:string\nevidence",
		`print parse_command_line('cmd.exe /c "whoami /all"', "windows")`:                                                                                       "print_0:dynamic\n[\"cmd.exe\",\"/c\",\"whoami /all\"]",
	} {
		if got, err := run(t, query); err != nil || got != want {
			t.Errorf("%s\n got %q %v\nwant %q", query, got, err, want)
		}
	}
}
