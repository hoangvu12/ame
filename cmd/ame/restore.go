package main

import (
	"errors"
	"time"

	"github.com/hoangvu12/ame/internal/startup"
	"github.com/hoangvu12/ame/internal/wadalign"
	"github.com/hoangvu12/ame/internal/wadpatch"
)

func runRestore() int {
	for wadpatch.GameRunning() {
		time.Sleep(5 * time.Second)
	}
	if !waitForInstanceLock(lockWaitTimeout) {
		return 0
	}
	if err := wadpatch.Restore(); err != nil && !errors.Is(err, wadalign.ErrRecordLost) {
		return 1
	}
	startup.DisableRestore()
	return 0
}
