package server

import (
	"testing"
	"time"
)

func fastPatchWatch(t *testing.T) chan struct{} {
	t.Helper()
	done := make(chan struct{})
	oldPoll := patchWatchPoll
	patchWatchPoll = 5 * time.Millisecond
	patchWatchMu.Lock()
	patchWatchDone = done
	patchWatchMu.Unlock()
	t.Cleanup(func() { patchWatchPoll = oldPoll })
	return done
}

func waitPatchWatch(t *testing.T, done chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the patch watcher never stopped")
	}
}

func TestPatchNeeded(t *testing.T) {
	cases := []struct {
		phase   string
		sawGame bool
		want    bool
	}{
		{"ChampSelect", false, true},
		{"GameStart", false, true},
		{"Reconnect", true, true},
		{"InProgress", true, true},
		{"WaitingForStats", true, false},
		{"EndOfGame", true, false},
		{"Lobby", false, false},
		{"Matchmaking", false, false},
		{"ReadyCheck", false, false},
		{"None", false, false},
	}
	for _, c := range cases {
		stubGame(t, false, true, c.phase)
		if got := patchNeeded(c.sawGame); got != c.want {
			t.Errorf("phase %s after a game=%v: needed=%v, want %v", c.phase, c.sawGame, got, c.want)
		}
	}
}

func TestWatcherRestoresAfterADodge(t *testing.T) {
	stubs := stubGame(t, false, true, "Lobby")
	done := fastPatchWatch(t)
	watchPatch()
	waitPatchWatch(t, done)
	if stubs.restores.Load() != 1 {
		t.Fatalf("restores=%d, want 1", stubs.restores.Load())
	}
}

func TestCleanupDuringAMatchRestoresAfterIt(t *testing.T) {
	stubs := stubGame(t, true, true, "InProgress")
	done := fastPatchWatch(t)
	HandleCleanup()
	stubs.phase.Store("EndOfGame")
	stubs.game.Store(false)
	waitPatchWatch(t, done)
	if stubs.restores.Load() != 1 {
		t.Fatalf("restores=%d after the game, want 1", stubs.restores.Load())
	}
}
