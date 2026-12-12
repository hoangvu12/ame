package wadalign

import (
	"bytes"
	"crypto/sha256"
	"errors"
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
	b, err := NewBuilder(finalDir, 11, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range livePackages(t) {
		b.Add(p)
	}
	if len(b.Skins()) == 0 {
		t.Fatal("no package placed")
	}
	patch, err := b.Patch()
	if err != nil {
		t.Fatal(err)
	}
	before := map[string][32]byte{}
	for _, w := range patch.Wads {
		before[w.Game] = fileSHA256(t, w.Game)
	}
	t.Logf("%d package(s) placed: %d slot(s), %.1f MB in %d WAD(s)", len(patch.Skins), countSlots(patch), float64(patch.Size())/1e6, len(patch.Wads))

	store := NewStore(t.TempDir())
	if err := store.Apply(patch, 5*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	if !store.Applied() {
		t.Fatal("Applied is false after Apply")
	}
	for _, w := range patch.Wads {
		head, raw, err := readHeadAndTOC(w.Game)
		if err != nil {
			t.Fatal(err)
		}
		if sha256Hex(append(head, raw...)) != w.TOCSHA256 {
			t.Errorf("%s: table of contents changed", w.Game)
		}
		if st, err := os.Stat(w.Game); err != nil || st.Size() != w.Size {
			t.Errorf("%s: size changed", w.Game)
		}
		for _, s := range w.Slots {
			got, err := readAt(w.Game, s.Off, s.CSZ)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, s.Data) {
				t.Errorf("%s: slot at %d does not hold the patch", w.Game, s.Off)
			}
		}
	}
	if _, err := b.Patch(); !errors.Is(err, ErrGameFilesPatched) {
		t.Errorf("building over a patched game: got %v, want ErrGameFilesPatched", err)
	}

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

func countSlots(p *Patch) int {
	n := 0
	for _, w := range p.Wads {
		n += len(w.Slots)
	}
	return n
}
