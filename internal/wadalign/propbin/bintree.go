package propbin

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// Kind is the type byte of a property value.
type Kind uint8

// The value kinds of the format. A hash is FNV-1a 32, or since patch 26.21
// also 8 bytes (an XXH3); a file is an XXH64.
const (
	KindNone Kind = iota
	KindBool
	KindI8
	KindU8
	KindI16
	KindU16
	KindI32
	KindU32
	KindI64
	KindU64
	KindF32
	KindVec2
	KindVec3
	KindVec4
	KindMtx44
	KindRGBA
	KindString
	KindHash
	KindFile
)

// The container kinds of the format.
const (
	KindList Kind = 128 + iota
	KindList2
	KindPointer
	KindEmbed
	KindLink
	KindOption
	KindMap
	KindFlag
)

// IsList reports whether k is list or list2.
func (k Kind) IsList() bool { return k == KindList || k == KindList2 }

// IsStruct reports whether k is pointer or embed.
func (k Kind) IsStruct() bool { return k == KindPointer || k == KindEmbed }

var hashWidths = []int{4, 8}

func fixedSize(k Kind) (int, bool) {
	switch k {
	case KindNone:
		return 0, true
	case KindBool, KindI8, KindU8, KindFlag:
		return 1, true
	case KindI16, KindU16:
		return 2, true
	case KindI32, KindU32, KindF32, KindRGBA, KindLink:
		return 4, true
	case KindI64, KindU64, KindVec2, KindFile:
		return 8, true
	case KindVec3:
		return 12, true
	case KindVec4:
		return 16, true
	case KindMtx44:
		return 64, true
	}
	return 0, false
}

// FNV1a is the 32-bit hash of a name, a class, an object path or a link,
// taken over the lowercased text.
func FNV1a(text string) uint32 {
	h := uint32(0x811C9DC5)
	for _, c := range []byte(strings.ToLower(text)) {
		h = (h ^ uint32(c)) * 0x01000193
	}
	return h
}

// Struct is the value of a pointer or an embed: a class and its fields, in order.
type Struct struct {
	ClassHash uint32
	Fields    []Field
}

// Get returns the first field named nameHash, or nil.
func (s *Struct) Get(nameHash uint32) *Field {
	for i := range s.Fields {
		if s.Fields[i].Name == nameHash {
			return &s.Fields[i]
		}
	}
	return nil
}

// Field is a named value; Name is the FNV-1a of the field's name.
type Field struct {
	Name  uint32
	Value Value
}

// Pair is one entry of a map.
type Pair struct{ Key, Value Value }

// Value is one property value.
//
// Fixed-size kinds and hashes hold their stored bytes in Raw (a hash 4 or 8
// of them), a string its text. List, list2 and option hold the kind of their
// items in Item and the items in Items; a map the kind of its keys in Key, of
// its values in Item, and its entries in Pairs. Pointer and embed hold their
// struct in Struct, nil for the null one.
//
// Decoded Raw bytes share memory with the object they came from: replace
// them, never write into them.
type Value struct {
	Kind   Kind
	Raw    []byte
	Key    Kind
	Item   Kind
	Items  []Value
	Pairs  []Pair
	Struct *Struct
}

// BinObject is a decoded object: its path hash, class and top-level fields.
type BinObject struct {
	PathHash  uint32
	ClassHash uint32
	Fields    []Field
}

// DecodeObject decodes the stored bytes of an object (path hash, field count,
// fields) of class classHash.
//
// The file does not store a hash's width. Each sized region resolves its own:
// a list's hashes from its size and count, a map's keys and values by the one
// combination that ends at its size, and the fields of an object or struct by
// trying 4 bytes then 8 in file order, backtracking until they end at the
// region's size.
func DecodeObject(classHash uint32, blob []byte) (*BinObject, error) {
	if len(blob) < 6 {
		return nil, fmt.Errorf("truncated object")
	}
	fields, err := readFields(blob, 6, len(blob), int(binary.LittleEndian.Uint16(blob[4:])))
	if err != nil {
		return nil, err
	}
	return &BinObject{binary.LittleEndian.Uint32(blob), classHash, fields}, nil
}

