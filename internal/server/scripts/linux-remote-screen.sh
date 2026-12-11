#!/bin/bash
# TechRx RMM: set up remote screen on a Linux desktop (Ubuntu/Debian/Mint).
# - Wayland-only GNOME (Ubuntu 25.10+): enables GNOME Desktop Sharing (RDP) for
#   the logged-in user with a random password; connect with Remote Desktop
#   through the RMM tunnel (rmm-agent connect -port 3389 -launch).
# - Xorg desktops: installs x11vnc as a localhost-only service for the browser
#   viewer, sets a random VNC password, switches GDM to Xorg where possible.
# Run as root. Re-run any time to reset the password.
set -e
if ! systemctl list-unit-files 2>/dev/null | grep -qE '^(gdm3?|lightdm|sddm)\.service'; then
  echo "No desktop login manager (gdm/lightdm/sddm) found. This looks like a server without a desktop."
  echo "Use SSH through the tunnel instead: rmm-agent connect ... -port 22"
  exit 1
fi
export DEBIAN_FRONTEND=noninteractive

# ---------------------------------------------------------------------------
# Wayland-only GNOME (Ubuntu 25.10+, Fedora 43+): x11vnc can't capture it.
# Use GNOME's built-in Desktop Sharing (RDP) for the logged-in user instead.
# ---------------------------------------------------------------------------
gnome_wayland_only() {
  command -v grdctl >/dev/null || return 1
  pgrep -x gnome-shell >/dev/null || return 1
  # an Xorg GNOME session still installed means x11vnc can work after a reboot
  if grep -qil gnome /usr/share/xsessions/*.desktop 2>/dev/null; then return 1; fi
  return 0
}

setup_gnome_rdp() {
  SUSER=""
  for s in $(loginctl list-sessions --no-legend 2>/dev/null | awk '{print $1}'); do
    if [ "$(loginctl show-session "$s" -p Type --value)" = wayland ] && \
       [ "$(loginctl show-session "$s" -p Class --value)" = user ] && \
       [ "$(loginctl show-session "$s" -p Active --value)" = yes ]; then
      SUSER=$(loginctl show-session "$s" -p Name --value); break
    fi
  done
  if [ -z "$SUSER" ]; then
    echo "This is a Wayland-only GNOME desktop: screen sharing uses GNOME Desktop Sharing (RDP),"
    echo "which shares the logged-in session. Nobody is logged in on the desktop right now."
    echo "Log in on the machine (or enable automatic login), then run this script again."
    exit 1
  fi
  SUID=$(id -u "$SUSER")
  SHOME=$(getent passwd "$SUSER" | cut -d: -f6)
  as_user() { runuser -u "$SUSER" -- env XDG_RUNTIME_DIR="/run/user/$SUID" DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$SUID/bus" "$@"; }

  # an old x11vnc setup can't work here; remove it to avoid confusion
  systemctl disable --now x11vnc >/dev/null 2>&1 || true

  D="$SHOME/.local/share/gnome-remote-desktop"
  as_user mkdir -p "$D"
  if [ ! -s "$D/rmm-tls.crt" ] || [ ! -s "$D/rmm-tls.key" ]; then
    as_user openssl req -new -x509 -nodes -newkey rsa:2048 -days 3650 -subj "/CN=$(hostname)" \
      -keyout "$D/rmm-tls.key" -out "$D/rmm-tls.crt" >/dev/null 2>&1
  fi
  RDPUSER=rmm
  RDPPASS=$(tr -dc 'a-zA-Z0-9' </dev/urandom | head -c 16 || true)
  as_user grdctl rdp disable >/dev/null 2>&1 || true
  as_user grdctl rdp set-tls-key "$D/rmm-tls.key"
  as_user grdctl rdp set-tls-cert "$D/rmm-tls.crt"
  if ! as_user grdctl rdp set-credentials "$RDPUSER" "$RDPPASS" 2>/dev/null; then
    printf '%s\n%s\n' "$RDPUSER" "$RDPPASS" | as_user grdctl rdp set-credentials || {
      echo "Could not store the RDP credentials. GNOME keeps them in the user's keyring, which"
      echo "must be unlocked (log in with a password rather than automatic login), then re-run."; exit 1; }
  fi
  as_user grdctl rdp disable-view-only
  as_user grdctl rdp enable
  as_user systemctl --user enable gnome-remote-desktop.service >/dev/null 2>&1 || true
  as_user systemctl --user restart gnome-remote-desktop.service
  sleep 4
  echo "GNOME Desktop Sharing (RDP) enabled for the session of: $SUSER"
  as_user grdctl status 2>/dev/null | sed -n '1,12p'
  echo ""
  echo "RDP username: $RDPUSER"
  echo "RDP password: $RDPPASS"
  echo ""
  echo "This desktop can't be shown in the browser viewer (it only supports RDP)."
  echo "Connect from your Windows PC through the RMM tunnel:"
  echo '  & "C:\Program Files\RMM Agent\rmm-agent.exe" connect -server <your RMM URL> -token <API token> -device <id> -port 3389 -launch'
  echo "Remote Desktop opens automatically; sign in with the username and password above."
  echo "Sharing follows the logged-in user: it stops when they log out. Re-run this script to change the password."
  exit 0
}

if gnome_wayland_only; then setup_gnome_rdp; fi

# ---------------------------------------------------------------------------
# Xorg desktops (Ubuntu 24.04 and older, Mint, Xubuntu...): x11vnc
# ---------------------------------------------------------------------------
if ! command -v x11vnc >/dev/null; then
  echo "Installing x11vnc..."
  if ! UPD=$(apt-get update -qq 2>&1) || echo "$UPD" | grep -q "no longer has a Release file"; then
    if echo "$UPD" | grep -q "no longer has a Release file"; then
      echo "This Ubuntu release ($(lsb_release -cs 2>/dev/null)) is end-of-life: its packages moved to old-releases.ubuntu.com,"
      echo "so x11vnc can't be downloaded. Either upgrade the OS (recommended - EOL releases get no security fixes),"
      echo "or point apt at the archive and run this again:"
      echo "  sed -i -E 's#http://(archive|security)\.ubuntu\.com#http://old-releases.ubuntu.com#g' /etc/apt/sources.list.d/ubuntu.sources /etc/apt/sources.list"
      echo "  apt-get update"
    else
      echo "apt-get update failed:"; echo "$UPD"
    fi
    exit 1
  fi
  apt-get install -y -qq x11vnc >/dev/null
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
if pgrep -x Xwayland >/dev/null && ! pgrep -x Xorg >/dev/null; then NEED_REBOOT=1; fi

PW=$(tr -dc 'a-zA-Z0-9' </dev/urandom | head -c 8 || true)
x11vnc -storepasswd "$PW" /etc/x11vnc.pass >/dev/null 2>&1
chmod 600 /etc/x11vnc.pass

# Launcher: attach to the newest X server (the logged-in desktop, or else the
# login screen) using that server's own -auth file, and re-attach when a
# user logs in or out. Avoids x11vnc's FINDDISPLAY, which needs netstat and
# a HOME directory for xauth.
cat > /usr/local/bin/rmm-x11vnc <<'LAUNCHER'
#!/bin/bash
XPROCS=${RMM_XPROCS:-Xorg}
PASS=/etc/x11vnc.pass
LOG=/var/log/x11vnc.log
log() { echo "$(date '+%d/%m/%Y %H:%M:%S') rmm-x11vnc: $*" >> "$LOG"; }

# true if something on localhost:5900 answers with an RFB banner within 3 s
alive_vnc() {
  local b
  b=$(timeout 3 bash -c 'exec 3<>/dev/tcp/127.0.0.1/5900 && head -c 3 <&3' 2>/dev/null)
  [ "$b" = "RFB" ]
}

# newest X server first; prints "<auth file> <pid>"
pick() {
  ps -C "$XPROCS" -o etimes=,pid=,args= 2>/dev/null | sort -n | while read -r _ pid args; do
    auth=$(sed -n 's/.* -auth \([^ ]*\).*/\1/p' <<<"$args")
    if [ -n "$auth" ] && [ -r "$auth" ]; then echo "$auth $pid"; break; fi
  done
}

