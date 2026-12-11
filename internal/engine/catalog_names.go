package engine

import "slices"

// specialNames are functions compiled outside the scalar registry.
var specialNames = []string{
	"iff", "iif", "case", "coalesce", "toscalar", "materialize", "isnull", "isnotnull", "notnull", "isempty",
	"isnotempty", "notempty", "now", "ago", "rand", "new_guid", "column_ifexists", "pack_all", "bag_pack_columns",
	"prev", "next", "row_number", "row_cumsum", "row_rank_dense", "row_rank_min", "row_window_session",
	"datetime", "timespan", "dynamic", "column_names_of", "bin_auto",
}

// OperatorNames lists the tabular operators the engine runs.
var OperatorNames = []string{
	"as", "count", "distinct", "evaluate", "extend", "getschema", "invoke", "join", "limit", "lookup",
	"make-series", "mv-apply", "mv-expand", "order by", "parse", "parse-kv", "parse-where", "partition",
	"project", "project-away", "project-by-names", "project-keep", "project-rename", "project-reorder", "render", "sample",
	"sample-distinct", "scan", "search", "serialize", "sort by", "summarize", "take", "top", "top-hitters",
	"top-nested", "union", "where",
}

// FunctionNames lists the scalar functions, sorted.
func FunctionNames() []string {
	names := append([]string(nil), specialNames...)
	for name := range scalarFns {
		names = append(names, name)
	}
	return sortedUnique(names)
}

// AggregateNames lists the aggregation functions, sorted.
func AggregateNames() []string {
	var names []string
	for name := range aggregateFns {
		names = append(names, name)
	}
	return sortedUnique(names)
}

func sortedUnique(names []string) []string {
	slices.Sort(names)
	return slices.Compact(names)
}
