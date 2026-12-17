#!/usr/bin/env bash
# setup_hosts.sh — idempotent setup for the REBE mock backend. Undo everything with uninstall.sh.
#
# Why this is the setup that matters (Proton + WinHTTP):
#   * DNS: the game's container uses the HOST /etc/hosts  -> needs entries there (sudo).
#     (Wine's drive_c/.../etc/hosts is NOT used.)
#   * TLS: the game uses WinHTTP -> Wine schannel -> trusts Wine's root store, which Wine
#     rebuilds at every start from the Steam Linux Runtime's
#     /etc/ssl/certs/ca-certificates.crt (it deletes certs added to the registry by hand,
#     and SSL_CERT_FILE is ignored). So we append our CA to that runtime bundle.
#   * Port 443 is privileged -> sysctl to let a normal user bind it (sudo, resets on reboot).
set -e

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"   # project folder (scripts live in scripts/linux)
CERTS="$ROOT/config/certs"
STEAM_COMMON="$HOME/.local/share/Steam/steamapps/common"
HOSTNAMES=(hjm.rebe.capcom.com hjm.qa.rebe.capcom.com game.capcom.com)

echo "=== REBE Mock Backend Setup ==="

# 1. Certificates ----------------------------------------------------------------
if [ ! -f "$CERTS/server.crt" ] || [ ! -f "$CERTS/ca.crt" ]; then
    echo "[1/4] Generating certificates..."
    mkdir -p "$CERTS"; cd "$CERTS"
    openssl genrsa -out ca.key 2048 2>/dev/null
    openssl req -new -x509 -days 3650 -key ca.key -out ca.crt \
        -subj "/O=reverse-offline/CN=reverse-offline Local Root CA" 2>/dev/null
    openssl genrsa -out server.key 2048 2>/dev/null
    cat > server.ext <<EOF
[req]
req_extensions = v3_req
distinguished_name = dn
prompt = no
[dn]
CN = hjm.rebe.capcom.com
[v3_req]
subjectAltName = @alt_names
extendedKeyUsage = serverAuth
[alt_names]
DNS.1 = hjm.rebe.capcom.com
DNS.2 = *.rebe.capcom.com
DNS.3 = hjm.qa.rebe.capcom.com
DNS.4 = game.capcom.com
DNS.5 = *.capcom.com
EOF
    openssl req -new -key server.key -out server.csr -config server.ext 2>/dev/null
    openssl x509 -req -days 3650 -in server.csr -CA ca.crt -CAkey ca.key \
        -CAcreateserial -out server.crt -extfile server.ext -extensions v3_req 2>/dev/null
    rm -f server.csr server.ext ca.srl          # generation leftovers
    cd "$ROOT"
else
    echo "[1/4] Certificates exist."
fi

# 2. Trust the CA inside the Steam Linux Runtime (what Wine actually reads) ------
echo "[2/4] Adding mock CA to Steam Linux Runtime CA bundle(s)..."
MARKER="$(sed -n '2p' "$CERTS/ca.crt")"
found=0
for B in "$STEAM_COMMON"/SteamLinuxRuntime_*/*_platform_*/files/etc/ssl/certs/ca-certificates.crt; do
    [ -f "$B" ] || continue
    found=1
    if grep -qF "$MARKER" "$B"; then
        echo "   already trusted: $B"
    else
        # append in place (keeps the hardlink into the live container copy)
        { printf '\n'; cat "$CERTS/ca.crt"; } >> "$B"
        echo "   added to: $B"
    fi
done
[ $found = 1 ] || echo "   WARNING: no SteamLinuxRuntime bundle found under $STEAM_COMMON"
echo "   NOTE: a Steam runtime update or 'Verify integrity' on the runtime reverts this — just rerun setup_hosts.sh."
echo "   NOTE: the game must be (re)started AFTER this step for Wine to pick up the CA."

# 3. Host /etc/hosts ------------------------------------------------------------
echo "[3/4] Checking /etc/hosts..."
missing=()
for h in "${HOSTNAMES[@]}"; do
    grep -qE "^127\.0\.0\.1[[:space:]]+$h([[:space:]]|$)" /etc/hosts || missing+=("$h")
done
if [ ${#missing[@]} -eq 0 ]; then
    echo "   OK"
else
    echo "   Missing: ${missing[*]}  — run:"
    printf "     printf '"; for h in "${missing[@]}"; do printf '127.0.0.1  %s\\n' "$h"; done; printf "' | sudo tee -a /etc/hosts\n"
fi

# 4. Port 443 -------------------------------------------------------------------
echo "[4/4] Checking port 443 permission..."
UNPRIV=$(cat /proc/sys/net/ipv4/ip_unprivileged_port_start 2>/dev/null || echo 1024)
if [ "$UNPRIV" -le 443 ]; then
    echo "   OK (ip_unprivileged_port_start=$UNPRIV)"
else
    echo "   Not allowed yet — run (resets on reboot):"
    echo "     sudo sysctl net.ipv4.ip_unprivileged_port_start=443"
fi

echo "Setup done."
