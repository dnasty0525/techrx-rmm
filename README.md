# TechRx RMM

[![CI](https://github.com/dnasty0525/techrx-rmm/actions/workflows/ci.yml/badge.svg)](https://github.com/dnasty0525/techrx-rmm/actions/workflows/ci.yml) [![Release](https://img.shields.io/github/v/release/dnasty0525/techrx-rmm?include_prereleases)](https://github.com/dnasty0525/techrx-rmm/releases/latest)

**Website & install guide:** https://dnasty0525.github.io/techrx-rmm/

A self-hosted remote monitoring and management (RMM) and PSA platform for a computer-repair or MSP business. It has a cross-platform agent, a single-binary server, and a web console. Third-party antivirus, firewall and backup products plug in through connectors.

**No third-party dependencies.** The whole project uses only the Go standard library. That includes the WebSocket transport, the datastore, the PBKDF2 password hashing, and the Stripe and PayPal clients. One `go build` gives you a single static binary for each platform.

```
┌──────────────┐  wss (outbound only)   ┌───────────────────────────┐  https   ┌──────────────┐
│  rmm-agent   │ ─────────────────────▶ │        rmm-server         │ ◀─────── │ Web console  │
│ Win/Mac/Linux│  metrics, inventory,   │ hub · API · schedulers    │          │ (techs)      │
│ runs as      │  jobs, terminal,       │ alerts · patching · PSA   │ ◀─────── │ Client portal│
│ SYSTEM/root  │  TCP tunnels           │ billing · integrations    │          │ (end users)  │
└──────────────┘                        └─────┬───────────────┬─────┘          └──────────────┘
                                              │ vendor APIs   │ Stripe / PayPal / SMTP / chat webhooks
                                    Bitdefender, Malwarebytes, Acronis, Veeam, B2, OPNsense, webhooks
```

Agents only make **outbound** HTTPS connections, so you never open ports on client networks. RDP, VNC, SSH and LAN web UIs all travel through the agent's tunnel.

## Features

| Area | What you get |
|---|---|
| **Monitoring** | Live CPU, RAM and disk for every volume, plus uptime and logged-in user. History is kept at 1-minute resolution for 48 h and hourly for 120 days. Up/down events give you availability %. Charts cover 1 h to 90 d. |
| **Alerts** | Rules for CPU, memory, disk, offline, AV disabled or outdated, firewall off, backup failing, integration critical, and security updates pending for N days. Each rule can be scoped to a client and can auto-resolve, email you, post to Slack/Discord/Teams, and create a ticket. A maintenance mode suppresses alerts. |
| **Remote management** | Scripts in PowerShell, cmd, bash, sh or Python, with live output streaming, timeouts, cancel, and runs across a whole client. Includes a script library with 17 built-ins, an interactive web terminal, software installs (winget, choco, apt, dnf, brew, or an MSI/EXE/PKG URL), reboot, and in-browser VNC (bundled noVNC). RDP, SSH, or any TCP port runs through `rmm-agent connect`. |
| **Patching** | Windows Update through the WUA COM API, apt and dnf/yum on Linux, and softwareupdate on macOS. Policies set auto-approval (none, critical, security, all) on a weekly schedule, with an optional reboot. Techs can approve or decline per device or fleet-wide, or "install now". Installs are reconciled by re-scanning, failures are tracked, and a compliance CSV is available. |
| **Integrations** | API connectors: **Bitdefender GravityZone**, **Malwarebytes/ThreatDown Nebula**, **Acronis Cyber Protect Cloud**, **Veeam B&R**, **Backblaze B2** (backup freshness) and **OPNsense**. Agent hooks report Defender, Security Center AV and firewall, Windows Firewall, ufw, firewalld, nftables, the macOS firewall, Time Machine, Windows Server Backup, and about 15 known AV/backup services. There are also **generic webhooks** for any UTM, backup or EDR tool. Assets are auto-matched to devices by hostname, and remote actions (scan) are supported. |
| **Ticketing** | Tickets come from the client portal (no login, with rate limiting and a honeypot), from alerts automatically, or from techs. Each ticket has a priority-based SLA due date, assignment, internal notes vs. replies that email the requester, and billable time tracking. |
| **Live chat + AI assistant** | Clients chat from their portal page and technicians answer from a **Live chat** inbox with unread badges. An optional AI assistant (Claude, using your Anthropic API key) can answer when the client asks for it or when no technician replies within a set time. It never handles passwords and can't touch devices. It escalates to a ticket, with the transcript, on security incidents, hardware faults or anything it can't solve. |
| **Dashboard & reports** | Fleet KPIs, top CPU and fullest disks, and latest alerts and tickets. Printable client and device reports can be saved as PDF. Inventory, performance and patch data export as CSV. |
| **Billing** | Plans have a base price plus per-workstation, per-server and hourly rates, with included hours. Device usage is tracked daily, and invoices are generated monthly from peak devices plus uninvoiced labor. Invoices go out by **Stripe** (hosted invoice, signed webhook) or **PayPal** (Invoicing v2), or by email. Payment status is polled, and invoices can be generated automatically on the 1st. |
| **Security** | PBKDF2-SHA256 passwords (600k iterations), HttpOnly SameSite=Strict session cookies, CSRF header checks, Origin checks on WebSockets, and admin/tech/readonly roles. Login is rate-limited. API tokens are stored hashed. Each device gets its own token (the enrollment key is single-use per device). Every remote action is written to an audit log. Agent tunnels can't reach public IPs by default. |

## Install

You need an Ubuntu 22.04/24.04 server with a public IP (x86_64 or ARM64; 1 GB RAM is plenty for a few hundred endpoints). Any VPS works, as does Oracle Cloud's Always Free tier.

1. Point a DNS **A record** such as `rmm.yourcompany.com` at the server, and open TCP **80/443** in your cloud firewall (security list / security group / NSG).
2. Run:
   ```bash
   curl -fsSL https://raw.githubusercontent.com/dnasty0525/techrx-rmm/main/deploy/install-server.sh | sudo bash -s rmm.yourcompany.com
   ```
   This downloads the latest release, verifies `SHA256SUMS`, installs the server as a systemd service running as an unprivileged user, and sets up Caddy for automatic HTTPS. Re-run it to upgrade. Pin a version with `RMM_VERSION=v1.0.0`.
3. Open `https://rmm.yourcompany.com`, create the admin account, and set **Settings › General › Public URL**.
4. Set up **Settings › Notifications** (SMTP + chat webhook), and **Settings › Payments** if you bill through Stripe or PayPal.
5. For each customer: **Clients › Add client › Deploy agent**. Copy the one-liner, or push it through GPO, Intune or your current tool.

**Backups:** everything lives in `/opt/rmm/data` (`state.json` + `metrics.gob`). Snapshot it nightly and keep it private.
**Locked out?** `sudo systemctl stop rmm-server && sudo -u rmm /opt/rmm/rmm-server reset-password -data /opt/rmm/data -email you@x.com`

### Local test / development

```bash
make all                                   # bin/rmm-server + dist/rmm-agent-* for 7 platforms (Go 1.24+)
./bin/rmm-server -listen 127.0.0.1:8443 -data ./data -agents ./dist -insecure-dev
```
`-insecure-dev` allows the login cookie over plain HTTP. **Never use it in production.**

### Releases

Pushing a tag such as `v1.0.0` runs `.github/workflows/release.yml`. It builds the server (Linux x64/ARM64, Windows) and all seven agents, writes `SHA256SUMS`, and publishes a GitHub Release. The docs site in `docs/` is deployed to GitHub Pages by `.github/workflows/pages.yml`.

## Using it

* **Remote desktop (Windows):** run the *Enable Remote Desktop (RDP)* script once. Then from your PC:
  `rmm-agent connect -server https://rmm.yourmsp.com -token <API token> -device 12 -port 3389 -launch`
  This opens mstsc against a local port that tunnels to the device. Create tokens under **Settings › API tokens**.
* **Remote screen in the browser:** on a Windows device, go to **Remote access › Set up remote screen**. It installs TightVNC, locks it to the tunnel and prints a VNC password in the job output. Then click **Open remote screen** and enter that password. On macOS, enable Screen Sharing with a VNC password.
* **Reaching LAN gear:** `-host 192.168.1.1 -port 443` reaches a firewall or UTM web UI through any agent on that LAN.
* **Webhooks:** add a "Generic … webhook" integration, then POST `{"hostname":"PC-01","status":"failed","message":"…"}` to the URL it shows. Many field names are accepted: host/device/computer, status/severity/result/level, and message/title/description.
* **Updating agents:** after upgrading the server, devices running an older agent show an **update** tag. Use **Update agent** on a device, **Devices › Update agents** (selected devices, or all outdated ones), or turn on **Settings › General › Automatically update agents**. The agent downloads the matching build from your server, checks its SHA-256 and that it runs, swaps itself in, and restarts through systemd, launchd or Task Scheduler. If the new build fails that self-test, the old agent keeps running.
* **Mobile app:** the console installs as an app. On iPhone, use Safari › Share › **Add to Home Screen**. On Android, use Chrome › ⋮ › **Install app**. It opens full-screen with its own icon and a phone layout, and updates whenever you update the server.
* **Live chat & AI:** go to **Settings › Live chat & AI**. Paste an Anthropic API key to enable the assistant, and add your hours and emergency number so it can pass them on. Share each client's portal link (shown on the client page).
* **Stripe:** add the webhook endpoint `https://rmm.yourmsp.com/hooks/stripe` for `invoice.paid` and `invoice.voided`, and paste the signing secret into Settings.

## Code layout

```
cmd/rmm-server          server entrypoint (+ reset-password)
cmd/rmm-agent           agent: install | run | uninstall | status | connect
internal/proto          agent⇄server wire protocol (JSON control + binary stream frames)
internal/ws             RFC 6455 WebSocket client/server (tested up to 1 MiB frames)
internal/store          embedded datastore (JSON snapshots) + metric time-series
internal/server         hub, REST API, alerts, patching, tickets, portal, billing, reports, web console (embedded)
internal/integrations   connector framework + providers
internal/agent          agent core, jobs, terminal, tunnels, per-OS collectors (sys_windows/linux/darwin.go)
deploy/                 install-server.sh (service + Caddy + firewall), Caddyfile example
docs/                   GitHub Pages site
.github/workflows/      CI, release builds, Pages deploy
```

### Adding a connector

Create `internal/integrations/myvendor.go`, implement `Provider` (`Meta()` + `Sync()`), and call `Register(myvendor{})` from `init()`. You can also implement `Actioner` for remote actions and `WebhookParser` for push payloads. The console builds the config form from `Meta().Fields`. Nothing else needs to change.

## Verified so far

* An end-to-end run on Linux covered enrollment, metrics, inventory (1,047 packages), the security hook, a streamed script with exit code, timeout kill, the web terminal, and a 5.5 MB transfer through the TCP tunnel (byte-identical). Public-IP tunnels were refused. Also tested: webhook → device match → alert → auto-ticket, a portal ticket, a real apt security patch scanned, approved, installed and reconciled, the time entry → invoice line, all reports and CSVs, and server restart with the agent reconnecting automatically.
* Unit tests cover password hashing, Stripe signatures (including tampering and replay), WebSocket framing at the 0/125/126/64K/1M boundaries, webhook parsing, uptime math, auto-approval and plan pricing.
* All seven agent targets cross-compile and pass `go vet`.

## Known limitations / roadmap

* **Windows and macOS agents compile but haven't been run on real machines yet.** Test the PowerShell collectors, patching and the scheduled-task install on a lab PC before wide rollout.
* **Vendor connectors** follow each vendor's published API but haven't been tested against live tenants. Malwarebytes response field names are parsed defensively. Use **Test connection** first.
* The terminal is pipe-based, not a PTY, so full-screen apps (vim, top) won't render. Use VNC or RDP for those.
* On Windows the agent runs as a SYSTEM scheduled task with restart-on-failure, not a native SCM service.
* **Code-sign the agent** (an Authenticode certificate) before deployment, or Defender and SmartScreen may flag an unsigned binary that runs scripts.
* There's no built-in 2FA yet. Until it's added, put the console behind Cloudflare Access, Tailscale or a VPN, because anyone who gets into an admin account can run code on every endpoint.
* The datastore suits hundreds to low thousands of endpoints. Beyond that, swap `internal/store` for Postgres; all access goes through `View`/`Update`.
* Next up: agent self-update, 2FA (TOTP), email-to-ticket, SNMP/network device monitoring, and per-client script variables.

## Contributing & security

See [CONTRIBUTING.md](CONTRIBUTING.md). Please report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

## License

Copyright © 2026 Devin (TechRx Solutions)

TechRx RMM is free software licensed under the **GNU Affero General Public License v3.0** ([LICENSE](LICENSE)). You may use, modify and self-host it, including for your own paying clients. If you run a modified version for others over a network, you must make your modified source available to them under the same license.

Bundled noVNC (`internal/server/web/novnc/`) is © The noVNC authors, licensed under MPL-2.0; see its LICENSE.txt.
