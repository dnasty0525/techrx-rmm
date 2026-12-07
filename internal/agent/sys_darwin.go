//go:build darwin

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/proto"
)

func sysctl(name string) string {
	out, _ := runCapture(context.Background(), 5*time.Second, "/usr/sbin/sysctl", "-n", name)
	return out
}

func osInfo() (string, string) {
	name, _ := runCapture(context.Background(), 5*time.Second, "/usr/bin/sw_vers", "-productName")
	ver, _ := runCapture(context.Background(), 5*time.Second, "/usr/bin/sw_vers", "-productVersion")
	build, _ := runCapture(context.Background(), 5*time.Second, "/usr/bin/sw_vers", "-buildVersion")
	return name, strings.TrimSpace(ver + " (" + build + ")")
}

var bootRe = regexp.MustCompile(`sec = (\d+)`)

func bootTime() int64 {
	if m := bootRe.FindStringSubmatch(sysctl("kern.boottime")); m != nil {
		v, _ := strconv.ParseInt(m[1], 10, 64)
		return v
	}
	return 0
}

// cpuTimes isn't exposed without cgo; use sampled ps output instead.
func cpuTimes() (idle, total uint64, ok bool) { return 0, 0, false }

func cpuPercent() float64 {
	// iostat prints a 1s sample on the second line of data
	out, err := runCapture(context.Background(), 10*time.Second, "/usr/sbin/iostat", "-c", "2", "-w", "1", "-n", "0")
	if err != nil {
		return 0
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	f := strings.Fields(lines[len(lines)-1])
	if len(f) >= 3 {
		// columns: us sy id [1m 5m 15m]
		idle, err := strconv.ParseFloat(f[2], 64)
		if err == nil {
			return round1(100 - idle)
		}
	}
	return 0
}

func memInfo() (totalMB, usedPct float64) {
	total, _ := strconv.ParseFloat(sysctl("hw.memsize"), 64)
	if total == 0 {
		return 0, 0
	}
	out, _ := runCapture(context.Background(), 5*time.Second, "/usr/bin/vm_stat")
	pageSize := 4096.0
	if m := regexp.MustCompile(`page size of (\d+)`).FindStringSubmatch(out); m != nil {
		pageSize, _ = strconv.ParseFloat(m[1], 64)
	}
	pages := map[string]float64{}
	for _, l := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok {
			n, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(v), "."), 64)
			pages[strings.TrimSpace(k)] = n
		}
	}
	// "used" like Activity Monitor: app (active+wired) + compressed
	used := (pages["Pages active"] + pages["Pages wired down"] + pages["Pages occupied by compressor"]) * pageSize
	return round1(total / 1048576), round1(100 * used / total)
}

func disks() []proto.DiskUsage {
	mounts := []string{"/System/Volumes/Data"}
	if entries, err := os.ReadDir("/Volumes"); err == nil {
		for _, e := range entries {
			mounts = append(mounts, filepath.Join("/Volumes", e.Name()))
		}
	}
	var out []proto.DiskUsage
	seen := map[int32]bool{}
	for _, m := range mounts {
		var st syscall.Statfs_t
		if syscall.Statfs(m, &st) != nil || st.Blocks == 0 || seen[st.Fsid.Val[0]] {
			continue
		}
		if strings.HasPrefix(m, "/Volumes/") && st.Flags&0x1 != 0 { // read-only images (DMGs)
			continue
		}
		seen[st.Fsid.Val[0]] = true
		total := float64(st.Blocks) * float64(st.Bsize)
		free := float64(st.Bavail) * float64(st.Bsize)
		used := total - free
		name := m
		if m == "/System/Volumes/Data" {
			name = "/"
		}
		out = append(out, proto.DiskUsage{Mount: name, TotalGB: round1(total / 1e9), UsedGB: round1(used / 1e9), Percent: round1(100 * used / total)})
	}
	return out
}

func loggedUser() string {
	out, _ := runCapture(context.Background(), 5*time.Second, "/usr/bin/stat", "-f%Su", "/dev/console")
	if out == "root" {
		return ""
	}
	return out
}

func collectMetrics(s *cpuSampler) proto.Metrics {
	total, pct := memInfo()
	up := int64(0)
	if bt := bootTime(); bt > 0 {
		up = time.Now().Unix() - bt
	}
	return proto.Metrics{CPU: cpuPercent(), MemPercent: pct, MemTotalMB: total, Disks: disks(), UptimeSec: up, LoggedUser: loggedUser()}
}

func collectInventory() proto.Inventory {
	host, _ := os.Hostname()
	name, ver := osInfo()
	total, _ := memInfo()
	inv := proto.Inventory{Hostname: host, OS: name, OSVersion: ver, Arch: sysctl("hw.machine"), CPUCores: numCPU(), MemTotalMB: total,
		CPUModel: sysctl("machdep.cpu.brand_string"), Vendor: "Apple", Disks: disks()}
	inv.IPs, inv.MACs = netAddrs()
	ctx := context.Background()
	if out, err := runCapture(ctx, 60*time.Second, "/usr/sbin/system_profiler", "SPHardwareDataType", "-json"); err == nil {
		var hw struct {
			SPHardwareDataType []struct {
				MachineModel string `json:"machine_model"`
				MachineName  string `json:"machine_name"`
				Serial       string `json:"serial_number"`
			}
		}
		if json.Unmarshal([]byte(out), &hw) == nil && len(hw.SPHardwareDataType) > 0 {
			h := hw.SPHardwareDataType[0]
			inv.Model = strings.TrimSpace(h.MachineName + " " + h.MachineModel)
			inv.Serial = h.Serial
		}
	}
	if out, err := runCapture(ctx, 3*time.Minute, "/usr/sbin/system_profiler", "SPApplicationsDataType", "-json"); err == nil {
		var apps struct {
			SPApplicationsDataType []struct {
				Name    string `json:"_name"`
				Version string `json:"version"`
				Source  string `json:"obtained_from"`
				Path    string `json:"path"`
			}
		}
		if json.Unmarshal([]byte(out), &apps) == nil {
			for _, a := range apps.SPApplicationsDataType {
				if strings.HasPrefix(a.Path, "/Applications") {
					inv.Software = append(inv.Software, proto.Software{Name: a.Name, Version: a.Version, Publisher: a.Source})
				}
			}
		}
	}
	return inv
}

