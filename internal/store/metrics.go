package store

import (
	"encoding/gob"
	"os"
	"sync"
	"time"
)

// Point is one aggregated sample. Disk is the fullest volume's usage %.
type Point struct {
	TS     int64
	CPU    float32
	Mem    float32
	Disk   float32
	MaxCPU float32
	N      int32
}

const (
	minuteRetention = 48 * time.Hour
	hourRetention   = 120 * 24 * time.Hour
)

type series struct {
	Minutes []Point // 1-minute buckets, last 48h
	Hours   []Point // 1-hour buckets, last 120 days
}

// MetricStore keeps per-device performance history in memory with
// periodic gob snapshots.
type MetricStore struct {
	mu   sync.RWMutex
	path string
	data map[int64]*series
}

func OpenMetrics(path string) (*MetricStore, error) {
	m := &MetricStore{path: path, data: map[int64]*series{}}
	f, err := os.Open(path)
	if err == nil {
		defer f.Close()
		if err := gob.NewDecoder(f).Decode(&m.data); err != nil {
			m.data = map[int64]*series{} // tolerate corruption: start fresh
		}
	}
	return m, nil
}

func addInto(p *Point, cpu, mem, disk float32) {
	n := float32(p.N)
	p.CPU = (p.CPU*n + cpu) / (n + 1)
	p.Mem = (p.Mem*n + mem) / (n + 1)
	p.Disk = (p.Disk*n + disk) / (n + 1)
	if cpu > p.MaxCPU {
		p.MaxCPU = cpu
	}
	p.N++
}

// Add records a raw sample.
func (m *MetricStore) Add(device int64, ts int64, cpu, mem, disk float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.data[device]
	if s == nil {
		s = &series{}
		m.data[device] = s
	}
	c, me, d := float32(cpu), float32(mem), float32(disk)
	minute := ts - ts%60
	if n := len(s.Minutes); n > 0 && s.Minutes[n-1].TS == minute {
		addInto(&s.Minutes[n-1], c, me, d)
	} else {
		s.Minutes = append(s.Minutes, Point{TS: minute, CPU: c, Mem: me, Disk: d, MaxCPU: c, N: 1})
	}
	hour := ts - ts%3600
	if n := len(s.Hours); n > 0 && s.Hours[n-1].TS == hour {
		addInto(&s.Hours[n-1], c, me, d)
	} else {
		s.Hours = append(s.Hours, Point{TS: hour, CPU: c, Mem: me, Disk: d, MaxCPU: c, N: 1})
	}
	cut := ts - int64(minuteRetention.Seconds())
	if len(s.Minutes) > 0 && s.Minutes[0].TS < cut {
		i := 0
		for i < len(s.Minutes) && s.Minutes[i].TS < cut {
			i++
		}
		s.Minutes = append([]Point(nil), s.Minutes[i:]...)
	}
	hcut := ts - int64(hourRetention.Seconds())
	if len(s.Hours) > 0 && s.Hours[0].TS < hcut {
		i := 0
		for i < len(s.Hours) && s.Hours[i].TS < hcut {
			i++
		}
		s.Hours = append([]Point(nil), s.Hours[i:]...)
	}
}

// Series returns points between from and to, choosing minute resolution
// when the range fits in the minute retention window.
func (m *MetricStore) Series(device, from, to int64) []Point {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := m.data[device]
	if s == nil {
		return nil
	}
	src := s.Hours
	if time.Now().Unix()-from <= int64(minuteRetention.Seconds()) {
		src = s.Minutes
	}
	out := []Point{}
	for _, p := range src {
		if p.TS >= from && p.TS <= to {
			out = append(out, p)
		}
	}
	return out
}

// Avg averages a metric ("cpu","mem","disk") since a unix time. ok=false
// when there is no data covering the window.
func (m *MetricStore) Avg(device int64, metric string, since int64) (avg float64, ok bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := m.data[device]
	if s == nil || len(s.Minutes) == 0 {
		return 0, false
	}
	// require data at (or before) the window start so a single spike
	// right after boot doesn't immediately alert
	if s.Minutes[0].TS > since {
		return 0, false
	}
	var sum float64
	var n int
	for i := len(s.Minutes) - 1; i >= 0 && s.Minutes[i].TS >= since; i-- {
		p := s.Minutes[i]
		switch metric {
		case "cpu":
			sum += float64(p.CPU)
		case "mem":
			sum += float64(p.Mem)
		case "disk":
			sum += float64(p.Disk)
		}
		n++
	}
	if n == 0 {
		return 0, false
	}
	return sum / float64(n), true
}

// Summary returns avg and max of each metric over a window (hourly data).
type Summary struct {
	AvgCPU, MaxCPU, AvgMem, MaxMem, AvgDisk, MaxDisk float64
	Samples                                          int
}

func (m *MetricStore) Summarize(device, from, to int64) Summary {
	pts := m.Series(device, from, to)
	var s Summary
	for _, p := range pts {
		s.AvgCPU += float64(p.CPU)
		s.AvgMem += float64(p.Mem)
		s.AvgDisk += float64(p.Disk)
		if float64(p.MaxCPU) > s.MaxCPU {
			s.MaxCPU = float64(p.MaxCPU)
		}
		if float64(p.Mem) > s.MaxMem {
			s.MaxMem = float64(p.Mem)
		}
		if float64(p.Disk) > s.MaxDisk {
			s.MaxDisk = float64(p.Disk)
		}
	}
	if n := float64(len(pts)); n > 0 {
		s.AvgCPU /= n
		s.AvgMem /= n
		s.AvgDisk /= n
	}
	s.Samples = len(pts)
	return s
}

func (m *MetricStore) Delete(device int64) {
	m.mu.Lock()
	delete(m.data, device)
	m.mu.Unlock()
}

func (m *MetricStore) Save() error {
	m.mu.RLock()
	tmp := m.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		m.mu.RUnlock()
		return err
	}
	err = gob.NewEncoder(f).Encode(m.data)
	m.mu.RUnlock()
	f.Close()
	if err != nil {
		return err
	}
	return os.Rename(tmp, m.path)
}
