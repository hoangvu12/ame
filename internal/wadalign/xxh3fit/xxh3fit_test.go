package xxh3fit_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"testing"

	"github.com/zeebo/xxh3"

	"github.com/hoangvu12/ame/internal/wadalign/xxh3fit"
)

func stream(key string, n int) []byte {
	var out []byte
	for i := 0; len(out) < n; i++ {
		sum := sha256.Sum256([]byte(key + "|" + strconv.Itoa(i)))
		out = append(out, sum[:]...)
	}
	return out[:n]
}

func target(key string) uint64 {
	sum := sha256.Sum256([]byte("t|" + key))
	return binary.LittleEndian.Uint64(sum[:])
}

func hexSHA(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func chooseSeq(total int) string {
	parts := make([]string, total+1)
	for p := range parts {
		parts[p] = string(xxh3fit.Choose(p, total))
	}
	return strings.Join(parts, ",")
}

func tailSeq(total int) string {
	seq := make([]byte, total+1)
	for p := range seq {
		seq[p] = '0'
		if xxh3fit.TailFits(total, p) {
			seq[p] = '1'
		}
	}
	return string(seq)
}

func TestChooseMatchesReference(t *testing.T) {
	for _, v := range chooseVectors {
		if got := hexSHA([]byte(chooseSeq(v.total))); got != v.choose {
			t.Errorf("Choose(*, %d): sha256 %s, want %s", v.total, got, v.choose)
		}
		if got := hexSHA([]byte(tailSeq(v.total))); got != v.tailFits {
			t.Errorf("TailFits(%d, *): sha256 %s, want %s", v.total, got, v.tailFits)
		}
	}
	sweep := sha256.New()
	for total := 1; total <= chooseSweepLast; total++ {
		fmt.Fprintf(sweep, "%s;%s\n", chooseSeq(total), tailSeq(total))
	}
	if got := hex.EncodeToString(sweep.Sum(nil)); got != chooseSweep {
		t.Errorf("Choose and TailFits for every prefix of totals 1..%d differ from the reference", chooseSweepLast)
	}
}

func TestSolveMatchesReference(t *testing.T) {
	seen := map[string]int{}
	for _, v := range solveVectors {
		key := fmt.Sprintf("%d|%d|%d", v.total, v.prefix, map[bool]int{false: 0, true: 1}[v.zeroFiller])
		filler := make([]byte, v.total-v.prefix)
		if !v.zeroFiller {
			filler = stream("f|"+key, v.total-v.prefix)
		}
		got, err := xxh3fit.Solve(stream("p|"+key, v.prefix), filler, target(key))
		seen[v.construction]++
		if v.sha256 == "" {
			if err == nil {
				t.Errorf("Solve(%d of %d): no error, want one", v.prefix, v.total)
			}
			continue
		}
		if err != nil {
			t.Errorf("Solve(%d of %d): %v", v.prefix, v.total, err)
			continue
		}
		if h := hexSHA(got); h != v.sha256 {
			t.Errorf("Solve(%d of %d, %s): sha256 %s, want %s", v.prefix, v.total, v.construction, h, v.sha256)
		}
	}
	for _, c := range []string{"tail", "block", "last32", ""} {
		if seen[c] == 0 {
			t.Errorf("no reference vector for construction %q", c)
		}
	}
}

func TestSolveAtBlockMatchesReference(t *testing.T) {
	for _, v := range atBlockVectors {
		got, err := xxh3fit.SolveAtBlock(stream("b|"+strconv.Itoa(v.total), v.total), target(fmt.Sprintf("%d|%d", v.total, v.block)), v.block)
		switch {
		case v.sha256 == "" && err == nil:
			t.Errorf("SolveAtBlock(%d, block %d): no error, want one", v.total, v.block)
		case v.sha256 != "" && err != nil:
			t.Errorf("SolveAtBlock(%d, block %d): %v", v.total, v.block, err)
		case v.sha256 != "" && hexSHA(got) != v.sha256:
			t.Errorf("SolveAtBlock(%d, block %d): sha256 %s, want %s", v.total, v.block, hexSHA(got), v.sha256)
		}
	}
}

func TestSolveHitsTarget(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	totals := []int{241, 242, 255, 256, 257, 300, 511, 1000, 1023, 1024, 1025, 1100, 1150, 1216, 1217, 1279, 1280,
		1281, 2047, 2048, 2049, 2100, 3071, 3072, 3073, 4096 + 200, 65536, 65537, 1 << 20, 3*1<<20 + 17}
	for _, total := range totals {
		for trial := 0; trial < 40; trial++ {
			prefixLen := rng.Intn(total + 1)
			if trial%4 == 0 {
				prefixLen = total - rng.Intn(min(total, 400)+1)
			}
			prefix := make([]byte, prefixLen)
			filler := make([]byte, total-prefixLen)
			rng.Read(prefix)
			if trial%2 == 0 {
				rng.Read(filler)
			}
			want := rng.Uint64()
			construction := xxh3fit.Choose(prefixLen, total)
			got, err := xxh3fit.Solve(prefix, filler, want)
			if construction == "" {
				if err == nil {
					t.Errorf("Solve(%d of %d): no error though Choose found no construction", prefixLen, total)
				}
				continue
			}
			if err != nil {
				t.Errorf("Solve(%d of %d, %s): %v", prefixLen, total, construction, err)
				continue
			}
			if len(got) != total || !bytes.Equal(got[:prefixLen], prefix) {
				t.Errorf("Solve(%d of %d, %s): length %d or prefix changed", prefixLen, total, construction, len(got))
			}
			if h := xxh3.Hash(got); h != want {
				t.Errorf("Solve(%d of %d, %s): xxh3 %#x, want %#x", prefixLen, total, construction, h, want)
			}
		}
	}
}

func TestSolveRejectsShortBuffers(t *testing.T) {
	for _, total := range []int{0, 1, 64, 240} {
		if _, err := xxh3fit.Solve(nil, make([]byte, total), 1); err == nil {
			t.Errorf("Solve of %d bytes: no error", total)
		}
	}
}

func TestSolveAtBlockHitsTarget(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	for _, total := range []int{1025, 2048, 2049, 5000, 65600, 1<<20 + 3} {
		buf := make([]byte, total)
		rng.Read(buf)
		nbBlocks := (total - 1) / 1024
		for _, block := range []int{0, nbBlocks / 2, nbBlocks - 1} {
			want := rng.Uint64()
			got, err := xxh3fit.SolveAtBlock(buf, want, block)
			if err != nil {
				t.Fatalf("SolveAtBlock(%d, block %d): %v", total, block, err)
			}
			at := block * 1024
			if len(got) != total || !bytes.Equal(got[:at], buf[:at]) || !bytes.Equal(got[at+128:], buf[at+128:]) {
				t.Errorf("SolveAtBlock(%d, block %d): changed bytes outside [%d, %d)", total, block, at, at+128)
			}
			if h := xxh3.Hash(got); h != want {
				t.Errorf("SolveAtBlock(%d, block %d): xxh3 %#x, want %#x", total, block, h, want)
			}
		}
		for _, block := range []int{-1, nbBlocks} {
			if _, err := xxh3fit.SolveAtBlock(buf, 0, block); err == nil {
				t.Errorf("SolveAtBlock(%d, block %d): no error", total, block)
			}
		}
	}
}
