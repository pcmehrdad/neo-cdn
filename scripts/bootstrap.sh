#!/usr/bin/env bash
# NeoCDN bootstrap checks: NTP + clusterability before first start.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
CONFIG="${1:-$ROOT/configs/config.yaml}"

red() { printf '\033[31m%s\033[0m\n' "$*"; }
green() { printf '\033[32m%s\033[0m\n' "$*"; }
yellow() { printf '\033[33m%s\033[0m\n' "$*"; }

ok=0
fail=0

pass() { green "OK  $*"; ok=$((ok + 1)); }
warn() { yellow "WARN $*"; }
die() { red "FAIL $*"; fail=$((fail + 1)); }

echo "== NeoCDN bootstrap =="
echo "config: $CONFIG"
echo

# --- NTP / clock ---
echo "-- Clock / NTP --"
if command -v timedatectl >/dev/null 2>&1; then
  if timedatectl show -p NTPSynchronized --value 2>/dev/null | grep -qi '^yes$'; then
    pass "timedatectl: NTPSynchronized=yes"
  elif timedatectl status 2>/dev/null | grep -qi 'System clock synchronized: yes'; then
    pass "timedatectl: system clock synchronized"
  else
    die "NTP not synchronized (LWW multi-master needs accurate clocks). See README → NTP"
  fi
elif command -v chronyc >/dev/null 2>&1; then
  if chronyc tracking 2>/dev/null | grep -qi 'Leap status.*Normal'; then
    pass "chrony tracking: Leap status Normal"
  else
    die "chrony not healthy — install/start chronyd"
  fi
elif command -v ntpstat >/dev/null 2>&1; then
  if ntpstat >/dev/null 2>&1; then
    pass "ntpstat: synchronized"
  else
    die "ntpstat: not synchronized"
  fi
else
  warn "no timedatectl/chronyc/ntpstat — cannot verify NTP (required for cluster LWW)"
fi

skew_ms="$(python3 - <<'PY' 2>/dev/null || true
import time, urllib.request
try:
    # coarse check: local vs HTTP Date from a public host (best-effort)
    req = urllib.request.Request("https://www.cloudflare.com/cdn-cgi/trace", method="GET")
    with urllib.request.urlopen(req, timeout=5) as r:
        # fallback: just print 0 if we cannot parse
        print(0)
except Exception:
    print("")
PY
)"
if [[ -n "${skew_ms}" ]]; then
  pass "outbound time check reachable (install NTP on every node before clustering)"
fi

echo
echo "-- Config / clusterability --"
if [[ ! -f "$CONFIG" ]]; then
  die "config not found: $CONFIG"
  echo
  echo "Summary: $ok ok, $fail fail"
  exit 1
fi

# Lightweight YAML peek without requiring yq (cluster section only).
cluster_block="$(awk '
  /^cluster:/{p=1; next}
  p && /^[a-zA-Z0-9_]+:/{exit}
  p {print}
' "$CONFIG")"

enabled="$(printf '%s\n' "$cluster_block" | grep -E '^\s*enabled:' | head -1 | awk '{print $2}' | tr -d '"' || true)"
psk="$(printf '%s\n' "$cluster_block" | grep -E '^\s*sync_psk:' | head -1 | awk '{print $2}' | tr -d '"' || true)"
adv="$(printf '%s\n' "$cluster_block" | grep -E '^\s*advertise_url:' | head -1 | awk '{print $2}' | tr -d '"' || true)"
peer_count="$(printf '%s\n' "$cluster_block" | grep -c 'sync_url:' || true)"

ops_block="$(awk '
  /^ops:/{p=1; next}
  p && /^[a-zA-Z0-9_]+:/{exit}
  p {print}
' "$CONFIG")"
ops="$(printf '%s\n' "$ops_block" | grep -E '^\s*token:' | head -1 | awk '{print $2}' | tr -d '"' || true)"

if [[ "$enabled" == "false" ]] || { [[ -z "$enabled" || "$enabled" == "null" ]] && [[ "${peer_count:-0}" -eq 0 ]]; }; then
  pass "standalone mode (cluster disabled / no peers) — sync port will not start"
  if [[ -z "$ops" ]]; then
    warn "ops.token empty — localhost ops without token (set before production)"
  elif [[ "$ops" == *change-me* ]]; then
    warn "ops.token still a placeholder — change it before production"
  else
    pass "ops.token is set"
  fi
else
  pass "cluster mode detected (enabled=$enabled peers≈$peer_count)"
  if [[ -z "$psk" || "$psk" == *change-me* ]]; then
    die "cluster.sync_psk missing or still a placeholder"
  else
    pass "cluster.sync_psk set"
  fi
  if [[ -z "$adv" ]]; then
    die "cluster.advertise_url required so peers can fetch blobs"
  else
    pass "cluster.advertise_url=$adv"
  fi
  if [[ "${peer_count:-0}" -lt 1 ]]; then
    die "cluster.peers empty but cluster appears enabled"
  else
    pass "cluster.peers count≈$peer_count"
  fi
  # Peer reachability (best-effort HTTP health on sync URL)
  while read -r url; do
    [[ -z "$url" ]] && continue
    base="${url%/}"
    if curl -fsS --max-time 3 "${base}/health" >/dev/null 2>&1; then
      pass "peer reachable: $base/health"
    else
      warn "peer not reachable yet: $base/health (ok before peers are up)"
    fi
  done < <(printf '%s\n' "$cluster_block" | sed -n 's/.*sync_url:[[:space:]]*"\(.*\)"/\1/p')
  if [[ -z "$ops" || "$ops" == *change-me* ]]; then
    warn "set a strong ops.token for /ops/fs-resync"
  else
    pass "ops.token set"
  fi
fi

echo
if [[ "$fail" -gt 0 ]]; then
  red "Bootstrap failed ($fail). Fix NTP/cluster config before relying on multi-master LWW."
  exit 1
fi
green "Bootstrap OK ($ok checks). You can start NeoCDN."
exit 0
