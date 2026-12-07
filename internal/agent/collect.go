package agent

import (
	"net"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// cpuSampler turns cumulative idle/total CPU counters into a percentage.
type cpuSampler struct {
	mu          sync.Mutex
	idle, total uint64
	have        bool
}

func newCPUSampler() *cpuSampler {
	s := &cpuSampler{}
	if idle, total, ok := cpuTimes(); ok {
		s.idle, s.total, s.have = idle, total, true
	}
	return s
}

func (s *cpuSampler) percent() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	idle, total, ok := cpuTimes()
	if !ok {
		return 0
	}
	defer func() { s.idle, s.total, s.have = idle, total, true }()
	if !s.have || total <= s.total {
		return 0
	}
	di, dt := float64(idle-s.idle), float64(total-s.total)
	p := 100 * (1 - di/dt)
	if p < 0 {
		p = 0
	}
	return round1(p)
}

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }

func netAddrs() (ips, macs []string) {
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback != 0 || i.Flags&net.FlagUp == 0 {
			continue
		}
		if len(i.HardwareAddr) > 0 {
			macs = append(macs, i.HardwareAddr.String())
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLinkLocalUnicast() {
				ips = append(ips, ipn.IP.String())
			}
		}
	}
	sort.Strings(ips)
	return
}

func boolPtr(b bool) *bool { return &b }

func numCPU() int { return runtime.NumCPU() }

// firstLine returns the first non-empty line.
func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}
