// Command rmm-server runs the RMM backend and web console.
//
//	rmm-server [-listen :8443] [-data ./data] [-tls-cert c.pem -tls-key k.pem] [-agents ./dist]
//	rmm-server reset-password -data ./data -email you@example.com
package main

import (
	"bufio"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/dnasty0525/techrx-rmm/internal/server"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "reset-password" {
		resetPassword(os.Args[2:])
		return
	}
	cfg := server.Config{}
	flag.StringVar(&cfg.Listen, "listen", ":8443", "listen address")
	flag.StringVar(&cfg.DataDir, "data", "./data", "data directory")
	flag.StringVar(&cfg.TLSCert, "tls-cert", "", "TLS certificate (PEM). Omit when behind a TLS reverse proxy")
	flag.StringVar(&cfg.TLSKey, "tls-key", "", "TLS private key (PEM)")
	flag.StringVar(&cfg.AgentDistDir, "agents", "./dist", "directory holding built agent binaries served at /download/agent/")
	flag.BoolVar(&cfg.InsecureDev, "insecure-dev", false, "allow login cookies over plain HTTP (local testing only)")
	flag.Parse()
	log.Printf("rmm-server %s", server.Version)

	s, err := server.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		<-sig
		log.Print("shutting down…")
		s.Shutdown() // flushes state.json and metrics.gob
		close(done)
	}()
	if err := s.Run(); err != nil {
		log.Fatal(err)
	}
	<-done // Run returns as soon as shutdown starts; wait for the final save
	log.Print("data saved, bye")
}

func resetPassword(args []string) {
	fs := flag.NewFlagSet("reset-password", flag.ExitOnError)
	data := fs.String("data", "./data", "data directory")
	email := fs.String("email", "", "user email")
	fs.Parse(args)
	fmt.Print("New password (min 10 chars): ")
	pw, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	pw = strings.TrimSpace(pw)
	if err := server.ResetPassword(*data, *email, pw); err != nil {
		log.Fatal(err)
	}
	fmt.Println("Password updated. (Stop the server before running this, or restart it afterwards.)")
}
