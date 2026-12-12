package wadalign

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/hoangvu12/ame/internal/wadalign/propbin"
)

// padPropExact pads a PROP BIN to exactly target bytes with dummy objects
// whose paths start at dummyIndex (BINs loaded together take different
// ranges, so no two share an object).
func padPropExact(raw []byte, target, dummyIndex int) ([]byte, error) {
	if len(raw) == target {
		return raw, nil
	}
	if len(raw) > target {
		return nil, &fitError{fmt.Sprintf("PROP bin (%d B) exceeds slot usz (%d B)", len(raw), target)}
	}
	pb, err := propbin.Parse(raw)
	if err != nil {
		return nil, err
	}
	need := target - len(pb.Bytes())
	overhead := propbin.DummyEntryCost(0)
	if need < overhead {
		return nil, &fitError{fmt.Sprintf("PROP bin needs %d B pad (min dummy is %d B)", need, overhead)}
	}
	const maxStr = 65500
	k := (need + overhead + maxStr - 1) / (overhead + maxStr)
	rem := need - overhead*k
	for i := 0; i < k; i++ {
		n := min(maxStr, rem)
		rem -= n
		if err := pb.AppendDummy(n, dummyIndex+i); err != nil {
			return nil, err
		}
	}
	out := pb.Bytes()
	if len(out) != target {
		return nil, fmt.Errorf("padded PROP is %d B, expected %d B", len(out), target)
	}
	if _, err := propbin.Parse(out); err != nil {
		return nil, err
	}
	return out, nil
}

func splitProp(raw []byte, parts int) ([][]byte, error) {
	if parts == 1 {
		return [][]byte{raw}, nil
	}
	pb, err := propbin.Parse(raw)
	if err != nil {
		return nil, err
	}
	count := len(pb.Objects)
	if count < parts {
		return nil, fmt.Errorf("%d objects cannot make %d parts", count, parts)
	}
	total := 0
	sizes := make([]int, count)
	for i, o := range pb.Objects {
		sizes[i] = len(o) + 8
		total += sizes[i]
	}
	cuts, run, k := []int{0}, 0, 1
	for i, s := range sizes {
		if k < parts && float64(run) >= float64(total)*float64(k)/float64(parts) && i > cuts[len(cuts)-1] {
			cuts = append(cuts, i)
			k++
		}
		run += s
	}
	for len(cuts) < parts {
		cuts = append(cuts, max(cuts[len(cuts)-1]+1, count-(parts-len(cuts))))
	}
	cuts = append(cuts, count)
	var out [][]byte
	for n := 0; n+1 < len(cuts); n++ {
		a, b := cuts[n], cuts[n+1]
		part := &propbin.PropBin{Version: pb.Version, Classes: pb.Classes[a:b], Objects: pb.Objects[a:b]}
		if n == 0 {
			part.Dependencies = pb.Dependencies
		}
		out = append(out, part.Bytes())
	}
	merged, err := propbin.Parse(out[0])
	if err != nil {
		return nil, err
	}
	for _, extra := range out[1:] {
		p, err := propbin.Parse(extra)
		if err != nil {
			return nil, err
		}
		merged.Classes = append(merged.Classes, p.Classes...)
		merged.Objects = append(merged.Objects, p.Objects...)
	}
	if !bytes.Equal(merged.Bytes(), raw) {
		return nil, fmt.Errorf("split parts do not add back up to the BIN")
	}
	return out, nil
}

func propDependencies(data []byte) ([]string, error) {
	pb, err := propbin.Parse(data)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(pb.Dependencies))
	for i, d := range pb.Dependencies {
		out[i] = string(d)
	}
	return out, nil
}

func propObjectCount(data []byte) (int, error) {
	pb, err := propbin.Parse(data)
	if err != nil {
		return 0, err
	}
	return len(pb.Objects), nil
}

func replacePropStringValues(raw []byte, order []string, replacements map[string]string) ([]byte, error) {
	pb, err := propbin.Parse(raw)
	if err != nil {
		return nil, err
	}
	low := map[string]string{}
	var keys [][]byte
	for _, k := range order {
		if _, seen := low[strings.ToLower(k)]; !seen {
			keys = append(keys, []byte(strings.ToLower(k)))
		}
		low[strings.ToLower(k)] = replacements[k]
	}
	deps := make([][]byte, len(pb.Dependencies))
	for i, d := range pb.Dependencies {
		if to, ok := low[strings.ToLower(string(d))]; ok {
			deps[i] = []byte(to)
		} else {
			deps[i] = d
		}
	}
	pb.Dependencies = deps
	objects := make([][]byte, len(pb.Objects))
	copy(objects, pb.Objects)
	for i, blob := range objects {
		lowBlob := bytes.ToLower(blob)
		for _, k := range keys {
			if bytes.Contains(lowBlob, k) {
				patched, err := patchBlobStrings(blob, pb.Classes[i], low)
				if err != nil {
					return nil, err
				}
				objects[i] = patched
				break
			}
		}
	}
	pb.Objects = objects
	out := pb.Bytes()
	if _, err := propbin.Parse(out); err != nil {
		return nil, err
	}
	return out, nil
}

var fixedPropSize = map[byte]int{0: 0, 1: 1, 2: 1, 3: 1, 4: 2, 5: 2, 6: 4, 7: 4, 8: 8, 9: 8,
	10: 4, 11: 8, 12: 12, 13: 16, 14: 64, 15: 4, 17: 4, 18: 8, 0x84: 4, 0x87: 1}

