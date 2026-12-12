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
	BinFile   string      `json:"bin_file,omitempty"`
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
// patch is applied, applied.json (whose presence marks it) and the .bin file
// it names (the original bytes) are on disk before the first game byte
// changes, so a crash leaves what the next Restore needs. While a patch is
// applied, builders read the game's original bytes in its place.
type Store struct {
	dir string
	mu  sync.Mutex
}

// NewStore keeps its record in dir.
func NewStore(dir string) *Store {
	s := &Store{dir: dir}
	if rec, originals, err := s.load(); err == nil && rec != nil {
		rememberOriginals(*rec, originals)
	}
	return s
}

func (s *Store) jsonPath() string { return filepath.Join(s.dir, stateJSON) }

func (s *Store) binPath(rec record) string {
	if rec.BinFile != "" {
		return filepath.Join(s.dir, rec.BinFile)
	}
	return filepath.Join(s.dir, stateBin)
}

func (s *Store) load() (*record, []byte, error) {
	recBytes, err := os.ReadFile(s.jsonPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var rec record
	if err := json.Unmarshal(recBytes, &rec); err != nil || rec.Wads == nil {
		return nil, nil, fmt.Errorf("%w: the record cannot be read", ErrRecordLost)
	}
	originals, err := os.ReadFile(s.binPath(rec))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("%w: the saved original bytes are gone", ErrRecordLost)
	}
	if err != nil {
		return nil, nil, err
	}
	if rec.BinDigest != contentDigest(originals) {
		return nil, nil, fmt.Errorf("%w: the saved original bytes are damaged", ErrRecordLost)
	}
	for _, w := range rec.Wads {
		for _, sl := range w.Slots {
			if sl.OrigAt < 0 || sl.OrigAt+int(sl.CSZ) > len(originals) {
				return nil, nil, fmt.Errorf("%w: slot at %d has no original bytes", ErrRecordLost, sl.Off)
			}
		}
	}
	return &rec, originals, nil
}

// Stale reports whether the game changed a WAD the applied patch is in (an
// update), so its saved original bytes are no longer the game's.
func (s *Store) Stale() bool {
	rec, _, err := s.load()
	if err != nil || rec == nil {
		return false
	}
	for _, w := range rec.Wads {
		if id, err := tocID(w.Game); err == nil && id != w.TOCSHA256 {
			return true
		}
	}
	return false
}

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
// bytes. When a patch is already applied, p takes its place in the same
// step: the slots only the old patch used get their original bytes back.
// Nothing is written unless every WAD opens for writing, is the version p was
// built for, and every slot holds the game's bytes or the old patch's.
// cancelled is asked before each WAD is written; when it says so, the game's
// files are put back to the game's own bytes.
func (s *Store) Apply(p *Patch, lockTimeout time.Duration, cancelled func() bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, oldOriginals, err := s.load()
	if errors.Is(err, ErrRecordLost) {
		s.discard()
	}
	if err != nil {
		return err
	}
	plan, err := s.checked(p, old, oldOriginals, lockTimeout, cancelled)
	defer plan.close()
	if err != nil {
		return err
	}
	if err := s.saveRecord(plan.duringWrite, plan.originals); err != nil {
		if old == nil {
			s.discard()
		}
		return fmt.Errorf("%w: cannot save the game's original bytes: %v", ErrPatch, err)
	}
	writeErr := func() error {
		for _, w := range plan.wads {
			if cancelled != nil && cancelled() {
				return fmt.Errorf("%w: cancelled before writing", ErrPatch)
			}
			for _, sl := range w.writes {
				if _, err := w.f.WriteAt(sl.data, int64(sl.off)); err != nil {
					return fmt.Errorf("%w: writing %s: %v", ErrPatch, filepath.Base(w.game), err)
				}
			}
			if err := w.f.Close(); err != nil {
				return fmt.Errorf("%w: writing %s: %v", ErrPatch, filepath.Base(w.game), err)
			}
			keepTimes(w.game, w.times)
		}
		return nil
	}()
	if writeErr == nil {
		if plan.replaced {
			s.writeRecord(plan.afterWrite)
		}
		return nil
	}
	if _, err := s.restore(maxDuration(lockTimeout, 10*time.Second), nil, ""); err != nil {
		return fmt.Errorf("%v; taking it back out failed: %w", writeErr, err)
	}
	return writeErr
}

type slotWrite struct {
	off  uint32
	data []byte
}

type wadWrite struct {
	game   string
	f      *os.File
	times  [2]int64
	writes []slotWrite
}