func readValue(buf []byte, off int, kind Kind, hashWidth int) (Value, int, error) {
	if size, ok := fixedSize(kind); ok {
		end := off + size
		if end > len(buf) {
			return Value{}, 0, fmt.Errorf("truncated value of kind %d at %d", kind, off)
		}
		return Value{Kind: kind, Raw: buf[off:end:end]}, end, nil
	}
	switch {
	case kind == KindHash:
		end := off + hashWidth
		if end > len(buf) {
			return Value{}, 0, fmt.Errorf("truncated hash at %d", off)
		}
		return Value{Kind: kind, Raw: buf[off:end:end]}, end, nil
	case kind == KindString:
		if off+2 > len(buf) {
			return Value{}, 0, fmt.Errorf("truncated string at %d", off)
		}
		end := off + 2 + int(binary.LittleEndian.Uint16(buf[off:]))
		if end > len(buf) {
			return Value{}, 0, fmt.Errorf("truncated string at %d", off)
		}
		return Value{Kind: kind, Raw: buf[off+2 : end : end]}, end, nil
	case kind.IsList():
		if off+9 > len(buf) {
			return Value{}, 0, fmt.Errorf("truncated list at %d", off)
		}
		item := Kind(buf[off])
		size := int(binary.LittleEndian.Uint32(buf[off+1:]))
		count := int(binary.LittleEndian.Uint32(buf[off+5:]))
		pos, end := off+9, off+5+size
		width := 4
		if item == KindHash && count != 0 {
			width = (size - 4) / count
			if (width != 4 && width != 8) || width*count != size-4 {
				return Value{}, 0, fmt.Errorf("list of hashes at %d: %d bytes for %d items", off, size-4, count)
			}
		}
		var items []Value
		for range count {
			v, next, err := readValue(buf, pos, item, width)
			if err != nil {
				return Value{}, 0, err
			}
			items, pos = append(items, v), next
		}
		if pos != end {
			return Value{}, 0, fmt.Errorf("list at %d: %+d bytes off its size", off, pos-end)
		}
		return Value{Kind: kind, Item: item, Items: items}, end, nil
	case kind.IsStruct():
		if off+4 > len(buf) {
			return Value{}, 0, fmt.Errorf("truncated struct at %d", off)
		}
		classHash := binary.LittleEndian.Uint32(buf[off:])
		if classHash == 0 {
			return Value{Kind: kind}, off + 4, nil
		}
		if off+10 > len(buf) {
			return Value{}, 0, fmt.Errorf("truncated struct at %d", off)
		}
		end := off + 8 + int(binary.LittleEndian.Uint32(buf[off+4:]))
		if end > len(buf) {
			return Value{}, 0, fmt.Errorf("struct at %d runs past its container", off)
		}
		fields, err := readFields(buf, off+10, end, int(binary.LittleEndian.Uint16(buf[off+8:])))
		if err != nil {
			return Value{}, 0, err
		}
		return Value{Kind: kind, Struct: &Struct{classHash, fields}}, end, nil
	case kind == KindOption:
		if off+2 > len(buf) {
			return Value{}, 0, fmt.Errorf("truncated option at %d", off)
		}
		item, count := Kind(buf[off]), int(buf[off+1])
		pos := off + 2
		var items []Value
		for range count {
			v, next, err := readValue(buf, pos, item, hashWidth)
			if err != nil {
				return Value{}, 0, err
			}
			items, pos = append(items, v), next
		}
		return Value{Kind: kind, Item: item, Items: items}, pos, nil
	case kind == KindMap:
		return readMap(buf, off)
	}
	return Value{}, 0, fmt.Errorf("unknown value kind %d at %d", kind, off)
}

