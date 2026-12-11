package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// AgentFileName is the release asset name for this platform.
func AgentFileName() string {
	n := "rmm-agent-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		n += ".exe"
	}
	return n
}

// selfUpdate downloads the agent build the server hosts for this platform,
// verifies it, and swaps it in place of the running binary. The caller then
// restarts the process (see restartForUpdate).
func (a *Agent) selfUpdate(ctx context.Context, args map[string]string, out io.Writer) (int, error) {
	want := strings.ToLower(args["sha256"])
	file := args["file"]
	if file == "" {
		file = AgentFileName()
	}
	if file != AgentFileName() {
		return -1, fmt.Errorf("server offered %s but this agent is %s", file, AgentFileName())
	}
	if len(want) != 64 {
		return -1, errors.New("update job has no valid sha256")
	}
	exe, err := os.Executable()
	if err != nil {
		return -1, err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	fmt.Fprintf(out, "current version %s at %s\n", Version, exe)

	url := strings.TrimRight(a.cfg.Server, "/") + "/download/agent/" + file
	tc, err := a.cfg.tlsConfig()
	if err != nil {
		return -1, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if tc != nil {
		tr.TLSClientConfig = tc
	}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(dctx, "GET", url, nil)
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return -1, fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return -1, fmt.Errorf("download %s: HTTP %d", url, resp.StatusCode)
	}

	newPath := exe + ".new"
	f, err := os.OpenFile(newPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return -1, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 200<<20))
	f.Close()
	if err != nil {
		os.Remove(newPath)
		return -1, fmt.Errorf("download: %w", err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != want {
		os.Remove(newPath)
		return -1, fmt.Errorf("checksum mismatch (got %s, want %s) - update aborted", got[:12], want[:12])
	}
	fmt.Fprintf(out, "downloaded %d bytes, sha256 verified\n", n)

	// make sure the new binary actually runs on this machine before switching
	vctx, vcancel := context.WithTimeout(ctx, 20*time.Second)
	defer vcancel()
	vcmd := exec.CommandContext(vctx, newPath, "version")
	setProcAttrs(vcmd)
	vout, err := vcmd.Output()
	newVer := strings.TrimSpace(string(vout))
	if err != nil || newVer == "" {
		os.Remove(newPath)
		return -1, fmt.Errorf("new binary failed its self-test: %v", err)
	}
	if v := args["version"]; v != "" && v != newVer {
		os.Remove(newPath)
		return -1, fmt.Errorf("new binary reports %s, expected %s", newVer, v)
	}
	if newVer == Version {
		os.Remove(newPath)
		fmt.Fprintf(out, "already running %s, nothing to do\n", Version)
		return 0, errAlreadyCurrent
	}

	if err := swapBinary(exe, newPath); err != nil {
		os.Remove(newPath)
		return -1, fmt.Errorf("replace binary: %w", err)
	}
	fmt.Fprintf(out, "installed %s, restarting the agent service...\n", newVer)
	log.Printf("self-update: %s -> %s, restarting", Version, newVer)
	return 0, nil
}

var errAlreadyCurrent = errors.New("already current")

// cleanupOldBinary removes a previous version left behind by an update.
func CleanupOldBinary() {
	if exe, err := os.Executable(); err == nil {
		os.Remove(exe + ".old")
	}
}