func pgrep(name string) bool { return exec.Command("/usr/bin/pgrep", "-x", name).Run() == nil }

func collectSecurity() []proto.SecurityProduct {
	ctx := context.Background()
	var out []proto.SecurityProduct
	o, _ := runCapture(ctx, 10*time.Second, "/usr/libexec/ApplicationFirewall/socketfilterfw", "--getglobalstate")
	out = append(out, proto.SecurityProduct{Category: "firewall", Name: "macOS Application Firewall", Enabled: strings.Contains(o, "enabled"), Detail: o, Source: "socketfilterfw"})
	// XProtect is always present; report it so the AV rule has a baseline
	out = append(out, proto.SecurityProduct{Category: "antivirus", Name: "XProtect (built-in)", Enabled: true, Source: "macos"})
	for proc, name := range map[string]string{"RTProtectionDaemon": "Malwarebytes", "BDLDaemon": "Bitdefender", "falcond": "CrowdStrike Falcon",
		"SentinelAgent": "SentinelOne", "wdav": "Microsoft Defender", "SophosScanD": "Sophos"} {
		if pgrep(proc) {
			out = append(out, proto.SecurityProduct{Category: "antivirus", Name: name, Enabled: true, Source: "process:" + proc})
		}
	}
	if tm, err := runCapture(ctx, 20*time.Second, "/usr/bin/tmutil", "latestbackup"); err == nil && tm != "" {
		// path ends in YYYY-MM-DD-HHMMSS(.backup)
		if m := regexp.MustCompile(`(\d{4}-\d{2}-\d{2}-\d{6})`).FindStringSubmatch(tm); m != nil {
			if t, err := time.ParseInLocation("2006-01-02-150405", m[1], time.Local); err == nil {
				age := time.Since(t).Hours()
				out = append(out, proto.SecurityProduct{Category: "backup", Name: "Time Machine", Enabled: true, UpToDate: boolPtr(age < 72),
					Detail: fmt.Sprintf("last backup %.0fh ago", age), Source: "tmutil", LastEvent: t.Unix()})
			}
		}
	}
	return out
}

func (a *Agent) scanPatches(ctx context.Context, w io.Writer) (proto.PatchList, error) {
	pl := proto.PatchList{Scanned: time.Now().Unix()}
	out, err := runCapture(ctx, 10*time.Minute, "/usr/sbin/softwareupdate", "-l")
	if err != nil && !strings.Contains(out, "Software Update Tool") {
		return pl, fmt.Errorf("softwareupdate: %v: %s", err, out)
	}
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "* Label:") {
			continue
		}
		label := strings.TrimSpace(strings.TrimPrefix(l, "* Label:"))
		p := proto.Patch{ID: label, UID: label, Title: label, Source: "softwareupdate", Category: "update"}
		if i+1 < len(lines) {
			info := lines[i+1]
			if t := regexp.MustCompile(`Title: ([^,]+)`).FindStringSubmatch(info); t != nil {
				p.Title = t[1]
			}
			if strings.Contains(info, "Recommended: YES") {
				p.Severity = "important"
			}
			if strings.Contains(info, "Action: restart") {
				pl.RebootRequired = true
			}
		}
		if strings.Contains(strings.ToLower(p.Title), "security") {
			p.Category = "security"
		}
		pl.Patches = append(pl.Patches, p)
	}
	return pl, nil
}

func (a *Agent) installPatches(ctx context.Context, j proto.Job, out *streamWriter) (int, error) {
	if len(j.PatchIDs) == 0 {
		return 0, nil
	}
	var b strings.Builder
	for _, id := range j.PatchIDs {
		fmt.Fprintf(&b, "/usr/sbin/softwareupdate -i %s --agree-to-license || rc=1\n", shQuote(id))
	}
	return a.runScript(ctx, j.ID, "bash", "rc=0\n"+b.String()+"exit $rc", time.Duration(j.TimeoutSec)*time.Second, out)
}

const plistPath = "/Library/LaunchDaemons/com.rmm.agent.plist"

func InstallService(exe string) error {
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>com.rmm.agent</string>
<key>ProgramArguments</key><array><string>%s</string><string>run</string></array>
<key>RunAtLoad</key><true/><key>KeepAlive</key><true/>
<key>StandardErrorPath</key><string>/Library/Logs/rmm-agent.err</string>
</dict></plist>`, exe)
	exec.Command("/bin/launchctl", "bootout", "system/com.rmm.agent").Run()
	if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
		return err
	}
	if out, err := exec.Command("/bin/launchctl", "bootstrap", "system", plistPath).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl: %v: %s", err, out)
	}
	return nil
}

func UninstallService() error {
	exec.Command("/bin/launchctl", "bootout", "system/com.rmm.agent").Run()
	os.Remove(plistPath)
	return nil
}

func DefaultInstallPath() string { return "/usr/local/bin/rmm-agent" }

func LogPath() string { return filepath.Join(ConfigDir(), "agent.log") }