func patchBlobStrings(blob []byte, class uint32, low map[string]string) ([]byte, error) {
	if len(blob) < 6 {
		return nil, &propbin.PropError{Msg: "truncated object"}
	}
	out := append([]byte{}, blob[:6]...)
	count := int(binary.LittleEndian.Uint16(blob[4:]))
	pos := 6
	for i := 0; i < count; i++ {
		if pos+5 > len(blob) {
			return nil, &propbin.PropError{Msg: "string walker ran past the object"}
		}
		name := binary.LittleEndian.Uint32(blob[pos:])
		tid := blob[pos+4]
		nameBytes := blob[pos : pos+4]
		pos += 5
		eff := tid
		if tid == 17 && class == 0xFF9D3409 && name == 0x8D39BDE6 {
			eff = 18
		}
		val, next, err := patchValue(blob, pos, eff, low)
		if err != nil {
			return nil, err
		}
		pos = next
		out = append(append(append(out, nameBytes...), tid), val...)
	}
	if pos != len(blob) {
		return nil, &propbin.PropError{Msg: fmt.Sprintf("string walker ended at %d, expected %d", pos, len(blob))}
	}
	return out, nil
}

func patchValue(blob []byte, pos int, tid byte, low map[string]string) ([]byte, int, error) {
	le := binary.LittleEndian
	short := func(n int) error {
		if pos+n > len(blob) {
			return &propbin.PropError{Msg: fmt.Sprintf("value of type %#x runs past the object at %d", tid, pos)}
		}
		return nil
	}
	if n, ok := fixedPropSize[tid]; ok {
		if err := short(n); err != nil {
			return nil, 0, err
		}
		return blob[pos : pos+n], pos + n, nil
	}
	switch tid {
	case 0x10:
		if err := short(2); err != nil {
			return nil, 0, err
		}
		n := int(le.Uint16(blob[pos:]))
		if err := short(2 + n); err != nil {
			return nil, 0, err
		}
		s := string(blob[pos+2 : pos+2+n])
		if to, ok := low[strings.ToLower(s)]; ok {
			return append(le.AppendUint16(nil, uint16(len(to))), to...), pos + 2 + n, nil
		}
		return blob[pos : pos+2+n], pos + 2 + n, nil
	case 0x80, 0x81:
		if err := short(9); err != nil {
			return nil, 0, err
		}
		elem := blob[pos]
		end := pos + 5 + int(le.Uint32(blob[pos+1:]))
		count := int(le.Uint32(blob[pos+5:]))
		cur := pos + 9
		body := le.AppendUint32(nil, uint32(count))
		for i := 0; i < count; i++ {
			v, next, err := patchValue(blob, cur, elem, low)
			if err != nil {
				return nil, 0, err
			}
			body, cur = append(body, v...), next
		}
		if cur != end {
			return nil, 0, &propbin.PropError{Msg: fmt.Sprintf("list walk mismatch %d != %d", cur, end)}
		}
		return append(le.AppendUint32([]byte{elem}, uint32(len(body))), body...), end, nil
	case 0x82, 0x83:
		if err := short(4); err != nil {
			return nil, 0, err
		}
		cls := le.Uint32(blob[pos:])
		if tid == 0x82 && cls == 0 {
			return blob[pos : pos+4], pos + 4, nil
		}
		if err := short(10); err != nil {
			return nil, 0, err
		}
		end := pos + 8 + int(le.Uint32(blob[pos+4:]))
		count := int(le.Uint16(blob[pos+8:]))
		cur := pos + 10
		body := le.AppendUint16(nil, uint16(count))
		for i := 0; i < count; i++ {
			if cur+5 > len(blob) {
				return nil, 0, &propbin.PropError{Msg: "struct walk ran past the object"}
			}
			nameBytes, ft := blob[cur:cur+4], blob[cur+4]
			v, next, err := patchValue(blob, cur+5, ft, low)
			if err != nil {
				return nil, 0, err
			}
			body = append(append(append(body, nameBytes...), ft), v...)
			cur = next
		}
		if cur != end {
			return nil, 0, &propbin.PropError{Msg: fmt.Sprintf("struct walk mismatch %d != %d", cur, end)}
		}
		out := le.AppendUint32(le.AppendUint32(nil, cls), uint32(len(body)))
		return append(out, body...), end, nil
	case 0x85:
		if err := short(2); err != nil {
			return nil, 0, err
		}
		elem, present := blob[pos], blob[pos+1]
		if present == 0 {
			return blob[pos : pos+2], pos + 2, nil
		}
		v, end, err := patchValue(blob, pos+2, elem, low)
		if err != nil {
			return nil, 0, err
		}
		return append([]byte{elem, present}, v...), end, nil
	case 0x86:
		if err := short(10); err != nil {
			return nil, 0, err
		}
		kt, vt := blob[pos], blob[pos+1]
		end := pos + 6 + int(le.Uint32(blob[pos+2:]))
		count := int(le.Uint32(blob[pos+6:]))
		cur := pos + 10
		body := le.AppendUint32(nil, uint32(count))
		for i := 0; i < count; i++ {
			k, next, err := patchValue(blob, cur, kt, low)
			if err != nil {
				return nil, 0, err
			}
			v, next2, err := patchValue(blob, next, vt, low)
			if err != nil {
				return nil, 0, err
			}
			body, cur = append(append(body, k...), v...), next2
		}
		if cur != end {
			return nil, 0, &propbin.PropError{Msg: fmt.Sprintf("map walk mismatch %d != %d", cur, end)}
		}
		return append(le.AppendUint32([]byte{kt, vt}, uint32(len(body))), body...), end, nil
	}
	return nil, 0, &propbin.PropError{Msg: fmt.Sprintf("unsupported PROP type %#x at %d", tid, pos)}
}
