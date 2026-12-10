#!/bin/bash
# TechRx RMM: set up remote screen on a Linux desktop (Ubuntu/Debian/Mint).
# Installs x11vnc as a localhost-only service reached through the RMM tunnel,
# sets a random VNC password, and switches GDM from Wayland to Xorg if needed.
# Run as root. Re-run any time to reset the password.
set -e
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
    x11vnc -display "$DISP" -auth "$AUTH" -forever -shared -noxdamage -repeat -rfbauth "$PASS" \
           -rfbport 5900 -localhost -quiet -o "$LOG" &
    VNC=$!
    sleep 3
    if kill -0 "$VNC" 2>/dev/null; then
      attached=1
      log "attached to display $DISP (X server pid $XPID)"
      while kill -0 "$VNC" 2>/dev/null; do        # re-attach if a newer session appears
        sleep 8
        read -r A2 _ <<<"$(pick)"
        if [ "$A2" != "$AUTH" ]; then log "session changed, re-attaching"; kill "$VNC"; break; fi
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
