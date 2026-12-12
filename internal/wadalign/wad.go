// Package wadalign applies skin packages to League by rewriting entries of
// the game's own WAD archives in place, each entry keeping its size and
// checksum, and puts the original bytes back after the game. It is a port of
// WadAlign from Rose (https://github.com/Alban1911/Rose, MIT).
package wadalign

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/cespare/xxhash/v2"
	"github.com/zeebo/xxh3"

	"github.com/hoangvu12/ame/internal/wadalign/zstd"
)

const (
	headerSize = 272
	entrySize  = 32
	skipMagic  = 0x184D2A50
)

const (
	entryRaw   = 0
	entryZstd  = 3
	entryZstdN = 4
)

type entry struct {
	Index int
	Off   uint32
	CSZ   uint32
	USZ   uint32
	Type  uint8
	Dup   uint8
	Ck    uint64
	Hash  uint64
}

type toc struct {
	entries []entry
	byHash  map[uint64]int
}

func (t *toc) get(ph uint64) (entry, bool) {
	i, ok := t.byHash[ph]
	if !ok {
		return entry{}, false
	}
	return t.entries[i], true
}

func parseTOC(raw []byte, count int) *toc {
	t := &toc{byHash: make(map[uint64]int, count)}
	for i := 0; i < count; i++ {
		b := raw[i*entrySize:]
		e := entry{
			Index: i,
			Hash:  binary.LittleEndian.Uint64(b),
			Off:   binary.LittleEndian.Uint32(b[8:]),
			CSZ:   binary.LittleEndian.Uint32(b[12:]),
			USZ:   binary.LittleEndian.Uint32(b[16:]),
			Type:  b[20] & 0xF,
			Dup:   b[21],
			Ck:    binary.LittleEndian.Uint64(b[24:]),
		}
		if at, seen := t.byHash[e.Hash]; seen {
			t.entries[at] = e
			continue
		}
		t.byHash[e.Hash] = len(t.entries)
		t.entries = append(t.entries, e)
	}
	return t
}

func tocOfData(data []byte) (*toc, error) {
	if len(data) < headerSize || string(data[:2]) != "RW" {
		return nil, errors.New("not a RW archive")
	}
	n := int(binary.LittleEndian.Uint32(data[268:]))
	if headerSize+n*entrySize > len(data) {
		return nil, errors.New("truncated table of contents")
	}
	return parseTOC(data[headerSize:headerSize+n*entrySize], n), nil
}

func headAndTOCOf(r io.ReaderAt, name string) ([]byte, []byte, error) {
	head := make([]byte, headerSize)
	if _, err := r.ReadAt(head, 0); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", name, err)
	}
	if string(head[:2]) != "RW" {
		return nil, nil, fmt.Errorf("%s: not a RW archive", name)
	}
	raw := make([]byte, int(binary.LittleEndian.Uint32(head[268:]))*entrySize)
	if _, err := r.ReadAt(raw, headerSize); err != nil {
		return nil, nil, fmt.Errorf("%s: truncated table of contents", name)
	}
	return head, raw, nil
}

func readHeadAndTOC(path string) ([]byte, []byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	return headAndTOCOf(f, filepath.Base(path))
}

func tocID(path string) (string, error) {
	head, raw, err := readHeadAndTOC(path)
	if err != nil {
		return "", err
	}
	return sha256Hex(append(head, raw...)), nil
}

var tocCache = struct {
	sync.Mutex
	m map[string]cachedTOC
}{m: map[string]cachedTOC{}}

type cachedTOC struct {
	stamp [sha1.Size]byte
	toc   *toc
}

func readTOC(path string) (*toc, error) {
	head, raw, err := readHeadAndTOC(path)
	if err != nil {
		return nil, err
	}
	stamp := sha1.Sum(append(head, raw...))
	key := wadKey(path)
	tocCache.Lock()
	hit, ok := tocCache.m[key]
	tocCache.Unlock()
	if ok && hit.stamp == stamp {
		return hit.toc, nil
	}
	t := parseTOC(raw, int(binary.LittleEndian.Uint32(head[268:])))
	tocCache.Lock()
	tocCache.m[key] = cachedTOC{stamp, t}
	tocCache.Unlock()
	return t, nil
}

