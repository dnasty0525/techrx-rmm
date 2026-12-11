//go:build windows

package agent

import (
	"fmt"
	"os"
	"os/exec"
	"time"
)

// swapBinary: Windows can't overwrite a running .exe, but it can rename it.
func swapBinary(exe, newPath string) error {
	_ = os.Remove(exe + ".old")
	if err := os.Rename(exe, exe+".old"); err != nil {
		return err
	}
	if err := os.Rename(newPath, exe); err != nil {
		_ = os.Rename(exe+".old", exe) // roll back
		return err
	}
	return nil
}

// restartForUpdate asks Task Scheduler (not this process) to restart the
// "RMM Agent" task, via a one-off helper task. A child process of ours would
// be killed together with the agent when the task stops.
func restartForUpdate() {
	at := time.Now().Add(2 * time.Minute).Format("15:04")
	ps := `Start-Sleep 2; Stop-ScheduledTask -TaskName 'RMM Agent'; Start-Sleep 2; Start-ScheduledTask -TaskName 'RMM Agent'; ` +
		`Unregister-ScheduledTask -TaskName 'RMM Agent Restart' -Confirm:$false`
	create := exec.Command("schtasks", "/Create", "/F", "/TN", "RMM Agent Restart", "/RU", "SYSTEM", "/SC", "ONCE", "/ST", at,
		"/TR", fmt.Sprintf(`powershell.exe -NoProfile -WindowStyle Hidden -Command "%s"`, ps))
	setProcAttrs(create)
	if err := create.Run(); err == nil {
		run := exec.Command("schtasks", "/Run", "/TN", "RMM Agent Restart")
		setProcAttrs(run)
		if run.Run() == nil {
			return // the helper task stops and restarts us
		}
	}
	// fallback: exit; the task's restart-on-failure setting brings us back
	os.Exit(1)
}
