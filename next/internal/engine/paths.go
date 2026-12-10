package engine

import "github.com/kawijayaa/striem/next/internal/table"

// PathReader is a stored column that extracts a dynamic path without
// decoding whole values.
type PathReader interface {
	Path(keys []any) table.Vector
}

func pathVector(v table.Vector, keys []any) table.Vector {
	switch x := v.(type) {
	case PathReader:
		return x.Path(keys)
	case *table.Selection:
		if inner := pathVector(x.Base, keys); inner != nil {
			return &table.Selection{Base: inner, Indexes: x.Indexes}
		}
	case table.Range:
		if inner := pathVector(x.Base, keys); inner != nil {
			return table.Range{Base: inner, Start: x.Start, N: x.N}
		}
	case *table.Concat:
		parts := make([]table.Vector, len(x.Parts))
		for k, p := range x.Parts {
			if parts[k] = pathVector(p, keys); parts[k] == nil {
				return nil
			}
		}
		return table.NewConcat(parts)
	}
	return nil
}
