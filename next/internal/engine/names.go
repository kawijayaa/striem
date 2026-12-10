package engine

import (
	"strings"

	"github.com/kawijayaa/striem/next/internal/syntax"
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
	namePrefix                            // the prefix alone
)

type nameRule struct {
	kind   nameKind
	prefix string
}

var nameRules = map[string]nameRule{
	"abs":                  {nameFirst, ""},
	"acos":                 {nameFirst, ""},
	"anyif":                {namePrefixFirst, "anyif"},
	"asin":                 {nameFirst, ""},
	"atan":                 {nameFirst, ""},
	"atan2":                {nameFirst, ""},
	"avg":                  {namePrefixFirst, "avg"},
	"avgif":                {namePrefixFirst, "avgif"},
	"bin":                  {nameFirst, ""},
	"bin_at":               {nameFirst, ""},
	"binary_all_and":       {nameFirst, ""},
	"binary_all_or":        {nameFirst, ""},
	"binary_all_xor":       {nameFirst, ""},
	"binary_and":           {nameFirst, ""},
	"binary_not":           {nameFirst, ""},
	"binary_or":            {nameFirst, ""},
	"binary_shift_left":    {nameFirst, ""},
	"binary_shift_right":   {nameFirst, ""},
	"binary_xor":           {nameFirst, ""},
	"bitset_count_ones":    {nameFirst, ""},
	"buildschema":          {namePrefixFirst, "schema"},
	"ceiling":              {nameFirst, ""},
	"column_ifexists":      {nameFirst, ""},
	"columnifexists":       {nameFirst, ""},
	"cos":                  {nameFirst, ""},
	"count":                {namePrefixFirst, "count"},
	"count_distinct":       {namePrefixFirst, "count_distinct"},
	"count_distinctif":     {namePrefixFirst, "count_distinctif"},
	"countif":              {namePrefixFirst, "countif"},
	"dcount":               {namePrefixFirst, "dcount"},
	"dcountif":             {namePrefixFirst, "dcountif"},
	"erf":                  {nameFirst, ""},
	"erfc":                 {nameFirst, ""},
	"exp":                  {nameFirst, ""},
	"exp10":                {nameFirst, ""},
	"exp2":                 {nameFirst, ""},
	"floor":                {nameFirst, ""},
	"format_datetime":      {nameFirst, ""},
	"format_timespan":      {nameFirst, ""},
	"gamma":                {nameFirst, ""},
	"gettype":              {namePrefixFirst, "type"},
	"log":                  {nameFirst, ""},
	"log10":                {nameFirst, ""},
	"log2":                 {nameFirst, ""},
	"loggamma":             {nameFirst, ""},
	"make_bag":             {namePrefixFirst, "bag"},
	"make_bag_if":          {namePrefixFirst, "bag"},
	"make_datetime":        {nameOnly, ""},
	"make_dictionary":      {namePrefixFirst, "dictionary"},
	"make_list":            {namePrefixFirst, "list"},
	"make_list_if":         {namePrefixFirst, "list"},
	"make_list_with_nulls": {namePrefixFirst, "list"},
	"make_set":             {namePrefixFirst, "set"},
	"make_set_if":          {namePrefixFirst, "set"},
	"make_timespan":        {nameOnly, ""},
	"makelist":             {namePrefixFirst, "list"},
	"makeset":              {namePrefixFirst, "set"},
	"max":                  {namePrefixFirst, "max"},
	"maxif":                {namePrefixFirst, "maxif"},
	"min":                  {namePrefixFirst, "min"},
	"minif":                {namePrefixFirst, "minif"},
	"parse_csv":            {nameFirst, ""},
	"parse_json":           {nameFirst, ""},
	"parse_xml":            {nameFirst, ""},
	"parsejson":            {nameFirst, ""},
	"passthrough":          {nameFirst, ""},
	"pow":                  {nameFirst, ""},
	"rand":                 {nameFirst, ""},
	"repeat":               {namePrefixFirst, "repeat"},
	"round":                {nameFirst, ""},
	"sin":                  {nameFirst, ""},
	"split":                {nameFirst, ""},
	"sqrt":                 {nameFirst, ""},
	"startofday":           {nameFirst, ""},
	"stdev":                {namePrefixFirst, "stdev"},
	"stdevif":              {namePrefixFirst, "stdevif"},
	"stdevp":               {namePrefixFirst, "stdevp"},
	"string_size":          {nameFunctionFirst, ""},
	"strlen":               {nameFunctionFirst, ""},
	"sum":                  {namePrefixFirst, "sum"},
	"sumif":                {namePrefixFirst, "sumif"},
	"take_anyif":           {nameFirst, ""},
	"tan":                  {nameFirst, ""},
	"tobool":               {nameFirst, ""},
	"toboolean":            {nameFirst, ""},
	"todatetime":           {nameFirst, ""},
	"todecimal":            {nameFirst, ""},
	"todouble":             {nameFirst, ""},
	"todynamic":            {nameFirst, ""},
	"toguid":               {nameFirst, ""},
	"tohex":                {nameFirst, ""},
	"toint":                {nameFirst, ""},
	"tolong":               {nameFirst, ""},
	"toobject":             {nameFirst, ""},
	"toreal":               {nameFirst, ""},
	"tostring":             {nameFirst, ""},
	"totime":               {nameFirst, ""},
	"totimespan":           {nameFirst, ""},
	"treepath":             {namePrefixFirst, "tree"},
	"variance":             {namePrefixFirst, "variance"},
	"varianceif":           {namePrefixFirst, "varianceif"},
	"variancep":            {namePrefixFirst, "variancep"},
	"variancepif":          {namePrefixFirst, "variancepif"},
	"bin_auto":             {nameFirst, ""},
}

// conversionNames keep the first argument's bound name, so
// tostring(Event.System.EventID) is named Event_System_EventID.
var conversionNames = map[string]bool{
	"parse_json": true, "parsejson": true, "todynamic": true, "toobject": true, "parse_csv": true, "parse_xml": true,
	"tostring": true, "tohex": true, "tolong": true, "toint": true, "toreal": true, "todouble": true, "todatetime": true,
	"totimespan": true, "totime": true, "tobool": true, "toboolean": true, "todecimal": true, "toguid": true,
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
		name := strings.ToLower(lastName(function.Name))
		rule, ok := nameRules[name]
		if !ok {
			return ""
		}
		first := ""
		if len(v.Args) > 0 {
			first = inferredName(v.Args[0])
		}
		return applyRule(rule, name, first, len(v.Args))
	}
	return ""
}

func applyRule(rule nameRule, name, first string, args int) string {
	switch rule.kind {
	case nameFirst:
		return first
	case nameOnly:
		if args == 1 {
			return first
		}
	case namePrefixFirst:
		return rule.prefix + "_" + first
	case nameFunctionFirst:
		if first != "" {
			return name + "_" + first
		}
	case namePrefix:
		return rule.prefix
	}
	return ""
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
