package database

import (
	"fmt"
	"reflect"

	"github.com/mattn/go-sqlite3"
)

// aggregateConstructors lists every Go aggregate SQLite can call. Each
// type's Step and Done must return an error last and defer recovered(), so
// a panic becomes a query error: go-sqlite3 does not recover panics, and
// one in a callback would bring down the server.
func aggregateConstructors() map[string]any {
	constructors := map[string]any{
		"kql_reduce":         func() *reduceAggregate { return &reduceAggregate{} },
		"kql_reduce_source":  func() *reduceAggregate { return &reduceAggregate{source: true} },
		"kql_buildschema":    func() *buildSchemaAggregate { return &buildSchemaAggregate{} },
		"kql_tdigest_merge":  func() *tdigestMerge { return &tdigestMerge{} },
		"kql_make_bag":       func() *bagAggregate { return &bagAggregate{} },
		"kql_count_distinct": func() *distinctCount { return &distinctCount{seen: make(map[string]struct{})} },
		"kql_make_list":      func() *kqlCollection { return &kqlCollection{} },
		"kql_make_set": func() *kqlCollection {
			return &kqlCollection{distinct: true, seen: make(map[string]struct{})}
		},
		"kql_make_set_value": func() *kqlValueCollection {
			return &kqlValueCollection{collection: kqlCollection{distinct: true, seen: make(map[string]struct{})}}
		},
	}
	for _, config := range []struct {
		name             string
		population, root bool
	}{
		{"kql_variance", false, false}, {"kql_variancep", true, false}, {"kql_stdev", false, true}, {"kql_stdevp", true, true},
	} {
		constructors[config.name] = func() *statistic { return &statistic{population: config.population, root: config.root} }
	}
	for name, mode := range map[string]string{"kql_tdigest": "digest", "kql_percentile": "single", "kql_percentiles_array": "array"} {
		constructors[name] = func() *percentileAggregate { return &percentileAggregate{mode: mode} }
	}
	for name, merge := range map[string]bool{"kql_hll": false, "kql_hll_merge": true} {
		constructors[name] = func() *hllAggregate { return &hllAggregate{merge: merge} }
	}
	for _, operation := range []string{"and", "or", "xor"} {
		constructors["kql_binary_all_"+operation] = func() *bitwiseAggregate { return &bitwiseAggregate{operation: operation} }
	}
	for name, config := range map[string][2]bool{"kql_collect_list": {false, false}, "kql_collect_set": {true, false}, "kql_collect_list_nulls": {false, true}} {
		constructors[name] = func() *collectAggregate { return &collectAggregate{distinct: config[0], nulls: config[1]} }
	}
	return constructors
}

// registerAggregate registers an aggregate after checking that its methods
// can report a recovered panic.
func registerAggregate(connection any, name string, constructor any) error {
	if err := checkAggregateSignature(constructor); err != nil {
		return fmt.Errorf("aggregate %s: %w", name, err)
	}
	sqliteConnection, ok := connection.(*sqlite3.SQLiteConn)
	if !ok {
		return fmt.Errorf("aggregate %s: unexpected connection %T", name, connection)
	}
	return sqliteConnection.RegisterAggregator(name, constructor, true)
}

func checkAggregateSignature(constructor any) error {
	kind := reflect.TypeOf(constructor)
	if kind == nil || kind.Kind() != reflect.Func || kind.NumOut() != 1 {
		return fmt.Errorf("constructor must return one aggregate")
	}
	aggregate := kind.Out(0)
	for _, method := range []string{"Step", "Done"} {
		function, found := aggregate.MethodByName(method)
		if !found {
			return fmt.Errorf("missing %s", method)
		}
		if outputs := function.Type.NumOut(); outputs == 0 || function.Type.Out(outputs-1) != errorType {
			return fmt.Errorf("%s must return an error last so a recovered panic becomes a query error", method)
		}
	}
	return nil
}
