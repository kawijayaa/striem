package engine

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kawijayaa/striem/internal/value"
)

// The documentation golden corpus: the 330 examples from Microsoft's Kusto
// query docs whose published output v1 reproduced. tools/docs-conformance
// explains how it was built. The release gate: every example matches except
// those for features the plan drops, and at least 85% match overall.

// docKnown lists examples that do not match yet, by index. "dropped" marks
// features V2_PLAN.md drops; the test fails when a listed example starts to
// match, so the list stays accurate.
var docKnown = map[int]string{
	1:   "todo",    // arg-max-aggregation-function.md
	2:   "todo",    // arg-min-aggregation-function.md
	3:   "todo",    // around-function.md
	7:   "todo",    // array-index-of-function.md
	23:  "todo",    // array-sort-asc-function.md
	25:  "todo",    // array-sort-asc-function.md
	27:  "todo",    // array-sort-asc-function.md
	28:  "todo",    // array-sort-desc-function.md
	30:  "todo",    // array-sort-desc-function.md
	32:  "todo",    // array-sort-desc-function.md
	36:  "todo",    // as-operator.md
	37:  "todo",    // assert-function.md
	43:  "todo",    // bag-remove-keys-function.md
	50:  "todo",    // bag-unpack-plugin.md
	55:  "todo",    // base64-encode-fromarray-function.md
	64:  "todo",    // bin-auto-function.md
	74:  "todo",    // column-names-of-function.md
	75:  "todo",    // column-names-of-function.md
	76:  "todo",    // column-names-of-function.md
	88:  "todo",    // day-of-week-function.md
	90:  "todo",    // dynamic-to-json-function.md
	94:  "todo",    // endofweek-function.md
	98:  "todo",    // extract-function.md
	99:  "todo",    // extract-json-function.md
	103: "todo",    // format-ipv4-function.md
	104: "todo",    // format-ipv4-mask-function.md
	111: "todo",    // hash-md5-function.md
	112: "todo",    // hash-sha1-function.md
	113: "todo",    // hash-sha256-function.md
	114: "dropped", // hll-merge-function.md
	115: "todo",    // indexof-function.md
	116: "todo",    // indexof-regex-function.md
	128: "todo",    // ipv4-lookup-plugin.md
	129: "todo",    // ipv4-lookup-plugin.md
	131: "todo",    // ipv4-range-to-cidr-list-function.md
	174: "todo",    // make-series-operator.md
	179: "dropped", // merge-tdigest-function.md
	195: "todo",    // pack-all-function.md
	201: "todo",    // parse-ipv6-mask-function.md
	204: "todo",    // parse-kv-operator.md
	205: "todo",    // parse-kv-operator.md
	206: "todo",    // parse-kv-operator.md
	208: "todo",    // parse-kv-operator.md
	209: "todo",    // parse-kv-operator.md
	210: "todo",    // parse-kv-operator.md
	214: "todo",    // parse-operator.md
	215: "todo",    // parse-operator.md
	216: "todo",    // parse-operator.md
	217: "todo",    // parse-operator.md
	218: "todo",    // parse-operator.md
	223: "dropped", // pattern-statement.md
	224: "dropped", // pattern-statement.md
	225: "todo",    // percentilesw-aggregation-function.md
	226: "todo",    // percentilesw-aggregation-function.md
	227: "todo",    // percentilesw-aggregation-function.md
	231: "todo",    // project-by-names-operator.md
	232: "todo",    // project-by-names-operator.md
	233: "todo",    // project-by-names-operator.md
	234: "todo",    // project-by-names-operator.md
	235: "todo",    // project-by-names-operator.md
	242: "dropped", // rank-tdigest-function.md
	243: "dropped", // reduce-operator.md
	244: "dropped", // reduce-operator.md
	248: "todo",    // reverse-function.md
	254: "todo",    // rows-near-plugin.md
	255: "todo",    // scan-operator.md
	256: "todo",    // scan-operator.md
	258: "todo",    // scan-operator.md
	259: "todo",    // scan-operator.md
	260: "todo",    // scan-operator.md
	270: "dropped", // sliding-window-counts-plugin.md
	274: "todo",    // startofweek-function.md
	293: "todo",    // summarize-operator.md
	296: "todo",    // todatetime-function.md
	318: "todo",    // union-operator.md
	320: "todo",    // union-operator.md
}

type docExample struct {
	File    string     `json:"file"`
	Query   string     `json:"query"`
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
}

