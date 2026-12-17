// Package parquet reads Apache Parquet files' metadata and columns, with no
// dependencies beyond the standard library.
//
// ParseInfo summarises a file from its footer alone (schema, row groups,
// column statistics): two ranged reads get it, however big the file.
// ParseFile and Decode go further and decode chosen column chunks, enough for
// Delta Lake checkpoints: data pages v1 and v2 with PLAIN, dictionary and DELTA
// encodings, compressed with Snappy, gzip or LZ4 (raw), or not at all, nested
// lists and maps included.
package parquet

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

// A Parquet file ends with its metadata (schema, row groups, column
// statistics) and the magic "PAR1". The metadata is Thrift compact protocol,
// decoded here into a generic tree.

// MaxFooter is the largest footer read: anything bigger is taken as damage.
const MaxFooter = 64 << 20

// ColumnInfo summarises a column over the whole file.
type ColumnInfo struct {
	Name     string `json:"name"`
	Type     string `json:"type"`     // physical type
	Logical  string `json:"logical"`  // logical or converted type, if any
	Optional bool   `json:"optional"` // can be null
	Repeated bool   `json:"repeated,omitempty"`
	Nulls    int64  `json:"nulls"` // over all row groups, when statistics have it; -1 unknown
	Min      string `json:"min,omitempty"`
	Max      string `json:"max,omitempty"`
	Bytes    int64  `json:"bytes"` // compressed, over all row groups
	RawBytes int64  `json:"rawBytes"`
	Codec    string `json:"codec,omitempty"`
}

// Info summarises a file from its footer.
type Info struct {
	Rows      int64             `json:"rows"`
	RowGroups int               `json:"rowGroups"`
	Columns   []ColumnInfo      `json:"columns"`
	CreatedBy string            `json:"createdBy,omitempty"`
	Version   int64             `json:"version"`
	Footer    int64             `json:"footerBytes"`
	Meta      map[string]string `json:"meta,omitempty"` // key-value metadata (long values cut)
	Nested    bool              `json:"nested,omitempty"`
}

// ---------- Thrift compact protocol ----------

type tstruct map[int16]any // field id -> int64, float64, bool, []byte, []any, tstruct

type treader struct {
	b   []byte
	err error
}

// ErrMalformed means the metadata can't be decoded.
var ErrMalformed = errors.New("malformed metadata")

func (r *treader) byte1() byte {
	if r.err != nil || len(r.b) == 0 {
		r.err = ErrMalformed
		return 0
	}
	c := r.b[0]
	r.b = r.b[1:]
	return c
}

func (r *treader) uvarint() uint64 {
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.err = ErrMalformed
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *treader) zigzag() int64 { u := r.uvarint(); return int64(u>>1) ^ -int64(u&1) }

func (r *treader) value(t byte, depth int) any {
	if depth > 64 {
		r.err = ErrMalformed
	}
	if r.err != nil {
		return nil
	}
	switch t {
	case 1:
		return true
	case 2:
		return false
	case 3:
		return int64(int8(r.byte1()))
	case 4, 5, 6:
		return r.zigzag()
	case 7:
		if len(r.b) < 8 {
			r.err = ErrMalformed
			return nil
		}
		v := math.Float64frombits(binary.LittleEndian.Uint64(r.b))
		r.b = r.b[8:]
		return v
	case 8:
		n := r.uvarint()
		if r.err != nil || n > uint64(len(r.b)) {
			r.err = ErrMalformed
			return nil
		}
		v := r.b[:n]
		r.b = r.b[n:]
		return v
	case 9, 10:
		h := r.byte1()
		size, et := int(h>>4), h&0x0f
		if size == 15 {
			size = int(r.uvarint())
		}
		if size < 0 || size > len(r.b)+1 { // every element takes a byte at least, booleans too
			r.err = ErrMalformed
			return nil
		}
		out := make([]any, 0, size)
		for i := 0; i < size && r.err == nil; i++ {
			if et == 1 || et == 2 { // booleans in lists take a byte each
				out = append(out, r.byte1() == 1)
				continue
			}
			out = append(out, r.value(et, depth+1))
		}
		return out
	case 11:
		size := int(r.uvarint())
		if size == 0 {
			return map[any]any{}
		}
		if size < 0 || size > len(r.b) { // every entry takes a byte at least
			r.err = ErrMalformed
			return nil
		}
		kv := r.byte1()
		m := map[any]any{}
		for i := 0; i < size && r.err == nil; i++ {
			k := r.value(kv>>4, depth+1)
			v := r.value(kv&0x0f, depth+1)
			switch x := k.(type) {
			case []byte:
				k = string(x)
			case []any, map[any]any, tstruct: // can't be a key: no valid footer has one
				r.err = ErrMalformed
				return nil
			}
			m[k] = v
		}
		return m
	case 12:
		return r.structure(depth + 1)
	}
	r.err = fmt.Errorf("unknown thrift type %d", t)
	return nil
}

