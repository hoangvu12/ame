package wadalign

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
)

var sknMagic = []byte{0x33, 0x22, 0x11, 0x00}

// padBnkExact grows a Wwise bank's BKHD chunk with zeros up to target bytes:
// Wwise skips extra bytes inside BKHD but rejects unknown trailing chunks.
func padBnkExact(raw []byte, target int) ([]byte, error) {
	need := target - len(raw)
	if need == 0 {
		return raw, nil
	}
	if need < 0 {
		return nil, fmt.Errorf("BNK (%d B) exceeds slot usz (%d B)", len(raw), target)
	}
	if len(raw) < 8 || string(raw[:4]) != "BKHD" {
		return nil, fmt.Errorf("invalid Wwise .bnk header (expected BKHD)")
	}
	size := binary.LittleEndian.Uint32(raw[4:])
	end := 8 + int(size)
	if end > len(raw) {
		return nil, fmt.Errorf("truncated BKHD chunk (%d > %d)", end, len(raw))
	}
	out := make([]byte, 0, target)
	out = append(out, "BKHD"...)
	out = binary.LittleEndian.AppendUint32(out, size+uint32(need))
	out = append(out, raw[8:end]...)
	out = append(out, make([]byte, need)...)
	return append(out, raw[end:]...), nil
}

func trimSknToFit(skn []byte, target int) ([]byte, error) {
	if len(skn) <= target {
		return append(append([]byte{}, skn...), make([]byte, target-len(skn))...), nil
	}
	le := binary.LittleEndian
	if len(skn) < 12 {
		return nil, fmt.Errorf("truncated SKN")
	}
	magic, major, minor := le.Uint32(skn), le.Uint16(skn[4:]), le.Uint16(skn[6:])
	if magic != 0x00112233 || major < 4 {
		return nil, fmt.Errorf("unsupported SKN version %d.%d (%#x)", major, minor, magic)
	}
	nsub := int(le.Uint32(skn[8:]))
	type submesh struct {
		name           []byte
		sv, nv, si, ni uint32
	}
	subs := make([]submesh, nsub)
	pos := 12
	if pos+nsub*80+60 > len(skn) {
		return nil, fmt.Errorf("SKN buffer layout mismatch")
	}
	for i := range subs {
		b := skn[pos+64:]
		subs[i] = submesh{skn[pos : pos+64], le.Uint32(b), le.Uint32(b[4:]), le.Uint32(b[8:]), le.Uint32(b[12:])}
		pos += 80
	}
	flags, nidx, nvert, vtxSize, vtxType := le.Uint32(skn[pos:]), le.Uint32(skn[pos+4:]), le.Uint32(skn[pos+8:]), le.Uint32(skn[pos+12:]), le.Uint32(skn[pos+16:])
	bbox := skn[pos+20 : pos+60]
	dataOff := pos + 60
	idxBytes := int(nidx) * 2
	vtxBytes := int(nvert) * int(vtxSize)
	if dataOff+idxBytes+vtxBytes > len(skn) {
		return nil, fmt.Errorf("SKN buffer layout mismatch")
	}
	tail := skn[dataOff+idxBytes+vtxBytes:]
	last := -1
	for i := nsub - 1; i >= 0; i-- {
		if subs[i].nv > 0 {
			last = i
			break
		}
	}
	if last < 0 {
		return nil, fmt.Errorf("SKN has no geometry submesh to trim")
	}
	g := subs[last]
	if g.sv+g.nv != nvert || g.si+g.ni != nidx {
		return nil, fmt.Errorf("last geometry submesh %d is not at buffer end", last)
	}
	subs[last].sv, subs[last].nv, subs[last].si, subs[last].ni = 0, 0, 0, 0
	newIdx, newVert := g.si, g.sv
	out := make([]byte, 0, target)
	out = le.AppendUint32(out, magic)
	out = le.AppendUint16(out, major)
	out = le.AppendUint16(out, minor)
	out = le.AppendUint32(out, uint32(nsub))
	for _, s := range subs {
		out = append(out, s.name...)
		for _, v := range []uint32{s.sv, s.nv, s.si, s.ni} {
			out = le.AppendUint32(out, v)
		}
	}
	for _, v := range []uint32{flags, newIdx, newVert, vtxSize, vtxType} {
		out = le.AppendUint32(out, v)
	}
	out = append(out, bbox...)
	out = append(out, skn[dataOff:dataOff+int(newIdx)*2]...)
	out = append(out, skn[dataOff+idxBytes:dataOff+idxBytes+int(newVert)*int(vtxSize)]...)
	out = append(out, tail...)
	if len(out) > target {
		return nil, fmt.Errorf("SKN still %d B after trimming submesh %d (target %d B)", len(out), last, target)
	}
	return append(out, make([]byte, target-len(out))...), nil
}

func wwiseHash(name string) uint32 {
	h := uint32(2166136261)
	for _, b := range []byte(strings.ToLower(name)) {
		h = h*16777619 ^ uint32(b)
	}
	return h
}

// retargetPlayActions points the bank's Play actions naming oldID at newID
// and returns how many changed. Each Play action's body ends with [fade curve
// u8][bank id u32][u32 0]. start is where the sections after BKHD begin.
func retargetPlayActions(bnk []byte, start int, oldID, newID uint32) (int, error) {
	le := binary.LittleEndian
	old := le.AppendUint32(nil, oldID)
	renamed := 0
	q := start
	for q+8 <= len(bnk) {
		size := int(le.Uint32(bnk[q+4:]))
		if string(bnk[q:q+4]) == "HIRC" {
			end := q + 8 + size
			p := q + 12
			count := int(le.Uint32(bnk[q+8:]))
			for i := 0; i < count; i++ {
				if p+5 > len(bnk) {
					return renamed, fmt.Errorf("HIRC objects run past the bank")
				}
				objType, bodySize := bnk[p], int(le.Uint32(bnk[p+1:]))
				body := p + 5
				if body+bodySize > len(bnk) {
					return renamed, fmt.Errorf("HIRC objects run past the bank")
				}
				if objType == 3 && bodySize >= 14 && bnk[body+4] == 3 && bnk[body+5] == 4 &&
					bytes.Equal(bnk[body+bodySize-8:body+bodySize-4], old) {
					le.PutUint32(bnk[body+bodySize-8:], newID)
					renamed++
				}
				p = body + bodySize
			}
			if p != end {
				return renamed, fmt.Errorf("HIRC objects end at %d, chunk at %d", p, end)
			}
		}
		q += 8 + size
	}
	if q != len(bnk) {
		return renamed, fmt.Errorf("bank sections end at %d, file at %d", q, len(bnk))
	}
	return renamed, nil
}
