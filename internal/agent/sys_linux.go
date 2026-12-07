//go:build linux

package agent

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/proto"
)

func readFile(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

func osInfo() (string, string) {
	vals := map[string]string{}
	for _, l := range strings.Split(readFile("/etc/os-release"), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			vals[k] = strings.Trim(v, `"`)
		}
	}
	name := vals["PRETTY_NAME"]
	if name == "" {
		name = "Linux"
	}
	var u syscall.Utsname
	syscall.Uname(&u)
	return name, "kernel " + utsString(u.Release[:])
}

func utsString[T int8 | uint8](b []T) string {
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if c == 0 {
			break
		}
		out = append(out, byte(c))
	}
	return string(out)
}

func uptimeSec() int64 {
	f := strings.Fields(readFile("/proc/uptime"))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return int64(v)
}

func bootTime() int64 { return time.Now().Unix() - uptimeSec() }

func cpuTimes() (idle, total uint64, ok bool) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return
	}
	fields := strings.Fields(sc.Text())
	if len(fields) < 5 || fields[0] != "cpu" {
		return
	}
	for i, v := range fields[1:] {
		n, _ := strconv.ParseUint(v, 10, 64)
		if i >= 8 { // guest time is already in user
			break
		}
		total += n
		if i == 3 || i == 4 { // idle + iowait
			idle += n
		}
	}
	return idle, total, true
}

func memInfo() (totalMB, usedPct float64) {
	vals := map[string]float64{}
	for _, l := range strings.Split(readFile("/proc/meminfo"), "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 {
			v, _ := strconv.ParseFloat(f[1], 64)
			vals[strings.TrimSuffix(f[0], ":")] = v
		}
	}
	total := vals["MemTotal"]
	avail := vals["MemAvailable"]
	if total == 0 {
		return 0, 0
	}
	return round1(total / 1024), round1(100 * (total - avail) / total)
}

var realFS = map[string]bool{"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true, "zfs": true,
	"vfat": true, "exfat": true, "ntfs": true, "ntfs3": true, "f2fs": true, "reiserfs": true, "jfs": true, "fuseblk": true}

func disks() []proto.DiskUsage {
	var out []proto.DiskUsage
	seen := map[string]bool{}
	for _, l := range strings.Split(readFile("/proc/mounts"), "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || !realFS[f[2]] || seen[f[0]] {
			continue
		}
		mount := strings.ReplaceAll(f[1], `\040`, " ")
		if strings.HasPrefix(mount, "/snap/") || strings.HasPrefix(mount, "/boot/efi") {
			continue
		}
		var st syscall.Statfs_t
		if syscall.Statfs(mount, &st) != nil || st.Blocks == 0 {
			continue
		}
		seen[f[0]] = true
		total := float64(st.Blocks) * float64(st.Bsize)
		free := float64(st.Bavail) * float64(st.Bsize)
		used := total - float64(st.Bfree)*float64(st.Bsize)
		out = append(out, proto.DiskUsage{Mount: mount, TotalGB: round1(total / 1e9), UsedGB: round1(used / 1e9),
			Percent: round1(100 * used / (used + free))})
	}
	return out
}

func loggedUser() string {
	out, _ := runCapture(context.Background(), 5*time.Second, "who")
	if f := strings.Fields(firstLine(out)); len(f) > 0 {
		return f[0]
	}
	return ""
}

func collectMetrics(s *cpuSampler) proto.Metrics {
	total, pct := memInfo()
	return proto.Metrics{CPU: s.percent(), MemPercent: pct, MemTotalMB: total, Disks: disks(), UptimeSec: uptimeSec(), LoggedUser: loggedUser()}
}

