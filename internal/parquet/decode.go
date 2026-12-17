package parquet

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"strings"
)

// The column reader: ParseFile reads the footer's layout, then Decode decodes
// only the column chunks asked for. Nested lists and maps decode by their
// repetition and definition levels.

// Leaf is a column of values: a leaf of the schema.
type Leaf struct {
	Path           string // dotted, as written: "add.path", "metaData.configuration.key_value.key"
	ptype          int64  // physical type
	typeLen        int64  // FIXED_LEN_BYTE_ARRAY width
	maxDef, maxRep int
}

// Chunk is where one column's values for one row group are, and how they're stored.
type Chunk struct {
	codec                    int64
	Start, Size, numValues   int64
	dataOffset, dictOffset   int64
	compressed, uncompressed int64
}

// File is a Parquet file's layout: its leaf columns and row groups.
type File struct {
	Leaves    []Leaf
	RowGroups []RowGroup
	byPath    map[string]int
}

// RowGroup is a horizontal slice of the file: its row count and a chunk per leaf.
type RowGroup struct {
	Rows   int64
	Chunks []Chunk
}

// Column is one column chunk, decoded: an entry per level (one per row for a
// flat column; one per element for a list or map), each with its row, its
// definition level, and its value when defined to the full depth.
type Column struct {
	Rows []int32
	Defs []uint8
	Vals []any // nil below maxDef; int64, float64, bool, string, []byte
	Leaf Leaf
}

// ErrUnsupported means a page uses an encoding or codec this reader doesn't.
var ErrUnsupported = errors.New("unsupported Parquet encoding")

// ParseFile reads a file's layout from its footer: the metadata bytes, without
// the trailing length and "PAR1".
func ParseFile(b []byte) (*File, error) {
	r := &treader{b: b}
	fm := r.structure(0)
	if r.err != nil {
		return nil, r.err
	}
	f := &File{byPath: map[string]int{}}
	schema := fm.list(2)
	var walk func(i int, prefix string, def, rep int) int
	walk = func(i int, prefix string, def, rep int) int {
		if i >= len(schema) {
			return i
		}
		se, _ := schema[i].(tstruct)
		full := se.str(4)
		if prefix != "" {
			full = prefix + "." + full
		}
		switch se.int(3) {
		case 1: // optional
			def++
		case 2: // repeated
			def++
			rep++
		}
		kids := int(se.int(5))
		if kids == 0 && se.has(1) {
			f.byPath[full] = len(f.Leaves)
			f.Leaves = append(f.Leaves, Leaf{full, se.int(1), se.int(2), def, rep})
			return i + 1
		}
		j := i + 1
		for k := 0; k < kids && j < len(schema); k++ { // a group can't claim more than the schema holds
			j = walk(j, full, def, rep)
		}
		return j
	}
	if len(schema) > 0 {
		root, _ := schema[0].(tstruct)
		j := 1
		for k := 0; k < int(root.int(5)) && j < len(schema); k++ {
			j = walk(j, "", 0, 0)
		}
	}
	for _, rgv := range fm.list(4) {
		rg, _ := rgv.(tstruct)
		g := RowGroup{Rows: rg.int(3)}
		for _, ccv := range rg.list(1) {
			cc, _ := ccv.(tstruct)
			md := cc.sub(3)
			if md == nil {
				return nil, errors.New("column metadata kept outside the footer: not supported")
			}
			ch := Chunk{codec: md.int(4), numValues: md.int(5), uncompressed: md.int(6), compressed: md.int(7), dataOffset: md.int(9), dictOffset: md.int(11)}
			ch.Start = ch.dataOffset
			if md.has(11) && ch.dictOffset > 0 && ch.dictOffset < ch.Start {
				ch.Start = ch.dictOffset
			}
			ch.Size = ch.compressed
			g.Chunks = append(g.Chunks, ch)
		}
		f.RowGroups = append(f.RowGroups, g)
	}
	return f, nil
}

// Lookup finds a leaf by its exact dotted path.
func (f *File) Lookup(path string) (int, bool) {
	i, ok := f.byPath[path]
	return i, ok
}

// Find finds a leaf by its dotted path, or by a prefix and last name, which
// matches lists and maps however the writer named their inner groups; -1 if
// there's none.
func (f *File) Find(path string) int {
	if i, ok := f.byPath[path]; ok {
		return i
	}
	if i := strings.LastIndexByte(path, '.'); i >= 0 {
		pre, last := path[:i+1], path[i:]
		for j, l := range f.Leaves {
			if strings.HasPrefix(l.Path, pre) && strings.HasSuffix(l.Path, last) {
				return j
			}
		}
	}
	return -1
}

