package server

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hoangvu12/ame/internal/config"
	"github.com/hoangvu12/ame/internal/wadalign"
	"github.com/hoangvu12/ame/internal/wadpatch"
)

func TestMain(m *testing.M) {
	gameRunning = func() bool { return false }
	patchApplied = func() bool { return false }
	buildPatch = func(string, int, []string, func() bool) (*wadalign.Patch, map[string]error, error) {
		panic("test reached the patch build")
	}
	writePatch = func(*wadalign.Patch) error { panic("test reached the game files") }
	restorePatch = func() error { panic("test reached the game files") }
	gameflowPhase = func() (string, error) { return "", errors.New("no client in tests") }
	clientRunning = func() bool { return false }
	gameMapID = func() (int, error) { return 0, errors.New("no client in tests") }
	dir, err := os.MkdirTemp("", "ame-server-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	config.AmeDir = dir
	config.SkinsDir = filepath.Join(dir, "skins")
	config.PenguDir = filepath.Join(dir, "pengu")
	config.CustomModsDir = filepath.Join(dir, "custom-mods")
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type gameStubs struct {
	game     atomic.Bool
	applied  atomic.Bool
	phase    atomic.Value
	probes   atomic.Int32
	restores atomic.Int32
}

func stubGame(t *testing.T, running, applied bool, phase string) *gameStubs {
	t.Helper()
	s := &gameStubs{}
	s.game.Store(running)
	s.applied.Store(applied)
	s.phase.Store(phase)
	oldRunning, oldApplied, oldRestore, oldPhase := gameRunning, patchApplied, restorePatch, gameflowPhase
	gameRunning = s.game.Load
	patchApplied = s.applied.Load
	restorePatch = func() error {
		if s.game.Load() {
			return wadpatch.ErrGameRunning
		}
		s.restores.Add(1)
		s.applied.Store(false)
		return nil
	}
	gameflowPhase = func() (string, error) {
		s.probes.Add(1)
		return s.phase.Load().(string), nil
	}
	setPreparedChampion("", false)
	t.Cleanup(func() {
		gameRunning, patchApplied, restorePatch, gameflowPhase = oldRunning, oldApplied, oldRestore, oldPhase
		setPreparedChampion("", false)
	})
	return s
}

// loopbackClient registers a server-side connection whose peer reads what
// the server sends, without the application connection handler.
func loopbackClient(t *testing.T) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		accepted <- conn
		<-release
	}))
	peer, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	conn := <-accepted
	clientsMu.Lock()
	clients[conn] = &sync.Mutex{}
	clientsMu.Unlock()
	t.Cleanup(func() {
		clientsMu.Lock()
		delete(clients, conn)
		clientsMu.Unlock()
		close(release)
		peer.Close()
		conn.Close()
		srv.Close()
	})
	return conn, peer
}

func readStatus(t *testing.T, peer *websocket.Conn) StatusMessage {
	t.Helper()
	peer.SetReadDeadline(time.Now().Add(3 * time.Second))
	var msg StatusMessage
	if err := peer.ReadJSON(&msg); err != nil {
		t.Fatalf("no status from the server: %v", err)
	}
	return msg
}

func TestDecideChange(t *testing.T) {
	cases := []struct {
		name string
		c    changeContext
		want changeVerdict
	}{
		{"nothing armed, no game", changeContext{stage: stageUnknown}, changeAllowed},
		{"nothing armed, League running", changeContext{gameRunning: true}, changeRefused},
		{"armed, League running: keep it", changeContext{gameRunning: true, armed: true}, changeKept},
		{"armed during champion select", changeContext{armed: true, stage: stageBefore}, changeAllowed},
		{"armed, champion select ended", changeContext{armed: true, stage: stageLaunching}, changeKept},
		{"armed, client silent", changeContext{armed: true, stage: stageUnknown}, changeKept},
	}
	for _, c := range cases {
		got, reason := decideChange(c.c)
		if got != c.want {
			t.Fatalf("%s: verdict=%d (%s), want %d", c.name, got, reason, c.want)
		}
		if got != changeAllowed && reason == "" {
			t.Fatalf("%s: blocked without a reason", c.name)
		}
	}
}

