package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/proto"
	"github.com/dnasty0525/techrx-rmm/internal/store"
)

// Version is the server's release version, stamped at build time with
// -ldflags "-X github.com/dnasty0525/techrx-rmm/internal/server.Version=v1.2.3".
// Release builds ship agents with the same version, so it doubles as the
// "latest agent" version.
var Version = "dev"

func agentFile(goos, goarch string) string {
	n := "rmm-agent-" + goos + "-" + goarch
	if goos == "windows" {
		n += ".exe"
	}
	return n
}

type distInfo struct {
	mod  time.Time
	size int64
	sum  string
}

var distCache sync.Map // path -> distInfo

// distChecksum returns the sha256 of a hosted agent binary (cached by mtime).
func (s *Server) distChecksum(file string) (string, error) {
	if s.cfg.AgentDistDir == "" {
		return "", errors.New("server has no -agents directory configured")
	}
	p := filepath.Join(s.cfg.AgentDistDir, file)
	st, err := os.Stat(p)
	if err != nil {
		return "", fmt.Errorf("agent build %s is not on the server (re-run the server installer)", file)
	}
	if v, ok := distCache.Load(p); ok {
		if d := v.(distInfo); d.mod.Equal(st.ModTime()) && d.size == st.Size() {
			return d.sum, nil
		}
	}
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	distCache.Store(p, distInfo{st.ModTime(), st.Size(), sum})
	return sum, nil
}

// updateAvailable reports whether a device runs an older agent than the
// server can provide.
func (s *Server) updateAvailable(d *store.Device) bool {
	if Version == "dev" || d.AgentVersion == "" || d.AgentVersion == Version || d.OS == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(s.cfg.AgentDistDir, agentFile(d.OS, d.Arch)))
	return err == nil
}

// queueAgentUpdate creates an update_agent job for one device.
func (s *Server) queueAgentUpdate(by string, deviceID int64) (int64, error) {
	var d store.Device
	var ok bool
	s.db.View(func(st *store.State) {
		if x := st.Devices[deviceID]; x != nil {
			d, ok = *x, true
		}
	})
	if !ok {
		return 0, errors.New("unknown device")
	}
	file := agentFile(d.OS, d.Arch)
	sum, err := s.distChecksum(file)
	if err != nil {
		return 0, err
	}
	args := map[string]string{"file": file, "sha256": sum}
	if Version != "dev" {
		args["version"] = Version
	}
	return s.createJob(by, store.Job{DeviceID: deviceID, Kind: proto.JobUpdateAgent, Args: args, TimeoutSec: 900})
}

func (s *Server) handleUpdateAgents(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DeviceIDs   []int64 `json:"device_ids"`
		AllOutdated bool    `json:"all_outdated"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	targets := in.DeviceIDs
	if in.AllOutdated {
		s.db.View(func(st *store.State) {
			for _, d := range st.Devices {
				if s.updateAvailable(d) {
					targets = append(targets, d.ID)
				}
			}
		})
	}
	var ids []int64
	var errs []string
	for _, id := range targets {
		jid, err := s.queueAgentUpdate(userFrom(r).Email, id)
		if err != nil {
			errs = append(errs, fmt.Sprintf("device %d: %v", id, err))
			continue
		}
		ids = append(ids, jid)
	}
	s.audit(r, "agent_update", fmt.Sprintf("%d devices", len(ids)), Version)
	if errs == nil {
		errs = []string{}
	}
	writeJSON(w, 200, map[string]any{"job_ids": ids, "errors": errs, "version": Version})
}

// autoUpdateAgents (Settings > General) rolls new agents out gradually:
// at most 25 online devices per run, and each device at most every 6 hours.
func (s *Server) autoUpdateAgents() {
	var on bool
	s.db.View(func(st *store.State) { on = st.Settings.AutoUpdateAgents })
	if !on || Version == "dev" {
		return
	}
	cutoff := time.Now().Add(-6 * time.Hour).Unix()
	var targets []int64
	s.db.View(func(st *store.State) {
		recent := map[int64]bool{}
		for _, j := range st.Jobs {
			if j.Kind == proto.JobUpdateAgent && j.Created > cutoff {
				recent[j.DeviceID] = true
			}
		}
		for _, id := range sortedKeys(st.Devices) {
			d := st.Devices[id]
			if d.Online && !recent[id] && s.updateAvailable(d) {
				targets = append(targets, id)
				if len(targets) >= 25 {
					break
				}
			}
		}
	})
	for _, id := range targets {
		s.queueAgentUpdate("auto-update", id)
	}
}
