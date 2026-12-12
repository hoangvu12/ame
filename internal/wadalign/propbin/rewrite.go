package propbin

import (
	"encoding/binary"
	"errors"
	"sort"
)

var errMismatch = errors.New("object does not read with 4-byte hashes")

type rewriter struct {
	buf     []byte
	out     []byte
	texts   map[string][]byte
	files   map[uint64]uint64
	targets []int
}

// RewritePaths returns blob (an object) with each string value whose
// ASCII-lowercased text is a key of texts replaced by its value there, and
// each file value that is a key of files by its value there, every size
// around them fixed. Hashes are read as 4 bytes: it returns nil when the
// object does not read that way (DecodeObject reads it then).
//
// targets, when not nil, are the sorted offsets in blob of the values to
// replace: a list, map or struct holding none of them is copied unread.
func RewritePaths(blob []byte, texts map[string][]byte, files map[uint64]uint64, targets []int) []byte {
	if len(blob) < 6 {
		return nil
	}
	r := &rewriter{buf: blob, out: append([]byte{}, blob[:6]...), texts: texts, files: files, targets: targets}
	pos := 6
	for range int(binary.LittleEndian.Uint16(blob[4:])) {
		if pos+5 > len(blob) {
			return nil
		}
		r.out = append(r.out, blob[pos:pos+5]...)
		var err error
		if pos, err = r.value(pos+5, Kind(blob[pos+4])); err != nil {
			return nil
		}
	}
	if pos != len(blob) {
		return nil
	}
	return r.out
}

func (r *rewriter) untouched(start, end int) bool {
	if r.targets == nil {
		return false
	}
	i := sort.SearchInts(r.targets, start)
	return i == len(r.targets) || r.targets[i] >= end
}

func (r *rewriter) value(off int, kind Kind) (int, error) {
	buf := r.buf
	if size, ok := fixedSize(kind); ok {
		if off+size > len(buf) {
			return 0, errMismatch
		}
		if kind == KindFile {
			if v, ok := r.files[binary.LittleEndian.Uint64(buf[off:])]; ok {
				r.out = binary.LittleEndian.AppendUint64(r.out, v)
				return off + size, nil
			}
		}
		r.out = append(r.out, buf[off:off+size]...)
		return off + size, nil
	}
	switch {
	case kind == KindHash:
		if off+4 > len(buf) {
			return 0, errMismatch
		}
		r.out = append(r.out, buf[off:off+4]...)
		return off + 4, nil
	case kind == KindString:
		if off+2 > len(buf) {
			return 0, errMismatch
		}
		end := off + 2 + int(binary.LittleEndian.Uint16(buf[off:]))
		if end > len(buf) {
			return 0, errMismatch
		}
		if len(r.texts) > 0 {
			if v, ok := r.texts[string(asciiLower(buf[off+2:end]))]; ok {
				if len(v) > 0xFFFF {
					return 0, errMismatch
				}
				r.out = binary.LittleEndian.AppendUint16(r.out, uint16(len(v)))
				r.out = append(r.out, v...)
				return end, nil
			}
		}
		r.out = append(r.out, buf[off:end]...)
		return end, nil
	case kind.IsList():
		if off+9 > len(buf) {
			return 0, errMismatch
		}
		item := Kind(buf[off])
		end := off + 5 + int(binary.LittleEndian.Uint32(buf[off+1:]))
		count := int(binary.LittleEndian.Uint32(buf[off+5:]))
		return r.sized(off, end, 9, 1, 5, func(pos int) (int, error) {
			var err error
			for range count {
				if pos, err = r.value(pos, item); err != nil {
					return 0, err
				}
			}
			return pos, nil
		})
	case kind.IsStruct():
		if off+4 > len(buf) {
			return 0, errMismatch
		}
		if binary.LittleEndian.Uint32(buf[off:]) == 0 {
			r.out = append(r.out, buf[off:off+4]...)
			return off + 4, nil
		}
		if off+10 > len(buf) {
			return 0, errMismatch
		}
		end := off + 8 + int(binary.LittleEndian.Uint32(buf[off+4:]))
		count := int(binary.LittleEndian.Uint16(buf[off+8:]))
		return r.sized(off, end, 10, 4, 8, func(pos int) (int, error) {
			var err error
			for range count {
				if pos+5 > len(buf) {
					return 0, errMismatch
				}
				r.out = append(r.out, buf[pos:pos+5]...)
				if pos, err = r.value(pos+5, Kind(buf[pos+4])); err != nil {
					return 0, err
				}
			}
			return pos, nil
		})
	case kind == KindOption:
		if off+2 > len(buf) {
			return 0, errMismatch
		}
		item, count := Kind(buf[off]), int(buf[off+1])
		r.out = append(r.out, buf[off:off+2]...)
		pos := off + 2
		var err error
		for range count {
			if pos, err = r.value(pos, item); err != nil {
				return 0, err
			}
		}
		return pos, nil
	case kind == KindMap:
		if off+10 > len(buf) {
			return 0, errMismatch
		}
		keyKind, valueKind := Kind(buf[off]), Kind(buf[off+1])
		end := off + 6 + int(binary.LittleEndian.Uint32(buf[off+2:]))
		count := int(binary.LittleEndian.Uint32(buf[off+6:]))
		return r.sized(off, end, 10, 2, 6, func(pos int) (int, error) {
			var err error
			for range count {
				if pos, err = r.value(pos, keyKind); err != nil {
					return 0, err
				}
				if pos, err = r.value(pos, valueKind); err != nil {
					return 0, err
				}
			}
			return pos, nil
		})
	}
	return 0, errMismatch
}

func (r *rewriter) sized(off, end, headerLen, sizeAt, sizeEnd int, body func(int) (int, error)) (int, error) {
	if r.untouched(off, end) {
		if end > len(r.buf) {
			return 0, errMismatch
		}
		r.out = append(r.out, r.buf[off:end]...)
		return end, nil
	}
	start := len(r.out)
	r.out = append(r.out, r.buf[off:off+headerLen]...)
	pos, err := body(off + headerLen)
	if err != nil {
		return 0, err
	}
	if pos != end {
		return 0, errMismatch
	}
	binary.LittleEndian.PutUint32(r.out[start+sizeAt:], uint32(len(r.out)-start-sizeEnd))
	return end, nil
}

func asciiLower(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		out[i] = c
	}
	return out
}
