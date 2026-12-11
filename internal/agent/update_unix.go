//go:build !windows

package agent

import (
	"os"
)

// swapBinary atomically replaces the running executable. The running
// process keeps its open inode, so this is safe on Linux and macOS.
func swapBinary(exe, newPath string) error {
	_ = os.Remove(exe + ".old")
	_ = os.Link(exe, exe+".old") // keep a copy for manual rollback
	return os.Rename(newPath, exe)
}

// restartForUpdate exits; systemd (Restart=always) and launchd (KeepAlive)
// start the new binary straight away.
func restartForUpdate() {
	os.Exit(0)
}