func (r *treader) structure(depth int) tstruct {
	s := tstruct{}
	var last int16
	for r.err == nil {
		h := r.byte1()
		if h == 0 {
			return s
		}
		t := h & 0x0f
		id := last + int16(h>>4)
		if h>>4 == 0 {
			id = int16(r.zigzag())
		}
		last = id
		s[id] = r.value(t, depth)
	}
	return s
}

func (s tstruct) int(id int16) int64 { v, _ := s[id].(int64); return v }
func (s tstruct) has(id int16) bool  { _, ok := s[id]; return ok }
func (s tstruct) str(id int16) string {
	b, _ := s[id].([]byte)
	return string(b)
}
func (s tstruct) list(id int16) []any { v, _ := s[id].([]any); return v }
func (s tstruct) sub(id int16) tstruct {
	v, _ := s[id].(tstruct)
	return v
}

// ---------- the footer ----------

var (
	parquetTypes  = []string{"BOOLEAN", "INT32", "INT64", "INT96", "FLOAT", "DOUBLE", "BYTE_ARRAY", "FIXED_LEN_BYTE_ARRAY"}
	parquetCodecs = []string{"none", "Snappy", "Gzip", "LZO", "Brotli", "LZ4", "Zstd", "LZ4 raw"}
	convTypes     = map[int64]string{0: "string", 1: "map", 2: "list", 3: "enum", 4: "decimal", 5: "date", 6: "time (ms)", 7: "time (µs)", 8: "timestamp (ms)", 9: "timestamp (µs)", 10: "uint8", 11: "uint16", 12: "uint32", 13: "uint64", 14: "int8", 15: "int16", 16: "int32", 17: "int64", 18: "json", 19: "bson", 20: "interval"}
)

func nameOf(list []string, i int64) string {
	if i >= 0 && int(i) < len(list) {
		return list[i]
	}
	return fmt.Sprint(i)
}

// logicalOf names a schema element's logical type: the newer union (field 10)
// first, the older converted type (field 6) otherwise.
func logicalOf(se tstruct) string {
	if lt := se.sub(10); lt != nil {
		for id, v := range lt {
			sub, _ := v.(tstruct)
			switch id {
			case 1:
				return "string"
			case 2:
				return "map"
			case 3:
				return "list"
			case 4:
				return "enum"
			case 5:
				return fmt.Sprintf("decimal(%d,%d)", sub.int(2), sub.int(1))
			case 6:
				return "date"
			case 7, 8:
				unit := "ms"
				if u := sub.sub(2); u != nil {
					switch {
					case u.has(2):
						unit = "µs"
					case u.has(3):
						unit = "ns"
					}
				}
				if id == 7 {
					return "time (" + unit + ")"
				}
				return "timestamp (" + unit + ")"
			case 10:
				return fmt.Sprintf("int%d", sub.int(1))
			case 11:
				return "null"
			case 12:
				return "json"
			case 13:
				return "bson"
			case 14:
				return "uuid"
			case 15:
				return "float16"
			}
		}
	}
	if se.has(6) {
		if s, ok := convTypes[se.int(6)]; ok {
			if s == "decimal" {
				return fmt.Sprintf("decimal(%d,%d)", se.int(8), se.int(7))
			}
			return s
		}
	}
	return ""
}

// statValue shows a min or max statistic by the column's types.
func statValue(b []byte, ptype int64, logical string) string {
	if b == nil {
		return ""
	}
	switch ptype {
	case 0:
		if len(b) > 0 && b[0] != 0 {
			return "true"
		}
		return "false"
	case 1:
		if len(b) < 4 {
			return ""
		}
		v := int32(binary.LittleEndian.Uint32(b))
		if logical == "date" {
			return time.Unix(int64(v)*86400, 0).UTC().Format("2006-01-02")
		}
		return fmt.Sprint(v)
	case 2:
		if len(b) < 8 {
			return ""
		}
		v := int64(binary.LittleEndian.Uint64(b))
		switch {
		case strings.HasPrefix(logical, "timestamp (ms)"):
			return time.UnixMilli(v).UTC().Format("2006-01-02 15:04:05.000")
		case strings.HasPrefix(logical, "timestamp (µs)"):
			return time.UnixMicro(v).UTC().Format("2006-01-02 15:04:05.000000")
		case strings.HasPrefix(logical, "timestamp (ns)"):
			return time.Unix(0, v).UTC().Format("2006-01-02 15:04:05.000000000")
		}
		return fmt.Sprint(v)
	case 4:
		if len(b) < 4 {
			return ""
		}
		return fmt.Sprint(math.Float32frombits(binary.LittleEndian.Uint32(b)))
	case 5:
		if len(b) < 8 {
			return ""
		}
		return fmt.Sprint(math.Float64frombits(binary.LittleEndian.Uint64(b)))
	case 6, 7:
		if strings.HasPrefix(logical, "decimal") || !utf8.Valid(b) {
			return fmt.Sprintf("0x%x", b)
		}
		s := string(b)
		if len(s) > 80 {
			s = s[:77] + "…"
		}
		return s
	}
	return ""
}

