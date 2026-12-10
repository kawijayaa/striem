package api

import "testing"

func TestQueryByteBudget(t *testing.T) {
	for _, c := range []struct {
		limit int64
		slots int
		want  int64
	}{{-1, 2, 512 << 20}, {2 << 30, 2, 512 << 20}, {2 << 30, 8, 128 << 20}, {256 << 20, 16, 64 << 20}} {
		if got := queryByteBudget(c.limit, c.slots); got != c.want {
			t.Errorf("%d/%d: %d", c.limit, c.slots, got)
		}
	}
}
