package wadalign

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	stateVersion = 2
	stateJSON    = "applied.json"
	stateBin     = "applied.bin"
	lockRetry    = 250 * time.Millisecond
)

// ErrPatch means a patch could not be written (nothing of it is left in the
// game's files) or not yet taken back out (the record keeps it for later).
var ErrPatch = errors.New("wadalign: patch failed")

// ErrWadLocked means another program (League, an antivirus) holds a game WAD.
var ErrWadLocked = fmt.Errorf("%w: a game file is in use by another program", ErrPatch)

// ErrRecordLost means the record of an applied patch cannot be used, so what
// it changed cannot be put back; a repair of the game does.
var ErrRecordLost = errors.New("wadalign: the record of the applied patch is lost")

// SlotPatch is the new bytes of one table entry of a game WAD.
type SlotPatch struct {
	Off        uint32
	CSZ        uint32
	Data       []byte
	OrigDigest string
	NewDigest  string
}

// WadPatch is every changed entry of one game WAD, built against the version
// of it whose header and table hash to TOCSHA256.
type WadPatch struct {
	Game      string
	Size      int64
	TOCSHA256 string
	Slots     []SlotPatch
}

// Patch holds the changed entries per game WAD, in the order they are
// written: the hosts (Global, the maps) first and the champions last, so the
// game never finds a champion's skin linking to files not yet in place.
type Patch struct {
	Wads     []WadPatch
	Skins    []string
	FinalDir string
}

// Size is the number of bytes the patch writes.
func (p *Patch) Size() int {
	n := 0
	for _, w := range p.Wads {
		for _, s := range w.Slots {
			n += int(s.CSZ)
		}
	}
	return n
}

type record struct {
	Version   int         `json:"version"`
	BinDigest string      `json:"bin_digest"`
	Skins     []string    `json:"skins"`
	FinalDir  string      `json:"final_dir"`
	AppliedAt float64     `json:"applied_at"`
	Wads      []recordWad `json:"wads"`
}

type recordWad struct {
	Game      string       `json:"game"`
	Size      int64        `json:"size"`
	TOCSHA256 string       `json:"toc_sha256"`
	TimesNs   [2]int64     `json:"times_ns"`
	Slots     []recordSlot `json:"slots"`
	Rel       string       `json:"rel,omitempty"`
}

type recordSlot struct {
	Off        uint32 `json:"off"`
	CSZ        uint32 `json:"csz"`
	OrigDigest string `json:"orig_digest"`
	NewDigest  string `json:"new_digest"`
	OrigAt     int    `json:"orig_at"`
}

// Store writes patches into the game's WADs and takes them back out. While a
// patch is applied, applied.json (whose presence marks it) and applied.bin
// (the original bytes) are on disk before the first game byte changes, so a
// crash leaves what the next Restore needs.
type Store struct {
	dir string
	mu  sync.Mutex
}

// NewStore keeps its record in dir.
func NewStore(dir string) *Store {
	return &Store{dir: dir}
}

func (s *Store) jsonPath() string { return filepath.Join(s.dir, stateJSON) }
func (s *Store) binPath() string  { return filepath.Join(s.dir, stateBin) }

// Applied reports whether a patch is in the game's files.
func (s *Store) Applied() bool {
	_, err := os.Stat(s.jsonPath())
	return err == nil
}

// AppliedSkins names the packages of the applied patch.
func (s *Store) AppliedSkins() []string {
	var rec record
	if b, err := os.ReadFile(s.jsonPath()); err == nil && json.Unmarshal(b, &rec) == nil {
		return rec.Skins
	}
	return nil
}

// Apply writes p into the game's WADs, after saving each slot's original
// bytes. Nothing is written unless every WAD opens for writing, is the version
// p was built for, and every slot still holds the game's bytes. cancelled is
// asked before each WAD is written; when it says so, the patch is taken back
// out.
func (s *Store) Apply(p *Patch, lockTimeout time.Duration, cancelled func() bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Applied() {
		return fmt.Errorf("%w: a patch is already applied", ErrPatch)
	}
	files, rec, originals, err := s.checked(p, lockTimeout, cancelled)
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	if err != nil {
		return err
	}
	if err := s.saveRecord(rec, originals); err != nil {
		s.discard()
		return fmt.Errorf("%w: cannot save the game's original bytes: %v", ErrPatch, err)
	}
	writeErr := func() error {
		for i, w := range p.Wads {
			if cancelled != nil && cancelled() {
				return fmt.Errorf("%w: cancelled before writing", ErrPatch)
			}
			f := files[i]
			for _, sl := range w.Slots {
				if _, err := f.WriteAt(sl.Data, int64(sl.Off)); err != nil {
					return fmt.Errorf("%w: writing %s: %v", ErrPatch, filepath.Base(w.Game), err)
				}
			}
			if err := f.Close(); err != nil {
				return fmt.Errorf("%w: writing %s: %v", ErrPatch, filepath.Base(w.Game), err)
			}
			keepTimes(w.Game, rec.Wads[i].TimesNs)
		}
		return nil
	}()
	if writeErr == nil {
		return nil
	}
	if _, err := s.restore(maxDuration(lockTimeout, 10*time.Second), nil, ""); err != nil {
		return fmt.Errorf("%v; taking it back out failed: %w", writeErr, err)
	}
	return writeErr
}

