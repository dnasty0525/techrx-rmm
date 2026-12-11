package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/proto"
)

const maxOutput = 256 << 10

func defaultShell() string {
	if runtime.GOOS == "windows" {
		return "powershell"
	}
	if _, err := exec.LookPath("bash"); err == nil {
		return "bash"
	}
	return "sh"
}

// scriptCommand writes body to a temp file and returns the command to run it.
func scriptCommand(ctx context.Context, shell, body string) (*exec.Cmd, func(), error) {
	if shell == "" {
		shell = defaultShell()
	}
	dir, err := os.MkdirTemp("", "rmmjob")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	var name string
	var args []string
	switch shell {
	case "powershell", "pwsh":
		f := filepath.Join(dir, "job.ps1")
		// UTF-8 BOM so Windows PowerShell 5.1 reads non-ASCII correctly
		prelude := "\uFEFF$ProgressPreference='SilentlyContinue'\n[Console]::OutputEncoding=[Text.Encoding]::UTF8\n"
		if err := os.WriteFile(f, []byte(prelude+body), 0o600); err != nil {
			cleanup()
			return nil, nil, err
		}
		exe := "powershell.exe"
		if shell == "pwsh" || runtime.GOOS != "windows" {
			exe = "pwsh"
		}
		name, args = exe, []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", f}
	case "cmd":
		f := filepath.Join(dir, "job.cmd")
		os.WriteFile(f, []byte("@echo off\r\n"+strings.ReplaceAll(body, "\n", "\r\n")), 0o600)
		name, args = "cmd.exe", []string{"/d", "/c", f}
	case "bash", "sh", "zsh":
		f := filepath.Join(dir, "job.sh")
		os.WriteFile(f, []byte(body), 0o700)
		name, args = "/bin/"+shell, []string{f}
		if p, err := exec.LookPath(shell); err == nil {
			name = p
		}
	case "python":
		f := filepath.Join(dir, "job.py")
		os.WriteFile(f, []byte(body), 0o600)
		name = "python3"
		if runtime.GOOS == "windows" {
			name = "python"
		}
		args = []string{f}
	default:
		cleanup()
		return nil, nil, fmt.Errorf("unsupported shell %q", shell)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "RMM_AGENT=1")
	setProcAttrs(cmd)
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 5 * time.Second
	return cmd, cleanup, nil
}

// streamWriter collects output and forwards chunks to the server.
type streamWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	pending bytes.Buffer
	flush   func(string)
}

func (w *streamWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf.Len() < maxOutput {
		w.buf.Write(p)
	}
	w.pending.Write(p)
	if w.pending.Len() > 8<<10 {
		w.flushLocked()
	}
	return len(p), nil
}

func (w *streamWriter) flushLocked() {
	if w.pending.Len() > 0 && w.flush != nil {
		w.flush(strings.ToValidUTF8(w.pending.String(), "?"))
	}
	w.pending.Reset()
}

func (w *streamWriter) Flush() {
	w.mu.Lock()
	w.flushLocked()
	w.mu.Unlock()
}

func (w *streamWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.ToValidUTF8(w.buf.String(), "?")
}

