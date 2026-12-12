package propbin

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"testing"
)

func u32(n uint32) Value { return Value{Kind: KindU32, Raw: binary.LittleEndian.AppendUint32(nil, n)} }

func hash4(n uint32) Value {
	return Value{Kind: KindHash, Raw: binary.LittleEndian.AppendUint32(nil, n)}
}

func hash8(n uint64) Value {
	return Value{Kind: KindHash, Raw: binary.LittleEndian.AppendUint64(nil, n)}
}

func text(s string) Value { return Value{Kind: KindString, Raw: []byte(s)} }

func encode(t *testing.T, o *BinObject) []byte {
	t.Helper()
	blob, err := EncodeObject(o)
	if err != nil {
		t.Fatal(err)
	}
	return blob
}

func decode(t *testing.T, class uint32, blob []byte) *BinObject {
	t.Helper()
	o, err := DecodeObject(class, blob)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func everyKind() *BinObject {
	inner := func() *Struct {
		return &Struct{FNV1a("Inner"), []Field{{FNV1a("n"), u32(7)}, {FNV1a("h"), hash4(0xABCDEF12)}}}
	}
	m44 := make([]byte, 64)
	for i := range m44 {
		m44[i] = byte(i)
	}
	return &BinObject{FNV1a("Objects/One"), FNV1a("Outer"), []Field{
		{FNV1a("b"), Value{Kind: KindBool, Raw: []byte{1}}},
		{FNV1a("i8"), Value{Kind: KindI8, Raw: []byte{0xFB}}},
		{FNV1a("u64"), Value{Kind: KindU64, Raw: binary.LittleEndian.AppendUint64(nil, 1<<40)}},
		{FNV1a("f"), Value{Kind: KindF32, Raw: []byte{0, 0, 0xC0, 0x3F}}},
		{FNV1a("v3"), Value{Kind: KindVec3, Raw: bytes.Repeat([]byte{1, 2, 3, 4}, 3)}},
		{FNV1a("m44"), Value{Kind: KindMtx44, Raw: m44}},
		{FNV1a("rgba"), Value{Kind: KindRGBA, Raw: []byte{1, 2, 3, 4}}},
		{FNV1a("s"), text("assets/a.tex")},
		{FNV1a("h"), hash4(0x12345678)},
		{FNV1a("file"), Value{Kind: KindFile, Raw: binary.LittleEndian.AppendUint64(nil, 0x1122334455667788)}},
		{FNV1a("link"), Value{Kind: KindLink, Raw: binary.LittleEndian.AppendUint32(nil, FNV1a("Objects/Two"))}},
		{FNV1a("flag"), Value{Kind: KindFlag, Raw: []byte{1}}},
		{FNV1a("list"), Value{Kind: KindList, Item: KindString, Items: []Value{text("a"), text("bc")}}},
		{FNV1a("list2"), Value{Kind: KindList2, Item: KindEmbed, Items: []Value{{Kind: KindEmbed, Struct: inner()}}}},
		{FNV1a("ptr"), Value{Kind: KindPointer, Struct: inner()}},
		{FNV1a("null"), Value{Kind: KindPointer}},
		{FNV1a("opt"), Value{Kind: KindOption, Item: KindU32, Items: []Value{u32(3)}}},
		{FNV1a("none"), Value{Kind: KindOption, Item: KindU32}},
		{FNV1a("map"), Value{Kind: KindMap, Key: KindHash, Item: KindPointer, Pairs: []Pair{{hash4(5), Value{Kind: KindPointer, Struct: inner()}}}}},
	}}
}

func TestEveryKindComesBackByteForByte(t *testing.T) {
	blob := encode(t, everyKind())
	obj := decode(t, FNV1a("Outer"), blob)
	if !reflect.DeepEqual(obj, everyKind()) {
		t.Fatalf("decoded %+v", obj)
	}
	if !bytes.Equal(encode(t, obj), blob) {
		t.Fatal("re-encoded bytes differ")
	}
	if f := obj.Fields[14].Value.Struct.Get(FNV1a("n")); f == nil || !bytes.Equal(f.Value.Raw, u32(7).Raw) {
		t.Fatalf("ptr.n reads %+v", f)
	}
}

func TestFloatBitsAreKept(t *testing.T) {
	nan := binary.LittleEndian.AppendUint32(nil, 0x7FC00001)
	obj := &BinObject{1, 2, []Field{{3, Value{Kind: KindF32, Raw: nan}}}}
	if got := decode(t, 2, encode(t, obj)).Fields[0].Value.Raw; !bytes.Equal(got, nan) {
		t.Fatalf("got %x", got)
	}
}

func TestATruncatedObjectIsRefused(t *testing.T) {
	blob := encode(t, everyKind())
	if _, err := DecodeObject(FNV1a("Outer"), blob[:len(blob)-3]); err == nil {
		t.Fatal("a truncated object decoded")
	}
}

func TestAnEightByteHashFieldIsFoundByTheSizes(t *testing.T) {
	wide := hash8(0x1122334455667788)
	obj := &BinObject{1, 2, []Field{
		{FNV1a("name"), wide},
		{FNV1a("parts"), Value{Kind: KindList2, Item: KindEmbed, Items: []Value{
			{Kind: KindEmbed, Struct: &Struct{7, []Field{{8, u32(1)}}}},
		}}},
	}}
	blob := encode(t, obj)
	back := decode(t, 2, blob)
	if !bytes.Equal(back.Fields[0].Value.Raw, wide.Raw) {
		t.Fatalf("hash reads %x", back.Fields[0].Value.Raw)
	}
	if !bytes.Equal(encode(t, back), blob) {
		t.Fatal("re-encoded bytes differ")
	}
}

func TestAListAndAMapOfEightByteHashes(t *testing.T) {
	wide := []Value{hash8(1 << 40), hash8(2 << 40)}
	obj := &BinObject{1, 2, []Field{
		{3, Value{Kind: KindList, Item: KindHash, Items: wide}},
		{4, Value{Kind: KindMap, Key: KindHash, Item: KindString, Pairs: []Pair{{wide[0], text("x")}}}},
		{5, hash4(9)},
	}}
	if got := decode(t, 2, encode(t, obj)); !reflect.DeepEqual(got, obj) {
		t.Fatalf("decoded %+v", got)
	}
}

func pathsObject(tex string, file uint64) *BinObject {
	return &BinObject{FNV1a("Objects/Paths"), 9, []Field{
		{FNV1a("tex"), text(tex)},
		{FNV1a("deep"), Value{Kind: KindList, Item: KindEmbed, Items: []Value{
			{Kind: KindEmbed, Struct: &Struct{5, []Field{
				{FNV1a("file"), Value{Kind: KindFile, Raw: binary.LittleEndian.AppendUint64(nil, file)}},
				{FNV1a("names"), Value{Kind: KindMap, Key: KindU32, Item: KindString, Pairs: []Pair{{u32(1), text(tex)}}}},
			}}},
		}}},
		{FNV1a("other"), Value{Kind: KindOption, Item: KindString, Items: []Value{text("keep.tex")}}},
	}}
}

func TestRewritePathsReplacesStringsAndFilesAndFixesSizes(t *testing.T) {
	blob := encode(t, pathsObject("ASSETS/Old.tex", 0xAAAA))
	texts := map[string][]byte{"assets/old.tex": []byte("assets/a/much/longer/new/path.tex")}
	files := map[uint64]uint64{0xAAAA: 0xBBBB}
	want := encode(t, pathsObject("assets/a/much/longer/new/path.tex", 0xBBBB))
	if got := RewritePaths(blob, texts, files, nil); !bytes.Equal(got, want) {
		t.Fatalf("got %x\nwant %x", got, want)
	}
	if got := RewritePaths(blob, nil, nil, nil); !bytes.Equal(got, blob) {
		t.Fatal("rewriting nothing changed the object")
	}
}

func TestRewritePathsCopiesContainersWithoutTargetsUnread(t *testing.T) {
	blob := encode(t, pathsObject("ASSETS/Old.tex", 0xAAAA))
	texts := map[string][]byte{"assets/old.tex": []byte("new.tex")}
	firstString := 6 + 5
	back := decode(t, 9, RewritePaths(blob, texts, nil, []int{firstString}))
	if s := string(back.Fields[0].Value.Raw); s != "new.tex" {
		t.Fatalf("targeted string reads %q", s)
	}
	if s := string(back.Fields[1].Value.Items[0].Struct.Fields[1].Value.Pairs[0].Value.Raw); s != "ASSETS/Old.tex" {
		t.Fatalf("string in an untargeted list reads %q", s)
	}
}

func TestRewritePathsGivesUpOnEightByteHashes(t *testing.T) {
	obj := &BinObject{1, 2, []Field{{3, hash8(1 << 40)}, {4, text("a.tex")}}}
	if got := RewritePaths(encode(t, obj), map[string][]byte{"a.tex": []byte("b.tex")}, nil, nil); got != nil {
		t.Fatalf("got %x", got)
	}
}
