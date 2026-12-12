package server

import (
	"sync"
	"time"

	"github.com/hoangvu12/ame/internal/display"
)

var patchWatchPoll = 2 * time.Second

var (
	patchWatchMu   sync.Mutex
	patchWatching  bool
	patchWatchDone chan struct{}
)

func watchPatch() {
	patchWatchMu.Lock()
	defer patchWatchMu.Unlock()
	if patchWatching {
		return
	}
	patchWatching = true
	go runPatchWatch(gameRunning())
}

func runPatchWatch(sawGame bool) {
	for {
		time.Sleep(patchWatchPoll)
		patchWatchMu.Lock()
		if !patchApplied() {
			patchWatching = false
			if patchWatchDone != nil {
				close(patchWatchDone)
				patchWatchDone = nil
			}
			patchWatchMu.Unlock()
			return
		}
		patchWatchMu.Unlock()
		if gameRunning() {
			sawGame = true
			continue
		}
		if patchNeeded(sawGame) {
			continue
		}
		if sawGame {
			display.Log("WadAlign: League closed; restoring the game files")
		} else {
			display.Log("WadAlign: champion select ended without a game; restoring the game files")
		}
		HandleCleanup()
	}
}

func patchNeeded(sawGame bool) bool {
	phase, err := gameflowPhase()
	if err != nil {
		return clientRunning()
	}
	switch phase {
	case "GameStart", "InProgress", "Reconnect":
		return true
	case "ChampSelect", "WaitingForStats", "PreEndOfGame", "EndOfGame":
		return !sawGame
	}
	return false
}