// runScript executes and streams output. Returns exit code.
func (a *Agent) runScript(ctx context.Context, jobID int64, shell, body string, timeout time.Duration, out *streamWriter) (int, error) {
	if timeout <= 0 {
		timeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd, cleanup, err := scriptCommand(ctx, shell, body)
	if err != nil {
		return -1, err
	}
	defer cleanup()
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Stdin = nil
	done := make(chan struct{})
	go func() { // periodic flush for live output
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				out.Flush()
			}
		}
	}()
	err = cmd.Run()
	close(done)
	out.Flush()
	if ctx.Err() == context.DeadlineExceeded {
		return -1, fmt.Errorf("timeout after %s", timeout)
	}
	if ctx.Err() == context.Canceled {
		return -1, errors.New("canceled")
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

func (a *Agent) runJob(parent context.Context, j proto.Job) {
	ctx, cancel := context.WithCancel(parent)
	a.jobsMu.Lock()
	a.jobs[j.ID] = cancel
	a.jobsMu.Unlock()
	defer func() {
		cancel()
		a.jobsMu.Lock()
		delete(a.jobs, j.ID)
		a.jobsMu.Unlock()
	}()
	started := time.Now().Unix()
	out := &streamWriter{flush: func(chunk string) {
		a.send(proto.TJobOutput, proto.JobOutput{JobID: j.ID, Chunk: chunk})
	}}
	timeout := time.Duration(j.TimeoutSec) * time.Second
	var code int
	var err error
	restartAfter := false
	log.Printf("job #%d (%s) started", j.ID, j.Kind)
	switch j.Kind {
	case proto.JobScript:
		code, err = a.runScript(ctx, j.ID, j.Shell, j.Script, timeout, out)
	case proto.JobInstall:
		shell, body, berr := installScript(j.Args)
		if berr != nil {
			code, err = -1, berr
		} else {
			code, err = a.runScript(ctx, j.ID, shell, body, timeout, out)
		}
	case proto.JobInventory:
		a.sendInventory()
		fmt.Fprintln(out, "inventory collected and sent")
	case proto.JobSecurityScan:
		a.sendSecurity()
		fmt.Fprintln(out, "security status collected and sent")
	case proto.JobPatchScan:
		var pl proto.PatchList
		pl, err = a.scanPatches(ctx, out)
		if err == nil {
			pl.JobID = j.ID
			a.send(proto.TPatchList, pl)
			fmt.Fprintf(out, "%d updates available, reboot required: %v\n", len(pl.Patches), pl.RebootRequired)
		} else {
			code = -1
		}
	case proto.JobPatchInstall:
		code, err = a.installPatches(ctx, j, out)
		// rescan so the server can reconcile what actually got installed
		if pl, serr := a.scanPatches(ctx, io.Discard); serr == nil {
			pl.JobID = j.ID
			a.send(proto.TPatchList, pl)
		}
		if j.Reboot && err == nil && code == 0 {
			fmt.Fprintln(out, "rebooting in 60 seconds as requested by policy")
			go func() { time.Sleep(60 * time.Second); reboot() }()
		}
	case proto.JobUpdateAgent:
		code, err = a.selfUpdate(ctx, j.Args, out)
		if err == errAlreadyCurrent {
			err = nil
		} else if err == nil {
			restartAfter = true
		}
	case proto.JobReboot:
		fmt.Fprintln(out, "rebooting in 15 seconds")
		go func() { time.Sleep(15 * time.Second); reboot() }()
	default:
		code, err = -1, fmt.Errorf("unsupported job kind %q", j.Kind)
	}
	out.Flush()
	res := proto.JobResult{JobID: j.ID, ExitCode: code, Output: out.String(), Started: started, Finished: time.Now().Unix()}
	if err != nil {
		res.Error = err.Error()
	}
	if serr := a.send(proto.TJobResult, res); serr != nil {
		log.Printf("job #%d: could not report result: %v", j.ID, serr)
	}
	log.Printf("job #%d finished (exit %d, err %v)", j.ID, code, err)
	if restartAfter {
		time.Sleep(2 * time.Second) // let the result reach the server
		restartForUpdate()
	}
}

func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// installScript builds a package-manager install command.
func installScript(args map[string]string) (shell, body string, err error) {
	mgr, pkg, u := args["manager"], args["package"], args["url"]
	switch {
	case u != "" && runtime.GOOS == "windows":
		silent := args["silent_args"]
		return "powershell", fmt.Sprintf(`$u=%s; $ext=[IO.Path]::GetExtension(([uri]$u).AbsolutePath).ToLower()
$f=Join-Path $env:TEMP ("rmm-install"+$ext)
Invoke-WebRequest -UseBasicParsing $u -OutFile $f
if ($ext -eq '.msi') { $p=Start-Process msiexec.exe -ArgumentList '/i',('"'+$f+'"'),'/qn','/norestart' -Wait -PassThru }
else { $a=%s; if(-not $a){$a='/S'}; $p=Start-Process $f -ArgumentList $a -Wait -PassThru }
Remove-Item $f -Force -ErrorAction SilentlyContinue
"Installer exit code: $($p.ExitCode)"; if ($p.ExitCode -notin 0,3010) { exit $p.ExitCode }`, psQuote(u), psQuote(silent)), nil
	case u != "" && runtime.GOOS == "darwin":
		return "bash", fmt.Sprintf(`set -e; f=$(mktemp /tmp/rmmXXXX).pkg; curl -fsSL %s -o "$f"; installer -pkg "$f" -target /; rm -f "$f"`, shQuote(u)), nil
	case u != "":
		return "", "", errors.New("URL installs on Linux: use the package manager instead")
	}
	if pkg == "" {
		return "", "", errors.New("package required")
	}
	switch mgr {
	case "", "winget":
		if runtime.GOOS != "windows" {
			return "", "", errors.New("winget is Windows only")
		}
		return "powershell", wingetLocator + fmt.Sprintf(`& $wg install --id %s -e --silent --scope machine --accept-package-agreements --accept-source-agreements --disable-interactivity
exit $LASTEXITCODE`, psQuote(pkg)), nil
	case "choco":
		return "powershell", fmt.Sprintf("choco install %s -y --no-progress; exit $LASTEXITCODE", psQuote(pkg)), nil
	case "apt":
		return "bash", "export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y " + shQuote(pkg), nil
	case "dnf", "yum":
		return "bash", mgr + " install -y " + shQuote(pkg), nil
	case "brew":
		// Homebrew refuses to run as root; run as the console user
		return "bash", `u=$(stat -f%Su /dev/console); sudo -u "$u" -i brew install ` + shQuote(pkg), nil
	}
	return "", "", fmt.Errorf("unknown package manager %q", mgr)
}

// winget isn't on PATH for SYSTEM; locate the App Installer binary.
const wingetLocator = `$wg = (Get-Command winget.exe -ErrorAction SilentlyContinue).Source
if (-not $wg) { $wg = Get-ChildItem "$env:ProgramFiles\WindowsApps\Microsoft.DesktopAppInstaller_*_x64__8wekyb3d8bbwe\winget.exe" -ErrorAction SilentlyContinue | Sort-Object FullName -Descending | Select-Object -First 1 -ExpandProperty FullName }
if (-not $wg) { Write-Error "winget not found (install App Installer)"; exit 1 }
`

// runCapture runs a command and returns trimmed combined output.
func runCapture(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	setProcAttrs(cmd)
	b, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(b)), err
}

// powershell runs an inline script and returns stdout.
func powershell(ctx context.Context, timeout time.Duration, script string) (string, error) {
	return runCapture(ctx, timeout, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-Command", "$ProgressPreference='SilentlyContinue';[Console]::OutputEncoding=[Text.Encoding]::UTF8;"+script)
}
