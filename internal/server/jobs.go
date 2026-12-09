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

const queuedJobTTL = 7 * 24 * time.Hour

// createJob stores a job and sends it immediately if the device is online;
// otherwise it waits in the queue until the agent reconnects.
func (s *Server) createJob(by string, j store.Job) (int64, error) {
	if j.TimeoutSec <= 0 {
		j.TimeoutSec = 900
	}
	if j.TimeoutSec > 6*3600 {
		j.TimeoutSec = 6 * 3600
	}
	now := time.Now().Unix()
	err := s.db.Update(func(st *store.State) error {
		d := st.Devices[j.DeviceID]
		if d == nil {
			return errors.New("unknown device")
		}
		j.ID = st.NextID("job")
		j.ClientID = d.ClientID
		j.Status = store.JobQueued
		j.CreatedBy = by
		j.Created = now
		j.ExpiresAt = now + int64(queuedJobTTL.Seconds())
		st.Jobs[j.ID] = &j
		pruneJobs(st)
		return nil
	})
	if err != nil {
		return 0, err
	}
	s.dispatchJob(j.ID)
	return j.ID, nil
}

func pruneJobs(st *store.State) {
	if len(st.Jobs) <= 20000 {
		return
	}
	ids := sortedKeys(st.Jobs)
	for _, id := range ids[:len(ids)-20000] {
		delete(st.Jobs, id)
	}
}

func (s *Server) dispatchJob(jobID int64) {
	var j store.Job
	var ok bool
	s.db.View(func(st *store.State) {
		if x := st.Jobs[jobID]; x != nil && x.Status == store.JobQueued {
			j, ok = *x, true
		}
	})
	if !ok || !s.hub.isOnline(j.DeviceID) {
		return
	}
	pj := proto.Job{ID: j.ID, Kind: j.Kind, Shell: j.Shell, Script: j.Script, Args: j.Args, PatchIDs: j.PatchIDs, Reboot: j.Reboot, TimeoutSec: j.TimeoutSec}
	if err := s.hub.send(j.DeviceID, proto.TJob, "", pj); err != nil {
		return
	}
	s.db.Update(func(st *store.State) error {
		if x := st.Jobs[jobID]; x != nil && x.Status == store.JobQueued {
			x.Status = store.JobSent
			x.Started = time.Now().Unix()
		}
		return nil
	})
}

func (h *Hub) dispatchQueued(deviceID int64) {
	var ids []int64
	now := time.Now().Unix()
	h.s.db.Update(func(st *store.State) error {
		for _, j := range st.Jobs {
			if j.DeviceID != deviceID {
				continue
			}
			switch j.Status {
			case store.JobQueued:
				if j.ExpiresAt > 0 && j.ExpiresAt < now {
					j.Status, j.Error, j.Finished = store.JobCanceled, "expired while device offline", now
				} else {
					ids = append(ids, j.ID)
				}
			case store.JobSent, store.JobRunning:
				// agent restarted mid-job: we can't know the outcome
				j.Status, j.Error, j.Finished = store.JobFailed, "agent disconnected during execution", now
			}
		}
		return nil
	})
	sort.Slice(ids, func(i, k int) bool { return ids[i] < ids[k] })
	for _, id := range ids {
		h.s.dispatchJob(id)
	}
}

func (s *Server) finishJob(deviceID int64, res proto.JobResult) {
	var job store.Job
	s.db.Update(func(st *store.State) error {
		j := st.Jobs[res.JobID]
		if j == nil || j.DeviceID != deviceID {
			return nil
		}
		if j.Status == store.JobCanceled {
			return nil
		}
		j.ExitCode = res.ExitCode
		if res.Output != "" {
			j.Output = store.TrimJobOutput(res.Output)
		}
		j.Error = res.Error
		j.Finished = time.Now().Unix()
		if res.Error == "" && res.ExitCode == 0 {
			j.Status = store.JobSuccess
		} else if strings.Contains(res.Error, "timeout") {
			j.Status = store.JobTimeout
		} else {
			j.Status = store.JobFailed
		}
		job = *j
		return nil
	})
	if job.Kind == proto.JobPatchInstall && job.Status != store.JobSuccess {
		s.markPatchesFailed(deviceID, job.PatchIDs, job.Error)
	}
}

