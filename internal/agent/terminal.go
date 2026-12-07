package agent

import (
	"io"
	"log"
	"os"
	"os/exec"
	"runtime"
	"sync"

	"github.com/dnasty0525/techrx-rmm/internal/proto"
)

// termSession is a pipe-based interactive shell. There is no PTY, so
// full-screen programs (vim, top) won't render, but normal command-line
// work, PowerShell and bash all behave.
type termSession struct {
	ch    uint64
	cmd   *exec.Cmd
	stdin io.WriteCloser
	once  sync.Once
}

func (t *termSession) write(b []byte) {
	t.stdin.Write(b)
}

func (t *termSession) close() {
	t.once.Do(func() {
		t.stdin.Close()
		killTree(t.cmd)
	})
}

func shellForTerminal(want string) (string, []string) {
	if runtime.GOOS == "windows" {
		if want == "cmd" {
			return "cmd.exe", []string{"/q"}
		}
		// "-Command -" reads commands from stdin line by line
		return "powershell.exe", []string{"-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", "-"}
	}
	if want == "sh" {
		return "/bin/sh", []string{"-i"}
	}
	if p, err := exec.LookPath("bash"); err == nil {
		return p, []string{"--noprofile", "--norc", "-i"}
	}
	return "/bin/sh", []string{"-i"}
}

func (a *Agent) openTerminal(t proto.TermOpen) {
	name, args := shellForTerminal(t.Shell)
	cmd := exec.Command(name, args...)
	setProcAttrs(cmd)
	cmd.Env = append(os.Environ(), "TERM=dumb", "PS1=\\u@\\h:\\w\\$ ")
	if home, err := os.UserHomeDir(); err == nil {
		cmd.Dir = home
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		a.send(proto.TTermClosed, proto.ChannelRef{Channel: t.Channel, Error: err.Error()})
		return
	}
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		a.send(proto.TTermClosed, proto.ChannelRef{Channel: t.Channel, Error: err.Error()})
		return
	}
	sess := &termSession{ch: t.Channel, cmd: cmd, stdin: stdin}
	a.chMu.Lock()
	a.terms[t.Channel] = sess
	a.chMu.Unlock()
	log.Printf("terminal %d opened (%s)", t.Channel, name)

	host, _ := os.Hostname()
	banner := "Connected to " + host + " — " + name + " (no PTY: interactive full-screen apps are not supported)\r\n"
	a.sendBinary(proto.EncodeBinary(proto.BTermData, t.Channel, []byte(banner)))
	go func() {
		buf := make([]byte, 16<<10)
		for {
			n, err := pr.Read(buf)
			if n > 0 {
				if a.sendBinary(proto.EncodeBinary(proto.BTermData, t.Channel, buf[:n])) != nil {
					sess.close()
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	err = cmd.Wait()
	pw.Close()
	a.chMu.Lock()
	delete(a.terms, t.Channel)
	a.chMu.Unlock()
	msg := "shell exited"
	if err != nil {
		msg = err.Error()
	}
	a.send(proto.TTermClosed, proto.ChannelRef{Channel: t.Channel, Error: msg})
	log.Printf("terminal %d closed", t.Channel)
}

func (a *Agent) closeTerminal(ch uint64) {
	a.chMu.Lock()
	t := a.terms[ch]
	a.chMu.Unlock()
	if t != nil {
		t.close()
	}
}
