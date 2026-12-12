package engine

import (
	"github.com/kawijayaa/striem/internal/syntax"
	"github.com/kawijayaa/striem/internal/value"
)

// Row window functions read neighbouring rows of serialized input. They
// keep state between rows, so perRow evaluates them for every row in order
// and keeps the results.

func (x *executor) compileOffset(n *syntax.CallExpression, name string, e *env) (*cexpr, bool, error) {
	if e.t == nil {
		return nil, true, errorAt(n, "%s() needs input rows", name)
	}
	if len(n.Args) < 1 || len(n.Args) > 3 {
		return nil, true, errorAt(n, "%s() takes 1 to 3 arguments", name)
	}
	args, err := x.compileArgs(n.Args, e)
	if err != nil {
		return nil, true, err
	}
	offset := int64(1)
	if len(args) > 1 {
		if !args[1].isConst {
			return nil, true, errorAt(n, "%s() needs a constant offset", name)
		}
		offset, _ = toLong(args[1].eval(0))
	}
	if name == "prev" {
		offset = -offset
	}
	rows := e.t.Rows
	f := args[0].eval
	typ := args[0].typ
	var def evalFn = func(int) any { return nil }
	if typ == value.String {
		// Strings are never null.
		def = func(int) any { return "" }
	}
	if len(args) > 2 {
		def = args[2].eval
	}
	return dynamicExpr(typ, func(i int) any {
		j := int64(i) + offset
		if j < 0 || j >= int64(rows) {
			return def(i)
		}
		return f(int(j))
	}), true, nil
}

// windowArgs compiles a row window function's arguments, failing with
// usage unless there are min to max of them. The argument at restartAt,
// if given, starts the window again on the rows where it holds.
func (x *executor) windowArgs(n *syntax.CallExpression, e *env, min, max, restartAt int, usage string) ([]*cexpr, func(i int) bool, error) {
	args, err := x.compileArgs(n.Args, e)
	if err != nil {
		return nil, nil, err
	}
	if len(args) < min || len(args) > max {
		return nil, nil, errorAt(n, "%s", usage)
	}
	restart := func(int) bool { return false }
	if restartAt < len(args) {
		f := args[restartAt].eval
		restart = func(i int) bool { return truthy(f(i)) }
	}
	return args, restart, nil
}

// perRow runs f over every row in order, since f moves its state from row
// to row, and keeps the results. A call skipped for some rows, as in one
// branch of iff(), still counts them.
func perRow(typ value.Type, f evalFn) *cexpr {
	var results []any
	return dynamicExpr(typ, func(i int) any {
		for len(results) <= i {
			results = append(results, f(len(results)))
		}
		return results[i]
	})
}

func (x *executor) compileRowNumber(n *syntax.CallExpression, e *env) (*cexpr, bool, error) {
	args, restart, err := x.windowArgs(n, e, 0, 2, 1, "row_number() takes at most 2 arguments")
	if err != nil {
		return nil, true, err
	}
	start := int64(1)
	if len(args) > 0 {
		start, _ = toLong(args[0].eval(0))
	}
	current := start - 1
	return perRow(value.Long, func(i int) any {
		if restart(i) || i == 0 {
			current = start
		} else {
			current++
		}
		return current
	}), true, nil
}

func (x *executor) compileRowCumsum(n *syntax.CallExpression, e *env) (*cexpr, bool, error) {
	args, restart, err := x.windowArgs(n, e, 1, 2, 1, "row_cumsum() takes 1 or 2 arguments")
	if err != nil {
		return nil, true, err
	}
	typ := args[0].typ
	if !typ.Numeric() && typ != value.Timespan {
		return nil, true, errorAt(n, "row_cumsum() needs a number or timespan")
	}
	f := args[0].eval
	var sum any
	return perRow(typ, func(i int) any {
		v := f(i)
		if i == 0 || restart(i) {
			sum = nil
		}
		switch {
		case v == nil:
		case sum == nil:
			sum = v
		default:
			sum = arith("+", sum, v)
		}
		return sum
	}), true, nil
}

func (x *executor) compileRowRank(n *syntax.CallExpression, name string, e *env) (*cexpr, bool, error) {
	args, restart, err := x.windowArgs(n, e, 1, 2, 1, name+"() takes 1 or 2 arguments")
	if err != nil {
		return nil, true, err
	}
	f := args[0].eval
	dense := name == "row_rank_dense"
	var rank, position int64
	var previous any
	return perRow(value.Long, func(i int) any {
		v := f(i)
		if i == 0 || restart(i) {
			rank, position, previous = 1, 1, v
			return rank
		}
		position++
		if !(v == nil && previous == nil) && (v == nil || previous == nil || !value.Equal(v, previous)) {
			if dense {
				rank++
			} else {
				rank = position
			}
		}
		previous = v
		return rank
	}), true, nil
}

// row_window_session(Expr, MaxDistanceFromFirst, MaxDistanceBetweenNeighbors [, Restart])
func (x *executor) compileRowSession(n *syntax.CallExpression, e *env) (*cexpr, bool, error) {
	args, restart, err := x.windowArgs(n, e, 3, 4, 3, "row_window_session() takes 3 or 4 arguments")
	if err != nil {
		return nil, true, err
	}
	f := args[0].eval
	maxFirst, _ := args[1].eval(0).(value.TimespanValue)
	maxGap, _ := args[2].eval(0).(value.TimespanValue)
	var start, previous value.DatetimeValue
	started := false
	return perRow(value.Datetime, func(i int) any {
		v, ok := f(i).(value.DatetimeValue)
		if !ok {
			return nil
		}
		if !started || restart(i) || int64(v)-int64(start) > int64(maxFirst) || int64(v)-int64(previous) > int64(maxGap) {
			start, started = v, true
		}
		previous = v
		return start
	}), true, nil
}
