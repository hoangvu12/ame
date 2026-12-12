package wadalign

import (
	"bytes"
	"crypto/sha256"
	"io"
	"os"
	"testing"
	"time"
)

func fileSHA256(t *testing.T, path string) [32]byte {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func TestApplyRestoreLive(t *testing.T) {
	if os.Getenv("AME_LIVE_WADALIGN_WRITE") != "1" {
		t.Skip("set AME_LIVE_WADALIGN_WRITE=1 to patch and restore the installed game's WADs")
	}
	Logf = t.Logf
	finalDir := liveFinalDir()
	packages := livePackages(t)
	patch := liveBuild(t, finalDir, packages)
	half := liveBuild(t, finalDir, packages[:len(packages)/2+1])
	before := map[string][32]byte{}
	for _, p := range []*Patch{patch, half} {
		for _, w := range p.Wads {
			before[w.Game] = fileSHA256(t, w.Game)
		}
	}

	store := NewStore(t.TempDir())
	t.Cleanup(func() { rememberOriginals(record{}, nil) })
	t.Cleanup(func() {
		if store.Applied() {
			if _, err := store.Restore(5*time.Second, nil, finalDir); err != nil {
				t.Errorf("game files left patched: %v", err)
			}
		}
	})
	if err := store.Apply(patch, 5*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	if !store.Applied() {
		t.Fatal("Applied is false after Apply")
	}
	expectPatched(t, patch)
	if rebuilt := liveBuild(t, finalDir, packages); !samePatch(rebuilt, patch) {
		t.Error("building while the patch is applied gave another patch than building on the game's own files")
	}
	if err := store.Apply(half, 5*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	expectPatched(t, half)

	restored, err := store.Restore(5*time.Second, nil, finalDir)
	if err != nil || !restored {
		t.Fatalf("Restore = %v, %v", restored, err)
	}
	if store.Applied() {
		t.Error("Applied is true after Restore")
	}
	for game, sum := range before {
		if fileSHA256(t, game) != sum {
			t.Errorf("%s: not byte-identical after restore", game)
		}
	}
}

func expectPatched(t *testing.T, patch *Patch) {
	t.Helper()
	for _, w := range patch.Wads {
		head, raw, err := readHeadAndTOC(w.Game)
		if err != nil {
			t.Fatal(err)
		}
		if sha256Hex(append(head, raw...)) != w.TOCSHA256 {
			t.Errorf("%s: table of contents changed", w.Game)
		}
		f, err := os.Open(w.Game)
		if err != nil {
			t.Fatal(err)
		}
		if st, err := f.Stat(); err != nil || st.Size() != w.Size {
			t.Errorf("%s: size changed", w.Game)
		}
		for _, s := range w.Slots {
			got := make([]byte, s.CSZ)
			if _, err := f.ReadAt(got, int64(s.Off)); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, s.Data) {
				t.Errorf("%s: slot at %d does not hold the patch", w.Game, s.Off)
			}
		}
		f.Close()
	}
}

func liveBuild(t *testing.T, finalDir string, packages []string) *Patch {
	t.Helper()
	b, err := NewBuilder(finalDir, 11, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range packages {
		b.Add(p)
	}
	if len(b.Skins()) == 0 {
		t.Fatal("no package placed")
	}
	patch, err := b.Patch()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d package(s) placed: %d slot(s), %.1f MB in %d WAD(s)", len(patch.Skins), countSlots(patch), float64(patch.Size())/1e6, len(patch.Wads))
	return patch
}

func samePatch(a, b *Patch) bool {
	if len(a.Wads) != len(b.Wads) {
		return false
	}
	for i := range a.Wads {
		x, y := a.Wads[i], b.Wads[i]
		if x.Game != y.Game || x.TOCSHA256 != y.TOCSHA256 || len(x.Slots) != len(y.Slots) {
			return false
		}
		for j := range x.Slots {
			if x.Slots[j].Off != y.Slots[j].Off || !bytes.Equal(x.Slots[j].Data, y.Slots[j].Data) || x.Slots[j].OrigDigest != y.Slots[j].OrigDigest {
				return false
			}
		}
	}
	return true
}

func countSlots(p *Patch) int {
	n := 0
	for _, w := range p.Wads {
		n += len(w.Slots)
	}
	return n
}