while true; do
  read -r AUTH XPID <<<"$(pick)"
  if [ -z "$AUTH" ]; then
    if pgrep -x Xwayland >/dev/null; then log "only a Wayland session is running - reboot so the login screen uses Xorg"; fi
    sleep 5; continue
  fi
  attached=0
  for sock in $(ls -1r /tmp/.X11-unix/ 2>/dev/null); do
    DISP=":${sock#X}"
    # -noshm: GDM's Xorg refuses MIT-SHM attaches from a root service (BadAccess), which kills x11vnc
    x11vnc -display "$DISP" -auth "$AUTH" -forever -shared -noxdamage -noshm -repeat -rfbauth "$PASS" \
           -rfbport 5900 -localhost -quiet -o "$LOG" &
    VNC=$!
    sleep 3
    if kill -0 "$VNC" 2>/dev/null; then
      attached=1
      log "attached to display $DISP (X server pid $XPID)"
      fails=0; n=0
      while kill -0 "$VNC" 2>/dev/null; do        # re-attach if a newer session appears
        sleep 8; n=$((n + 1))
        read -r A2 _ <<<"$(pick)"
        if [ "$A2" != "$AUTH" ]; then log "session changed, re-attaching"; kill "$VNC"; break; fi
        # every ~30 s make sure x11vnc still answers; it can wedge after a viewer disconnects
        if [ $((n % 4)) = 0 ]; then
          if alive_vnc; then fails=0; else fails=$((fails + 1)); fi
          if [ "$fails" -ge 2 ]; then log "x11vnc stopped answering, restarting it"; kill -9 "$VNC"; break; fi
        fi
      done
      wait "$VNC" 2>/dev/null
      break
    fi
    wait "$VNC" 2>/dev/null
  done
  [ "$attached" = 0 ] && { log "could not attach using $AUTH"; sleep 5; }
  sleep 1
done
LAUNCHER
chmod 755 /usr/local/bin/rmm-x11vnc

cat > /etc/systemd/system/x11vnc.service <<'UNIT'
[Unit]
Description=x11vnc for RMM remote screen (localhost only)
After=display-manager.service

[Service]
ExecStart=/usr/local/bin/rmm-x11vnc
Restart=always
RestartSec=3

[Install]
WantedBy=graphical.target
UNIT
systemctl daemon-reload
systemctl enable x11vnc >/dev/null 2>&1
systemctl restart x11vnc
sleep 6

echo ""
echo "VNC password: $PW"
echo "Use it in Device > Remote access > Open remote screen. Re-run this script to change it."
if [ "$NEED_REBOOT" = 1 ]; then
  echo ""
  echo "IMPORTANT: this desktop is using Wayland. The login screen is now set to Xorg - REBOOT this"
  echo "machine before connecting (Device > Reboot), then log in on the desktop as usual."
elif (ss -ltn 2>/dev/null || netstat -ltn 2>/dev/null) | grep -q '127.0.0.1:5900'; then
  echo "x11vnc is listening on localhost:5900 - ready."
else
  echo "x11vnc is waiting for a desktop session; see the end of /var/log/x11vnc.log"
fi