func collectInventory() proto.Inventory {
	host, _ := os.Hostname()
	name, ver := osInfo()
	total, _ := memInfo()
	inv := proto.Inventory{Hostname: host, OS: name, OSVersion: ver, Arch: archName(), CPUCores: numCPU(), MemTotalMB: total, Disks: disks()}
	for _, l := range strings.Split(readFile("/proc/cpuinfo"), "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == "model name" {
			inv.CPUModel = strings.TrimSpace(v)
			break
		}
	}
	inv.Vendor = readFile("/sys/class/dmi/id/sys_vendor")
	inv.Model = readFile("/sys/class/dmi/id/product_name")
	inv.Serial = readFile("/sys/class/dmi/id/product_serial") // root only
	inv.IPs, inv.MACs = netAddrs()
	ctx := context.Background()
	if out, err := runCapture(ctx, 60*time.Second, "dpkg-query", "-W", "-f=${Package}\t${Version}\n"); err == nil {
		inv.Software = parseTabList(out)
	} else if out, err := runCapture(ctx, 60*time.Second, "rpm", "-qa", "--qf", "%{NAME}\t%{VERSION}-%{RELEASE}\t%{VENDOR}\n"); err == nil {
		inv.Software = parseTabList(out)
	}
	return inv
}

func parseTabList(out string) []proto.Software {
	var sw []proto.Software
	for _, l := range strings.Split(out, "\n") {
		f := strings.Split(l, "\t")
		if len(f) >= 2 && f[0] != "" {
			s := proto.Software{Name: f[0], Version: f[1]}
			if len(f) > 2 && f[2] != "(none)" {
				s.Publisher = f[2]
			}
			sw = append(sw, s)
		}
		if len(sw) >= 5000 {
			break
		}
	}
	return sw
}

func archName() string {
	var u syscall.Utsname
	syscall.Uname(&u)
	return utsString(u.Machine[:])
}

func svcActive(name string) bool {
	err := exec.Command("systemctl", "is-active", "--quiet", name).Run()
	return err == nil
}

func collectSecurity() []proto.SecurityProduct {
	ctx := context.Background()
	var out []proto.SecurityProduct
	fw := proto.SecurityProduct{Category: "firewall", Name: "none detected", Source: "linux"}
	if o, err := runCapture(ctx, 10*time.Second, "ufw", "status"); err == nil {
		fw = proto.SecurityProduct{Category: "firewall", Name: "ufw", Enabled: strings.Contains(o, "Status: active"), Detail: firstLine(o), Source: "ufw"}
	} else if o, err := runCapture(ctx, 10*time.Second, "firewall-cmd", "--state"); err == nil || strings.Contains(o, "not running") {
		fw = proto.SecurityProduct{Category: "firewall", Name: "firewalld", Enabled: strings.TrimSpace(o) == "running", Detail: o, Source: "firewalld"}
	} else if o, err := runCapture(ctx, 10*time.Second, "nft", "list", "ruleset"); err == nil {
		fw = proto.SecurityProduct{Category: "firewall", Name: "nftables", Enabled: strings.Contains(o, "chain"), Detail: fmt.Sprintf("%d rules lines", strings.Count(o, "\n")), Source: "nft"}
	}
	out = append(out, fw)
	for svc, name := range map[string]string{"clamav-daemon": "ClamAV", "clamd@scan": "ClamAV", "falcon-sensor": "CrowdStrike Falcon",
		"sentinelone": "SentinelOne", "mdatp": "Microsoft Defender for Endpoint", "bdsec": "Bitdefender EDR"} {
		if _, err := os.Stat("/etc/systemd/system/" + svc + ".service"); err == nil || svcActive(svc) {
			out = append(out, proto.SecurityProduct{Category: "antivirus", Name: name, Enabled: svcActive(svc), Source: "systemd:" + svc})
		}
	}
	for svc, name := range map[string]string{"veeamservice": "Veeam Agent for Linux", "acronis_mms": "Acronis Cyber Protect agent"} {
		if svcActive(svc) {
			out = append(out, proto.SecurityProduct{Category: "backup", Name: name, Enabled: true, Source: "systemd:" + svc})
		}
	}
	return out
}

// ---------- patching ----------

