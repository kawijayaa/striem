package syntax

import "strings"

// MakeSeriesItem is one [Name =] Aggregation [default = Value] entry.
type MakeSeriesItem struct {
	Name        string
	Aggregation Expression
	Default     Expression
	Span        Span
}

// MakeSeriesSpec is the typed body of make-series. Range marks the alternate
// "on Axis in range(start, stop, step)" form, whose stop is inclusive.
type MakeSeriesSpec struct {
	Kind  string
	Items []MakeSeriesItem
	Axis  Expression
	From  Expression
	To    Expression
	Step  Expression
	Range bool
	By    []Expression
}

func (MakeSeriesSpec) operatorBody() {}

func parseMakeSeries(op Operator, tokens []Token) (OperatorBody, []ParseError) {
	const code = "KQLP0354"
	spec := MakeSeriesSpec{}
	for len(tokens) >= 3 && lower(tokens[0]) == "kind" && tokens[1].Text == "=" {
		if lower(tokens[2]) != "nonempty" {
			return spec, fail(code, "make-series kind must be nonempty", tokens[2].Span)
		}
		spec.Kind, tokens = "nonempty", tokens[3:]
	}
	items, rest, _ := cutKeyword(tokens, "on")
	if len(items) == 0 || len(rest) == 0 {
		return spec, fail(code, "make-series requires aggregations followed by on Axis", op.Span)
	}
	var d diagnostics
	for _, part := range splitTopLevel(items, ",") {
		item := MakeSeriesItem{Span: tokensSpan(part)}
		if index := topLevelKeyword(part, "default"); index > 0 {
			if index+2 >= len(part) || part[index+1].Text != "=" {
				return spec, d.fail(code, "make-series default requires default = value", item.Span)
			}
			item.Default, part = d.expr(part[index+2:]), part[:index]
		}
		if len(part) == 0 {
			return spec, d.fail(code, "make-series requires an aggregation", item.Span)
		}
		expressions := d.list(part)
		if len(expressions) != 1 {
			return spec, d.fail(code, "make-series requires one aggregation per item", item.Span)
		}
		item.Aggregation = expressions[0]
		if named, ok := item.Aggregation.(*NamedExpression); ok {
			item.Name, item.Aggregation = named.Name, named.Value
		}
		spec.Items = append(spec.Items, item)
	}
	axisTokens, by, hasBy := cutKeyword(rest, "by")
	if hasBy && len(by) == 0 {
		return spec, d.fail(code, "make-series by requires group expressions", rest[len(axisTokens)].Span)
	}
	spec.By = d.list(by)
	// on Axis in range(start, stop, step)
	if axis, bounds, found := cutKeyword(axisTokens, "in"); found && len(axis) > 0 {
		spec.Axis, spec.Range = d.expr(axis), true
		call, ok := d.expr(bounds).(*CallExpression)
		if ok {
			name, isName := call.Function.(*NameExpression)
			ok = isName && strings.EqualFold(name.Name, "range") && len(call.Args) == 3
		}
		if !ok {
			return spec, d.fail(code, "make-series in requires range(start, stop, step)", tokensSpan(bounds))
		}
		spec.From, spec.To, spec.Step = call.Args[0], call.Args[1], call.Args[2]
		return spec, d
	}
	bounds, step, _ := cutKeyword(axisTokens, "step")
	if len(bounds) == 0 || len(step) == 0 {
		return spec, d.fail(code, "make-series requires step", tokensSpan(axisTokens))
	}
	spec.Step = d.expr(step)
	if before, to, found := cutKeyword(bounds, "to"); found {
		spec.To, bounds = d.expr(to), before
	}
	if before, from, found := cutKeyword(bounds, "from"); found {
		spec.From, bounds = d.expr(from), before
	}
	spec.Axis = d.expr(bounds)
	return spec, d
}