// Limits on what a page or chunk may claim, far above what writers make: a
// corrupt or hostile file gets an error, not all the memory there is.
const (
	maxPageBytes   = 1 << 30 // a page, uncompressed
	maxPageValues  = 1 << 24 // values in a page
	maxChunkValues = 1 << 26 // values in a column chunk
)

// Decode decodes one column chunk's bytes (from the chunk's start).
func Decode(b []byte, ch Chunk, leaf Leaf) (*Column, error) {
	col := &Column{Leaf: leaf}
	var dict []any
	row := int32(-1)
	read := int64(0)
	for read < ch.numValues && len(b) > 0 {
		r := &treader{b: b}
		h := r.structure(0)
		if r.err != nil {
			return nil, fmt.Errorf("page header: %w", r.err)
		}
		b = r.b
		csize, usize := h.int(3), h.int(2)
		if csize < 0 || usize < 0 || usize > maxPageBytes {
			return nil, ErrMalformed
		}
		if int64(len(b)) < csize {
			return nil, io.ErrUnexpectedEOF
		}
		// Values in the page: the dictionary's count or the data page's.
		if n := max(h.sub(7).int(1), h.sub(5).int(1), h.sub(8).int(1)); h.sub(7).int(1) < 0 || h.sub(5).int(1) < 0 || h.sub(8).int(1) < 0 ||
			n > maxPageValues || read+n > maxChunkValues {
			return nil, ErrMalformed
		}
		page := b[:csize]
		b = b[csize:]
		switch h.int(1) {
		case 2: // dictionary
			data, err := pqDecompress(ch.codec, page, usize)
			if err != nil {
				return nil, err
			}
			dh := h.sub(7)
			vals, _, err := pqPlain(data, leaf, int(dh.int(1)))
			if err != nil {
				return nil, err
			}
			dict = vals
		case 0: // data page v1
			data, err := pqDecompress(ch.codec, page, usize)
			if err != nil {
				return nil, err
			}
			dh := h.sub(5)
			n := int(dh.int(1))
			var reps, defs []int32
			if leaf.maxRep > 0 {
				reps, data, err = pqLevels(data, leaf.maxRep, n)
				if err != nil {
					return nil, err
				}
			}
			if leaf.maxDef > 0 {
				defs, data, err = pqLevels(data, leaf.maxDef, n)
				if err != nil {
					return nil, err
				}
			}
			if err := col.add(data, int(dh.int(2)), dict, reps, defs, n, &row); err != nil {
				return nil, err
			}
			read += int64(n)
		case 3: // data page v2: levels first and never compressed
			dh := h.sub(8)
			n := int(dh.int(1))
			rl, dl := dh.int(6), dh.int(5)
			if rl < 0 || dl < 0 || rl+dl > int64(len(page)) {
				return nil, io.ErrUnexpectedEOF
			}
			var reps, defs []int32
			var err error
			if leaf.maxRep > 0 {
				if reps, err = rleHybrid(page[:rl], bitWidth(leaf.maxRep), n); err != nil {
					return nil, err
				}
			}
			if leaf.maxDef > 0 {
				if defs, err = rleHybrid(page[rl:rl+dl], bitWidth(leaf.maxDef), n); err != nil {
					return nil, err
				}
			}
			data := page[rl+dl:]
			if !dh.has(7) || dh[7] == true {
				if data, err = pqDecompress(ch.codec, data, usize-rl-dl); err != nil {
					return nil, err
				}
			}
			if err := col.add(data, int(dh.int(4)), dict, reps, defs, n, &row); err != nil {
				return nil, err
			}
			read += int64(n)
		}
	}
	return col, nil
}

