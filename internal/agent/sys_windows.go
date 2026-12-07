//go:build windows

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/dnasty0525/techrx-rmm/internal/proto"
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procGetSystemTimes       = kernel32.NewProc("GetSystemTimes")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetTickCount64       = kernel32.NewProc("GetTickCount64")
	procGetLogicalDrives     = kernel32.NewProc("GetLogicalDriveStringsW")
	procGetDriveType         = kernel32.NewProc("GetDriveTypeW")
	procGetDiskFreeSpaceEx   = kernel32.NewProc("GetDiskFreeSpaceExW")
)

func ftToU64(ft syscall.Filetime) uint64 { return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime) }

func cpuTimes() (idle, total uint64, ok bool) {
	var i, k, u syscall.Filetime
	r, _, _ := procGetSystemTimes.Call(uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
	if r == 0 {
		return 0, 0, false
	}
	// kernel time includes idle time
	return ftToU64(i), ftToU64(k) + ftToU64(u), true
}

type memStatusEx struct {
	Length, MemoryLoad                       uint32
	TotalPhys, AvailPhys                     uint64
	TotalPageFile, AvailPageFile             uint64
	TotalVirtual, AvailVirtual, AvailExtVirt uint64
}

func memInfo() (totalMB, usedPct float64) {
	m := memStatusEx{Length: uint32(unsafe.Sizeof(memStatusEx{}))}
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m))); r == 0 || m.TotalPhys == 0 {
		return 0, 0
	}
	return round1(float64(m.TotalPhys) / 1048576), round1(100 * float64(m.TotalPhys-m.AvailPhys) / float64(m.TotalPhys))
}

func uptimeSec() int64 {
	r, _, _ := procGetTickCount64.Call()
	return int64(r / 1000)
}

func bootTime() int64 { return time.Now().Unix() - uptimeSec() }