func wadKey(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return strings.ToLower(filepath.Clean(abs))
}

func pathHash(path string) uint64 {
	return xxhash.Sum64String(strings.ToLower(path))
}

func xx3(b []byte) uint64 {
	return xxh3.Hash(b)
}

const digestSeed = 0x526F7365

func contentDigest(data []byte) string {
	sum := xxh3.Hash128Seed(data, digestSeed).Bytes()
	return hex.EncodeToString(sum[:])
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func decompress(buf []byte) ([]byte, error) {
	return zstd.Decompress(buf)
}

func makeFrame(data []byte, level int, sizeHint int) ([]byte, error) {
	if sizeHint <= 0 {
		return zstd.Compress(data, level)
	}
	if sizeHint < 128*1024 {
		sizeHint = 128 * 1024
	}
	return zstd.CompressSized(data, level, uint64(sizeHint))
}

func zstdFrameEnd(chunk []byte) (int, bool) {
	n := len(chunk)
	if n < 6 || string(chunk[:4]) != "\x28\xb5\x2f\xfd" {
		return 0, false
	}
	descriptor := chunk[4]
	if descriptor&0x08 != 0 {
		return 0, false
	}
	singleSegment := descriptor&0x20 != 0
	at := 5 + [4]int{0, 1, 2, 4}[descriptor&3]
	if !singleSegment {
		at++
	}
	fcs := [4]int{0, 2, 4, 8}[descriptor>>6]
	if fcs == 0 && singleSegment {
		fcs = 1
	}
	at += fcs
	for {
		if at+3 > n {
			return 0, false
		}
		header := int(chunk[at]) | int(chunk[at+1])<<8 | int(chunk[at+2])<<16
		kind := header >> 1 & 3
		if kind == 3 {
			return 0, false
		}
		if kind == 1 {
			at += 4
		} else {
			at += 3 + header>>3
		}
		if header&1 != 0 {
			break
		}
	}
	if descriptor&0x04 != 0 {
		at += 4
	}
	return at, at <= n
}

// holdsPatch reports whether a stored chunk is one a patch wrote: a zstd frame
// followed by the skippable frame carrying the alignment. The game's own
// chunks are a single frame.
func holdsPatch(chunk []byte) bool {
	end, ok := zstdFrameEnd(chunk)
	if !ok || len(chunk)-end < 8 {
		return false
	}
	magic := binary.LittleEndian.Uint32(chunk[end:])
	return magic >= 0x184D2A50 && magic <= 0x184D2A5F
}

func detFiller(key string, n int) []byte {
	out := make([]byte, 0, n+sha256.Size)
	for i := 0; len(out) < n; i++ {
		sum := sha256.Sum256([]byte(key + "|" + strconv.Itoa(i)))
		out = append(out, sum[:]...)
	}
	return out[:n]
}

func readEntry(raw []byte, e entry) ([]byte, error) {
	end := int(e.Off) + int(e.CSZ)
	if end > len(raw) {
		return nil, fmt.Errorf("entry %#016x runs past the archive", e.Hash)
	}
	chunk := raw[e.Off:end]
	if e.Type == entryZstd || e.Type == entryZstdN {
		return decompress(chunk)
	}
	return chunk, nil
}

type unpatchedGameFile struct {
	*os.File
	originals []originalSlot
}

func openUnpatchedGameFile(path string) (*unpatchedGameFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	originalBytes.RLock()
	originals := originalBytes.byWad[wadKey(path)]
	originalBytes.RUnlock()
	return &unpatchedGameFile{f, originals}, nil
}

func (g *unpatchedGameFile) ReadAt(p []byte, off int64) (int, error) {
	n, err := g.File.ReadAt(p, off)
	for _, o := range g.originals {
		lo, hi := max(off, o.off), min(off+int64(n), o.off+int64(len(o.data)))
		if lo < hi {
			copy(p[lo-off:hi-off], o.data[lo-o.off:hi-o.off])
		}
	}
	return n, err
}

func readAt(path string, off, n uint32) ([]byte, error) {
	f, err := openUnpatchedGameFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, int64(off)); err != nil {
		return nil, err
	}
	return buf, nil
}