// add decodes one data page's values and records its level entries.
func (c *Column) add(data []byte, enc int, dict []any, reps, defs []int32, n int, row *int32) error {
	present := n
	if defs != nil {
		present = 0
		for _, d := range defs {
			if int(d) == c.Leaf.maxDef {
				present++
			}
		}
	}
	var vals []any
	var err error
	switch enc {
	case 0: // PLAIN
		vals, _, err = pqPlain(data, c.Leaf, present)
	case 2, 8: // PLAIN_DICTIONARY, RLE_DICTIONARY
		if len(data) == 0 {
			if present > 0 {
				return io.ErrUnexpectedEOF
			}
			break
		}
		var idx []int32
		idx, err = rleHybrid(data[1:], int(data[0]), present)
		vals = make([]any, len(idx))
		for i, k := range idx {
			if k < 0 || int(k) >= len(dict) {
				return errors.New("dictionary index out of range")
			}
			vals[i] = dict[k]
		}
	case 3: // RLE: booleans in v2 pages, with a length prefix
		if len(data) < 4 {
			return io.ErrUnexpectedEOF
		}
		var bs []int32
		bs, err = rleHybrid(data[4:], 1, present)
		vals = make([]any, len(bs))
		for i, v := range bs {
			vals[i] = v == 1
		}
	case 5: // DELTA_BINARY_PACKED
		var ints []int64
		ints, _, err = deltaPacked(data, present)
		vals = make([]any, len(ints))
		for i, v := range ints {
			vals[i] = v
		}
	case 6: // DELTA_LENGTH_BYTE_ARRAY
		vals, err = deltaLengthBytes(data, present)
	case 7: // DELTA_BYTE_ARRAY
		vals, err = deltaBytes(data, present)
	default:
		return fmt.Errorf("%w (%d)", ErrUnsupported, enc)
	}
	if err != nil {
		return err
	}
	if len(vals) < present {
		return io.ErrUnexpectedEOF
	}
	vi := 0
	for i := 0; i < n; i++ {
		if reps == nil || reps[i] == 0 {
			*row++
		}
		d := uint8(c.Leaf.maxDef)
		if defs != nil {
			d = uint8(defs[i])
		}
		var v any
		if int(d) == c.Leaf.maxDef {
			v = vals[vi]
			vi++
		}
		c.Rows = append(c.Rows, *row)
		c.Defs = append(c.Defs, d)
		c.Vals = append(c.Vals, v)
	}
	return nil
}

func bitWidth(max int) int { return bits.Len(uint(max)) }

// pqLevels reads v1 page levels: a 4-byte length, then the RLE/bit-packed hybrid.
func pqLevels(b []byte, max, n int) ([]int32, []byte, error) {
	if len(b) < 4 {
		return nil, nil, io.ErrUnexpectedEOF
	}
	l := int(binary.LittleEndian.Uint32(b))
	if 4+l > len(b) {
		return nil, nil, io.ErrUnexpectedEOF
	}
	lv, err := rleHybrid(b[4:4+l], bitWidth(max), n)
	return lv, b[4+l:], err
}

// rleHybrid decodes n values of the RLE / bit-packed hybrid encoding.
func rleHybrid(b []byte, width, n int) ([]int32, error) {
	if n < 0 {
		return nil, ErrMalformed
	}
	out := make([]int32, 0, min(n, len(b)*8+64)) // runs may hold many more: append grows it
	if width == 0 {
		return make([]int32, n), nil
	}
	if width > 32 {
		return nil, ErrMalformed
	}
	vb := (width + 7) / 8
	for len(out) < n {
		h, k := binary.Uvarint(b)
		if k <= 0 {
			return nil, io.ErrUnexpectedEOF
		}
		b = b[k:]
		if h&1 == 0 { // a run of one value
			cnt := int(h >> 1)
			if len(b) < vb {
				return nil, io.ErrUnexpectedEOF
			}
			var v int32
			for i := 0; i < vb; i++ {
				v |= int32(b[i]) << (8 * i)
			}
			b = b[vb:]
			for i := 0; i < cnt && len(out) < n; i++ {
				out = append(out, v)
			}
			continue
		}
		groups := int(min(h>>1, uint64(n-len(out)+7)/8)) // no more than the values still wanted
		nb := groups * width
		if len(b) < nb {
			nb = len(b) // a final group may be cut short
		}
		unpackBits(b[:nb], width, groups*8, func(v uint64) {
			if len(out) < n {
				out = append(out, int32(v))
			}
		})
		b = b[nb:]
		if nb < groups*width {
			break
		}
	}
	if len(out) < n {
		return out, io.ErrUnexpectedEOF
	}
	return out, nil
}

// unpackBits calls fn for count values of width bits, packed LSB first.
func unpackBits(b []byte, width, count int, fn func(uint64)) {
	pos, total := 0, len(b)*8
	for i := 0; i < count; i++ {
		if pos+width > total {
			return
		}
		var v uint64
		for j := 0; j < width; {
			at := pos + j
			bit := at % 8
			take := min(8-bit, width-j)
			v |= uint64(b[at/8]>>uint(bit)&(1<<uint(take)-1)) << uint(j)
			j += take
		}
		pos += width
		fn(v)
	}
}