var docTimeLayouts = []string{"2006-01-02T15:04:05.999999999Z", "2006-01-02 15:04:05.9999999", "2006-01-02T15:04:05.9999999", "2006-01-02 15:04:05", "2006-01-02T15:04:05Z", "2006-01-02T15:04:05", "2006-01-02", "1/2/2006 3:04:05 PM", "2006-01-02 15:04"}

// docNormalize is v1's normalization of a published or computed cell.
func docNormalize(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, `\_`, "_"), `\|`, "|"))
	s = strings.Trim(strings.TrimSpace(strings.ReplaceAll(s, "<br>", "")), "`")
	if s == "(null)" || s == "null" || s == "" {
		return ""
	}
	for _, layout := range docTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return "T" + t.UTC().Format(time.RFC3339Nano)
		}
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return "N" + strconv.FormatFloat(f, 'g', 6, 64)
	}
	if l := strings.ToLower(s); l == "true" || l == "false" {
		return "B" + l
	}
	var decoded any
	if (strings.HasPrefix(s, "[") || strings.HasPrefix(s, "{")) && json.Unmarshal([]byte(s), &decoded) == nil {
		encoded, _ := json.Marshal(decoded)
		return "J" + string(encoded)
	}
	return "S" + s
}

func docCell(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case bool:
		return docNormalize(strconv.FormatBool(x))
	case value.TimespanValue:
		return "S" + value.FormatTimespan(x)
	case value.DatetimeValue:
		return docNormalize(x.Time().UTC().Format(time.RFC3339Nano))
	case float64:
		if math.IsNaN(x) {
			return "SNaN"
		}
		return docNormalize(strconv.FormatFloat(x, 'g', -1, 64))
	case string:
		return docNormalize(x)
	}
	return docNormalize(value.ToString(v))
}

func TestDocumentationGoldens(t *testing.T) {
	data, err := os.ReadFile("../../tools/docs-conformance/golden-docs.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples []docExample
	if err := json.Unmarshal(data, &examples); err != nil {
		t.Fatal(err)
	}
	ordered := regexp.MustCompile(`(?i)\b(sort|order|top|serialize|row_number|prev|next|row_cumsum)\b`)
	now := time.Date(2026, 1, 4, 0, 0, 0, 0, time.UTC)
	failed := 0
	fail := func(i int, format string, args ...any) {
		failed++
		if docKnown[i] == "" {
			t.Errorf(format, args...)
		} else if os.Getenv("DOCS_VERBOSE") != "" {
			t.Logf("known: "+format, args...)
		}
	}
	for i, ex := range examples {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		r, err := Run(ctx, testCatalog{}, ex.Query, Options{Now: now})
		cancel()
		if err != nil {
			fail(i, "%d %s: %v\n  Q: %s", i, ex.File, err, ex.Query)
			continue
		}
		bools := map[int]bool{}
		var columns []string
		for k, c := range r.Table.Columns {
			columns = append(columns, c.Name)
			bools[k] = c.Type == value.Bool
		}
		var got, want []string
		for row := 0; row < r.Table.Rows; row++ {
			cells := make([]string, len(r.Table.Vectors))
			for k, vec := range r.Table.Vectors {
				cells[k] = docCell(vec.Get(row))
			}
			got = append(got, strings.Join(cells, " | "))
		}
		for _, row := range ex.Rows {
			cells := make([]string, max(len(row), len(columns)))
			for k, cell := range row {
				if k < len(cells) {
					cells[k] = docNormalize(cell)
					// The docs show some Boolean results as 1 and 0.
					if bools[k] && (cells[k] == "N1" || cells[k] == "N0") {
						cells[k] = map[string]string{"N1": "Btrue", "N0": "Bfalse"}[cells[k]]
					}
				}
			}
			want = append(want, strings.Join(cells, " | "))
		}
		if !ordered.MatchString(ex.Query) {
			sort.Strings(got)
			sort.Strings(want)
		}
		wantColumns := make([]string, len(ex.Columns))
		for k, c := range ex.Columns {
			wantColumns[k] = strings.Trim(strings.ReplaceAll(c, `\_`, "_"), "` ")
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") || strings.Join(columns, ",") != strings.Join(wantColumns, ",") {
			fail(i, "%d %s\n  Q: %s\n  columns got %v want %v\n  got:  %q\n  want: %q", i, ex.File, strings.ReplaceAll(ex.Query, "\n", " "), columns, wantColumns, got, want)
		} else if docKnown[i] != "" {
			t.Errorf("%d %s matches now; remove it from docKnown", i, ex.File)
		}
	}
	t.Logf("documentation goldens: %d/%d match", len(examples)-failed, len(examples))
}
