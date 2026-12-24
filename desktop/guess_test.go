package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kawijayaa/striem/internal/deploy"
)

func write(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTableName(t *testing.T) {
	for name, want := range map[string]string{
		"signins.ndjson": "Signins", "signins.NDJSON.gz": "Signins", "access.log.1": "Access_log_1",
		"o'brien@example.com-audit.csv": "O_brien_example_com_audit", "2024-01.json": "Log_2024_01",
		"events.csv": "Events_log", "日本.log": "Logs", "noextension": "Noextension",
	} {
		got := tableName("/logs/" + name)
		if got != want || !deploy.ValidTableName(got) {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestGuess(t *testing.T) {
	apache := `203.0.113.9 - - [10/Oct/2024:13:55:36 +0200] "GET / HTTP/1.1" 200 23 "-" "curl/8"` + "\n"
	for _, test := range []struct {
		name, file, text string
		want             deploy.Dataset
		note             string
	}{
		{"ndjson", "a.ndjson", `{"user":"a","endTime":"2024-01-01T00:00:00Z","time":"2024-01-01T00:00:00Z"}`,
			deploy.Dataset{Format: "json", TimestampPath: "time"}, ""},
		{"nested time with a dotted key", "a.json", `{"event":{"log.time":1704067200123}}`,
			deploy.Dataset{Format: "json", TimestampPath: `event.log\.time`}, ""},
		{"records in an object", "trail.json", `{"version":1,"Records":[{"eventTime":"2024-01-01T00:00:00Z","resources":[{"a":1}]}]}`,
			deploy.Dataset{Format: "json", RecordsPath: "Records", TimestampPath: "eventTime"}, ""},
		{"arrays in several objects are not the records", "a.json", `{"time":"2024-01-01T00:00:00Z","items":[{"a":1}]}` + "\n" + `{"time":"2024-01-01T00:00:01Z","items":[{"a":1}]}`,
			deploy.Dataset{Format: "json", TimestampPath: "time"}, ""},
		{"csv with day first", "a.csv", "Date,User\n13/02/2024 4:05:06 PM,a\n1/02/2024 4:05:06 PM,b\n",
			deploy.Dataset{Format: "csv", TimestampPath: "Date", TimestampFormat: "2/01/2006 3:04:05 PM"}, ""},
		{"csv with unclear days", "a.csv", "Date,User\n3/02/2024 4:05:06 PM,a\n",
			deploy.Dataset{Format: "csv", TimestampPath: "Date"}, "month/day/year"},
		{"semicolons", "a.csv", "time;user;note\n2024-01-01 00:00:00;a;x,y\n",
			deploy.Dataset{Format: "csv", Delimiter: ";", TimestampPath: "time"}, ""},
		{"a table without a telling name", "export.txt", "time\tuser\thost\n2024-01-01 00:00:00\ta\tb\n",
			deploy.Dataset{Format: "csv", Delimiter: "tab", TimestampPath: "time"}, ""},
		{"apache", "access.log", apache + apache,
			deploy.Dataset{Format: "text", Pattern: linePatterns[0], TimestampPath: "time", TimestampFormat: "02/Jan/2006:15:04:05 -0700"}, ""},
		{"python logging", "app.log", "2024-01-01 00:00:00,123 INFO started\n",
			deploy.Dataset{Format: "text", Pattern: linePatterns[3], TimestampPath: "time"}, ""},
		{"unknown text", "notes.log", "hello, there\nworld\n",
			deploy.Dataset{Format: "text"}, "No known line format"},
		{"zeek", "conn.log", "#separator \\x09\n#fields\tts\tuid\tduration\n#types\ttime\tstring\tinterval\n1704067200.5\tC1\t3.5\n",
			deploy.Dataset{Format: "zeek", TimestampPath: "ts"}, ""},
		{"iis", "u_ex.log", "#Fields: date time cs-method time-taken\n2024-01-01 00:00:00 GET 5\n",
			deploy.Dataset{Format: "w3c", TimestampPath: "timestamp"}, ""},
		{"no time", "a.json", `{"user":"a","id":12}`, deploy.Dataset{Format: "json"}, "No time field"},
		{"a time under another name", "mail.csv", "Subject,Received\nMeet at 10:30,12/06/2026 10:10:53 PM\nHi,13/06/2026 1:10:53 AM\n",
			deploy.Dataset{Format: "csv", TimestampPath: "Received", TimestampFormat: "2/01/2006 3:04:05 PM"}, ""},
		{"not text", "a.bin", "\x00\x01\x02", deploy.Dataset{Format: "auto"}, ""},
		{"empty", "a.json", "", deploy.Dataset{Format: "json"}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, note := guess(t.Context(), write(t, test.file, test.text))
			got.Name, got.Table, got.Path = "", "", ""
			if got.Format != test.want.Format || got.Delimiter != test.want.Delimiter || got.RecordsPath != test.want.RecordsPath ||
				got.Pattern != test.want.Pattern || got.TimestampPath != test.want.TimestampPath || got.TimestampFormat != test.want.TimestampFormat {
				t.Errorf("got  %+v\nwant %+v", got, test.want)
			}
			if test.note == "" && note != "" || !strings.Contains(note, test.note) {
				t.Errorf("note %q, want %q", note, test.note)
			}
		})
	}
}

func TestGuessYear(t *testing.T) {
	path := write(t, "auth.log", "Dec 30 10:00:00 web sshd[12]: Accepted\nJan  2 10:00:00 web sshd[12]: Closed\n")
	changed := time.Date(2024, 1, 2, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, changed, changed); err != nil {
		t.Fatal(err)
	}
	d, note := guess(t.Context(), path)
	if d.TimestampFormat != "Jan _2 15:04:05" || d.TimestampYear != 2023 || !strings.Contains(note, "no year") {
		t.Errorf("%+v, note %q", d, note)
	}
}