func readMap(buf []byte, off int) (Value, int, error) {
	if off+10 > len(buf) {
		return Value{}, 0, fmt.Errorf("truncated map at %d", off)
	}
	keyKind, valueKind := Kind(buf[off]), Kind(buf[off+1])
	end := off + 6 + int(binary.LittleEndian.Uint32(buf[off+2:]))
	count := int(binary.LittleEndian.Uint32(buf[off+6:]))
	widthsOf := func(k Kind) []int {
		if k == KindHash {
			return hashWidths
		}
		return hashWidths[:1]
	}
	var found [][]Pair
combos:
	for _, keyWidth := range widthsOf(keyKind) {
		for _, valueWidth := range widthsOf(valueKind) {
			pairs, pos, ok := readPairs(buf, off+10, count, keyKind, valueKind, keyWidth, valueWidth)
			if !ok || pos != end {
				continue
			}
			found = append(found, pairs)
			if keyWidth == 4 && valueWidth == 4 {
				break combos
			}
		}
	}
	if len(found) != 1 {
		which := "more than one"
		if len(found) == 0 {
			which = "no"
		}
		return Value{}, 0, fmt.Errorf("map at %d: %s reading ends at its size", off, which)
	}
	return Value{Kind: KindMap, Key: keyKind, Item: valueKind, Pairs: found[0]}, end, nil
}

func readPairs(buf []byte, pos, count int, keyKind, valueKind Kind, keyWidth, valueWidth int) ([]Pair, int, bool) {
	var pairs []Pair
	for range count {
		k, next, err := readValue(buf, pos, keyKind, keyWidth)
		if err != nil {
			return nil, 0, false
		}
		v, next, err := readValue(buf, next, valueKind, valueWidth)
		if err != nil {
			return nil, 0, false
		}
		pairs, pos = append(pairs, Pair{k, v}), next
	}
	return pairs, pos, true
}

func readFields(buf []byte, pos, end, count int) ([]Field, error) {
	var fields []Field
	steps := 1024 + 16*max(0, end-pos)
	var walk func(start int) (bool, error)
	walk = func(start int) (bool, error) {
		if len(fields) == count {
			return start == end, nil
		}
		steps--
		if steps < 0 {
			return false, fmt.Errorf("fields at %d: too many hash width combinations", pos)
		}
		if start+5 > len(buf) {
			return false, nil
		}
		name, kind := binary.LittleEndian.Uint32(buf[start:]), Kind(buf[start+4])
		widths := hashWidths[:1]
		if holdsHash(buf, start) {
			widths = hashWidths
		}
		for _, width := range widths {
			value, after, err := readValue(buf, start+5, kind, width)
			if err != nil || after > end {
				continue
			}
			fields = append(fields, Field{name, value})
			ok, err := walk(after)
			if err != nil || ok {
				return ok, err
			}
			fields = fields[:len(fields)-1]
		}
		return false, nil
	}
	ok, err := walk(pos)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("fields at %d: no reading ends at offset %d", pos, end)
	}
	return fields, nil
}

func holdsHash(buf []byte, start int) bool {
	kind := Kind(buf[start+4])
	if kind == KindHash {
		return true
	}
	return kind == KindOption && start+6 < len(buf) && Kind(buf[start+5]) == KindHash && buf[start+6] == 1
}

// EncodeObject returns the bytes stored for o (its class is stored apart),
// with every size recomputed.
func EncodeObject(o *BinObject) ([]byte, error) {
	if len(o.Fields) > 0xFFFF {
		return nil, fmt.Errorf("%d fields do not fit a u16", len(o.Fields))
	}
	out := binary.LittleEndian.AppendUint32(nil, o.PathHash)
	out = binary.LittleEndian.AppendUint16(out, uint16(len(o.Fields)))
	return writeFields(out, o.Fields)
}