// pqPlain decodes n PLAIN values.
func pqPlain(b []byte, leaf Leaf, n int) ([]any, []byte, error) {
	if n < 0 || int64(n) > int64(len(b))*8 { // each value takes a bit at least
		return nil, nil, io.ErrUnexpectedEOF
	}
	out := make([]any, 0, n)
	switch leaf.ptype {
	case 0: // BOOLEAN, bit-packed
		for i := 0; i < n; i++ {
			if i/8 >= len(b) {
				return nil, nil, io.ErrUnexpectedEOF
			}
			out = append(out, b[i/8]>>(uint(i)%8)&1 == 1)
		}
		return out, b[(n+7)/8:], nil
	case 1, 4: // INT32, FLOAT
		if len(b) < 4*n {
			return nil, nil, io.ErrUnexpectedEOF
		}
		for i := 0; i < n; i++ {
			u := binary.LittleEndian.Uint32(b[4*i:])
			if leaf.ptype == 1 {
				out = append(out, int64(int32(u)))
			} else {
				out = append(out, float64(math.Float32frombits(u)))
			}
		}
		return out, b[4*n:], nil
	case 2, 5: // INT64, DOUBLE
		if len(b) < 8*n {
			return nil, nil, io.ErrUnexpectedEOF
		}
		for i := 0; i < n; i++ {
			u := binary.LittleEndian.Uint64(b[8*i:])
			if leaf.ptype == 2 {
				out = append(out, int64(u))
			} else {
				out = append(out, math.Float64frombits(u))
			}
		}
		return out, b[8*n:], nil
	case 3, 7: // INT96, FIXED_LEN_BYTE_ARRAY
		w := int(leaf.typeLen)
		if leaf.ptype == 3 {
			w = 12
		}
		if len(b) < w*n {
			return nil, nil, io.ErrUnexpectedEOF
		}
		for i := 0; i < n; i++ {
			out = append(out, b[w*i:w*i+w])
		}
		return out, b[w*n:], nil
	case 6: // BYTE_ARRAY
		for i := 0; i < n; i++ {
			if len(b) < 4 {
				return nil, nil, io.ErrUnexpectedEOF
			}
			l := int(binary.LittleEndian.Uint32(b))
			if 4+l > len(b) {
				return nil, nil, io.ErrUnexpectedEOF
			}
			out = append(out, string(b[4:4+l]))
			b = b[4+l:]
		}
		return out, b, nil
	}
	return nil, nil, ErrUnsupported
}

// deltaPacked decodes DELTA_BINARY_PACKED integers and returns what follows them.
func deltaPacked(b []byte, n int) ([]int64, []byte, error) {
	rd := func() (uint64, bool) {
		v, k := binary.Uvarint(b)
		if k <= 0 {
			return 0, false
		}
		b = b[k:]
		return v, true
	}
	block, ok1 := rd()
	minis, ok2 := rd()
	total, ok3 := rd()
	first, ok4 := rd()
	if !(ok1 && ok2 && ok3 && ok4) || minis == 0 || block%minis != 0 || block/minis%8 != 0 {
		return nil, nil, io.ErrUnexpectedEOF
	}
	if block > 1<<16 || minis > block { // writers use 128 to 2048
		return nil, nil, ErrMalformed
	}
	if n >= 0 && total > uint64(n) { // only n are wanted
		total = uint64(n)
	}
	per := int(block / minis)
	out := make([]int64, 0, total)
	prev := int64(first>>1) ^ -int64(first&1)
	if total > 0 {
		out = append(out, prev)
	}
	for uint64(len(out)) < total {
		md, ok := rd()
		if !ok {
			return nil, nil, io.ErrUnexpectedEOF
		}
		minDelta := int64(md>>1) ^ -int64(md&1)
		if len(b) < int(minis) {
			return nil, nil, io.ErrUnexpectedEOF
		}
		widths := b[:minis]
		b = b[minis:]
		for m := 0; m < int(minis) && uint64(len(out)) < total; m++ {
			w := int(widths[m])
			nb := per * w / 8
			if len(b) < nb {
				return nil, nil, io.ErrUnexpectedEOF
			}
			unpackBits(b[:nb], w, per, func(d uint64) {
				if uint64(len(out)) < total {
					prev += minDelta + int64(d)
					out = append(out, prev)
				}
			})
			b = b[nb:]
		}
	}
	if len(out) > n && n >= 0 {
		out = out[:n]
	}
	return out, b, nil
}

func deltaLengthBytes(b []byte, n int) ([]any, error) {
	lens, rest, err := deltaPacked(b, n)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(lens))
	for _, l := range lens {
		if l < 0 || int(l) > len(rest) {
			return nil, io.ErrUnexpectedEOF
		}
		out = append(out, string(rest[:l]))
		rest = rest[l:]
	}
	return out, nil
}