func (s *Store) checked(p *Patch, lockTimeout time.Duration, cancelled func() bool) ([]*os.File, record, []byte, error) {
	rec := record{Version: stateVersion, Skins: p.Skins, FinalDir: p.FinalDir, AppliedAt: float64(time.Now().UnixNano()) / 1e9}
	var files []*os.File
	var originals []byte
	for _, w := range p.Wads {
		name := filepath.Base(w.Game)
		f, err := openRW(w.Game, lockTimeout, cancelled)
		if err != nil {
			return files, rec, nil, err
		}
		files = append(files, f)
		st, err := f.Stat()
		if err != nil {
			return files, rec, nil, fmt.Errorf("%w: cannot read %s: %v", ErrPatch, name, err)
		}
		head, raw, err := headAndTOCOf(f, name)
		if err != nil {
			return files, rec, nil, fmt.Errorf("%w: %v", ErrPatch, err)
		}
		if st.Size() != w.Size || sha256Hex(append(head, raw...)) != w.TOCSHA256 {
			return files, rec, nil, fmt.Errorf("%w: %s is not the version the patch was built for (did the game update?)", ErrPatch, name)
		}
		row := recordWad{Game: w.Game, Size: w.Size, TOCSHA256: w.TOCSHA256, TimesNs: fileTimes(st)}
		if p.FinalDir != "" {
			if rel, err := filepath.Rel(p.FinalDir, w.Game); err == nil && !strings.HasPrefix(rel, "..") {
				row.Rel = filepath.ToSlash(rel)
			}
		}
		for _, sl := range w.Slots {
			if len(sl.Data) != int(sl.CSZ) || contentDigest(sl.Data) != sl.NewDigest {
				return files, rec, nil, fmt.Errorf("%w: %s: the patch's slot at %d is damaged", ErrPatch, name, sl.Off)
			}
			cur := make([]byte, sl.CSZ)
			if _, err := f.ReadAt(cur, int64(sl.Off)); err != nil {
				return files, rec, nil, fmt.Errorf("%w: cannot read %s: %v", ErrPatch, name, err)
			}
			if contentDigest(cur) != sl.OrigDigest {
				return files, rec, nil, fmt.Errorf("%w: %s: the slot at %d no longer holds the game's own bytes", ErrPatch, name, sl.Off)
			}
			row.Slots = append(row.Slots, recordSlot{Off: sl.Off, CSZ: sl.CSZ, OrigDigest: sl.OrigDigest, NewDigest: sl.NewDigest, OrigAt: len(originals)})
			originals = append(originals, cur...)
		}
		rec.Wads = append(rec.Wads, row)
	}
	rec.BinDigest = contentDigest(originals)
	return files, rec, originals, nil
}

func (s *Store) saveRecord(rec record, originals []byte) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	if err := writeDurably(s.binPath(), originals); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return writeDurably(s.jsonPath(), b)
}

// Restore puts back the original bytes of the applied patch. It returns true
// when nothing of the patch is left in the game's files, false when a WAD
// could not be restored yet (it stays recorded for a later call). finalDir is
// the game's current DATA/FINAL, where a WAD is looked for when its recorded
// folder is gone. It returns ErrRecordLost when the record cannot be used.
func (s *Store) Restore(lockTimeout time.Duration, cancelled func() bool, finalDir string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restore(lockTimeout, cancelled, finalDir)
}

