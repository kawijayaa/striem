package engine

import (
	"strings"

	"github.com/kawijayaa/striem/internal/syntax"
)

// Result-name rules from the ResultNameKind declarations in
// microsoft/Kusto-Query-Language (src/Kusto.Language/Functions.cs and
// Aggregates.cs, Apache-2.0), as KSQL generated them. Functions without a
// rule give no name, so unnamed columns become ColumnN.

type nameKind uint8

const (
	nameFirst         nameKind = iota + 1 // the first argument's name
	nameOnly                              // the argument's name, when there is one argument
	namePrefixFirst                       // prefix_first
	nameFunctionFirst                     // function_first, when the first has a name
)

type nameRule struct {
	kind   nameKind
	prefix string
}

var nameRules = map[string]nameRule{}

// conversionNames keep the first argument's bound name, so
// tostring(Event.System.EventID) is named Event_System_EventID.
var conversionNames = map[string]bool{}

func init() {
	add := func(names string, rule nameRule) {
		for _, name := range strings.Fields(names) {
			nameRules[name] = rule
		}
	}
	// These functions name their result after their first argument.
	add(`abs acos asin atan atan2 bin bin_at bin_auto binary_all_and
		binary_all_or binary_all_xor binary_and binary_not binary_or
		binary_shift_left binary_shift_right binary_xor bitset_count_ones
		ceiling column_ifexists columnifexists cos erf erfc exp exp10 exp2
		floor format_datetime format_timespan gamma log log10 log2 loggamma
		parse_csv parse_json parse_xml parsejson passthrough pow rand round
		sin split sqrt startofday take_anyif tan tobool toboolean todatetime
		todecimal todouble todynamic toguid tohex toint tolong toobject toreal
		tostring totime totimespan`, nameRule{kind: nameFirst})
	// These prefix it with their own name, as sum_x.
	for _, name := range strings.Fields(`
		anyif avg avgif count count_distinct count_distinctif countif dcount
		dcountif max maxif min minif repeat stdev stdevif stdevp sum sumif
		variance varianceif variancep variancepif`) {
		nameRules[name] = nameRule{namePrefixFirst, name}
	}
	// These prefix it with a fixed word, as list_x.
	add("make_list make_list_if make_list_with_nulls makelist", nameRule{namePrefixFirst, "list"})
	add("make_set make_set_if makeset", nameRule{namePrefixFirst, "set"})
	add("make_bag make_bag_if", nameRule{namePrefixFirst, "bag"})
	add("make_dictionary", nameRule{namePrefixFirst, "dictionary"})
	add("buildschema", nameRule{namePrefixFirst, "schema"})
	add("gettype", nameRule{namePrefixFirst, "type"})
	add("treepath", nameRule{namePrefixFirst, "tree"})
	add("make_datetime make_timespan", nameRule{kind: nameOnly})
	add("string_size strlen", nameRule{kind: nameFunctionFirst})
	for _, name := range strings.Fields(`
		parse_json parsejson todynamic toobject parse_csv parse_xml tostring tohex tolong toint
		toreal todouble todatetime totimespan totime tobool toboolean todecimal toguid`) {
		conversionNames[name] = true
	}
}

// lastName is the last member of a dotted name.
func lastName(name string) string {
	parts := strings.Split(name, ".")
	return unquoteName(parts[len(parts)-1])
}

// inferredName applies Kusto's result-name rules to an expression's
// syntax: a column reference keeps its last member's name and a call
// follows its function's rule.
func inferredName(expression syntax.Expression) string {
	switch v := expression.(type) {
	case *syntax.NameExpression:
		return lastName(v.Name)
	case *syntax.CallExpression:
		function, ok := v.Function.(*syntax.NameExpression)
		if !ok {
			return ""
		}
		s, _ := ruleName(strings.ToLower(lastName(function.Name)), v.Args)
		return s
	}
	return ""
}

// ruleName applies the result-name rule of the function name to a call's
// arguments, reporting false when it has no rule.
func ruleName(name string, args []syntax.Expression) (string, bool) {
	rule, ok := nameRules[name]
	if !ok {
		return "", false
	}
	first := ""
	if len(args) > 0 {
		first = inferredName(args[0])
	}
	switch rule.kind {
	case nameFirst:
		return first, true
	case nameOnly:
		if len(args) == 1 {
			return first, true
		}
	case namePrefixFirst:
		return rule.prefix + "_" + first, true
	case nameFunctionFirst:
		if first != "" {
			return name + "_" + first, true
		}
	}
	return "", true
}

// callResultName names a scalar call's result: conversions keep their
// argument's bound name; other functions follow their rule.
func callResultName(n *syntax.CallExpression, lower string, args []*cexpr) string {
	if conversionNames[lower] {
		if len(args) > 0 {
			return args[0].name
		}
		return ""
	}
	return inferredName(n)
}
