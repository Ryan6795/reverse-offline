#!/usr/bin/env bash
# uninstall.sh — undo every system change made for the REBE mock backend
# (by setup_hosts.sh, install_steamblock.sh, install_ptrace.sh AND by earlier attempts). Safe to run more than once.
# Quit the game first. Steps needing root use sudo and will prompt.
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"   # project folder (scripts live in scripts/linux)
STEAM_COMMON="$HOME/.local/share/Steam/steamapps/common"
PFX="$HOME/.local/share/Steam/steamapps/compatdata/1236300/pfx"

echo "=== REBE mock: removing changes ==="

# 1. Stop our processes
echo "[1] Stopping mock server / helpers..."
pkill -f "$ROOT/reverse-offline" 2>/dev/null
pkill -f 'socat TCP4-LISTEN:443'       2>/dev/null

# remove_ca <bundle> <ca.crt>: delete the CA's PEM block from a bundle in place (keeps inode/hardlinks)
remove_ca() {
    local bundle="$1" ca="$2" body tmp
    body=$(grep -v -- '-----' "$ca" | tr -d '\r\n')
    tmp=$(mktemp)
    if awk -v body="$body" '
        /-----BEGIN CERTIFICATE-----/ { inb = 1; buf = $0 "\n"; cur = ""; next }
        inb { buf = buf $0 "\n"
              if ($0 ~ /-----END CERTIFICATE-----/) { inb = 0; if (cur == body) found = 1; else printf "%s", buf }
              else cur = cur $0
              next }
        { print }
        END { exit found ? 0 : 3 }' "$bundle" > "$tmp"; then
        cat "$tmp" > "$bundle" && echo "   removed from $bundle"
    else
        echo "   not present in $bundle"
    fi
    rm -f "$tmp"
}

# 1b. ptrace setting for the position tracker (install_ptrace.sh)
if [ -e /etc/sysctl.d/60-reverse-offline-ptrace.conf ]; then
    sudo rm -f /etc/sysctl.d/60-reverse-offline-ptrace.conf
    sudo sysctl -q -w kernel.yama.ptrace_scope=1
    echo "   ptrace_scope restored to 1 (removed /etc/sysctl.d/60-reverse-offline-ptrace.conf)"
fi

# 2. Remove our CA from the Steam Linux Runtime bundle(s)
echo "[2] Removing mock CA from Steam Linux Runtime CA bundle(s)..."
for B in "$STEAM_COMMON"/SteamLinuxRuntime_*/*_platform_*/files/etc/ssl/certs/ca-certificates.crt; do
    [ -f "$B" ] || continue
    remove_ca "$B" "$ROOT/config/certs/ca.crt"
done
# hosts files written into live container dirs by inject_hosts.sh
for H in "$STEAM_COMMON"/SteamLinuxRuntime_*/var/tmp-*/usr/etc/hosts; do
    [ -f "$H" ] && grep -q 'rebe.capcom.com' "$H" && rm -f "$H" && echo "   removed $H"
done

# 3. Wine prefix: hosts lines + leftover registry cert index (earlier attempts)
echo "[3] Cleaning Wine prefix..."
WH="$PFX/drive_c/windows/system32/drivers/etc/hosts"
if [ -f "$WH" ]; then
    sed -i -E '/REBE mock backend/d; /[[:space:]](hjm\.rebe|hjm\.qa\.rebe|game)\.capcom\.com[[:space:]]*$/d' "$WH"
    echo "   cleaned $WH"
fi
if pgrep -f 'Reverse.exe' >/dev/null; then
    echo "   game is running — skipping registry clean (quit the game and rerun)"
elif [ -f "$PFX/system.reg" ]; then
    THUMB=$(openssl x509 -in "$ROOT/config/certs/ca.crt" -noout -fingerprint -sha1 2>/dev/null | sed 's/.*=//;s/://g')
    if [ -n "$THUMB" ] && grep -q "\"$THUMB\"=dword" "$PFX/system.reg"; then
        sed -i "/^\"$THUMB\"=dword:00000001$/d" "$PFX/system.reg"
        echo "   removed registry value $THUMB"
    fi
fi

# 3b. REFramework (only if an old version of this project installed it)
G="$HOME/.local/share/Steam/steamapps/common/Resident Evil ReVerse"
if [ -e "$G/.rebe-mock-installed-dinput8" ]; then
    rm -f "$G/dinput8.dll" "$G/.rebe-mock-installed-dinput8" "$G"/re*_fw_config.txt "$G"/re*_framework_log.txt "$G"/reframework_*.txt "$G"/reframework_crash.dmp "$G"/il2cpp_dump.json
    rm -rf "$G/reframework"
    echo "   removed REFramework from game folder"
    echo "   also remove WINEDLLOVERRIDES=\"dinput8=n,b\" from the Steam launch option"
fi

# 3c. steamblock achievement blocker (only if installed by install_steamblock.sh)
if [ -e "$G/.rebe-mock-steamblock" ] && [ -e "$G/steam_api64_o.dll" ]; then
    mv -f "$G/steam_api64_o.dll" "$G/steam_api64.dll"
    rm -f "$G/.rebe-mock-steamblock" "$G/rebe_mock.ini" "$G/rebe_achievements.log"
    echo "   restored original steam_api64.dll (achievement blocker removed)"
fi

# 4. Root-level changes
echo "[4] Root-level changes (sudo will prompt)..."
# /etc/hosts
if grep -qE '[[:space:]](hjm\.rebe|hjm\.qa\.rebe|game)\.capcom\.com[[:space:]]*$' /etc/hosts; then
    sudo cp /etc/hosts /etc/hosts.rebe-mock.bak
    sudo sed -i -E '/^127\.0\.0\.1[[:space:]]+(hjm\.rebe|hjm\.qa\.rebe|game)\.capcom\.com[[:space:]]*$/d' /etc/hosts
    echo "   /etc/hosts cleaned (backup: /etc/hosts.rebe-mock.bak)"
else
    echo "   /etc/hosts: nothing to remove"
fi
# iptables NAT redirect added by an earlier attempt (not persistent, but remove if present)
if command -v iptables >/dev/null; then
    n=0
    while sudo iptables -t nat -D OUTPUT -d 216.137.53.0/24 -p tcp --dport 443 -j REDIRECT --to-port 443 2>/dev/null; do n=$((n+1)); done
    echo "   iptables: removed $n redirect rule(s)"
fi
# ufw rules for hosting lobbies (only if they were added)
if command -v ufw >/dev/null; then
    sudo ufw delete allow 5080/tcp >/dev/null 2>&1 && echo "   ufw: removed 5080/tcp"
    sudo ufw delete allow 5070/udp >/dev/null 2>&1 && echo "   ufw: removed 5070/udp"
fi
# debugger-attach permission opened for handshake reverse engineering (default on this distro: 1)
if [ "$(cat /proc/sys/kernel/yama/ptrace_scope 2>/dev/null)" = 0 ]; then
    sudo sysctl -q kernel.yama.ptrace_scope=1 && echo "   ptrace_scope reset to 1"
fi
# low-port sysctl (default is 1024; also resets on reboot)
if [ "$(cat /proc/sys/net/ipv4/ip_unprivileged_port_start)" != 1024 ]; then
    sudo sysctl -q net.ipv4.ip_unprivileged_port_start=1024 && echo "   ip_unprivileged_port_start reset to 1024"
fi

echo
echo "Manual step: remove the Steam launch option for RE:Verse if you set one:"
echo "   SSL_CERT_FILE=$ROOT/config/certs/ca_bundle.crt %command%"
echo "Done."
