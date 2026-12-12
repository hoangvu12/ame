package wadalign

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const fakeSlot = 64

func fakeWad(t *testing.T, dir, name string) (string, []byte) {
	t.Helper()
	data := make([]byte, headerSize+4096)
	copy(data, "RW")
	data[2] = 3
	for i := headerSize; i < len(data); i++ {
		data[i] = byte(i * 7)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path, append([]byte(nil), data...)
}

type fakeGame struct {
	path string
	orig []byte
}

func fakePatch(t *testing.T, marker byte, slots map[*fakeGame][]uint32) *Patch {
	t.Helper()
	p := &Patch{}
	for g, offs := range slots {
		id, err := tocID(g.path)
		if err != nil {
			t.Fatal(err)
		}
		w := WadPatch{Game: g.path, Size: int64(len(g.orig)), TOCSHA256: id}
		for _, off := range offs {
			data := bytes.Repeat([]byte{marker}, fakeSlot)
			w.Slots = append(w.Slots, SlotPatch{Off: off, CSZ: fakeSlot, Data: data,
				OrigDigest: contentDigest(g.orig[off : off+fakeSlot]), NewDigest: contentDigest(data)})
		}
		p.Wads = append(p.Wads, w)
	}
	return p
}

func expectFile(t *testing.T, g *fakeGame, marker byte, patched ...uint32) {
	t.Helper()
	want := append([]byte(nil), g.orig...)
	for _, off := range patched {
		copy(want[off:], bytes.Repeat([]byte{marker}, fakeSlot))
	}
	got, err := os.ReadFile(g.path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s does not hold the expected bytes (patched at %v)", filepath.Base(g.path), patched)
	}
}

func twoGames(t *testing.T) (*Store, *fakeGame, *fakeGame) {
	dir := t.TempDir()
	a, aOrig := fakeWad(t, dir, "A.wad.client")
	b, bOrig := fakeWad(t, dir, "B.wad.client")
	t.Cleanup(func() { rememberOriginals(record{}, nil) })
	return NewStore(filepath.Join(dir, "state")), &fakeGame{a, aOrig}, &fakeGame{b, bOrig}
}

func TestApplyReplacesTheAppliedPatch(t *testing.T) {
	s, a, b := twoGames(t)
	if err := s.Apply(fakePatch(t, 0xAA, map[*fakeGame][]uint32{a: {300, 500}, b: {400}}), time.Second, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(fakePatch(t, 0xBB, map[*fakeGame][]uint32{a: {500, 700}}), time.Second, nil); err != nil {
		t.Fatal(err)
	}
	expectFile(t, a, 0xBB, 500, 700)
	expectFile(t, b, 0)

	restored, err := s.Restore(time.Second, nil, "")
	if err != nil || !restored {
		t.Fatalf("Restore: %v, %v", restored, err)
	}
	expectFile(t, a, 0)
	expectFile(t, b, 0)
	if s.Applied() {
		t.Error("a patch is still recorded after Restore")
	}
}

func TestReplacingCancelledPutsBackTheGamesBytes(t *testing.T) {
	s, a, b := twoGames(t)
	if err := s.Apply(fakePatch(t, 0xAA, map[*fakeGame][]uint32{a: {300}, b: {400}}), time.Second, nil); err != nil {
		t.Fatal(err)
	}
	err := s.Apply(fakePatch(t, 0xBB, map[*fakeGame][]uint32{a: {300, 700}}), time.Second, func() bool { return true })
	if err == nil {
		t.Fatal("a cancelled Apply reported success")
	}
	expectFile(t, a, 0)
	expectFile(t, b, 0)
	if s.Applied() {
		t.Error("a patch is still recorded after a cancelled Apply")
	}
}

func TestRestoresARecordFromBeforeNamedBins(t *testing.T) {
	s, a, _ := twoGames(t)
	if err := s.Apply(fakePatch(t, 0xAA, map[*fakeGame][]uint32{a: {300}}), time.Second, nil); err != nil {
		t.Fatal(err)
	}
	rec, _, err := s.load()
	if err != nil || rec == nil {
		t.Fatalf("load: %v", err)
	}
	if err := os.Rename(s.binPath(*rec), filepath.Join(s.dir, stateBin)); err != nil {
		t.Fatal(err)
	}
	rec.BinFile = ""
	if err := s.writeRecord(*rec); err != nil {
		t.Fatal(err)
	}

	restored, err := s.Restore(time.Second, nil, "")
	if err != nil || !restored {
		t.Fatalf("Restore: %v, %v", restored, err)
	}
	expectFile(t, a, 0)
}

func TestBuilderReadsTheGamesBytesWhileAPatchIsApplied(t *testing.T) {
	s, a, _ := twoGames(t)
	if err := s.Apply(fakePatch(t, 0xAA, map[*fakeGame][]uint32{a: {300}}), time.Second, nil); err != nil {
		t.Fatal(err)
	}
	expectOriginal := func(when string) {
		t.Helper()
		got, err := readAt(a.path, 290, 100)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, a.orig[290:390]) {
			t.Errorf("%s: read the patch's bytes, not the game's", when)
		}
	}
	expectOriginal("after Apply")

	rememberOriginals(record{}, nil)
	NewStore(s.dir)
	expectOriginal("after ame restarts")
}
