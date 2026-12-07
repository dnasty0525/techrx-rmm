package server

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/proto"
	"github.com/dnasty0525/techrx-rmm/internal/store"
)

func policyFor(st *store.State, clientID int64) *store.PatchPolicy {
	var global *store.PatchPolicy
	for _, id := range sortedKeys(st.PatchPolicies) {
		p := st.PatchPolicies[id]
		if !p.Enabled {
			continue
		}
		if p.ClientID == clientID {
			return p
		}
		if p.ClientID == 0 && global == nil {
			global = p
		}
	}
	return global
}

func autoApproves(mode string, p *store.PatchRecord) bool {
	sev := strings.ToLower(p.Severity)
	cat := strings.ToLower(p.Category)
	switch mode {
	case "all":
		return true
	case "critical":
		return sev == "critical"
	case "security":
		return sev == "critical" || sev == "important" || strings.Contains(cat, "security") || strings.Contains(cat, "critical")
	}
	return false
}

// applyPatchList reconciles a scan result with stored patch records.
func (s *Server) applyPatchList(deviceID int64, pl proto.PatchList) {
	now := time.Now().Unix()
	s.db.Update(func(st *store.State) error {
		d := st.Devices[deviceID]
		if d == nil {
			return nil
		}
		d.LastPatchScan = now
		d.RebootRequired = pl.RebootRequired
		recs := st.Patches[deviceID]
		if recs == nil {
			recs = map[string]*store.PatchRecord{}
			st.Patches[deviceID] = recs
		}
		pol := policyFor(st, d.ClientID)
		seen := map[string]bool{}
		for _, p := range pl.Patches {
			if p.ID == "" {
				continue
			}
			seen[p.ID] = true
			r := recs[p.ID]
			if r == nil || r.State == store.PatchInstalled {
				r = &store.PatchRecord{DeviceID: deviceID, ID: p.ID, FirstSeen: now, State: store.PatchAvailable}
				recs[p.ID] = r
			}
			r.UID, r.Title, r.Severity, r.Category, r.SizeMB, r.Source = p.UID, p.Title, p.Severity, p.Category, p.SizeMB, p.Source
			r.LastSeen = now
			if !r.Manual && r.State == store.PatchAvailable && pol != nil && autoApproves(pol.AutoApprove, r) {
				r.State = store.PatchApproved
			}
		}
		// anything no longer reported was installed (or superseded)
		for id, r := range recs {
			if seen[id] {
				continue
			}
			switch r.State {
			case store.PatchAvailable, store.PatchApproved, store.PatchFailed:
				r.State, r.InstalledAt, r.Error = store.PatchInstalled, now, ""
			case store.PatchDeclined:
				delete(recs, id)
			case store.PatchInstalled:
				if now-r.InstalledAt > 90*86400 {
					delete(recs, id)
				}
			}
		}
		// an install job whose patches are still present failed for those
		if pl.JobID != 0 {
			if j := st.Jobs[pl.JobID]; j != nil && j.Kind == proto.JobPatchInstall {
				for _, id := range j.PatchIDs {
					if r := recs[id]; r != nil && seen[id] {
						r.State, r.Error = store.PatchFailed, "still pending after install job #"+fmt.Sprint(j.ID)
					}
				}
			}
		}
		return nil
	})
}

func (s *Server) markPatchesFailed(deviceID int64, ids []string, msg string) {
	s.db.Update(func(st *store.State) error {
		for _, id := range ids {
			if r := st.Patches[deviceID][id]; r != nil && r.State != store.PatchInstalled {
				r.State, r.Error = store.PatchFailed, truncate(msg, 300)
			}
		}
		return nil
	})
}

type patchRow struct {
	store.PatchRecord
	Hostname   string `json:"hostname"`
	ClientID   int64  `json:"client_id"`
	ClientName string `json:"client_name"`
}