func (a *Agent) scanPatches(ctx context.Context, out io.Writer) (proto.PatchList, error) {
	pl := proto.PatchList{Scanned: time.Now().Unix()}
	_, err := os.Stat("/var/run/reboot-required")
	pl.RebootRequired = err == nil
	if _, err := exec.LookPath("apt-get"); err == nil {
		runCapture(ctx, 5*time.Minute, "apt-get", "update", "-qq")
		o, err := runCapture(ctx, 2*time.Minute, "apt", "list", "--upgradable")
		if err != nil {
			return pl, fmt.Errorf("apt list: %v: %s", err, o)
		}
		for _, l := range strings.Split(o, "\n") {
			// openssl/jammy-updates,jammy-security 3.0.2-0ubuntu1.15 amd64 [upgradable from: ...]
			if !strings.Contains(l, "[upgradable") {
				continue
			}
			f := strings.Fields(l)
			name, suites, _ := strings.Cut(f[0], "/")
			cat := "update"
			if strings.Contains(suites, "security") {
				cat = "security"
			}
			pl.Patches = append(pl.Patches, proto.Patch{ID: name, UID: name, Title: name + " " + f[1], Category: cat, Source: "apt"})
		}
		return pl, nil
	}
	mgr := "dnf"
	if _, err := exec.LookPath("dnf"); err != nil {
		mgr = "yum"
	}
	if _, err := exec.LookPath(mgr); err != nil {
		return pl, fmt.Errorf("no supported package manager (apt, dnf, yum)")
	}
	sec := map[string]bool{}
	if o, err := runCapture(ctx, 3*time.Minute, mgr, "-q", "updateinfo", "list", "--security"); err == nil {
		for _, l := range strings.Split(o, "\n") {
			if f := strings.Fields(l); len(f) >= 3 {
				sec[pkgBase(f[2])] = true
			}
		}
	}
	o, err := runCapture(ctx, 5*time.Minute, mgr, "-q", "check-update")
	// exit code 100 means updates are available
	if ee, ok := err.(*exec.ExitError); err != nil && !(ok && ee.ExitCode() == 100) {
		return pl, fmt.Errorf("%s check-update: %v", mgr, err)
	}
	for _, l := range strings.Split(o, "\n") {
		f := strings.Fields(l)
		if len(f) != 3 || strings.HasPrefix(l, " ") || strings.Contains(f[0], "Obsoleting") {
			continue
		}
		name := pkgBase(f[0])
		cat := "update"
		if sec[name] {
			cat = "security"
		}
		pl.Patches = append(pl.Patches, proto.Patch{ID: name, UID: name, Title: name + " " + f[1], Category: cat, Source: mgr})
	}
	if _, err := exec.LookPath("needs-restarting"); err == nil {
		if e := exec.Command("needs-restarting", "-r").Run(); e != nil {
			pl.RebootRequired = true
		}
	}
	return pl, nil
}

// pkgBase strips the architecture suffix: openssl.x86_64 -> openssl
func pkgBase(s string) string {
	if i := strings.LastIndexByte(s, '.'); i > 0 {
		return s[:i]
	}
	return s
}

func (a *Agent) installPatches(ctx context.Context, j proto.Job, out *streamWriter) (int, error) {
	if len(j.PatchIDs) == 0 {
		return 0, nil
	}
	quoted := make([]string, len(j.PatchIDs))
	for i, p := range j.PatchIDs {
		quoted[i] = shQuote(p)
	}
	var script string
	if _, err := exec.LookPath("apt-get"); err == nil {
		script = "export DEBIAN_FRONTEND=noninteractive\napt-get install -y --only-upgrade -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold " + strings.Join(quoted, " ")
	} else {
		script = "dnf -y upgrade " + strings.Join(quoted, " ") + " || yum -y update " + strings.Join(quoted, " ")
	}
	return a.runScript(ctx, j.ID, "bash", script, time.Duration(j.TimeoutSec)*time.Second, out)
}

// ---------- service management ----------

const unitPath = "/etc/systemd/system/rmm-agent.service"

func InstallService(exe string) error {
	unit := fmt.Sprintf(`[Unit]
Description=RMM Agent
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=%s run
Restart=always
RestartSec=10

[Install]
WantedBy=multi-user.target
`, exe)
	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		return err
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", "--now", "rmm-agent"}, {"restart", "rmm-agent"}} {
		if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %v: %v: %s", args, err, out)
		}
	}
	return nil
}

func UninstallService() error {
	exec.Command("systemctl", "disable", "--now", "rmm-agent").Run()
	os.Remove(unitPath)
	exec.Command("systemctl", "daemon-reload").Run()
	return nil
}

func DefaultInstallPath() string { return "/usr/local/bin/rmm-agent" }

func LogPath() string { return filepath.Join(ConfigDir(), "agent.log") }
