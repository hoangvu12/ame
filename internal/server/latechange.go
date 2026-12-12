package server

import (
	"fmt"

	"github.com/gorilla/websocket"
	"github.com/hoangvu12/ame/internal/display"
	"github.com/hoangvu12/ame/internal/lcu"
	"github.com/hoangvu12/ame/internal/wadpatch"
)

var (
	gameRunning   = wadpatch.GameRunning
	patchApplied  = wadpatch.Applied
	buildPatch    = wadpatch.Build
	writePatch    = wadpatch.Write
	restorePatch  = wadpatch.Restore
	gameflowPhase = lcu.GameflowPhase
	clientRunning = lcu.IsClientRunning
	gameMapID     = lcu.GameflowMapID
)

type launchStage int

const (
	stageUnknown launchStage = iota
	stageBefore
	stageLaunching
)

func probeLaunchStage() launchStage {
	phase, err := gameflowPhase()
	if err != nil {
		return stageUnknown
	}
	switch phase {
	case "GameStart", "InProgress", "Reconnect":
		return stageLaunching
	}
	return stageBefore
}

type changeVerdict int

const (
	changeAllowed changeVerdict = iota
	changeKept                  // the set armed for this match stays; the change waits
	changeRefused               // League runs and no usable set is armed for it
)

// changeContext is everything decideChange weighs.
type changeContext struct {
	gameRunning bool
	armed       bool
	stage       launchStage
}

func decideChange(c changeContext) (changeVerdict, string) {
	if c.gameRunning {
		if c.armed {
			return changeKept, "League is already running"
		}
		return changeRefused, "League is already running"
	}
	if !c.armed {
		return changeAllowed, ""
	}
	switch c.stage {
	case stageLaunching:
		return changeKept, "champion select has ended"
	case stageUnknown:
		return changeKept, "the League client did not say whether champion select has ended"
	}
	return changeAllowed, ""
}

var (
	preparedChampionID string
	preparedOwnSkin    bool
)

func protectsPrepared(championID string, ownSkin bool) bool {
	stateMu.Lock()
	prepared, preparedOwn := preparedChampionID, preparedOwnSkin
	stateMu.Unlock()
	if prepared == "" || championID == "" || championID == "0" {
		return true
	}
	return prepared == championID && (preparedOwn || !ownSkin)
}

func setPreparedChampion(championID string, ownSkin bool) {
	stateMu.Lock()
	preparedChampionID, preparedOwnSkin = championID, ownSkin
	stateMu.Unlock()
}

func lateChange(championID string, ownSkin bool) (changeVerdict, string) {
	c := changeContext{
		gameRunning: gameRunning(),
		armed:       patchApplied() && protectsPrepared(championID, ownSkin),
	}
	if !c.gameRunning && c.armed {
		c.stage = probeLaunchStage()
	}
	return decideChange(c)
}

func reportBlockedChange(conn *websocket.Conn, source string, verdict changeVerdict, reason string) {
	switch verdict {
	case changeKept:
		display.Log(fmt.Sprintf("%s: keeping the skins prepared for this match (%s); the change applies next match", source, reason))
		sendStatus(conn, "kept", fmt.Sprintf("Keeping the skins prepared for this match (%s). Changes this late apply next match.", reason))
	case changeRefused:
		display.Log(fmt.Sprintf("%s: skins cannot change now: %s", source, reason))
		sendStatus(conn, "error", fmt.Sprintf("%s, so this match runs without these skins. They apply from the next match.", reason))
	}
}

func handleCleanupRequest(conn *websocket.Conn) {
	if gameRunning() {
		display.Log("WadAlign: cleanup request declined while League is running; the patch comes out when the game ends")
		// Its own status, so the plugin can undo the optimistic "skins off"
		// it set when sending the request; a "kept" can also answer a
		// selection.
		sendStatus(conn, "cleanupDeclined", "Skins cannot change during a match. Changes apply next match.")
		watchPatch()
		return
	}
	HandleCleanup()
}
