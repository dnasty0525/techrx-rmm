package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/integrations"
	"github.com/dnasty0525/techrx-rmm/internal/store"
)

var syncInFlight sync.Map // integration id -> struct{}

func (s *Server) handleListProviders(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.reg.List())
}

func (s *Server) maskIntegration(in store.Integration) store.Integration {
	p, ok := s.reg.Get(in.Provider)
	cfg := map[string]string{}
	for k, v := range in.Config {
		cfg[k] = v
	}
	if ok {
		for _, f := range p.Meta().Fields {
			if f.Secret && cfg[f.Key] != "" {
				cfg[f.Key] = secretMask
			}
		}
	}
	in.Config = cfg
	return in
}

func (s *Server) handleListIntegrations(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	base := s.publicBase(r)
	isAdmin := userFrom(r).Role == store.RoleAdmin
	s.db.View(func(st *store.State) {
		for _, id := range sortedKeys(st.Integrations) {
			in := s.maskIntegration(*st.Integrations[id])
			hook := ""
			if p, ok := s.reg.Get(in.Provider); ok && p.Meta().Style == "webhook" && isAdmin {
				hook = fmt.Sprintf("%s/hooks/integration/%d/%s", base, in.ID, in.WebhookSecret)
			}
			if !isAdmin {
				in.WebhookSecret = ""
			}
			cat := ""
			if p, ok := s.reg.Get(in.Provider); ok {
				cat = p.Meta().Category
			}
			out = append(out, map[string]any{"integration": in, "webhook_url": hook, "category": cat, "client_name": clientName(st, in.ClientID)})
		}
	})
	writeJSON(w, 200, out)
}

func (s *Server) handleSaveIntegration(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Provider    string            `json:"provider"`
		Name        string            `json:"name"`
		ClientID    int64             `json:"client_id"`
		Config      map[string]string `json:"config"`
		Enabled     bool              `json:"enabled"`
		SyncMinutes int               `json:"sync_minutes"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	p, ok := s.reg.Get(in.Provider)
	if !ok {
		writeErr(w, 400, "unknown provider")
		return
	}
	if in.Config == nil {
		in.Config = map[string]string{}
	}
	if in.SyncMinutes < 5 {
		in.SyncMinutes = 15
	}
	id, _ := pathID(r, "id")
	err := s.db.Update(func(st *store.State) error {
		var it *store.Integration
		if id == 0 {
			id = st.NextID("integration")
			it = &store.Integration{ID: id, Created: time.Now().Unix(), WebhookSecret: randToken(24)}
		} else if it = st.Integrations[id]; it == nil {
			return errors.New("not found")
		}
		for _, f := range p.Meta().Fields { // keep existing secrets when masked
			if f.Secret && in.Config[f.Key] == secretMask {
				in.Config[f.Key] = it.Config[f.Key]
			}
		}
		if err := integrations.Validate(p.Meta(), in.Config); err != nil {
			return err
		}
		it.Provider, it.Name, it.ClientID, it.Config, it.Enabled, it.SyncMinutes = in.Provider, in.Name, in.ClientID, in.Config, in.Enabled, in.SyncMinutes
		if it.Name == "" {
			it.Name = p.Meta().Name
		}
		st.Integrations[id] = it
		return nil
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.audit(r, "integration_save", in.Provider, in.Name)
	writeJSON(w, 200, map[string]int64{"id": id})
}

func (s *Server) handleDeleteIntegration(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	s.db.Update(func(st *store.State) error {
		delete(st.Integrations, id)
		for _, d := range st.Devices {
			delete(d.Integrations, id)
		}
		return nil
	})
	s.audit(r, "integration_delete", fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) integrationCopy(id int64) (store.Integration, bool) {
	var it store.Integration
	var ok bool
	s.db.View(func(st *store.State) {
		if x := st.Integrations[id]; x != nil {
			it, ok = *x, true
			it.Config = map[string]string{}
			for k, v := range x.Config {
				it.Config[k] = v
			}
		}
	})
	return it, ok
}

func (s *Server) handleTestIntegration(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	it, ok := s.integrationCopy(id)
	if !ok {
		writeErr(w, 404, "not found")
		return
	}
	p, _ := s.reg.Get(it.Provider)
	if p.Meta().Style == "webhook" {
		writeJSON(w, 200, map[string]any{"ok": true, "message": "Webhook integrations receive data; send a test POST to the webhook URL."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	assets, err := p.Sync(ctx, it.Config)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": fmt.Sprintf("Connected. %d assets returned.", len(assets))})
}

func (s *Server) handleSyncIntegration(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	if err := s.syncIntegration(id); err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleIntegrationAction(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var in struct {
		Action     string `json:"action"`
		ExternalID string `json:"external_id"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	it, ok := s.integrationCopy(id)
	if !ok {
		writeErr(w, 404, "not found")
		return
	}
	p, _ := s.reg.Get(it.Provider)
	act, ok := p.(integrations.Actioner)
	if !ok {
		writeErr(w, 400, "provider has no actions")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	msg, err := act.RunAction(ctx, it.Config, in.Action, in.ExternalID)
	s.audit(r, "integration_action", it.Name, in.Action+" "+in.ExternalID)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": msg})
}

// runIntegrationSyncs kicks off due API syncs in the background.
func (s *Server) runIntegrationSyncs(now time.Time) {
	var due []int64
	s.db.View(func(st *store.State) {
		for _, it := range st.Integrations {
			p, ok := s.reg.Get(it.Provider)
			if !ok || !it.Enabled || p.Meta().Style != "api" {
				continue
			}
			if now.Unix()-it.LastSync >= int64(max(it.SyncMinutes, 5)*60) {
				due = append(due, it.ID)
			}
		}
	})
	for _, id := range due {
		id := id
		go func() {
			if err := s.syncIntegration(id); err != nil {
				log.Printf("integration %d sync: %v", id, err)
			}
		}()
	}
}

func (s *Server) syncIntegration(id int64) error {
	if _, busy := syncInFlight.LoadOrStore(id, struct{}{}); busy {
		return errors.New("sync already running")
	}
	defer syncInFlight.Delete(id)
	it, ok := s.integrationCopy(id)
	if !ok {
		return errors.New("not found")
	}
	p, ok := s.reg.Get(it.Provider)
	if !ok {
		return errors.New("provider missing")
	}
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Minute)
	defer cancel()
	assets, err := p.Sync(ctx, it.Config)
	now := time.Now().Unix()
	if err != nil {
		s.db.Update(func(st *store.State) error {
			if x := st.Integrations[id]; x != nil {
				x.LastSync, x.LastError = now, truncate(err.Error(), 500)
			}
			return nil
		})
		return err
	}
	s.applyAssets(id, p.Meta(), assets, true)
	return nil
}

