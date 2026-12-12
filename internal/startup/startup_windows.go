//go:build windows

package startup

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

const (
	taskName        = "ame"
	restoreTaskName = "ame-restore"
)

// Enable creates a Windows Task Scheduler task to run ame.exe at user logon
// with highest privileges (avoids UAC prompt).
func Enable() error {
	return createLogonTask(taskName, "--minimized")
}

// Disable removes the scheduled task.
func Disable() error {
	deleteTask(taskName)
	return nil
}

// EnableRestore creates a task that runs ame with --restore at the next
// logon, so game files a patch is in are put back even if ame never runs
// again.
func EnableRestore() error {
	return createLogonTask(restoreTaskName, "--restore")
}

// DisableRestore removes the task EnableRestore creates.
func DisableRestore() {
	deleteTask(restoreTaskName)
}

func createLogonTask(name, flag string) error {
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %w", err)
	}
	deleteTask(name)
	cmd := exec.Command("schtasks", "/create",
		"/tn", name,
		"/tr", fmt.Sprintf(`"%s" %s`, exePath, flag),
		"/sc", "onlogon",
		"/rl", "highest",
		"/f",
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("schtasks create failed: %s", strings.TrimSpace(string(output)))
	}
	return nil
}

func deleteTask(name string) {
	cmd := exec.Command("schtasks", "/delete", "/tn", name, "/f")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Run()
}

// IsEnabled checks if the scheduled task exists.
func IsEnabled() bool {
	cmd := exec.Command("schtasks", "/query", "/tn", taskName)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Run() == nil
}