func TestLateChangeAsksTheClientOnlyWhenAnArmedSetIsAtStake(t *testing.T) {
	stubs := stubGame(t, false, false, "GameStart")
	if verdict, _ := lateChange("104", true); verdict != changeAllowed || stubs.probes.Load() != 0 {
		t.Fatalf("nothing armed: verdict=%d probes=%d", verdict, stubs.probes.Load())
	}
	stubs.applied.Store(true)
	setPreparedChampion("104", true)
	if verdict, _ := lateChange("104", true); verdict != changeKept || stubs.probes.Load() != 1 {
		t.Fatalf("armed for this champion: verdict=%d probes=%d", verdict, stubs.probes.Load())
	}
	// A set built for the champion the player swapped away from protects
	// nothing of theirs: trying the new one cannot cost the own skin.
	if verdict, _ := lateChange("238", true); verdict != changeAllowed {
		t.Fatalf("set for another champion protected: %d", verdict)
	}
}

// At 18:48 a swap to Anivia left a teammates-only set armed for her; the
// player's own skin was then kept out as a late change.
func TestSetWithoutTheOwnSkinNeverBlocksIt(t *testing.T) {
	stubGame(t, false, true, "GameStart")
	setPreparedChampion("34", false)
	if verdict, _ := lateChange("34", true); verdict != changeAllowed {
		t.Fatalf("own skin kept out by a teammates-only set: %d", verdict)
	}
	if verdict, _ := lateChange("34", false); verdict != changeKept {
		t.Fatalf("teammates-only change replaced the armed set too late: %d", verdict)
	}
	setPreparedChampion("34", true)
	if verdict, _ := lateChange("34", true); verdict != changeKept {
		t.Fatalf("armed own skin replaced too late: %d", verdict)
	}
}

func TestApplyKeepsTheArmedSetWhenTooLate(t *testing.T) {
	stubGame(t, false, true, "GameStart")
	setPreparedChampion("104", true)
	conn, peer := loopbackClient(t)
	handleApply(conn, "104", "104042", "", "Graves", "Skin", "")
	msg := readStatus(t, peer)
	if msg.Status != "kept" || !strings.Contains(msg.Message, "next match") {
		t.Fatalf("status=%+v", msg)
	}
}

func TestApplyWhileLeagueRunsNeverReachesTheGameFiles(t *testing.T) {
	stubGame(t, true, false, "InProgress")
	conn, peer := loopbackClient(t)
	handleApply(conn, "104", "104042", "", "Graves", "Skin", "")
	msg := readStatus(t, peer)
	if msg.Status != "error" || !strings.Contains(msg.Message, "League is already running") {
		t.Fatalf("status=%+v", msg)
	}
}

func TestCleanupRequestRestoresOnlyAfterTheGame(t *testing.T) {
	stubs := stubGame(t, true, true, "InProgress")
	done := fastPatchWatch(t)
	conn, peer := loopbackClient(t)
	handleCleanupRequest(conn)
	if msg := readStatus(t, peer); msg.Status != "cleanupDeclined" {
		t.Fatalf("status=%+v", msg)
	}
	stubs.phase.Store("WaitingForStats")
	stubs.game.Store(false)
	waitPatchWatch(t, done)
	if stubs.restores.Load() != 1 {
		t.Fatalf("restores=%d after the game, want 1", stubs.restores.Load())
	}
}

func TestEmptyPrefetchRestoresTheGameFiles(t *testing.T) {
	stubs := stubGame(t, false, true, "ChampSelect")
	handlePrefetch(nil, "104", "0", "", "", "", "", selectionRevision.Load())
	if stubs.restores.Load() != 1 {
		t.Fatalf("an empty selection before the match: restores=%d, want 1", stubs.restores.Load())
	}
}

func TestServerNeverSuspendsTheGame(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range parsed.Imports {
			if strings.Contains(spec.Path.Value, "internal/suspend") {
				t.Fatalf("%s imports the game suspender", file)
			}
		}
	}
}
