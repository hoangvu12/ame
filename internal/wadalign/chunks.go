package wadalign

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/hoangvu12/ame/internal/wadalign/xxh3fit"
)

const maxLevel = 22

func prefixBudget(csz int) int {
	if csz <= 240 {
		return 0
	}
	nbBlocks := (csz - 1) / 1024
	tail := 0
	if xxh3fit.TailFits(csz, 1) {
		lo, hi := 1, csz
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if xxh3fit.TailFits(csz, mid) {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		tail = lo
	}
	block := 0
	if nbBlocks >= 1 {
		base := (nbBlocks - 1) * 1024
		s0 := (csz-base-80)/64 - 1
		if s0 > 14 {
			s0 = 14
		}
		s0 -= ((s0 % 2) + 2) % 2
		if s0 >= 0 {
			block = base + s0*64
		}
	}
	last32 := 0
	if (csz-1)%64 >= 31 {
		last32 = csz - 32
	}
	return max(tail, block, last32)
}

type fitError struct{ msg string }

func (e *fitError) Error() string { return e.msg }

func skinFrame(minLevel int) frameOpts {
	return frameOpts{minLevel: minLevel, maxLevel: maxLevel}
}

type frameOpts struct {
	minLevel, maxLevel int
	zeroFiller         bool
	sizeHint           int
}

func (o frameOpts) levels() []int {
	if !o.zeroFiller {
		var out []int
		for lv := o.minLevel; lv <= o.maxLevel; lv++ {
			out = append(out, lv)
		}
		return out
	}
	out := []int{o.minLevel}
	for _, lv := range []int{6, 9, 14, 19, 22} {
		if o.minLevel < lv && lv <= o.maxLevel {
			out = append(out, lv)
		}
	}
	return out
}

func (b *Builder) aligned(payload []byte, slot entry, key string, opts frameOpts) ([]byte, error) {
	csz := int(slot.CSZ)
	budget := prefixBudget(csz)
	var frame, cand []byte
	for _, lv := range opts.levels() {
		if err := b.check(); err != nil {
			return nil, err
		}
		var err error
		cand, err = makeFrame(payload, lv, opts.sizeHint)
		if err != nil {
			return nil, err
		}
		if len(cand)+8 <= budget {
			frame = cand
			break
		}
	}
	if frame == nil {
		return nil, &fitError{fmt.Sprintf("%s: compressed payload (%d B at lv%d) exceeds slot budget %d B (csz %d)", key, len(cand)+8, opts.maxLevel, budget, csz)}
	}
	prefix := binary.LittleEndian.AppendUint32(append([]byte{}, frame...), skipMagic)
	prefix = binary.LittleEndian.AppendUint32(prefix, uint32(csz-len(frame)-8))
	if xxh3fit.Choose(len(prefix), csz) == "" {
		return nil, &fitError{fmt.Sprintf("%s: no closed-form window for csz %d", key, csz)}
	}
	filler := make([]byte, csz-len(prefix))
	if !opts.zeroFiller {
		filler = detFiller(key, len(filler))
	}
	out, err := xxh3fit.Solve(prefix, filler, slot.Ck)
	if err != nil {
		return nil, err
	}
	if xx3(out) != slot.Ck {
		return nil, fmt.Errorf("%s: aligned digest mismatch", key)
	}
	if back, err := decompress(out); err != nil || !bytes.Equal(back, payload) {
		return nil, fmt.Errorf("%s: aligned chunk decompression mismatch", key)
	}
	return out, nil
}

// alignedBnk hosts a Wwise bank in the zstd slot of targetPath. Under another
// name than its own, the bank's ID (in BKHD and in each Play action) becomes
// the hash of the new file stem, as Wwise would have built it there.
func (b *Builder) alignedBnk(raw []byte, slot entry, targetPath, key string) ([]byte, error) {
	if slot.Type != entryZstd {
		return nil, &fitError{key + ": expected a zstd (type 3) slot"}
	}
	bnk, _, err := renamedBank(raw, targetPath, key)
	if err != nil {
		return nil, err
	}
	padded, err := padBnkExact(bnk, int(slot.USZ))
	if err != nil {
		return nil, &fitError{fmt.Sprintf("%s: %v", key, err)}
	}
	return b.aligned(padded, slot, key, skinFrame(3))
}

func renamedBank(raw []byte, targetPath, key string) ([]byte, int, error) {
	if len(raw) < 16 || string(raw[:4]) != "BKHD" {
		return nil, 0, &fitError{key + ": invalid Wwise .bnk header"}
	}
	bnk := append([]byte{}, raw...)
	bkhdEnd := 8 + int(binary.LittleEndian.Uint32(bnk[4:]))
	if bkhdEnd > len(bnk) {
		return nil, 0, &fitError{fmt.Sprintf("%s: truncated BKHD chunk (%d > %d)", key, bkhdEnd, len(bnk))}
	}
	if targetPath == "" {
		return bnk, bkhdEnd, nil
	}
	stem := filepath.Base(filepath.FromSlash(targetPath))
	stem = strings.TrimSuffix(stem, filepath.Ext(stem))
	newID, oldID := wwiseHash(stem), binary.LittleEndian.Uint32(bnk[12:])
	if newID != oldID {
		binary.LittleEndian.PutUint32(bnk[12:], newID)
		if _, err := retargetPlayActions(bnk, bkhdEnd, oldID, newID); err != nil {
			return nil, 0, &fitError{fmt.Sprintf("%s: %v", key, err)}
		}
	}
	return bnk, bkhdEnd, nil
}

func (b *Builder) alignedRaw(data []byte, slot entry, key string) ([]byte, error) {
	size := int(slot.CSZ)
	if slot.Type != entryRaw || int(slot.USZ) != size {
		return nil, &fitError{key + ": not an uncompressed slot"}
	}
	if len(data)+2048 > size {
		return nil, &fitError{fmt.Sprintf("%s: %d B leave no room in an uncompressed slot of %d B", key, len(data), size)}
	}
	out, err := xxh3fit.Solve(data, make([]byte, size-len(data)), slot.Ck)
	if err != nil {
		return nil, &fitError{fmt.Sprintf("%s: %v", key, err)}
	}
	if xx3(out) != slot.Ck || !bytes.Equal(out[:len(data)], data) {
		return nil, fmt.Errorf("%s: uncompressed slot alignment mismatch", key)
	}
	return out, nil
}

func (b *Builder) alignedRawBnk(raw []byte, slot entry, targetPath, key string) ([]byte, error) {
	size := int(slot.CSZ)
	if slot.Type != entryRaw || int(slot.USZ) != size {
		return nil, &fitError{key + ": not an uncompressed slot"}
	}
	bnk, bkhdEnd, err := renamedBank(raw, targetPath, key)
	if err != nil {
		return nil, err
	}
	need := size - len(bnk)
	block := (bkhdEnd + 1023) / 1024
	if need < 0 || (block+1)*1024 > bkhdEnd+need || block >= (size-1)/1024 {
		return nil, &fitError{fmt.Sprintf("%s: %d B leave no room in an uncompressed slot of %d B", key, len(bnk), size)}
	}
	padded, err := padBnkExact(bnk, size)
	if err != nil {
		return nil, &fitError{fmt.Sprintf("%s: %v", key, err)}
	}
	out, err := xxh3fit.SolveAtBlock(padded, slot.Ck, block)
	if err != nil {
		return nil, &fitError{fmt.Sprintf("%s: %v", key, err)}
	}
	at := block * 1024
	if xx3(out) != slot.Ck || !bytes.Equal(out[:at], padded[:at]) || !bytes.Equal(out[at+128:], padded[at+128:]) {
		return nil, fmt.Errorf("%s: uncompressed bank alignment mismatch", key)
	}
	return out, nil
}