func disks() []proto.DiskUsage {
	buf := make([]uint16, 512)
	n, _, _ := procGetLogicalDrives.Call(uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	if n == 0 {
		return nil
	}
	var out []proto.DiskUsage
	// the buffer is a double-NUL-terminated list of strings
	start := 0
	for i := 0; i < int(n); i++ {
		if buf[i] != 0 {
			continue
		}
		root := syscall.UTF16ToString(buf[start:i])
		start = i + 1
		if root == "" {
			continue
		}
		p, _ := syscall.UTF16PtrFromString(root)
		if t, _, _ := procGetDriveType.Call(uintptr(unsafe.Pointer(p))); t != 3 { // DRIVE_FIXED
			continue
		}
		var freeAvail, total, totalFree uint64
		if r, _, _ := procGetDiskFreeSpaceEx.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&freeAvail)),
			uintptr(unsafe.Pointer(&total)), uintptr(unsafe.Pointer(&totalFree))); r == 0 || total == 0 {
			continue
		}
		used := total - totalFree
		out = append(out, proto.DiskUsage{Mount: strings.TrimSuffix(root, `\`), TotalGB: round1(float64(total) / 1e9),
			UsedGB: round1(float64(used) / 1e9), Percent: round1(100 * float64(used) / float64(total))})
	}
	return out
}

func regString(path, name string) string {
	var h syscall.Handle
	p, _ := syscall.UTF16PtrFromString(path)
	if syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, p, 0, syscall.KEY_READ|0x0100 /*WOW64_64KEY*/, &h) != nil {
		return ""
	}
	defer syscall.RegCloseKey(h)
	n, _ := syscall.UTF16PtrFromString(name)
	var typ, size uint32
	if syscall.RegQueryValueEx(h, n, nil, &typ, nil, &size) != nil || size == 0 {
		return ""
	}
	buf := make([]uint16, size/2+1)
	if syscall.RegQueryValueEx(h, n, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &size) != nil {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

func osInfo() (string, string) {
	const k = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`
	name := regString(k, "ProductName")
	build := regString(k, "CurrentBuild")
	var b int
	fmt.Sscan(build, &b)
	if b >= 22000 { // Windows 11 still reports "Windows 10" in ProductName
		name = strings.Replace(name, "Windows 10", "Windows 11", 1)
	}
	ver := strings.TrimSpace(regString(k, "DisplayVersion") + " build " + build)
	return name, ver
}

var (
	userMu      sync.Mutex
	userCache   string
	userFetched time.Time
)

func loggedUser() string {
	userMu.Lock()
	defer userMu.Unlock()
	if time.Since(userFetched) > 5*time.Minute {
		out, _ := powershell(context.Background(), 20*time.Second, "(Get-CimInstance Win32_ComputerSystem).UserName")
		userCache, userFetched = firstLine(out), time.Now()
	}
	return userCache
}

func collectMetrics(s *cpuSampler) proto.Metrics {
	total, pct := memInfo()
	return proto.Metrics{CPU: s.percent(), MemPercent: pct, MemTotalMB: total, Disks: disks(), UptimeSec: uptimeSec(), LoggedUser: loggedUser()}
}

const inventoryPS = `$cs=Get-CimInstance Win32_ComputerSystem; $bios=Get-CimInstance Win32_BIOS; $cpu=Get-CimInstance Win32_Processor | Select-Object -First 1
$sw = Get-ItemProperty 'HKLM:\Software\Microsoft\Windows\CurrentVersion\Uninstall\*','HKLM:\Software\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall\*' -ErrorAction SilentlyContinue |
  Where-Object { $_.DisplayName -and -not $_.SystemComponent -and -not $_.ParentKeyName } |
  Sort-Object DisplayName -Unique | ForEach-Object { @{name=[string]$_.DisplayName; version=[string]$_.DisplayVersion; publisher=[string]$_.Publisher} }
$tpm = try { (Get-CimInstance -Namespace root/cimv2/security/microsofttpm -ClassName Win32_Tpm -ErrorAction Stop).SpecVersion } catch { '' }
$bl = try { (Get-BitLockerVolume -MountPoint $env:SystemDrive -ErrorAction Stop).ProtectionStatus.ToString() } catch { '' }
@{vendor=[string]$cs.Manufacturer; model=[string]$cs.Model; serial=[string]$bios.SerialNumber; cpu=[string]$cpu.Name.Trim();
  domain=[string]$cs.Domain; bios=[string]$bios.SMBIOSBIOSVersion; tpm=[string]$tpm; bitlocker=$bl; software=@($sw)} | ConvertTo-Json -Depth 4 -Compress`

func collectInventory() proto.Inventory {
	host, _ := os.Hostname()
	name, ver := osInfo()
	total, _ := memInfo()
	inv := proto.Inventory{Hostname: host, OS: name, OSVersion: ver, Arch: os.Getenv("PROCESSOR_ARCHITECTURE"),
		CPUCores: numCPU(), MemTotalMB: total, Disks: disks(), Extra: map[string]string{}}
	inv.IPs, inv.MACs = netAddrs()
	out, err := powershell(context.Background(), 2*time.Minute, inventoryPS)
	if err != nil {
		inv.Extra["error"] = truncateStr(out, 300)
		return inv
	}
	var r struct {
		Vendor, Model, Serial, CPU, Domain, BIOS, TPM, BitLocker string
		Software                                                 []proto.Software
	}
	if json.Unmarshal([]byte(out), &r) == nil {
		inv.Vendor, inv.Model, inv.Serial, inv.CPUModel, inv.Software = r.Vendor, r.Model, r.Serial, r.CPU, r.Software
		inv.Extra["domain"], inv.Extra["bios"], inv.Extra["tpm"], inv.Extra["bitlocker_c"] = r.Domain, r.BIOS, r.TPM, r.BitLocker
	}
	return inv
}

func truncateStr(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// securityPS is the Windows "agent hook" for AV / firewall / backup
// products: Defender, Windows Security Center (third-party AV + firewall),
// Windows Firewall profiles, and well-known vendor services.
const securityPS = `$r=@()
try { $mp=Get-MpComputerStatus -ErrorAction Stop
  $r+=@{category='antivirus';name='Microsoft Defender';enabled=[bool]($mp.AntivirusEnabled -and $mp.RealTimeProtectionEnabled -and $mp.AMRunningMode -ne 'Passive Mode');
    up_to_date=[bool]($mp.AntivirusSignatureAge -le 3);source='defender';
    detail="mode $($mp.AMRunningMode); signatures $($mp.AntivirusSignatureAge)d old; quick scan $($mp.QuickScanAge)d ago"} } catch {}
try { Get-CimInstance -Namespace root/SecurityCenter2 -ClassName AntiVirusProduct -ErrorAction Stop | Where-Object { $_.displayName -notmatch 'Defender' } | ForEach-Object {
  $h='{0:x6}' -f [int]$_.productState
  $r+=@{category='antivirus';name=[string]$_.displayName;enabled=($h.Substring(2,2) -in '10','11');up_to_date=($h.Substring(4,2) -eq '00');source='securitycenter';detail="state 0x$h"} } } catch {}
try { Get-CimInstance -Namespace root/SecurityCenter2 -ClassName FirewallProduct -ErrorAction Stop | ForEach-Object {
  $h='{0:x6}' -f [int]$_.productState
  $r+=@{category='firewall';name=[string]$_.displayName;enabled=($h.Substring(2,2) -in '10','11');source='securitycenter';detail="state 0x$h"} } } catch {}
try { $p=Get-NetFirewallProfile -ErrorAction Stop; $off=@($p | Where-Object { -not $_.Enabled } | ForEach-Object Name)
  $r+=@{category='firewall';name='Windows Firewall';enabled=($off.Count -eq 0);source='netfirewall';detail=$(if($off.Count){"disabled profiles: $($off -join ', ')"}else{'all profiles on'})} } catch {}
$known=@{
 'EPSecurityService'=@('antivirus','Bitdefender Endpoint Security');'MBAMService'=@('antivirus','Malwarebytes');'MBEndpointAgent'=@('antivirus','Malwarebytes Endpoint Agent');
 'SentinelAgent'=@('antivirus','SentinelOne');'CSFalconService'=@('antivirus','CrowdStrike Falcon');'SAVService'=@('antivirus','Sophos');'ekrn'=@('antivirus','ESET');
 'WRSVC'=@('antivirus','Webroot');'VeeamEndpointBackupSvc'=@('backup','Veeam Agent');'MMS'=@('backup','Acronis Managed Machine Service');
 'bzserv'=@('backup','Backblaze');'CrashPlanService'=@('backup','CrashPlan');'Datto RMM'=@('backup','Datto');'CbBackupSvc'=@('backup','MSP360 Backup');'DuplicatiService'=@('backup','Duplicati')}
foreach($k in $known.Keys){ $s=Get-Service -Name $k -ErrorAction SilentlyContinue; if($s){ $r+=@{category=$known[$k][0];name=$known[$k][1];enabled=($s.Status -eq 'Running');source="service:$k";detail="service $($s.Status)"} } }
try { $wb=Get-WBSummary -ErrorAction Stop; if($wb.LastSuccessfulBackupTime){ $age=((Get-Date)-$wb.LastSuccessfulBackupTime).TotalHours
  $r+=@{category='backup';name='Windows Server Backup';enabled=$true;up_to_date=($age -lt 36);source='wbadmin';detail="last success $([int]$age)h ago"} } } catch {}
ConvertTo-Json -InputObject @($r) -Depth 3 -Compress`

func collectSecurity() []proto.SecurityProduct {
	out, err := powershell(context.Background(), 90*time.Second, securityPS)
	if err != nil {
		return nil
	}
	var items []struct {
		Category, Name, Source, Detail string
		Enabled                        bool
		UpToDate                       *bool `json:"up_to_date"`
	}
	if json.Unmarshal([]byte(out), &items) != nil {
		return nil
	}
	var res []proto.SecurityProduct
	for _, it := range items {
		res = append(res, proto.SecurityProduct{Category: it.Category, Name: it.Name, Enabled: it.Enabled, UpToDate: it.UpToDate, Detail: it.Detail, Source: it.Source})
	}
	return res
}

// ---------- Windows Update via the WUA COM API ----------

const patchScanPS = `$s=New-Object -ComObject Microsoft.Update.Session; $s.ClientApplicationID='RMM Agent'
$res=$s.CreateUpdateSearcher().Search("IsInstalled=0 and IsHidden=0 and Type='Software'")
$list=@(foreach($u in $res.Updates){ $kb=($u.KBArticleIDs | Select-Object -First 1)
  @{id=$(if($kb){"KB$kb"}else{$u.Identity.UpdateID}); uid=$u.Identity.UpdateID; title=$u.Title; severity=[string]$u.MsrcSeverity;
    category=(($u.Categories | ForEach-Object Name) -join ', '); size_mb=[math]::Round($u.MaxDownloadSize/1MB,1)} })
$rb=(New-Object -ComObject Microsoft.Update.SystemInfo).RebootRequired
ConvertTo-Json -InputObject @{patches=$list; reboot=$rb} -Depth 3 -Compress`

func (a *Agent) scanPatches(ctx context.Context, out io.Writer) (proto.PatchList, error) {
	pl := proto.PatchList{Scanned: time.Now().Unix()}
	o, err := powershell(ctx, 20*time.Minute, patchScanPS)
	if err != nil {
		return pl, fmt.Errorf("windows update scan failed: %v: %s", err, truncateStr(o, 500))
	}
	var r struct {
		Patches []proto.Patch `json:"patches"`
		Reboot  bool          `json:"reboot"`
	}
	if err := json.Unmarshal([]byte(o), &r); err != nil {
		return pl, fmt.Errorf("parse scan output: %v", err)
	}
	for i := range r.Patches {
		r.Patches[i].Source = "windows_update"
	}
	pl.Patches, pl.RebootRequired = r.Patches, r.Reboot
	return pl, nil
}

func (a *Agent) installPatches(ctx context.Context, j proto.Job, out *streamWriter) (int, error) {
	if len(j.PatchIDs) == 0 {
		return 0, nil
	}
	ids := make([]string, len(j.PatchIDs))
	for i, p := range j.PatchIDs {
		ids[i] = psQuote(p)
	}
	script := fmt.Sprintf(`$ids=@(%s)
$s=New-Object -ComObject Microsoft.Update.Session; $s.ClientApplicationID='RMM Agent'
$res=$s.CreateUpdateSearcher().Search("IsInstalled=0 and IsHidden=0 and Type='Software'")
$col=New-Object -ComObject Microsoft.Update.UpdateColl
foreach($u in $res.Updates){ $kb=($u.KBArticleIDs | Select-Object -First 1)
  if(($ids -contains "KB$kb") -or ($ids -contains $u.Identity.UpdateID)){ if(-not $u.EulaAccepted){$u.AcceptEula()}; [void]$col.Add($u); "queued: $($u.Title)" } }
if($col.Count -eq 0){ 'Nothing to install (already installed or superseded)'; exit 0 }
'Downloading...'; $d=$s.CreateUpdateDownloader(); $d.Updates=$col; [void]$d.Download()
'Installing...'; $i=$s.CreateUpdateInstaller(); $i.Updates=$col; $r=$i.Install()
for($k=0;$k -lt $col.Count;$k++){ $c=$r.GetUpdateResult($k).ResultCode; "$(@('NotStarted','InProgress','Succeeded','SucceededWithErrors','Failed','Aborted')[$c]): $($col.Item($k).Title)" }
"Overall result code $($r.ResultCode); reboot required: $($r.RebootRequired)"
if($r.ResultCode -ge 4){ exit 1 }`, strings.Join(ids, ","))
	return a.runScript(ctx, j.ID, "powershell", script, time.Duration(j.TimeoutSec)*time.Second, out)
}

// ---------- service (scheduled task running as SYSTEM) ----------
// A startup scheduled task avoids needing the Windows service control
// protocol while still running at boot as SYSTEM with auto-restart.

func InstallService(exe string) error {
	ps := fmt.Sprintf(`$a=New-ScheduledTaskAction -Execute %s -Argument 'run'
$t=New-ScheduledTaskTrigger -AtStartup
$s=New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable -MultipleInstances IgnoreNew
$p=New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
Register-ScheduledTask -TaskName 'RMM Agent' -Action $a -Trigger $t -Settings $s -Principal $p -Force | Out-Null
Stop-ScheduledTask -TaskName 'RMM Agent' -ErrorAction SilentlyContinue
Start-ScheduledTask -TaskName 'RMM Agent'`, psQuote(exe))
	out, err := powershell(context.Background(), 60*time.Second, ps)
	if err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	return nil
}

func UninstallService() error {
	powershell(context.Background(), 60*time.Second, `Stop-ScheduledTask -TaskName 'RMM Agent' -ErrorAction SilentlyContinue; Unregister-ScheduledTask -TaskName 'RMM Agent' -Confirm:$false -ErrorAction SilentlyContinue`)
	return nil
}

func DefaultInstallPath() string {
	pf := os.Getenv("ProgramFiles")
	if pf == "" {
		pf = `C:\Program Files`
	}
	return filepath.Join(pf, "RMM Agent", "rmm-agent.exe")
}

func LogPath() string { return filepath.Join(ConfigDir(), "agent.log") }