// ParseInfo summarises a file from its footer: the metadata bytes, without the
// trailing length and "PAR1".
func ParseInfo(b []byte) (*Info, error) {
	r := &treader{b: b}
	fm := r.structure(0)
	if r.err != nil {
		return nil, r.err
	}
	info := &Info{Version: fm.int(1), Rows: fm.int(3), CreatedBy: fm.str(6), Meta: map[string]string{}}
	// The schema is a flattened tree: the root, then each element with its
	// number of children. Leaves are the columns, in the order column chunks use.
	schema := fm.list(2)
	type leaf struct {
		path              string
		ptype             int64
		logical           string
		optional, repeats bool
	}
	var leaves []leaf
	var walk func(i int, prefix string, rep bool) int
	walk = func(i int, prefix string, rep bool) int {
		if i >= len(schema) {
			return i
		}
		se, _ := schema[i].(tstruct)
		name := se.str(4)
		full := name
		if prefix != "" {
			full = prefix + "." + name
		}
		repeated := rep || se.int(3) == 2
		kids := int(se.int(5))
		if kids == 0 && se.has(1) {
			leaves = append(leaves, leaf{full, se.int(1), logicalOf(se), se.int(3) == 1, repeated})
			return i + 1
		}
		info.Nested = info.Nested || i > 0
		j := i + 1
		for k := 0; k < kids && j < len(schema); k++ { // a group can't claim more than the schema holds
			j = walk(j, full, repeated)
		}
		return j
	}
	if len(schema) > 0 {
		root, _ := schema[0].(tstruct)
		j := 1
		for k := 0; k < int(root.int(5)) && j < len(schema); k++ {
			j = walk(j, "", false)
		}
	}
	cols := make([]ColumnInfo, len(leaves))
	minB, maxB := make([][]byte, len(leaves)), make([][]byte, len(leaves))
	for i, l := range leaves {
		cols[i] = ColumnInfo{Name: l.path, Type: nameOf(parquetTypes, l.ptype), Logical: l.logical, Optional: l.optional, Repeated: l.repeats}
	}
	nullsKnown := make([]bool, len(leaves))
	for i := range nullsKnown {
		nullsKnown[i] = true
	}
	rgs := fm.list(4)
	info.RowGroups = len(rgs)
	for _, rgv := range rgs {
		rg, _ := rgv.(tstruct)
		for ci, ccv := range rg.list(1) {
			if ci >= len(cols) {
				break
			}
			cc, _ := ccv.(tstruct)
			md := cc.sub(3)
			if md == nil {
				continue
			}
			col := &cols[ci]
			col.Bytes += md.int(7)
			col.RawBytes += md.int(6)
			col.Codec = nameOf(parquetCodecs, md.int(4))
			st := md.sub(12)
			if st == nil || !st.has(3) {
				nullsKnown[ci] = false
			} else {
				col.Nulls += st.int(3)
			}
			if st != nil { // min_value/max_value (5, 6), else the older min/max (2, 1)
				lo, _ := st[6].([]byte)
				hi, _ := st[5].([]byte)
				if lo == nil {
					lo, _ = st[2].([]byte)
					hi, _ = st[1].([]byte)
				}
				if lo != nil && (minB[ci] == nil || lessStat(lo, minB[ci], leaves[ci].ptype)) {
					minB[ci] = lo
				}
				if hi != nil && (maxB[ci] == nil || lessStat(maxB[ci], hi, leaves[ci].ptype)) {
					maxB[ci] = hi
				}
			}
		}
	}
	for i := range cols {
		if !nullsKnown[i] {
			cols[i].Nulls = -1
		}
		cols[i].Min = statValue(minB[i], leaves[i].ptype, leaves[i].logical)
		cols[i].Max = statValue(maxB[i], leaves[i].ptype, leaves[i].logical)
	}
	info.Columns = cols
	for _, kvv := range fm.list(5) {
		kv, _ := kvv.(tstruct)
		v := kv.str(2)
		if len(v) > 400 {
			v = v[:400] + "…"
		}
		info.Meta[kv.str(1)] = v
	}
	return info, nil
}

// lessStat compares two statistics of one column by its physical type.
func lessStat(a, b []byte, ptype int64) bool {
	switch ptype {
	case 1:
		if len(a) >= 4 && len(b) >= 4 {
			return int32(binary.LittleEndian.Uint32(a)) < int32(binary.LittleEndian.Uint32(b))
		}
	case 2:
		if len(a) >= 8 && len(b) >= 8 {
			return int64(binary.LittleEndian.Uint64(a)) < int64(binary.LittleEndian.Uint64(b))
		}
	case 4:
		if len(a) >= 4 && len(b) >= 4 {
			return math.Float32frombits(binary.LittleEndian.Uint32(a)) < math.Float32frombits(binary.LittleEndian.Uint32(b))
		}
	case 5:
		if len(a) >= 8 && len(b) >= 8 {
			return math.Float64frombits(binary.LittleEndian.Uint64(a)) < math.Float64frombits(binary.LittleEndian.Uint64(b))
		}
	}
	return string(a) < string(b)
}