// sweepJobs marks jobs that never reported back as timed out.
func (s *Server) sweepJobs() {
	now := time.Now().Unix()
	s.db.Update(func(st *store.State) error {
		for _, j := range st.Jobs {
			if (j.Status == store.JobSent || j.Status == store.JobRunning) && j.Started > 0 && now > j.Started+int64(j.TimeoutSec)+120 {
				j.Status, j.Error, j.Finished = store.JobTimeout, "no result from agent before timeout", now
			}
			if j.Status == store.JobQueued && j.ExpiresAt > 0 && j.ExpiresAt < now {
				j.Status, j.Error, j.Finished = store.JobCanceled, "expired while device offline", now
			}
		}
		return nil
	})
}

func (s *Server) handleCreateJobs(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DeviceIDs  []int64           `json:"device_ids"`
		ClientID   int64             `json:"client_id"`
		AllOS      string            `json:"os"` // with client_id: restrict to os
		Kind       string            `json:"kind"`
		Shell      string            `json:"shell"`
		Script     string            `json:"script"`
		ScriptID   int64             `json:"script_id"`
		Args       map[string]string `json:"args"`
		TimeoutSec int               `json:"timeout_sec"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if in.Kind == "" {
		in.Kind = proto.JobScript
	}
	switch in.Kind {
	case proto.JobScript, proto.JobInstall, proto.JobInventory, proto.JobSecurityScan, proto.JobPatchScan, proto.JobReboot:
	default:
		writeErr(w, 400, "unsupported job kind")
		return
	}
	if in.ScriptID != 0 {
		var sc *store.Script
		s.db.View(func(st *store.State) {
			if x := st.Scripts[in.ScriptID]; x != nil {
				c := *x
				sc = &c
			}
		})
		if sc == nil {
			writeErr(w, 404, "script not found")
			return
		}
		in.Script, in.Shell = sc.Body, sc.Shell
	}
	if in.Kind == proto.JobScript && strings.TrimSpace(in.Script) == "" {
		writeErr(w, 400, "script body required")
		return
	}
	if in.Kind == proto.JobInstall && in.Args["package"] == "" && in.Args["url"] == "" {
		writeErr(w, 400, "install requires args.package (with args.manager) or args.url")
		return
	}
	targets := in.DeviceIDs
	if in.ClientID != 0 {
		s.db.View(func(st *store.State) {
			for _, d := range st.Devices {
				if d.ClientID == in.ClientID && (in.AllOS == "" || d.OS == in.AllOS) {
					targets = append(targets, d.ID)
				}
			}
		})
	}
	if len(targets) == 0 {
		writeErr(w, 400, "no target devices")
		return
	}
	u := userFrom(r)
	var ids []int64
	for _, did := range targets {
		jid, err := s.createJob(u.Email, store.Job{DeviceID: did, Kind: in.Kind, Shell: in.Shell, Script: in.Script,
			ScriptID: in.ScriptID, Args: in.Args, TimeoutSec: in.TimeoutSec})
		if err == nil {
			ids = append(ids, jid)
		}
	}
	s.audit(r, "job_create", fmt.Sprintf("%d devices", len(ids)), in.Kind+": "+truncate(in.Script, 300))
	writeJSON(w, 201, map[string]any{"job_ids": ids})
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	dev := qInt(r, "device", 0)
	client := qInt(r, "client", 0)
	limit := int(qInt(r, "limit", 100))
	out := []store.Job{}
	s.db.View(func(st *store.State) {
		ids := sortedKeys(st.Jobs)
		for i := len(ids) - 1; i >= 0 && len(out) < limit; i-- {
			j := st.Jobs[ids[i]]
			if (dev != 0 && j.DeviceID != dev) || (client != 0 && j.ClientID != client) {
				continue
			}
			c := *j
			c.Output = truncate(c.Output, 400)
			out = append(out, c)
		}
	})
	writeJSON(w, 200, out)
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var j *store.Job
	s.db.View(func(st *store.State) {
		if x := st.Jobs[id]; x != nil {
			c := *x
			j = &c
		}
	})
	if j == nil {
		writeErr(w, 404, "not found")
		return
	}
	writeJSON(w, 200, j)
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var dev int64
	s.db.Update(func(st *store.State) error {
		if j := st.Jobs[id]; j != nil && (j.Status == store.JobQueued || j.Status == store.JobSent || j.Status == store.JobRunning) {
			dev = j.DeviceID
			j.Status, j.Finished, j.Error = store.JobCanceled, time.Now().Unix(), "canceled by "+userFrom(r).Email
		}
		return nil
	})
	if dev != 0 {
		s.hub.send(dev, proto.TJobCancel, "", map[string]int64{"id": id})
	}
	s.audit(r, "job_cancel", fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------- script library ----------

func (s *Server) handleListScripts(w http.ResponseWriter, r *http.Request) {
	out := []store.Script{}
	s.db.View(func(st *store.State) {
		for _, id := range sortedKeys(st.Scripts) {
			out = append(out, *st.Scripts[id])
		}
	})
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		return out[i].Name < out[j].Name
	})
	writeJSON(w, 200, out)
}

func (s *Server) handleSaveScript(w http.ResponseWriter, r *http.Request) {
	var in store.Script
	if err := readJSON(r, &in); err != nil || in.Name == "" || in.Body == "" {
		writeErr(w, 400, "name and body required")
		return
	}
	id, _ := pathID(r, "id")
	err := s.db.Update(func(st *store.State) error {
		if id == 0 {
			id = st.NextID("script")
		} else if st.Scripts[id] == nil {
			return errors.New("not found")
		}
		in.ID = id
		in.Builtin = false
		st.Scripts[id] = &in
		return nil
	})
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	s.audit(r, "script_save", in.Name, "")
	writeJSON(w, 200, map[string]int64{"id": id})
}

func (s *Server) handleDeleteScript(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	s.db.Update(func(st *store.State) error {
		delete(st.Scripts, id)
		return nil
	})
	s.audit(r, "script_delete", fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func builtinScripts() []store.Script {
	return []store.Script{
		{Name: "Clear temp files", Category: "Maintenance", Shell: "powershell", OS: "windows",
			Body: `$paths = @("$env:TEMP\*", "C:\Windows\Temp\*")
foreach ($p in $paths) { Remove-Item $p -Recurse -Force -ErrorAction SilentlyContinue }
Clear-RecycleBin -Force -ErrorAction SilentlyContinue
Write-Output "Temp files cleared"`},
		{Name: "Flush DNS + renew IP", Category: "Network", Shell: "powershell", OS: "windows",
			Body: "ipconfig /flushdns; ipconfig /release; ipconfig /renew; Get-NetIPConfiguration | Format-List"},
		{Name: "Run SFC + DISM health check", Category: "Repair", Shell: "powershell", OS: "windows",
			Body: "DISM /Online /Cleanup-Image /RestoreHealth\nsfc /scannow"},
		{Name: "Defender quick scan", Category: "Security", Shell: "powershell", OS: "windows",
			Body: "Update-MpSignature; Start-MpScan -ScanType QuickScan; Get-MpComputerStatus | Select AntivirusSignatureLastUpdated,QuickScanEndTime"},
		{Name: "Enable all Windows Firewall profiles", Category: "Security", Shell: "powershell", OS: "windows",
			Body: "Set-NetFirewallProfile -Profile Domain,Public,Private -Enabled True; Get-NetFirewallProfile | Select Name,Enabled"},
		{Name: "Upgrade all apps (winget)", Category: "Software", Shell: "powershell", OS: "windows",
			Body: "winget upgrade --all --silent --accept-source-agreements --accept-package-agreements --disable-interactivity"},
		{Name: "List installed apps", Category: "Inventory", Shell: "powershell", OS: "windows",
			Body: `Get-ItemProperty HKLM:\Software\Microsoft\Windows\CurrentVersion\Uninstall\*, HKLM:\Software\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall\* | Where DisplayName | Select DisplayName, DisplayVersion, Publisher | Sort DisplayName | Format-Table -AutoSize`},
		{Name: "Last 20 system errors", Category: "Diagnostics", Shell: "powershell", OS: "windows",
			Body: "Get-WinEvent -FilterHashtable @{LogName='System'; Level=1,2} -MaxEvents 20 | Format-List TimeCreated, ProviderName, Message"},
		{Name: "Check disk SMART status", Category: "Diagnostics", Shell: "powershell", OS: "windows",
			Body: "Get-PhysicalDisk | Select FriendlyName, MediaType, HealthStatus, OperationalStatus, Size"},
		{Name: "Set up remote screen (TightVNC)", Category: "Remote Access", Shell: "powershell", OS: "windows",
			Description: "Installs TightVNC, sets a random VNC password (shown in the job output) and only allows connections through the RMM tunnel. Re-run any time to reset the password.",
			Body: `$ErrorActionPreference = 'Stop'
$svc = Get-Service tvnserver -ErrorAction SilentlyContinue
if (-not $svc) {
  $wg = (Get-Command winget.exe -ErrorAction SilentlyContinue).Source
  if (-not $wg) { $wg = Get-ChildItem "$env:ProgramFiles\WindowsApps\Microsoft.DesktopAppInstaller_*_x64__8wekyb3d8bbwe\winget.exe" -ErrorAction SilentlyContinue | Sort-Object FullName -Descending | Select-Object -First 1 -ExpandProperty FullName }
  if (-not $wg) { throw "winget not found - install 'App Installer' from the Microsoft Store, or install TightVNC manually" }
  Write-Output "Installing TightVNC..."
  & $wg install --id GlavSoft.TightVNC -e --silent --scope machine --accept-package-agreements --accept-source-agreements --disable-interactivity | Out-Null
  Start-Sleep 5
  $svc = Get-Service tvnserver -ErrorAction SilentlyContinue
  if (-not $svc) { throw "TightVNC service (tvnserver) not found after install" }
}

# random 8-character password (VNC's maximum), stored the way TightVNC expects: DES with the fixed VNC key
$chars = 'abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789'.ToCharArray()
$rb = New-Object byte[] 8
[Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($rb)   # works on Windows PowerShell 5.1
$pw = -join ($rb | ForEach-Object { $chars[$_ % $chars.Length] })
$des = [Security.Cryptography.DES]::Create()
$des.Mode = 'ECB'; $des.Padding = 'None'
$des.Key = [byte[]](0xE8,0x4A,0xD6,0x60,0xC4,0x72,0x1A,0xE0)
$enc = $des.CreateEncryptor().TransformFinalBlock([Text.Encoding]::ASCII.GetBytes($pw), 0, 8)

$k = 'HKLM:\SOFTWARE\TightVNC\Server'
New-Item -Path $k -Force | Out-Null
Set-ItemProperty $k -Name Password -Value $enc -Type Binary
Set-ItemProperty $k -Name UseVncAuthentication -Value 1 -Type DWord
Set-ItemProperty $k -Name AllowLoopback -Value 1 -Type DWord   # the RMM tunnel connects from 127.0.0.1
Set-ItemProperty $k -Name LoopbackOnly -Value 1 -Type DWord    # nothing on the network can connect directly
Set-ItemProperty $k -Name AcceptRfbConnections -Value 1 -Type DWord
Set-ItemProperty $k -Name RfbPort -Value 5900 -Type DWord
Restart-Service tvnserver
Start-Sleep 3

$ok = (Test-NetConnection 127.0.0.1 -Port 5900 -WarningAction SilentlyContinue).TcpTestSucceeded
Write-Output "TightVNC listening on localhost:5900: $ok"
Write-Output ""
Write-Output "VNC password: $pw"
Write-Output "Use it in Device > Remote access > Open remote screen. Re-run this script to change it."
if (-not $ok) { exit 1 }`},
		{Name: "Set up remote screen (Linux desktop)", Category: "Remote Access", Shell: "bash", OS: "linux",
			Description: "Installs x11vnc (localhost only, reached through the RMM tunnel), sets a random VNC password shown in the job output, and switches GDM from Wayland to Xorg if needed (one reboot). Needs a desktop; for servers use SSH through the tunnel.",
			Body: `set -e
if ! systemctl list-unit-files 2>/dev/null | grep -qE '^(gdm3?|lightdm|sddm)\.service'; then
  echo "No desktop login manager (gdm/lightdm/sddm) found. This looks like a server without a desktop."
  echo "Use SSH through the tunnel instead: rmm-agent connect ... -port 22"
  exit 1
fi
export DEBIAN_FRONTEND=noninteractive
if ! command -v x11vnc >/dev/null; then
  echo "Installing x11vnc..."
  apt-get update -qq && apt-get install -y -qq x11vnc >/dev/null
fi

# x11vnc can't capture Wayland sessions; make GDM use Xorg
NEED_REBOOT=0
if [ -f /etc/gdm3/custom.conf ] && ! grep -qE '^[[:space:]]*WaylandEnable[[:space:]]*=[[:space:]]*false' /etc/gdm3/custom.conf; then
  if grep -qE '^[[:space:]]*#?[[:space:]]*WaylandEnable' /etc/gdm3/custom.conf; then
    sed -i -E 's/^[[:space:]]*#?[[:space:]]*WaylandEnable[[:space:]]*=.*/WaylandEnable=false/' /etc/gdm3/custom.conf
  else
    sed -i '/^\[daemon\]/a WaylandEnable=false' /etc/gdm3/custom.conf
  fi
  NEED_REBOOT=1
fi

PW=$(tr -dc 'a-zA-Z0-9' </dev/urandom | head -c 8)
x11vnc -storepasswd "$PW" /etc/x11vnc.pass >/dev/null 2>&1
chmod 600 /etc/x11vnc.pass

cat > /etc/systemd/system/x11vnc.service <<'UNIT'
[Unit]
Description=x11vnc for RMM remote screen (localhost only)
After=display-manager.service

[Service]
ExecStart=/usr/bin/x11vnc -display WAIT:cmd=FINDDISPLAY-run -auth guess -forever -loop -shared -noxdamage -repeat -rfbauth /etc/x11vnc.pass -rfbport 5900 -localhost -o /var/log/x11vnc.log
Restart=always
RestartSec=3

[Install]
WantedBy=graphical.target
UNIT
systemctl daemon-reload
systemctl enable x11vnc >/dev/null 2>&1
systemctl restart x11vnc
sleep 4

echo ""
echo "VNC password: $PW"
echo "Use it in Device > Remote access > Open remote screen. Re-run this script to change it."
if [ "$NEED_REBOOT" = 1 ]; then
  echo ""
  echo "IMPORTANT: switched the login screen from Wayland to Xorg. REBOOT this machine before connecting"
  echo "(Device > Reboot). After that, log in on the desktop as usual - it keeps using Xorg."
elif ss -ltn 2>/dev/null | grep -q '127.0.0.1:5900'; then
  echo "x11vnc is listening on localhost:5900"
else
  echo "x11vnc is waiting for a desktop session; details in /var/log/x11vnc.log"
fi`},
		{Name: "Remove x11vnc (Linux)", Category: "Remote Access", Shell: "bash", OS: "linux",
			Body: `systemctl disable --now x11vnc 2>/dev/null || true
rm -f /etc/systemd/system/x11vnc.service /etc/x11vnc.pass
systemctl daemon-reload
echo "x11vnc service removed (package left installed; Wayland setting unchanged)"`},
		{Name: "Remove TightVNC", Category: "Remote Access", Shell: "powershell", OS: "windows",
			Body: `Stop-Service tvnserver -ErrorAction SilentlyContinue
$app = Get-ItemProperty 'HKLM:\Software\Microsoft\Windows\CurrentVersion\Uninstall\*' | Where-Object { $_.DisplayName -like 'TightVNC*' } | Select-Object -First 1
if ($app) { Start-Process msiexec.exe -ArgumentList '/x', $app.PSChildName, '/qn', '/norestart' -Wait; 'TightVNC removed' } else { 'TightVNC not installed' }`},
		{Name: "Enable Remote Desktop (RDP)", Category: "Remote Access", Shell: "powershell", OS: "windows",
			Body: `Set-ItemProperty 'HKLM:\System\CurrentControlSet\Control\Terminal Server' -Name fDenyTSConnections -Value 0
Set-ItemProperty 'HKLM:\System\CurrentControlSet\Control\Terminal Server\WinStations\RDP-Tcp' -Name UserAuthentication -Value 1
Write-Output "RDP enabled with NLA. Connect through the RMM tunnel; no firewall rule needed."`},
		{Name: "Disk usage", Category: "Diagnostics", Shell: "bash", OS: "linux", Body: "df -h; echo; du -xh / --max-depth=1 2>/dev/null | sort -h | tail -15"},
		{Name: "Top processes", Category: "Diagnostics", Shell: "bash", OS: "linux", Body: "ps aux --sort=-%cpu | head -15"},
		{Name: "Failed systemd units", Category: "Diagnostics", Shell: "bash", OS: "linux", Body: "systemctl --failed --no-pager"},
		{Name: "Enable UFW firewall (allow SSH)", Category: "Security", Shell: "bash", OS: "linux", Body: "ufw allow OpenSSH && ufw --force enable && ufw status verbose"},
		{Name: "macOS: disk + battery health", Category: "Diagnostics", Shell: "bash", OS: "darwin", Body: "diskutil list; df -h /; system_profiler SPPowerDataType | grep -E 'Cycle Count|Condition|Maximum Capacity'"},
		{Name: "macOS: enable application firewall", Category: "Security", Shell: "bash", OS: "darwin", Body: "/usr/libexec/ApplicationFirewall/socketfilterfw --setglobalstate on; /usr/libexec/ApplicationFirewall/socketfilterfw --getglobalstate"},
	}
}