func (s *Store) restore(lockTimeout time.Duration, cancelled func() bool, finalDir string) (bool, error) {
	if !s.Applied() {
		return true, nil
	}
	recBytes, err := os.ReadFile(s.jsonPath())
	if err == nil {
		var originals []byte
		originals, err = os.ReadFile(s.binPath())
		if err == nil {
			return s.restoreRecord(recBytes, originals, lockTimeout, cancelled, finalDir)
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		if !s.Applied() {
			return true, nil
		}
		s.discard()
		return false, fmt.Errorf("%w: the saved original bytes are gone", ErrRecordLost)
	}
	return false, nil
}

func (s *Store) restoreRecord(recBytes, originals []byte, lockTimeout time.Duration, cancelled func() bool, finalDir string) (bool, error) {
	var rec record
	if err := json.Unmarshal(recBytes, &rec); err != nil || rec.Wads == nil {
		s.discard()
		return false, fmt.Errorf("%w: the record cannot be read", ErrRecordLost)
	}
	if rec.BinDigest != contentDigest(originals) {
		s.discard()
		return false, fmt.Errorf("%w: the saved original bytes are damaged", ErrRecordLost)
	}
	for i := len(rec.Wads) - 1; i >= 0; i-- {
		if err := restoreWad(rec.Wads[i], rec.FinalDir, originals, lockTimeout, cancelled, finalDir); err != nil {
			rec.Wads = rec.Wads[:i+1]
			if b, err := json.MarshalIndent(rec, "", "  "); err == nil {
				writeDurably(s.jsonPath(), b)
			}
			return false, nil
		}
	}
	s.discard()
	return true, nil
}

func restoreWad(w recordWad, recordedFinal string, originals []byte, lockTimeout time.Duration, cancelled func() bool, finalDir string) error {
	game, ok := locate(w, recordedFinal, finalDir)
	if !ok {
		return fmt.Errorf("its folder is not there (%s)", filepath.Dir(w.Game))
	}
	st, err := os.Stat(game)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if id, err := tocID(game); err != nil || st.Size() != w.Size || id != w.TOCSHA256 {
		return nil
	}
	for _, sl := range w.Slots {
		if sl.OrigAt+int(sl.CSZ) > len(originals) {
			return fmt.Errorf("slot at %d has no original bytes", sl.Off)
		}
	}
	f, err := openRW(game, lockTimeout, cancelled)
	if err != nil {
		return err
	}
	defer f.Close()
	holdsOriginal := func(sl recordSlot) (bool, error) {
		cur := make([]byte, sl.CSZ)
		if _, err := f.ReadAt(cur, int64(sl.Off)); err != nil {
			return false, err
		}
		return contentDigest(cur) == sl.OrigDigest, nil
	}
	changed := false
	for _, sl := range w.Slots {
		same, err := holdsOriginal(sl)
		if err != nil {
			return err
		}
		if same {
			continue
		}
		changed = true
		if _, err := f.WriteAt(originals[sl.OrigAt:sl.OrigAt+int(sl.CSZ)], int64(sl.Off)); err != nil {
			return err
		}
	}
	if changed {
		if err := f.Sync(); err != nil {
			return err
		}
		for _, sl := range w.Slots {
			same, err := holdsOriginal(sl)
			if err != nil {
				return err
			}
			if !same {
				return fmt.Errorf("the slot at %d did not take its original bytes", sl.Off)
			}
		}
	}
	f.Close()
	keepTimes(game, w.TimesNs)
	return nil
}

func locate(w recordWad, recordedFinal, finalDir string) (string, bool) {
	if st, err := os.Stat(w.Game); err == nil && !st.IsDir() {
		return w.Game, true
	}
	if finalDir != "" && w.Rel != "" && !strings.EqualFold(filepath.Clean(finalDir), filepath.Clean(recordedFinal)) {
		moved := filepath.Join(finalDir, filepath.FromSlash(w.Rel))
		if st, err := os.Stat(moved); err == nil && !st.IsDir() {
			return moved, true
		}
	}
	if st, err := os.Stat(filepath.Dir(w.Game)); err == nil && st.IsDir() {
		return w.Game, true
	}
	return "", false
}

func (s *Store) discard() {
	os.Remove(s.jsonPath())
	os.Remove(s.binPath())
}

func writeDurably(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func openRW(path string, timeout time.Duration, cancelled func() bool) (*os.File, error) {
	deadline := time.Now().Add(timeout)
	for {
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err == nil {
			return f, nil
		}
		if !inUse(err) {
			return nil, fmt.Errorf("%w: cannot open %s: %v", ErrPatch, filepath.Base(path), err)
		}
		if time.Now().After(deadline) || (cancelled != nil && cancelled()) {
			return nil, fmt.Errorf("%w (%s)", ErrWadLocked, filepath.Base(path))
		}
		time.Sleep(lockRetry)
	}
}

const (
	errorSharingViolation = syscall.Errno(32)
	errorLockViolation    = syscall.Errno(33)
)

func inUse(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, errorSharingViolation) || errors.Is(err, errorLockViolation)
}

func keepTimes(path string, ns [2]int64) {
	if ns == [2]int64{} {
		return
	}
	os.Chtimes(path, time.Unix(0, ns[0]), time.Unix(0, ns[1]))
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}
