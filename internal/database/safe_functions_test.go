package database

import (
	"context"
	"strings"
	"testing"
)

func TestRecoverFunction(t *testing.T) {
	withError := recoverFunction("boom", func(values ...any) (any, error) { panic("bad input") }).(func(...any) (any, error))
	if value, err := withError(1, 2); value != nil || err == nil || err.Error() != "boom failed on an unexpected value" {
		t.Fatalf("value %v err %v", value, err)
	}
	plain := recoverFunction("plain", func(a, b any) any { panic("x") }).(func(any, any) any)
	if value := plain(1, 2); value != nil {
		t.Fatalf("value %v", value)
	}
	normal := recoverFunction("normal", func(a int64) int64 { return a * 2 }).(func(int64) int64)
	if normal(21) != 42 {
		t.Fatal("wrapped function changed its result")
	}
}

// panickingAggregate stands in for an aggregate with a latent bug.
type panickingAggregate struct{}

func (panickingAggregate) Step(any) (failure error) {
	defer recovered("broken", &failure)
	panic("index out of range")
}

func (panickingAggregate) Done() (result any, failure error) {
	defer recovered("broken", &failure)
	return nil, nil
}

// TestAggregatePanicsBecomeQueryErrors checks that SQLite aggregates follow
// the recovery convention: go-sqlite3 does not recover panics, so an
// unrecovered one in Step or Done would crash the whole server.
func TestAggregatePanicsBecomeQueryErrors(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	connection, err := store.DB().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if err := connection.Raw(func(driverConnection any) error {
		return registerAggregate(driverConnection, "kql_broken", func() *panickingAggregate { return &panickingAggregate{} })
	}); err != nil {
		t.Fatal(err)
	}
	var value any
	err = connection.QueryRowContext(context.Background(), "SELECT kql_broken(1)").Scan(&value)
	if err == nil || !strings.Contains(err.Error(), "broken failed on an unexpected value") {
		t.Fatalf("err %v", err)
	}
	// Every registered aggregate must return errors from Step and Done, so
	// it can report a recovered panic.
	for name, constructor := range aggregateConstructors() {
		if err := checkAggregateSignature(constructor); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