func (s *Server) handleListPatches(w http.ResponseWriter, r *http.Request) {
	client := qInt(r, "client", 0)
	dev := qInt(r, "device", 0)
	state := r.URL.Query().Get("state")
	out := []patchRow{}
	s.db.View(func(st *store.State) {
		for did, recs := range st.Patches {
			d := st.Devices[did]
			if d == nil || (client != 0 && d.ClientID != client) || (dev != 0 && did != dev) {
				continue
			}
			cn := ""
			if c := st.Clients[d.ClientID]; c != nil {
				cn = c.Name
			}
			for _, p := range recs {
				if state != "" && p.State != state {
					continue
				}
				if state == "" && p.State == store.PatchInstalled && dev == 0 {
					continue // fleet view hides history unless asked
				}
				out = append(out, patchRow{PatchRecord: *p, Hostname: d.Hostname, ClientID: d.ClientID, ClientName: cn})
			}
		}
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].Hostname != out[j].Hostname {
			return out[i].Hostname < out[j].Hostname
		}
		return out[i].Title < out[j].Title
	})
	writeJSON(w, 200, out)
}

// handleSetPatchState approves/declines a patch on one device, or on every
// device that has it when device_id is 0 (manual override of policy).
func (s *Server) handleSetPatchState(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DeviceID int64  `json:"device_id"`
		PatchID  string `json:"patch_id"`
		State    string `json:"state"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if in.State != store.PatchApproved && in.State != store.PatchDeclined && in.State != store.PatchAvailable {
		writeErr(w, 400, "state must be approved, declined or available")
		return
	}
	n := 0
	s.db.Update(func(st *store.State) error {
		for did, recs := range st.Patches {
			if in.DeviceID != 0 && did != in.DeviceID {
				continue
			}
			if p := recs[in.PatchID]; p != nil && p.State != store.PatchInstalled {
				p.State, p.Manual = in.State, in.State != store.PatchAvailable
				n++
			}
		}
		return nil
	})
	s.audit(r, "patch_"+in.State, in.PatchID, fmt.Sprintf("%d devices", n))
	writeJSON(w, 200, map[string]int{"updated": n})
}

// handleInstallPatches installs now (manual override of the schedule).
func (s *Server) handleInstallPatches(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DeviceIDs []int64  `json:"device_ids"`
		PatchIDs  []string `json:"patch_ids"` // empty = all approved
		Reboot    bool     `json:"reboot"`
	}
	if err := readJSON(r, &in); err != nil || len(in.DeviceIDs) == 0 {
		writeErr(w, 400, "device_ids required")
		return
	}
	var jobs []int64
	for _, did := range in.DeviceIDs {
		ids := s.patchIDsToInstall(did, in.PatchIDs)
		if len(ids) == 0 {
			continue
		}
		jid, err := s.createJob(userFrom(r).Email, store.Job{DeviceID: did, Kind: proto.JobPatchInstall, PatchIDs: ids, Reboot: in.Reboot, TimeoutSec: 3 * 3600})
		if err == nil {
			jobs = append(jobs, jid)
		}
	}
	s.audit(r, "patch_install_now", fmt.Sprint(in.DeviceIDs), strings.Join(in.PatchIDs, ","))
	writeJSON(w, 200, map[string]any{"job_ids": jobs})
}

func (s *Server) patchIDsToInstall(deviceID int64, requested []string) []string {
	var ids []string
	s.db.View(func(st *store.State) {
		recs := st.Patches[deviceID]
		if len(requested) > 0 {
			for _, id := range requested {
				if p := recs[id]; p != nil && p.State != store.PatchInstalled && p.State != store.PatchDeclined {
					ids = append(ids, id)
				}
			}
			return
		}
		for id, p := range recs {
			if p.State == store.PatchApproved || (p.State == store.PatchFailed && !p.Manual) {
				ids = append(ids, id)
			}
		}
	})
	sort.Strings(ids)
	return ids
}

func (s *Server) handleScanPatches(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DeviceIDs []int64 `json:"device_ids"`
		ClientID  int64   `json:"client_id"`
	}
	readJSON(r, &in)
	targets := in.DeviceIDs
	if len(targets) == 0 {
		s.db.View(func(st *store.State) {
			for _, d := range st.Devices {
				if in.ClientID == 0 || d.ClientID == in.ClientID {
					targets = append(targets, d.ID)
				}
			}
		})
	}
	n := 0
	for _, did := range targets {
		if _, err := s.createJob(userFrom(r).Email, store.Job{DeviceID: did, Kind: proto.JobPatchScan, TimeoutSec: 1800}); err == nil {
			n++
		}
	}
	writeJSON(w, 200, map[string]int{"queued": n})
}

func (s *Server) handleListPatchPolicies(w http.ResponseWriter, r *http.Request) {
	out := []store.PatchPolicy{}
	s.db.View(func(st *store.State) {
		for _, id := range sortedKeys(st.PatchPolicies) {
			out = append(out, *st.PatchPolicies[id])
		}
	})
	writeJSON(w, 200, out)
}

func (s *Server) handleSavePatchPolicy(w http.ResponseWriter, r *http.Request) {
	var in store.PatchPolicy
	if err := readJSON(r, &in); err != nil || in.Name == "" {
		writeErr(w, 400, "name required")
		return
	}
	if in.Hour < 0 || in.Hour > 23 {
		writeErr(w, 400, "hour must be 0-23")
		return
	}
	switch in.AutoApprove {
	case "none", "critical", "security", "all":
	default:
		in.AutoApprove = "none"
	}
	id, _ := pathID(r, "id")
	err := s.db.Update(func(st *store.State) error {
		if id == 0 {
			id = st.NextID("patch_policy")
		} else if old := st.PatchPolicies[id]; old == nil {
			return errors.New("not found")
		} else {
			in.LastRun = old.LastRun
		}
		in.ID = id
		st.PatchPolicies[id] = &in
		return nil
	})
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	s.audit(r, "patch_policy_save", in.Name, "")
	writeJSON(w, 200, map[string]int64{"id": id})
}

func (s *Server) handleDeletePatchPolicy(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	s.db.Update(func(st *store.State) error {
		delete(st.PatchPolicies, id)
		return nil
	})
	s.audit(r, "patch_policy_delete", fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// runPatchSchedule fires due policies and keeps scan data fresh.
func (s *Server) runPatchSchedule(now time.Time) {
	var fire []store.PatchPolicy
	s.db.Update(func(st *store.State) error {
		for _, p := range st.PatchPolicies {
			if !p.Enabled || !p.Days[int(now.Weekday())] || p.Hour != now.Hour() {
				continue
			}
			if now.Unix()-p.LastRun < 3000 {
				continue
			}
			p.LastRun = now.Unix()
			fire = append(fire, *p)
		}
		return nil
	})
	for _, p := range fire {
		var devices []int64
		s.db.View(func(st *store.State) {
			for _, d := range st.Devices {
				if pol := policyFor(st, d.ClientID); pol != nil && pol.ID == p.ID {
					devices = append(devices, d.ID)
				}
			}
		})
		for _, did := range devices {
			ids := s.patchIDsToInstall(did, nil)
			if len(ids) > 0 {
				s.createJob("policy:"+p.Name, store.Job{DeviceID: did, Kind: proto.JobPatchInstall, PatchIDs: ids, Reboot: p.Reboot, TimeoutSec: 3 * 3600})
			} else {
				s.createJob("policy:"+p.Name, store.Job{DeviceID: did, Kind: proto.JobPatchScan, TimeoutSec: 1800})
			}
		}
	}
	// daily background scan for online devices
	var stale []int64
	s.db.View(func(st *store.State) {
		pending := map[int64]bool{}
		for _, j := range st.Jobs {
			if j.Kind == proto.JobPatchScan && (j.Status == store.JobQueued || j.Status == store.JobSent || j.Status == store.JobRunning) {
				pending[j.DeviceID] = true
			}
		}
		for _, d := range st.Devices {
			if d.Online && !pending[d.ID] && now.Unix()-d.LastPatchScan > 24*3600 && now.Unix()-d.FirstSeen > 300 {
				stale = append(stale, d.ID)
			}
		}
	})
	for _, did := range stale {
		s.createJob("scheduler", store.Job{DeviceID: did, Kind: proto.JobPatchScan, TimeoutSec: 1800})
	}
}
