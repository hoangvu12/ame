package wadalign

import (
	"crypto/sha1"
	"encoding/binary"
	"regexp"
	"sort"
	"sync"

	"github.com/hoangvu12/ame/internal/wadalign/zstd"
)

const maxScannedBin = 16 * 1024 * 1024

var (
	pathLikeRe      = regexp.MustCompile(`[A-Za-z0-9_/.\- ]{4,512}\.[A-Za-z0-9]{2,8}`)
	pathLikeWholeRe = regexp.MustCompile(`^[A-Za-z0-9_/.\- ]{1,512}\.[A-Za-z0-9]{2,8}$`)
)

type pathString struct {
	at   int
	text string
}

func pathStrings(raw []byte, check func() error) ([]pathString, error) {
	var out []pathString
	for n, m := range pathLikeRe.FindAllIndex(raw, -1) {
		if n%32 == 31 {
			if err := check(); err != nil {
				return nil, err
			}
		}
		end := m[1] - 4
		if m[0]+64 < end {
			end = m[0] + 64
		}
		for start := m[0]; start < end; start++ {
			if start < 2 {
				continue
			}
			n := int(binary.LittleEndian.Uint16(raw[start-2:]))
			if n >= 4 && start+n <= m[1] && pathLikeWholeRe.Match(raw[start:start+n]) {
				out = append(out, pathString{start, string(raw[start : start+n])})
				break
			}
		}
	}
	return out, nil
}

type namedPaths struct {
	order []uint64
	names map[uint64]string
}

func (n *namedPaths) set(h uint64, s string) {
	if n.names == nil {
		n.names = map[uint64]string{}
	}
	if _, ok := n.names[h]; !ok {
		n.order = append(n.order, h)
	}
	n.names[h] = s
}

func propStrings(raw []byte, check func() error) (namedPaths, error) {
	var out namedPaths
	found, err := pathStrings(raw, check)
	if err != nil {
		return out, err
	}
	for _, p := range found {
		out.set(pathHash(p.text), p.text)
	}
	return out, nil
}

var fixedValueSize = map[byte]int{1: 1, 2: 1, 3: 1, 4: 2, 5: 2, 6: 4, 7: 4, 8: 8, 9: 8, 10: 4, 11: 8, 12: 12, 13: 16,
	14: 64, 15: 4, 18: 8, 132: 4, 135: 1}

type hashAt struct {
	at   int
	hash uint64
}

func hashOffsets(raw []byte, wanted map[uint64]bool) []hashAt {
	if len(wanted) == 0 || len(raw) < 9 {
		return nil
	}
	le := binary.LittleEndian
	starts := map[int]bool{}
	for m := 0; m < len(raw)-8; m++ {
		if raw[m] != 0x12 {
			continue
		}
		starts[m+1] = true
		if m == 0 {
			continue
		}
		if raw[m-1]&0xFE == 0x80 && m+9 <= len(raw) {
			count := int(le.Uint32(raw[m+5:]))
			if count > 0 && m+9+8*count <= len(raw) {
				for k := 0; k < count; k++ {
					starts[m+9+8*k] = true
				}
			}
		}
		if raw[m-1] == 0x85 && raw[m+1] == 1 {
			starts[m+2] = true
		}
	}
	for m := 0; m < len(raw)-12; m++ {
		if raw[m] != 0x86 {
			continue
		}
		kk, vk := raw[m+1], raw[m+2]
		if kk != 0x12 && vk != 0x12 {
			continue
		}
		ks, okK := fixedValueSize[kk]
		vs, okV := fixedValueSize[vk]
		if !okK || !okV || m+11 > len(raw) {
			continue
		}
		size, count := int(le.Uint32(raw[m+3:])), int(le.Uint32(raw[m+7:]))
		if count == 0 || size != 4+count*(ks+vs) || m+11+count*(ks+vs) > len(raw) {
			continue
		}
		first := m + 11
		if kk != 0x12 {
			first += ks
		}
		for k := 0; k < count; k++ {
			starts[first+(ks+vs)*k] = true
			if kk == 0x12 && vk == 0x12 {
				starts[first+8+(ks+vs)*k] = true
			}
		}
	}
	pos := make([]int, 0, len(starts))
	for p := range starts {
		if p+8 <= len(raw) {
			pos = append(pos, p)
		}
	}
	sort.Ints(pos)
	var out []hashAt
	for _, p := range pos {
		if v := le.Uint64(raw[p:]); wanted[v] {
			out = append(out, hashAt{p, v})
		}
	}
	return out
}

