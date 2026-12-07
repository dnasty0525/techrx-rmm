# Security policy

TechRx RMM runs code as SYSTEM/root on every managed machine, so security reports are taken seriously.

## Reporting a vulnerability

**Please don't open a public issue.** Use GitHub's private reporting instead: **Security › Report a vulnerability** on this repository.

Include what you found, how to reproduce it, and the version (`rmm-agent version`, or the release tag). You'll get an acknowledgement within a few days. Fixes ship as a new release, credited to you unless you'd rather not be named.

## Supported versions

Only the latest release receives security fixes.

## Hardening checklist for operators

- Serve the console over HTTPS only. The installer sets up Caddy, so never use `-insecure-dev` in production.
- Put the console behind an extra login layer (Cloudflare Access, Tailscale, a VPN) until built-in 2FA ships. Exclude `/agent/ws`, `/download/*`, `/portal/*` and `/hooks/*` from that layer.
- Give technicians the `tech` role, not `admin`. Use `readonly` for anyone who only needs to look.
- Back up `/opt/rmm/data` and keep the backup private. It holds password hashes, API tokens and integration keys.
- Review **Settings › Audit log** regularly. Every script, terminal session and tunnel is recorded there.
- Code-sign the Windows agent before deploying it widely.