type applyPlan struct {
	wads        []wadWrite
	duringWrite record
	afterWrite  record
	originals   []byte
	replaced    bool
}

func (p *applyPlan) close() {
	for _, w := range p.wads {
		w.f.Close()
	}
}

func (s *Store) checked(p *Patch, old *record, oldOriginals []byte, lockTimeout time.Duration, cancelled func() bool) (*applyPlan, error) {
	plan := &applyPlan{
		duringWrite: record{Version: stateVersion, Skins: p.Skins, FinalDir: p.FinalDir, AppliedAt: float64(time.Now().UnixNano()) / 1e9},
		replaced:    old != nil,
	}
	oldByWad := map[string]recordWad{}
	var oldOrder []string
	if old != nil {
		for _, w := range old.Wads {
			oldByWad[wadKey(w.Game)] = w
			oldOrder = append(oldOrder, wadKey(w.Game))
		}
	}
	open := func(game string, size int64, tocSHA string) (*os.File, os.FileInfo, error) {
		name := filepath.Base(game)
		f, err := openRW(game, lockTimeout, cancelled)
		if err != nil {
			return nil, nil, err
		}
		plan.wads = append(plan.wads, wadWrite{game: game, f: f})
		st, err := f.Stat()
		if err != nil {
			return nil, nil, fmt.Errorf("%w: cannot read %s: %v", ErrPatch, name, err)
		}
		head, raw, err := headAndTOCOf(f, name)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %v", ErrPatch, err)
		}
		if st.Size() != size || sha256Hex(append(head, raw...)) != tocSHA {
			return nil, nil, fmt.Errorf("%w: %s is not the version the patch was built for (did the game update?)", ErrPatch, name)
		}
		return f, st, nil
	}
	restoreOnly := func(row recordWad, oldRow recordWad, skip map[uint32]bool) recordWad {
		w := &plan.wads[len(plan.wads)-1]
		for _, sl := range oldRow.Slots {
			if skip[sl.Off] {
				continue
			}
			orig := oldOriginals[sl.OrigAt : sl.OrigAt+int(sl.CSZ)]
			w.writes = append(w.writes, slotWrite{sl.Off, orig})
			sl.OrigAt = len(plan.originals)
			row.Slots = append(row.Slots, sl)
			plan.originals = append(plan.originals, orig...)
		}
		return row
	}
	inPatch := map[string]bool{}
	for _, w := range p.Wads {
		key := wadKey(w.Game)
		inPatch[key] = true
		name := filepath.Base(w.Game)
		f, st, err := open(w.Game, w.Size, w.TOCSHA256)
		if err != nil {
			return plan, err
		}
		oldRow, hadOld := oldByWad[key]
		hadOld = hadOld && oldRow.TOCSHA256 == w.TOCSHA256
		oldSlots := map[uint32]recordSlot{}
		if hadOld {
			for _, sl := range oldRow.Slots {
				oldSlots[sl.Off] = sl
			}
		}
		row := recordWad{Game: w.Game, Size: w.Size, TOCSHA256: w.TOCSHA256, TimesNs: fileTimes(st)}
		if hadOld {
			row.TimesNs = oldRow.TimesNs
		}
		if p.FinalDir != "" {
			if rel, err := filepath.Rel(p.FinalDir, w.Game); err == nil && !strings.HasPrefix(rel, "..") {
				row.Rel = filepath.ToSlash(rel)
			}
		}
		write := &plan.wads[len(plan.wads)-1]
		write.times = row.TimesNs
		taken := map[uint32]bool{}
		for _, sl := range w.Slots {
			if len(sl.Data) != int(sl.CSZ) || contentDigest(sl.Data) != sl.NewDigest {
				return plan, fmt.Errorf("%w: %s: the patch's slot at %d is damaged", ErrPatch, name, sl.Off)
			}
			cur := make([]byte, sl.CSZ)
			if _, err := f.ReadAt(cur, int64(sl.Off)); err != nil {
				return plan, fmt.Errorf("%w: cannot read %s: %v", ErrPatch, name, err)
			}
			orig, curDigest := cur, contentDigest(cur)
			if was, ok := oldSlots[sl.Off]; ok && was.CSZ == sl.CSZ {
				orig = oldOriginals[was.OrigAt : was.OrigAt+int(was.CSZ)]
				if curDigest != was.NewDigest && curDigest != was.OrigDigest {
					return plan, fmt.Errorf("%w: %s: the slot at %d holds neither the game's bytes nor the applied patch's", ErrPatch, name, sl.Off)
				}
				taken[sl.Off] = true
			} else if curDigest != sl.OrigDigest {
				return plan, fmt.Errorf("%w: %s: the slot at %d no longer holds the game's own bytes", ErrPatch, name, sl.Off)
			}
			if contentDigest(orig) != sl.OrigDigest {
				return plan, fmt.Errorf("%w: %s: the patch was built for other bytes at %d", ErrPatch, name, sl.Off)
			}
			write.writes = append(write.writes, slotWrite{sl.Off, sl.Data})
			row.Slots = append(row.Slots, recordSlot{Off: sl.Off, CSZ: sl.CSZ, OrigDigest: sl.OrigDigest, NewDigest: sl.NewDigest, OrigAt: len(plan.originals)})
			plan.originals = append(plan.originals, orig...)
		}
		applied := row
		applied.Slots = append([]recordSlot(nil), row.Slots...)
		plan.afterWrite.Wads = append(plan.afterWrite.Wads, applied)
		if hadOld {
			row = restoreOnly(row, oldRow, taken)
		}
		plan.duringWrite.Wads = append(plan.duringWrite.Wads, row)
	}
	for _, key := range oldOrder {
		oldRow := oldByWad[key]
		if inPatch[key] {
			continue
		}
		if id, err := tocID(oldRow.Game); err != nil || id != oldRow.TOCSHA256 {
			continue
		}
		if _, _, err := open(oldRow.Game, oldRow.Size, oldRow.TOCSHA256); err != nil {
			return plan, err
		}
		plan.wads[len(plan.wads)-1].times = oldRow.TimesNs
		row := oldRow
		row.Slots = nil
		plan.duringWrite.Wads = append(plan.duringWrite.Wads, restoreOnly(row, oldRow, nil))
	}
	plan.duringWrite.BinDigest = contentDigest(plan.originals)
	plan.duringWrite.BinFile = fmt.Sprintf("applied-%d.bin", time.Now().UnixNano())
	plan.afterWrite.Version, plan.afterWrite.Skins, plan.afterWrite.FinalDir, plan.afterWrite.AppliedAt = plan.duringWrite.Version, plan.duringWrite.Skins, plan.duringWrite.FinalDir, plan.duringWrite.AppliedAt
	plan.afterWrite.BinFile, plan.afterWrite.BinDigest = plan.duringWrite.BinFile, plan.duringWrite.BinDigest
	return plan, nil
}

