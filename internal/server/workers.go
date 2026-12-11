package server

import (
	"log"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/store"
)

func (s *Server) every(d time.Duration, name string, fn func(time.Time)) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		t := time.NewTicker(d)
		defer t.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case now := <-t.C:
				func() {
					defer func() {
						if r := recover(); r != nil {
							log.Printf("worker %s panic: %v", name, r)
						}
					}()
					fn(now)
				}()
			}
		}
	}()
}

func (s *Server) startWorkers() {
	s.every(30*time.Second, "alerts", func(time.Time) {
		s.offlineWatchdog()
		s.evaluateAlerts()
		s.sweepJobs()
	})
	s.every(time.Minute, "schedule", func(now time.Time) {
		s.runPatchSchedule(now)
		s.recordUsage(now)
		s.runIntegrationSyncs(now)
		s.autoInvoice(now)
	})
	s.every(30*time.Minute, "billing-poll", func(time.Time) { s.pollPayments() })
	s.every(10*time.Second, "chat", func(time.Time) { s.runChatWorker() })
	s.every(5*time.Minute, "agent-updates", func(time.Time) { s.autoUpdateAgents() })
}

// offlineWatchdog flags devices whose connection went silent without a
// clean close (half-open TCP, sleeping laptops, etc).
func (s *Server) offlineWatchdog() {
	now := time.Now().Unix()
	var stale []int64
	s.db.View(func(st *store.State) {
		for _, d := range st.Devices {
			if d.Online && now-d.LastSeen > int64(st.Settings.OfflineAfterSec) {
				stale = append(stale, d.ID)
			}
		}
	})
	for _, id := range stale {
		s.hub.mu.RLock()
		a := s.hub.agents[id]
		s.hub.mu.RUnlock()
		if a != nil {
			a.conn.Close() // read loop exits and marks offline
		} else {
			s.hub.setOnline(id, false)
		}
	}
}