func writeFields(out []byte, fields []Field) ([]byte, error) {
	var err error
	for _, f := range fields {
		out = binary.LittleEndian.AppendUint32(out, f.Name)
		out = append(out, byte(f.Value.Kind))
		if out, err = writeValue(out, f.Value); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func writeValue(out []byte, v Value) ([]byte, error) {
	var err error
	if size, ok := fixedSize(v.Kind); ok {
		if len(v.Raw) != size {
			return nil, fmt.Errorf("value of kind %d holds %d bytes, not %d", v.Kind, len(v.Raw), size)
		}
		return append(out, v.Raw...), nil
	}
	switch {
	case v.Kind == KindHash:
		if len(v.Raw) != 4 && len(v.Raw) != 8 {
			return nil, fmt.Errorf("a hash of %d bytes", len(v.Raw))
		}
		return append(out, v.Raw...), nil
	case v.Kind == KindString:
		if len(v.Raw) > 0xFFFF {
			return nil, fmt.Errorf("string longer than 65,535 bytes")
		}
		out = binary.LittleEndian.AppendUint16(out, uint16(len(v.Raw)))
		return append(out, v.Raw...), nil
	case v.Kind.IsList():
		start := len(out)
		out = append(out, byte(v.Item), 0, 0, 0, 0)
		out = binary.LittleEndian.AppendUint32(out, uint32(len(v.Items)))
		for _, item := range v.Items {
			if out, err = writeItem(out, item, v.Item); err != nil {
				return nil, err
			}
		}
		binary.LittleEndian.PutUint32(out[start+1:], uint32(len(out)-start-5))
		return out, nil
	case v.Kind.IsStruct():
		if v.Struct == nil {
			return append(out, 0, 0, 0, 0), nil
		}
		if len(v.Struct.Fields) > 0xFFFF {
			return nil, fmt.Errorf("%d fields do not fit a u16", len(v.Struct.Fields))
		}
		start := len(out)
		out = binary.LittleEndian.AppendUint32(out, v.Struct.ClassHash)
		out = append(out, 0, 0, 0, 0)
		out = binary.LittleEndian.AppendUint16(out, uint16(len(v.Struct.Fields)))
		if out, err = writeFields(out, v.Struct.Fields); err != nil {
			return nil, err
		}
		binary.LittleEndian.PutUint32(out[start+4:], uint32(len(out)-start-8))
		return out, nil
	case v.Kind == KindOption:
		if len(v.Items) > 1 {
			return nil, fmt.Errorf("an option holds at most one value")
		}
		out = append(out, byte(v.Item), byte(len(v.Items)))
		for _, item := range v.Items {
			if out, err = writeItem(out, item, v.Item); err != nil {
				return nil, err
			}
		}
		return out, nil
	case v.Kind == KindMap:
		start := len(out)
		out = append(out, byte(v.Key), byte(v.Item), 0, 0, 0, 0)
		out = binary.LittleEndian.AppendUint32(out, uint32(len(v.Pairs)))
		for _, p := range v.Pairs {
			if err = checkKind(p.Key, v.Key); err != nil {
				return nil, err
			}
			if err = checkKind(p.Value, v.Item); err != nil {
				return nil, err
			}
			if out, err = writeValue(out, p.Key); err != nil {
				return nil, err
			}
			if out, err = writeValue(out, p.Value); err != nil {
				return nil, err
			}
		}
		binary.LittleEndian.PutUint32(out[start+2:], uint32(len(out)-start-6))
		return out, nil
	}
	return nil, fmt.Errorf("unknown value kind %d", v.Kind)
}

func writeItem(out []byte, v Value, kind Kind) ([]byte, error) {
	if err := checkKind(v, kind); err != nil {
		return nil, err
	}
	return writeValue(out, v)
}

func checkKind(v Value, kind Kind) error {
	if v.Kind != kind {
		return fmt.Errorf("a value of kind %d where kind %d goes", v.Kind, kind)
	}
	return nil
}
