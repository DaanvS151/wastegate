package parquet

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParquetDecoder decodes every column of files pyarrow wrote with each
// encoding, codec and page version, and compares them with pyarrow's values.
func TestParquetDecoder(t *testing.T) {
	var want map[string]any
	b, err := os.ReadFile("testdata/pq/expect.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	rows := int(want["rows"].(float64))
	files, _ := filepath.Glob("testdata/pq/*.parquet")
	if len(files) < 5 {
		t.Fatalf("fixtures missing: %v", files)
	}
	for _, path := range files {
		t.Run(filepath.Base(path), func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			fl := int(uint32(data[len(data)-8]) | uint32(data[len(data)-7])<<8 | uint32(data[len(data)-6])<<16 | uint32(data[len(data)-5])<<24)
			f, err := ParseFile(data[len(data)-8-fl : len(data)-8])
			if err != nil {
				t.Fatal(err)
			}
			got := map[string][]any{}
			for _, k := range []string{"i64", "i32", "f64", "b", "s", "lst", "m", "st_a", "st_b"} {
				got[k] = make([]any, 0, rows)
			}
			for _, g := range f.RowGroups {
				col := func(path string) *Column {
					i := f.Find(path)
					if i < 0 {
						t.Fatalf("no column %s in %v", path, f.Leaves)
					}
					ch := g.Chunks[i]
					c, err := Decode(data[ch.Start:ch.Start+ch.Size], ch, f.Leaves[i])
					if err != nil {
						t.Fatalf("%s: %v", path, err)
					}
					return c
				}
				flat := func(key, path string) {
					c := col(path)
					out := make([]any, g.Rows)
					for i, r := range c.Rows {
						out[r] = c.Vals[i]
					}
					got[key] = append(got[key], out...)
				}
				flat("i64", "i64")
				flat("i32", "i32")
				flat("f64", "f64")
				flat("b", "b")
				flat("s", "s")
				flat("st_a", "st.a")
				flat("st_b", "st.b")
				// A list: def 0 null, 1 empty, 3 an element (2 a null element).
				lc := col("lst.list.element")
				lists := make([]any, g.Rows)
				for i, r := range lc.Rows {
					switch {
					case lc.Defs[i] == 0:
					case lists[r] == nil:
						lists[r] = []any{}
						fallthrough
					default:
						if lc.Defs[i] >= 2 {
							lists[r] = append(lists[r].([]any), lc.Vals[i])
						}
					}
				}
				got["lst"] = append(got["lst"], lists...)
				// A map: keys and values pair up by entry.
				kc, vc := col("m.key_value.key"), col("m.key_value.value")
				maps := make([]any, g.Rows)
				for i, r := range kc.Rows {
					if kc.Defs[i] == 0 {
						continue
					}
					if maps[r] == nil {
						maps[r] = []any{}
					}
					if kc.Defs[i] >= 2 {
						maps[r] = append(maps[r].([]any), []any{kc.Vals[i], vc.Vals[i]})
					}
				}
				got["m"] = append(got["m"], maps...)
			}
			for k, g := range got {
				w := want[k].([]any)
				if len(g) != len(w) {
					t.Fatalf("%s: %d values, want %d", k, len(g), len(w))
				}
				for i := range w {
					if norm(g[i]) != norm(w[i]) {
						t.Fatalf("%s row %d: %v, want %v", k, i, norm(g[i]), norm(w[i]))
					}
				}
			}
		})
	}
}

// norm prints a decoded or JSON value the same way for comparison.
func norm(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case int64:
		return fmt.Sprint(float64(x))
	case float64:
		return fmt.Sprint(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = norm(e)
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	return fmt.Sprint(v)
}
