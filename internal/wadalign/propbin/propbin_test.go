package propbin

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func bin(t *testing.T, deps []string, objects ...*BinObject) []byte {
	t.Helper()
	p := &PropBin{Version: 3}
	for _, d := range deps {
		p.Dependencies = append(p.Dependencies, []byte(d))
	}
	for _, o := range objects {
		p.Classes = append(p.Classes, o.ClassHash)
		p.Objects = append(p.Objects, encode(t, o))
	}
	return p.Bytes()
}

func parse(t *testing.T, data []byte) *PropBin {
	t.Helper()
	p, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseWritesBackTheSameBytes(t *testing.T) {
	data := bin(t, []string{"DATA/Characters/Annie/Annie.bin", "x"},
		&BinObject{1, 2, []Field{{3, text("hello")}}},
		&BinObject{4, 5, nil})
	p := parse(t, data)
	if !bytes.Equal(p.Bytes(), data) {
		t.Fatal("written bytes differ")
	}
	if len(p.Dependencies) != 2 || string(p.Dependencies[1]) != "x" || p.ObjectPath(1) != 4 || p.Classes[1] != 5 {
		t.Fatalf("parsed %+v", p)
	}
}

func TestParseRefusesBrokenFiles(t *testing.T) {
	good := bin(t, nil, &BinObject{1, 2, nil})
	version := append([]byte{}, good...)
	version[4] = 2
	for name, data := range map[string][]byte{
		"magic":     append([]byte("PTCH"), good[4:]...),
		"version":   version,
		"truncated": good[:len(good)-1],
		"trailing":  append(append([]byte{}, good...), 0),
	} {
		var propErr *PropError
		if _, err := Parse(data); !errors.As(err, &propErr) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestAppendDummyAddsItsCostAsAStringObject(t *testing.T) {
	p := parse(t, bin(t, nil, &BinObject{1, 2, nil}))
	before := len(p.Bytes())
	if err := p.AppendDummy(300, 50); err != nil {
		t.Fatal(err)
	}
	if grew := len(p.Bytes()) - before; grew != DummyEntryCost(300) {
		t.Fatalf("grew by %d, cost says %d", grew, DummyEntryCost(300))
	}
	after := parse(t, p.Bytes())
	dummy := decode(t, after.Classes[1], after.Objects[1])
	want := &BinObject{0x7F9A0001 + 50, 0x45CD899F, []Field{{0xECF1C6BC, text(strings.Repeat("a", 300))}}}
	if !reflect.DeepEqual(dummy, want) {
		t.Fatalf("dummy %+v", dummy)
	}
	if err := p.AppendDummy(10, 50); err == nil {
		t.Error("a second dummy at the same path was taken")
	}
	if err := p.AppendDummy(DummyStringMax+1, 51); err == nil {
		t.Error("a dummy over the string limit was taken")
	}
}
