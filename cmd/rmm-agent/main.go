// Command rmm-agent is the endpoint agent and technician tunnel client.
//
//	rmm-agent install -server https://rmm.example.com -key enr_...   (as admin/root)
//	rmm-agent run                                                    (service entry point)
//	rmm-agent uninstall
//	rmm-agent status
//	rmm-agent connect -server https://rmm.example.com -token rmm_... -device 12 -port 3389 [-launch]
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/dnasty0525/techrx-rmm/internal/agent"
)

func usage() {
	fmt.Fprintf(os.Stderr, `rmm-agent %s

Commands:
  install    -server URL -key ENROLLMENT_KEY [-ca-file ca.pem]   install as a service and enroll
  run        run in the foreground (used by the service)
  uninstall  remove the service (keeps the config unless -purge)
  status     show configuration
  connect    forward a local port to a device through the RMM (RDP/SSH/VNC/web UIs)
  version
`, agent.Version)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "install":
		cmdInstall(os.Args[2:])
	case "run":
		cmdRun()
	case "uninstall":
		fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
		purge := fs.Bool("purge", false, "also delete config and device token")
		fs.Parse(os.Args[2:])
		agent.UninstallService()
		if *purge {
			os.RemoveAll(agent.ConfigDir())
		}
		fmt.Println("RMM agent removed.")
	case "status":
		c, err := agent.LoadConfig()
		if err != nil {
			fmt.Println("not configured:", err)
			os.Exit(1)
		}
		fmt.Printf("server:   %s\nagent id: %s\nenrolled: %v\nconfig:   %s\nlog:      %s\n", c.Server, c.AgentID, c.DeviceToken != "", agent.ConfigPath(), agent.LogPath())
	case "connect":
		cmdConnect(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Println(agent.Version)
	default:
		usage()
		os.Exit(2)
	}
}

func cmdInstall(args []string) {
	fs := flag.NewFlagSet("install", flag.ExitOnError)
	server := fs.String("server", "", "RMM server URL, e.g. https://rmm.example.com")
	key := fs.String("key", "", "client enrollment key")
	ca := fs.String("ca-file", "", "PEM file with a private CA to trust (optional)")
	fs.Parse(args)
	if *server == "" || *key == "" {
		fmt.Fprintln(os.Stderr, "install requires -server and -key")
		os.Exit(2)
	}
	if !strings.HasPrefix(*server, "https://") && !strings.HasPrefix(*server, "http://localhost") && !strings.HasPrefix(*server, "http://127.") {
		fmt.Fprintln(os.Stderr, "warning: server is not https — agent traffic will not be encrypted")
	}
	// copy ourselves to the standard location
	self, _ := os.Executable()
	dst := agent.DefaultInstallPath()
	if abs, _ := filepath.Abs(self); !strings.EqualFold(abs, dst) {
		if err := copyFile(self, dst); err != nil {
			log.Fatalf("copy agent to %s: %v (run as administrator/root)", dst, err)
		}
	}
	cfg, err := agent.LoadConfig()
	if err != nil {
		cfg = &agent.Config{}
	}
	cfg.Server = strings.TrimRight(*server, "/")
	cfg.EnrollmentKey = *key
	cfg.CAFile = *ca
	if err := cfg.Save(); err != nil {
		log.Fatalf("save config: %v (run as administrator/root)", err)
	}
	if err := agent.InstallService(dst); err != nil {
		log.Fatalf("install service: %v", err)
	}
	fmt.Println("RMM agent installed and started. It will appear in the console within a minute.")
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	out.Close()
	os.Remove(dst) // Windows can't rename over an existing file
	return os.Rename(tmp, dst)
}

// rotatingLog keeps the agent log under ~5 MB.
type rotatingLog struct{ path string }

func (r rotatingLog) Write(p []byte) (int, error) {
	if st, err := os.Stat(r.path); err == nil && st.Size() > 5<<20 {
		os.Rename(r.path, r.path+".1")
	}
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return len(p), nil
	}
	defer f.Close()
	return f.Write(p)
}

func cmdRun() {
	os.MkdirAll(agent.ConfigDir(), 0o700)
	log.SetOutput(io.MultiWriter(os.Stderr, rotatingLog{agent.LogPath()}))
	cfg, err := agent.LoadConfig()
	if err != nil {
		log.Fatalf("no config (%v) — run 'rmm-agent install' first", err)
	}
	if cfg.AgentID == "" {
		cfg.Save()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	agent.CleanupOldBinary()
	log.Printf("rmm-agent %s starting, server %s", agent.Version, cfg.Server)
	agent.New(cfg).Run(ctx)
}

func cmdConnect(args []string) {
	fs := flag.NewFlagSet("connect", flag.ExitOnError)
	var o agent.ConnectOptions
	fs.StringVar(&o.Server, "server", os.Getenv("RMM_SERVER"), "RMM server URL")
	fs.StringVar(&o.Token, "token", os.Getenv("RMM_TOKEN"), "API token (create one under Settings > API tokens)")
	fs.Int64Var(&o.DeviceID, "device", 0, "device id")
	fs.IntVar(&o.Port, "port", 3389, "remote port (3389 RDP, 5900 VNC, 22 SSH, 443 web UI...)")
	fs.StringVar(&o.Host, "host", "", "remote host as seen from the device (default: the device itself)")
	fs.StringVar(&o.Local, "local", "127.0.0.1:0", "local listen address")
	fs.BoolVar(&o.Launch, "launch", false, "launch the matching client (mstsc for RDP)")
	fs.StringVar(&o.CAFile, "ca-file", "", "private CA PEM (optional)")
	fs.Parse(args)
	if o.Server == "" || o.Token == "" || o.DeviceID == 0 {
		fmt.Fprintln(os.Stderr, "connect requires -server, -token and -device (or RMM_SERVER / RMM_TOKEN env vars)")
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := agent.Connect(ctx, o); err != nil {
		log.Fatal(err)
	}
}
