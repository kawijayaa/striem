package engine

import (
	"github.com/kawijayaa/striem/next/internal/syntax"
	"github.com/kawijayaa/striem/next/internal/value"
)

// Row window functions read neighbouring rows of serialized input. They
// keep state between rows, which operators evaluate in order; a repeated
// call for the same row returns the cached result.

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

func (x *executor) compileRowNumber(n *syntax.CallExpression, e *env) (*cexpr, bool, error) {
	args, err := x.compileArgs(n.Args, e)
	if err != nil {
		return nil, true, err
	}
	if len(args) > 2 {
		return nil, true, errorAt(n, "row_number() takes at most 2 arguments")
	}
	start := int64(1)
	if len(args) > 0 {
		start, _ = toLong(args[0].eval(0))
	}
	var restart evalFn
	if len(args) > 1 {
		restart = args[1].eval
	}
	current, last := start-1, -1
	var cached any
	return dynamicExpr(value.Long, func(i int) any {
		if i == last {
			return cached
		}
		last = i
		if restart != nil && truthy(restart(i)) {
			current = start
		} else if i == 0 {
			current = start
		} else {
			current++
		}
		cached = current
		return cached
	}), true, nil
}

func (x *executor) compileRowCumsum(n *syntax.CallExpression, e *env) (*cexpr, bool, error) {
	args, err := x.compileArgs(n.Args, e)
	if err != nil {
		return nil, true, err
	}
	if len(args) < 1 || len(args) > 2 {
		return nil, true, errorAt(n, "row_cumsum() takes 1 or 2 arguments")
	}
	typ := args[0].typ
	if !typ.Numeric() && typ != value.Timespan {
		return nil, true, errorAt(n, "row_cumsum() needs a number or timespan")
	}
	f := args[0].eval
	var restart evalFn
	if len(args) > 1 {
		restart = args[1].eval
	}
	var sum any
	last := -1
	return dynamicExpr(typ, func(i int) any {
		if i == last {
			return sum
		}
		last = i
		v := f(i)
		if i == 0 || (restart != nil && truthy(restart(i))) {
			sum = nil
		}
		if v == nil {
			if sum == nil {
				return nil
			}
			return sum
		}
		if sum == nil {
			sum = v
		} else {
			sum = arith("+", sum, v)
		}
		return sum
	}), true, nil
}

func (x *executor) compileRowRank(n *syntax.CallExpression, name string, e *env) (*cexpr, bool, error) {
	args, err := x.compileArgs(n.Args, e)
	if err != nil {
		return nil, true, err
	}
	if len(args) < 1 || len(args) > 2 {
		return nil, true, errorAt(n, "%s() takes 1 or 2 arguments", name)
	}
	f := args[0].eval
	var restart evalFn
	if len(args) > 1 {
		restart = args[1].eval
	}
	dense := name == "row_rank_dense"
	var rank, position int64
	var previous any
	last := -1
	return dynamicExpr(value.Long, func(i int) any {
		if i == last {
			return rank
		}
		last = i
		v := f(i)
		if i == 0 || (restart != nil && truthy(restart(i))) {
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
	args, err := x.compileArgs(n.Args, e)
	if err != nil {
		return nil, true, err
	}
	if len(args) < 3 || len(args) > 4 {
		return nil, true, errorAt(n, "row_window_session() takes 3 or 4 arguments")
	}
	f := args[0].eval
	maxFirst, _ := args[1].eval(0).(value.TimespanValue)
	maxGap, _ := args[2].eval(0).(value.TimespanValue)
	var restart evalFn
	if len(args) > 3 {
		restart = args[3].eval
	}
	var start, previous value.DatetimeValue
	started := false
	var cached any
	last := -1
	return dynamicExpr(value.Datetime, func(i int) any {
		if i == last {
			return cached
		}
		last = i
		v, ok := f(i).(value.DatetimeValue)
		if !ok {
			cached = nil
			return nil
		}
		if !started || (restart != nil && truthy(restart(i))) ||
			int64(v)-int64(start) > int64(maxFirst) || int64(v)-int64(previous) > int64(maxGap) {
			start, started = v, true
		}
		previous = v
		cached = start
		return start
	}), true, nil
}
