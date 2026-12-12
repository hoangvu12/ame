// Package wadpatch writes skin patches into League's game files with
// WadAlign and takes them back out. Nothing is written or restored while
// League's game process runs: it reads those files.
package wadpatch

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/hoangvu12/ame/internal/config"
	"github.com/hoangvu12/ame/internal/game"
	"github.com/hoangvu12/ame/internal/startup"
	"github.com/hoangvu12/ame/internal/wadalign"
	"github.com/hoangvu12/ame/internal/winproc"
)

// ErrGameRunning means League's game process exists, so its files cannot
// change.
var ErrGameRunning = errors.New("League is already running")

// ErrNothingPlaced means no package fit the game files.
var ErrNothingPlaced = errors.New("no skin fits the game files")

const lockTimeout = 10 * time.Second

var store = sync.OnceValue(func() *wadalign.Store {
	return wadalign.NewStore(filepath.Join(config.AmeDir, "wadalign"))
})

// GameRunning reports whether League's game process exists.
func GameRunning() bool {
	return winproc.IsRunning("League of Legends.exe")
}

// Applied reports whether a patch is in the game files.
func Applied() bool {
	return store().Applied()
}

func finalDir(gameDir string) string {
	return filepath.Join(gameDir, "DATA", "FINAL")
}

// Build builds one patch for the game in gameDir from packages (skin packages
// or extracted mod folders), placed in order, against the game's own bytes:
// an applied patch stays in the game files meanwhile. mapID is the coming
// game's map, 0 when unknown. leftOut holds each package that did not fit,
// with the reason.
func Build(gameDir string, mapID int, packages []string, cancelled func() bool) (p *wadalign.Patch, leftOut map[string]error, err error) {
	if store().Stale() {
		if err := Restore(); err != nil {
			return nil, nil, err
		}
	}
	b, err := wadalign.NewBuilder(finalDir(gameDir), mapID, cancelled)
	if err != nil {
		return nil, nil, err
	}
	leftOut = map[string]error{}
	for _, pkg := range packages {
		err := b.Add(pkg)
		switch {
		case errors.Is(err, wadalign.ErrGameFilesPatched):
			return nil, nil, fmt.Errorf("%w; repair League in the Riot Client", err)
		case errors.Is(err, wadalign.ErrCancelled):
			return nil, nil, err
		case err != nil:
			leftOut[pkg] = err
		}
	}
	p, err = b.Patch()
	if errors.Is(err, wadalign.ErrGameFilesPatched) {
		return nil, nil, fmt.Errorf("%w; repair League in the Riot Client", err)
	}
	if err != nil {
		return nil, nil, err
	}
	if len(p.Wads) == 0 {
		return nil, leftOut, ErrNothingPlaced
	}
	return p, leftOut, nil
}

// Write puts p into the game files in place of any applied patch, in one
// step: the game files never go without a patch in between.
func Write(p *wadalign.Patch) error {
	if GameRunning() {
		return ErrGameRunning
	}
	if err := startup.EnableRestore(); err != nil {
		wadalign.Logf("WadAlign: no restore at next logon: %v", err)
	}
	err := store().Apply(p, lockTimeout, GameRunning)
	if !store().Applied() {
		startup.DisableRestore()
	}
	if err != nil && GameRunning() {
		return fmt.Errorf("%w (%v)", ErrGameRunning, err)
	}
	return err
}

// Restore takes the applied patch out of the game files. While League's
// game runs it fails with ErrGameRunning; a game file that cannot be
// restored yet stays recorded for the next call.
func Restore() error {
	s := store()
	if !s.Applied() {
		return nil
	}
	if GameRunning() {
		return ErrGameRunning
	}
	current := ""
	if dir := game.FindGameDir(); dir != "" {
		current = finalDir(dir)
	}
	restored, err := s.Restore(lockTimeout, GameRunning, current)
	if err != nil {
		return err
	}
	if !restored {
		if GameRunning() {
			return ErrGameRunning
		}
		return errors.New("some game files cannot be restored yet")
	}
	startup.DisableRestore()
	return nil
}
