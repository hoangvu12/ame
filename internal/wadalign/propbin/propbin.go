// Package propbin reads and writes League of Legends PROP (property bin) v3
// files, ported from Rose's WadAlign (github.com/Alban1911/Rose, MIT).
//
// A PropBin keeps each object as opaque bytes, and AppendDummy pads a file
// with synthetic objects. DecodeObject and EncodeObject give an object's typed
// tree when an edit needs it; RewritePaths repoints its paths without one.
package propbin

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

const (
	propVersion = 3

	stringType = 16

	dummyClassHash = 0x45CD899F
	dummyFieldHash = 0xECF1C6BC
	dummyPathBase  = 0x7F9A0001
	dummyByte      = 'a'

	// DummyStringMax is the longest string a synthetic pad object holds.
	DummyStringMax = 65_500
)

var propMagic = []byte("PROP")

// PropError reports a property bin that cannot be parsed or rebuilt safely.
type PropError struct{ Msg string }

func (e *PropError) Error() string { return e.Msg }

func propErr(format string, args ...any) error {
	return &PropError{fmt.Sprintf(format, args...)}
}

// PropBin is a parsed PROP v3 file. Each object is its path hash, a u16
// property count and the raw property bytes; Classes[i] is the class of
// Objects[i].
type PropBin struct {
	Version      uint32
	Dependencies [][]byte
	Classes      []uint32
	Objects      [][]byte
}

// Parse reads a PROP v3 file. The result's dependencies and objects point
// into data, which must not change while it is in use.
func Parse(data []byte) (*PropBin, error) {
	if len(data) < 12 || !bytes.Equal(data[:4], propMagic) {
		return nil, propErr("not a PROP file")
	}
	version := binary.LittleEndian.Uint32(data[4:])
	depCount := int(binary.LittleEndian.Uint32(data[8:]))
	if version != propVersion {
		return nil, propErr("unsupported PROP version %d", version)
	}
	pos := 12
	var deps [][]byte
	for range depCount {
		if pos+2 > len(data) {
			return nil, propErr("truncated dependency length")
		}
		n := int(binary.LittleEndian.Uint16(data[pos:]))
		pos += 2
		if pos+n > len(data) {
			return nil, propErr("truncated dependency string")
		}
		deps = append(deps, data[pos:pos+n:pos+n])
		pos += n
	}
	if pos+4 > len(data) {
		return nil, propErr("truncated object count")
	}
	objectCount := int(binary.LittleEndian.Uint32(data[pos:]))
	pos += 4
	if objectCount > 100_000 {
		return nil, propErr("implausible object count %d", objectCount)
	}
	if pos+4*objectCount > len(data) {
		return nil, propErr("truncated class hash table")
	}
	classes := make([]uint32, objectCount)
	for i := range classes {
		classes[i] = binary.LittleEndian.Uint32(data[pos+4*i:])
	}
	pos += 4 * objectCount
	objects := make([][]byte, objectCount)
	for i := range objects {
		if pos+4 > len(data) {
			return nil, propErr("truncated object %d size", i)
		}
		size := int(binary.LittleEndian.Uint32(data[pos:]))
		pos += 4
		if size < 6 || pos+size > len(data) {
			return nil, propErr("object %d size %d does not fit", i, size)
		}
		blob := data[pos : pos+size : pos+size]
		if binary.LittleEndian.Uint16(blob[4:]) > 10_000 {
			return nil, propErr("object %d has implausible prop count", i)
		}
		objects[i] = blob
		pos += size
	}
	if pos != len(data) {
		return nil, propErr("%d trailing bytes after last object", len(data)-pos)
	}
	return &PropBin{version, deps, classes, objects}, nil
}

// Bytes encodes the file. It panics when Classes and Objects differ in length.
func (p *PropBin) Bytes() []byte {
	if len(p.Classes) != len(p.Objects) {
		panic("propbin: class/object count mismatch")
	}
	size := 16 + 4*len(p.Classes)
	for _, dep := range p.Dependencies {
		size += 2 + len(dep)
	}
	for _, blob := range p.Objects {
		size += 4 + len(blob)
	}
	out := make([]byte, 0, size)
	out = append(out, propMagic...)
	out = binary.LittleEndian.AppendUint32(out, p.Version)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(p.Dependencies)))
	for _, dep := range p.Dependencies {
		out = binary.LittleEndian.AppendUint16(out, uint16(len(dep)))
		out = append(out, dep...)
	}
	out = binary.LittleEndian.AppendUint32(out, uint32(len(p.Classes)))
	for _, c := range p.Classes {
		out = binary.LittleEndian.AppendUint32(out, c)
	}
	for _, blob := range p.Objects {
		out = binary.LittleEndian.AppendUint32(out, uint32(len(blob)))
		out = append(out, blob...)
	}
	return out
}

// ObjectPath returns the path hash of object i.
func (p *PropBin) ObjectPath(i int) uint32 { return binary.LittleEndian.Uint32(p.Objects[i]) }

// AppendDummy appends a synthetic pad object of DummyEntryCost(stringLen)
// bytes: class 0x45CD899F, path 0x7F9A0001+pathIndex, holding one string of
// stringLen 'a's.
func (p *PropBin) AppendDummy(stringLen, pathIndex int) error {
	if stringLen < 0 || stringLen > DummyStringMax {
		return propErr("dummy string length %d out of range", stringLen)
	}
	pathHash := uint32(dummyPathBase + pathIndex)
	for i := range p.Objects {
		if p.ObjectPath(i) == pathHash {
			return propErr("dummy path hash 0x%08x already exists", pathHash)
		}
	}
	blob := make([]byte, 0, 13+stringLen)
	blob = binary.LittleEndian.AppendUint32(blob, pathHash)
	blob = binary.LittleEndian.AppendUint16(blob, 1)
	blob = binary.LittleEndian.AppendUint32(blob, dummyFieldHash)
	blob = append(blob, stringType)
	blob = binary.LittleEndian.AppendUint16(blob, uint16(stringLen))
	blob = append(blob, bytes.Repeat([]byte{dummyByte}, stringLen)...)
	p.Objects = append(p.Objects, blob)
	p.Classes = append(p.Classes, dummyClassHash)
	return nil
}

// DummyEntryCost is the number of bytes AppendDummy adds, class hash included.
func DummyEntryCost(stringLen int) int { return 4 + 4 + 4 + 2 + 5 + 2 + stringLen }