func (s *Store) saveRecord(rec record, originals []byte) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	if err := writeDurably(s.binPath(rec), originals); err != nil {
		return err
	}
	if err := s.writeRecord(rec); err != nil {
		os.Remove(s.binPath(rec))
		return err
	}
	rememberOriginals(rec, originals)
	s.removeOtherBins(rec)
	return nil
}

func (s *Store) writeRecord(rec record) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return writeDurably(s.jsonPath(), b)
}

func (s *Store) removeOtherBins(keep record) {
	bins, _ := filepath.Glob(filepath.Join(s.dir, "applied*.bin"))
	for _, b := range bins {
		if keep.Wads == nil || !strings.EqualFold(b, s.binPath(keep)) {
			os.Remove(b)
		}
	}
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
	rec, originals, err := s.load()
	if errors.Is(err, ErrRecordLost) {
		s.discard()
		return false, err
	}
	if err != nil {
		return false, nil
	}
	if rec == nil {
		return true, nil
	}
	for i := len(rec.Wads) - 1; i >= 0; i-- {
		if err := restoreWad(rec.Wads[i], rec.FinalDir, originals, lockTimeout, cancelled, finalDir); err != nil {
			rec.Wads = rec.Wads[:i+1]
			s.writeRecord(*rec)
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
	s.removeOtherBins(record{})
	rememberOriginals(record{}, nil)
}

type originalSlot struct {
	off  int64
	data []byte
}

var originalBytes = struct {
	sync.RWMutex
	byWad map[string][]originalSlot
}{}

func rememberOriginals(rec record, originals []byte) {
	byWad := map[string][]originalSlot{}
	for _, w := range rec.Wads {
		k := wadKey(w.Game)
		for _, sl := range w.Slots {
			byWad[k] = append(byWad[k], originalSlot{int64(sl.Off), originals[sl.OrigAt : sl.OrigAt+int(sl.CSZ)]})
		}
	}
	originalBytes.Lock()
	originalBytes.byWad = byWad
	originalBytes.Unlock()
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