func deltaBytes(b []byte, n int) ([]any, error) {
	pre, rest, err := deltaPacked(b, n)
	if err != nil {
		return nil, err
	}
	suf, err := deltaLengthBytes(rest, len(pre))
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(pre))
	prev := ""
	for i, p := range pre {
		if i >= len(suf) || p < 0 || int(p) > len(prev) {
			return nil, io.ErrUnexpectedEOF
		}
		v := prev[:p] + suf[i].(string)
		out = append(out, v)
		prev = v
	}
	return out, nil
}

// pqDecompress undoes a page's compression codec.
func pqDecompress(codec int64, b []byte, size int64) ([]byte, error) {
	if size < 0 || size > maxPageBytes {
		return nil, ErrMalformed
	}
	switch codec {
	case 0:
		return b, nil
	case 1:
		return snappyDecode(b)
	case 2:
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		return io.ReadAll(io.LimitReader(zr, size+1))
	case 7:
		return lz4Block(b, int(size))
	}
	return nil, fmt.Errorf("Parquet compressed with %s: not supported", nameOf(parquetCodecs, codec))
}

// snappyDecode decodes a raw Snappy block.
func snappyDecode(src []byte) ([]byte, error) {
	n, k := binary.Uvarint(src)
	if k <= 0 || n > 1<<30 {
		return nil, errors.New("snappy: bad length")
	}
	src = src[k:]
	dst := make([]byte, 0, n)
	for len(src) > 0 {
		tag := src[0]
		switch tag & 3 {
		case 0:
			l := int(tag >> 2)
			src = src[1:]
			if l >= 60 {
				nb := l - 59
				if len(src) < nb {
					return nil, io.ErrUnexpectedEOF
				}
				l = 0
				for i := 0; i < nb; i++ {
					l |= int(src[i]) << (8 * i)
				}
				src = src[nb:]
			}
			l++
			if len(src) < l {
				return nil, io.ErrUnexpectedEOF
			}
			dst = append(dst, src[:l]...)
			src = src[l:]
			continue
		}
		var length, off int
		switch tag & 3 {
		case 1:
			if len(src) < 2 {
				return nil, io.ErrUnexpectedEOF
			}
			length = 4 + int(tag>>2&7)
			off = int(tag&0xe0)<<3 | int(src[1])
			src = src[2:]
		case 2:
			if len(src) < 3 {
				return nil, io.ErrUnexpectedEOF
			}
			length = 1 + int(tag>>2)
			off = int(binary.LittleEndian.Uint16(src[1:]))
			src = src[3:]
		case 3:
			if len(src) < 5 {
				return nil, io.ErrUnexpectedEOF
			}
			length = 1 + int(tag>>2)
			off = int(binary.LittleEndian.Uint32(src[1:]))
			src = src[5:]
		}
		if off <= 0 || off > len(dst) {
			return nil, errors.New("snappy: bad offset")
		}
		for i := 0; i < length; i++ {
			dst = append(dst, dst[len(dst)-off])
		}
	}
	if uint64(len(dst)) != n {
		return nil, errors.New("snappy: length mismatch")
	}
	return dst, nil
}

// lz4Block decodes a raw LZ4 block.
func lz4Block(src []byte, size int) ([]byte, error) {
	dst := make([]byte, 0, size)
	for len(src) > 0 {
		tok := src[0]
		src = src[1:]
		lit := int(tok >> 4)
		if lit == 15 {
			for {
				if len(src) == 0 {
					return nil, io.ErrUnexpectedEOF
				}
				c := src[0]
				src = src[1:]
				lit += int(c)
				if c != 255 {
					break
				}
			}
		}
		if len(src) < lit {
			return nil, io.ErrUnexpectedEOF
		}
		dst = append(dst, src[:lit]...)
		src = src[lit:]
		if len(src) == 0 {
			break // the last sequence has literals only
		}
		if len(src) < 2 {
			return nil, io.ErrUnexpectedEOF
		}
		off := int(binary.LittleEndian.Uint16(src))
		src = src[2:]
		ml := int(tok & 15)
		if ml == 15 {
			for {
				if len(src) == 0 {
					return nil, io.ErrUnexpectedEOF
				}
				c := src[0]
				src = src[1:]
				ml += int(c)
				if c != 255 {
					break
				}
			}
		}
		ml += 4
		if off <= 0 || off > len(dst) {
			return nil, errors.New("lz4: bad offset")
		}
		for i := 0; i < ml; i++ {
			dst = append(dst, dst[len(dst)-off])
		}
	}
	return dst, nil
}