// applyAssets stores assets, matches them to devices and raises alerts for
// unmatched critical assets. replace=false merges (webhooks).
func (s *Server) applyAssets(id int64, meta integrations.Meta, assets []integrations.Asset, replace bool) {
	var notes []*notification
	now := time.Now().Unix()
	s.db.Update(func(st *store.State) error {
		it := st.Integrations[id]
		if it == nil {
			return nil
		}
		it.LastSync, it.LastError = now, ""
		// device lookup by short hostname, scoped to the integration's client
		byHost := map[string]*store.Device{}
		for _, d := range st.Devices {
			if it.ClientID == 0 || d.ClientID == it.ClientID {
				byHost[integrations.ShortHost(d.Hostname)] = d
				if d.DisplayName != "" {
					byHost[integrations.ShortHost(d.DisplayName)] = d
				}
			}
		}
		var stored []store.IntegrationAsset
		if !replace {
			stored = it.Assets
		}
		idx := map[string]int{}
		for i, a := range stored {
			idx[a.ExternalID+"|"+a.Hostname] = i
		}
		for _, a := range assets {
			if a.Hostname == "" && it.Config["default_hostname"] != "" {
				a.Hostname, a.Name = it.Config["default_hostname"], it.Config["default_hostname"]
			}
			sa := store.IntegrationAsset{IntegrationID: id, Provider: meta.Name, Category: meta.Category, ExternalID: a.ExternalID,
				Hostname: a.Hostname, Name: a.Name, Status: a.Status, Detail: a.Detail, LastSeen: a.LastSeen, Extra: a.Extra}
			// substring match lets Veeam job names like "PC-01 nightly" map to PC-01
			h := integrations.ShortHost(a.Hostname)
			d := byHost[h]
			if d == nil && h != "" {
				for host, dd := range byHost {
					if len(host) >= 4 && strings.Contains(strings.ToLower(a.Hostname), host) {
						d = dd
						break
					}
				}
			}
			if d != nil {
				sa.DeviceID = d.ID
			}
			k := sa.ExternalID + "|" + sa.Hostname
			if i, ok := idx[k]; ok {
				stored[i] = sa
			} else {
				idx[k] = len(stored)
				stored = append(stored, sa)
			}
		}
		if len(stored) > 5000 {
			stored = stored[len(stored)-5000:]
		}
		it.Assets = stored
		// rebuild device-level rollups for this integration (worst asset wins)
		for _, d := range st.Devices {
			delete(d.Integrations, id)
		}
		for _, a := range stored {
			if a.DeviceID == 0 {
				key := fmt.Sprintf("int:%d:asset:%s", id, a.ExternalID+"|"+a.Hostname)
				if a.Status == integrations.Critical {
					if n := s.raiseAlertLocked(st, key, 0, 0, it.ClientID, "critical", meta.Name+": "+a.Name, a.Detail, "integration", true, true); n != nil {
						notes = append(notes, n)
					}
				} else if a.Status == integrations.OK {
					s.resolveAlertLocked(st, key, "integration reports OK")
				}
				continue
			}
			d := st.Devices[a.DeviceID]
			if d == nil {
				continue
			}
			if d.Integrations == nil {
				d.Integrations = map[int64]store.IntegrationAsset{}
			}
			cur, exists := d.Integrations[id]
			if !exists || statusRank(a.Status) > statusRank(cur.Status) {
				d.Integrations[id] = a
			}
		}
		return nil
	})
	for _, n := range notes {
		s.notify(n.subject, n.body)
	}
}

func statusRank(s string) int {
	return map[string]int{"unknown": 0, "ok": 1, "warning": 2, "critical": 3}[s]
}

func (s *Server) handleIntegrationWebhook(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	it, ok := s.integrationCopy(id)
	if !ok || !constEq(it.WebhookSecret, r.PathValue("secret")) || !it.Enabled {
		http.NotFound(w, r)
		return
	}
	p, _ := s.reg.Get(it.Provider)
	parser, ok := p.(integrations.WebhookParser)
	if !ok {
		writeErr(w, 400, "provider does not accept webhooks")
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	assets, err := parser.ParseWebhook(body)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.applyAssets(id, p.Meta(), assets, false)
	writeJSON(w, 200, map[string]int{"accepted": len(assets)})
}