func startsWith(chunk []byte, n int) []byte {
	return zstd.DecompressPrefix(chunk, n)
}

type binRef struct {
	bin  uint64
	text string
}

var binIndexCache = struct {
	sync.Mutex
	m map[string]map[uint64][]binRef
}{m: map[string]map[uint64][]binRef{}}

func forEachGameBin(wadPath string, t *toc, check func() error, fn func(ph uint64, data []byte) bool) error {
	f, err := openUnpatchedGameFile(wadPath)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, e := range t.entries {
		if e.Type != entryZstd || e.USZ > maxScannedBin {
			continue
		}
		chunk := make([]byte, e.CSZ)
		if _, err := f.ReadAt(chunk, int64(e.Off)); err != nil {
			return err
		}
		if len(chunk) < 4 || string(startsWith(chunk, 4)) != "PROP" {
			continue
		}
		if err := check(); err != nil {
			return err
		}
		data, err := decompress(chunk)
		if err != nil {
			continue
		}
		if !fn(e.Hash, data) {
			return nil
		}
	}
	return nil
}

func binIndex(wadPath string, t *toc, check func() error) (map[uint64][]binRef, error) {
	head, raw, err := readHeadAndTOC(wadPath)
	if err != nil {
		return nil, err
	}
	stamp := sha1.Sum(append(head, raw...))
	key := wadKey(wadPath) + "|" + string(stamp[:])
	binIndexCache.Lock()
	hit, ok := binIndexCache.m[key]
	binIndexCache.Unlock()
	if ok {
		return hit, nil
	}
	index := map[uint64][]binRef{}
	var scanErr error
	err = forEachGameBin(wadPath, t, check, func(ph uint64, data []byte) bool {
		named, err := propStrings(data, check)
		if err != nil {
			scanErr = err
			return false
		}
		for _, h := range named.order {
			index[h] = append(index[h], binRef{ph, named.names[h]})
		}
		return true
	})
	if err == nil {
		err = scanErr
	}
	if err != nil {
		return nil, err
	}
	binIndexCache.Lock()
	binIndexCache.m[key] = index
	binIndexCache.Unlock()
	return index, nil
}

func binHashRefs(wadPath string, t *toc, hashes map[uint64]bool, check func() error) (map[uint64]bool, error) {
	found := map[uint64]bool{}
	err := forEachGameBin(wadPath, t, check, func(_ uint64, data []byte) bool {
		for _, h := range hashOffsets(data, hashes) {
			found[h.hash] = true
		}
		return len(found) < len(hashes)
	})
	return found, err
}

func reach(roots []uint64, read func(uint64) ([]byte, error), known map[uint64]bool, follow map[uint64]uint64, check func() error) (map[uint64]bool, map[uint64]string, error) {
	seen := map[uint64]bool{}
	names := map[uint64]string{}
	todo := append([]uint64{}, roots...)
	for len(todo) > 0 {
		ph := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if to, ok := follow[ph]; ok {
			ph = to
		}
		if seen[ph] {
			continue
		}
		seen[ph] = true
		data, err := read(ph)
		if err != nil {
			return nil, nil, err
		}
		if data == nil {
			continue
		}
		if err := check(); err != nil {
			return nil, nil, err
		}
		var texts []string
		if links, err := propDependencies(data); err == nil {
			texts = links
		}
		found, err := pathStrings(data, check)
		if err != nil {
			return nil, nil, err
		}
		for _, p := range found {
			texts = append(texts, p.text)
		}
		for _, text := range texts {
			h := pathHash(text)
			if _, ok := names[h]; !ok {
				names[h] = text
			}
			todo = append(todo, h)
		}
		for _, h := range hashOffsets(data, known) {
			todo = append(todo, h.hash)
		}
	}
	return seen, names, nil
}
