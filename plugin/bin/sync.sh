#!/bin/sh
set -eu
PATH=/bin:/sbin:/usr/bin:/usr/sbin

CFG="${RPKG_CONFIG_DIR:?}/config.txt"
RT="${RPKG_RUNTIME_DIR:?}"
STATE="$RT/dw6-state"
FINGER="$RT/dw6-fp"
CHAIN_M="ZTEPLUS_PLUG_DW6_M"
CHAIN_N="ZTEPLUS_PLUG_DW6_N"
CHAIN_F="ZTEPLUS_PLUG_DW6_F"

fail() {
  echo "dualwan-ipv6: $1" >&2
  exit 1
}

read_kv() {
  awk -F= -v k="$1" '$1==k {sub(/^[^=]*=/,""); print; exit}' "$CFG" 2>/dev/null || true
}

extract_macs() {
  printf '%s\n' "$1" | tr '[]",; \t\r' '\n\n\n\n\n\n\n\n' | tr 'A-F' 'a-f' | awk '
    /^[0-9a-f][0-9a-f](:[0-9a-f][0-9a-f]){5}$/ && $0 != "00:00:00:00:00:00" {
      if (!seen[$0]++) print $0
    }
  '
}

has_mac() {
  printf '%s\n' "$1" | awk -v t="$2" '$0==t { f=1; exit } END { exit !f }'
}

has_exact_line() {
  awk -v t="$1" '$0==t { f=1; exit } END { exit !f }'
}

# Auto-detect WAN1 and WAN2 (iface, hex_mark, table) from `ip -6 rule show`.
detect_wans() {
  ip -6 rule show 2>/dev/null | awk -v want_w2="$1" '
    /unreachable|prohibit/ { next }
    {
      for (i=1; i<=NF; i++) {
        if ($i == "oif" && i+3 <= NF && $(i+2) == "lookup") {
          iface = $(i+1); tbl = $(i+3)
          low = tolower(iface)
          if (low == "lo" || low == "br0" || index(low, "br-") == 1 || index(low, "sidestore") == 1) continue
          if (!(tbl in t2if)) {
            t2if[tbl] = iface
            order[++n] = tbl
          }
        }
        if ($i == "fwmark" && i+3 <= NF && $(i+2) == "lookup") {
          mk = $(i+1); sub(/\/.*$/, "", mk); tbl = $(i+3)
          if (tolower(mk) == "0xfe" || mk == "254" || mk == "0" || tolower(mk) == "0x0") continue
          if (!(tbl in t2mk)) t2mk[tbl] = tolower(mk)
        }
      }
    }
    END {
      cnt = 0
      for (k=1; k<=n; k++) {
        tbl = order[k]
        if ((tbl in t2if) && (tbl in t2mk)) {
          cnt++
          w_if[cnt] = t2if[tbl]
          w_mk[cnt] = t2mk[tbl]
          w_tb[cnt] = tbl
        }
      }
      if (cnt < 2) exit 1
      i1 = 1; i2 = 2
      if (want_w2 != "") {
        found = 0
        for (k=1; k<=cnt; k++) {
          if (w_if[k] == want_w2) { i2 = k; found = 1; break }
        }
        if (!found) exit 2
        if (i1 == i2) i1 = (i2 == 1 ? 2 : 1)
      }
      printf "%s %s %s %s %s %s\n", w_if[i1], w_mk[i1], w_tb[i1], w_if[i2], w_mk[i2], w_tb[i2]
    }
  '
}

FOLLOW_STOCK=$(read_kv FOLLOW_STOCK_BIND | tr 'A-Z' 'a-z')
CLEAN_BUG=$(read_kv CLEAN_V6_BUG | tr 'A-Z' 'a-z')
WAN2_OVERRIDE=$(read_kv WAN2_IFACE_OVERRIDE | tr -d ' \t\r')
STRICT_ULA=$(read_kv STRICT_ULA | tr 'A-F' 'a-f' | tr -d ' \t\r')
[ -n "$FOLLOW_STOCK" ] || FOLLOW_STOCK="true"
[ -n "$CLEAN_BUG" ] || CLEAN_BUG="true"

if [ -n "$WAN2_OVERRIDE" ]; then
  echo "$WAN2_OVERRIDE" | grep -Eq '^[a-zA-Z0-9._-]{1,15}$' || fail "无效的 WAN2 网卡名: $WAN2_OVERRIDE"
fi
if [ -n "$STRICT_ULA" ]; then
  echo "$STRICT_ULA" | grep -Eq '^fd[0-9a-f]{2}:[0-9a-f]{1,4}:[0-9a-f]{1,4}::[1-9a-f][0-9a-f]{0,3}$' || fail "无效的 ULA 地址: $STRICT_ULA"
fi

[ "$(cat /proc/sys/net/ipv6/conf/all/forwarding 2>/dev/null || echo 0)" = "1" ] || fail "系统 IPv6 转发未开启"

WAN_LINE=$(detect_wans "$WAN2_OVERRIDE" || true)
[ -n "$WAN_LINE" ] || fail "未从 ip -6 rule 探测到双 WAN 策略路由（请确认原厂双 WAN 已开启）"
set -- $WAN_LINE
WAN1_IF="$1"
WAN1_MK="$2"
WAN1_TB="$3"
WAN2_IF="$4"
WAN2_MK="$5"
WAN2_TB="$6"

ip -6 addr show dev "$WAN2_IF" 2>/dev/null | grep -q 'inet6 2.*scope global' || fail "WAN2($WAN2_IF) 当前无公网 IPv6 地址"
ip -6 route show table "$WAN2_TB" 2>/dev/null | grep -q "^default .*dev $WAN2_IF " || fail "WAN2($WAN2_IF) 路由表 $WAN2_TB 无默认 IPv6 路由"

# Normalize hex mark via POSIX shell arithmetic (handles both 0x3 and 3 on BusyBox).
WAN1_MK=$(printf '0x%x' "$((WAN1_MK))")
WAN2_MK=$(printf '0x%x' "$((WAN2_MK))")
WAN2_MK_FULL="${WAN2_MK}/0x000000ff"

# Step 1: Clean stock SR1010 bug (unconditional bare MARK in V6LanBindWan).
# Only deletes rules with NO match qualifiers (-s / -m / -i / -o). Safe no-op on unaffected firmware.
CLEANED_BUG=0
if [ "$CLEAN_BUG" = "true" ]; then
  for pat in "-A V6LanBindWan -j MARK --set-xmark ${WAN2_MK}/0xff" "-A V6LanBindWan -j MARK --set-xmark ${WAN2_MK_FULL}"; do
    while ip6tables -t mangle -S V6LanBindWan 2>/dev/null | has_exact_line "$pat"; do
      ip6tables -t mangle -D V6LanBindWan -j MARK --set-xmark "${WAN2_MK}/0xff" 2>/dev/null || break
      CLEANED_BUG=$((CLEANED_BUG + 1))
    done
  done
fi

WAN1_MACS=$(extract_macs "$(read_kv WAN1_DEVICES)")
MANUAL_WAN2_MACS=$(extract_macs "$(read_kv WAN2_DEVICES) $(read_kv EXTRA_WAN2_MACS)")

# Step 2: Follow stock IPv4 device-binding policy (`V4PolicyRoute` -> ARP -> MAC).
STOCK_WAN2_MACS=""
if [ "$FOLLOW_STOCK" = "true" ]; then
  BOUND_IPS=$(iptables -t mangle -S V4PolicyRoute 2>/dev/null | awk -v mk="$WAN2_MK" '
    /MARK/ && (index($0, mk "/0xff") > 0 || index($0, mk "/0x000000ff") > 0) {
      for (i=1; i<=NF; i++) if ($i == "-s" && i+1 <= NF) {
        ip = $(i+1); sub(/\/32$/, "", ip); print ip
      }
    }
  ')
  if [ -n "$BOUND_IPS" ] && [ -r /proc/net/arp ]; then
    STOCK_WAN2_MACS=$(awk '
      NR==FNR { ips[$1]=1; next }
      ($1 in ips) {
        m = tolower($4)
        if (m ~ /^[0-9a-f][0-9a-f](:[0-9a-f][0-9a-f]){5}$/ && m != "00:00:00:00:00:00" && !seen[m]++) print m
      }
    ' - /proc/net/arp <<EOF_IPS
$BOUND_IPS
EOF_IPS
    )
  fi
fi

# Merge WAN2 MACs while strictly honoring WAN1 VIP whitelist.
EFFECTIVE_WAN2_MACS=$(printf '%s\n%s\n' "$MANUAL_WAN2_MACS" "$STOCK_WAN2_MACS" | awk '
  /^[0-9a-f][0-9a-f](:[0-9a-f][0-9a-f]){5}$/ { if (!seen[$0]++) print $0 }
' | while IFS= read -r m; do
  [ -n "$m" ] || continue
  if [ -n "$WAN1_MACS" ] && has_mac "$WAN1_MACS" "$m"; then
    continue
  fi
  printf '%s\n' "$m"
done)

# Skip rewriting iptables if fingerprint & hooks already match.
DESIRED_FP="v1|w1=$WAN1_IF:$WAN1_MK|w2=$WAN2_IF:$WAN2_MK|wan1=$(printf '%s' "$WAN1_MACS" | tr '\n' ',')|wan2=$(printf '%s' "$EFFECTIVE_WAN2_MACS" | tr '\n' ',')|ula=$STRICT_ULA"
M_OK=0
N_OK=0
F_OK=1
ip6tables -t mangle -C PREROUTING -i br0 -d 2000::/3 -j "$CHAIN_M" 2>/dev/null && M_OK=1
ip6tables -t nat -C POSTROUTING -o "$WAN2_IF" -m mark --mark "${WAN2_MK}/0xff" -j "$CHAIN_N" 2>/dev/null && N_OK=1
if [ -n "$STRICT_ULA" ]; then
  F_OK=0
  ip6tables -C FORWARD -i br0 -s "$STRICT_ULA/128" -d 2000::/3 -j "$CHAIN_F" 2>/dev/null && F_OK=1
fi

if [ "$M_OK" = "1" ] && [ "$N_OK" = "1" ] && [ "$F_OK" = "1" ] && [ -f "$FINGER" ] && [ "$(cat "$FINGER" 2>/dev/null || true)" = "$DESIRED_FP" ]; then
  if [ "$CLEANED_BUG" -gt 0 ]; then
    echo "dualwan-ipv6: 已自动清理 $CLEANED_BUG 条原厂 V6LanBindWan 无条件误打标规则"
  fi
  exit 0
fi

# Clean prior NAT jump if WAN2 interface/mark changed between runs.
if [ -f "$STATE" ]; then
  OLD_W2_IF=$(awk -F= '$1=="WAN2_IF"{print $2}' "$STATE" 2>/dev/null || true)
  OLD_W2_MK=$(awk -F= '$1=="WAN2_MK"{print $2}' "$STATE" 2>/dev/null || true)
  OLD_ULA=$(awk -F= '$1=="STRICT_ULA"{print $2}' "$STATE" 2>/dev/null || true)
  if [ -n "$OLD_W2_IF" ] && [ -n "$OLD_W2_MK" ] && [ "$OLD_W2_IF:$OLD_W2_MK" != "$WAN2_IF:$WAN2_MK" ]; then
    while ip6tables -t nat -C POSTROUTING -o "$OLD_W2_IF" -m mark --mark "${OLD_W2_MK}/0xff" -j "$CHAIN_N" 2>/dev/null; do
      ip6tables -t nat -D POSTROUTING -o "$OLD_W2_IF" -m mark --mark "${OLD_W2_MK}/0xff" -j "$CHAIN_N" 2>/dev/null || break
    done
  fi
  if [ -n "$OLD_ULA" ] && [ "$OLD_ULA" != "$STRICT_ULA" ]; then
    while ip6tables -C FORWARD -i br0 -s "$OLD_ULA/128" -d 2000::/3 -j "$CHAIN_F" 2>/dev/null; do
      ip6tables -D FORWARD -i br0 -s "$OLD_ULA/128" -d 2000::/3 -j "$CHAIN_F" 2>/dev/null || break
    done
  fi
fi

# Step 3: NAT66 MASQUERADE for all WAN2-marked IPv6 traffic leaving WAN2_IF.
ip6tables -t nat -N "$CHAIN_N" 2>/dev/null || ip6tables -t nat -F "$CHAIN_N"
ip6tables -t nat -A "$CHAIN_N" -o "$WAN2_IF" -m mark --mark "${WAN2_MK}/0xff" -j MASQUERADE
if ! ip6tables -t nat -C POSTROUTING -o "$WAN2_IF" -m mark --mark "${WAN2_MK}/0xff" -j "$CHAIN_N" 2>/dev/null; then
  ip6tables -t nat -A POSTROUTING -o "$WAN2_IF" -m mark --mark "${WAN2_MK}/0xff" -j "$CHAIN_N"
fi

# Step 4: Mangle PREROUTING policy chain (appended after stock V6SrcAddrRouting & V6LanBindWan).
ip6tables -t mangle -N "$CHAIN_M" 2>/dev/null || ip6tables -t mangle -F "$CHAIN_M"
ip6tables -t mangle -A "$CHAIN_M" -m mark --mark 0xfe/0xff -j RETURN
if [ -n "$WAN1_MACS" ]; then
  printf '%s\n' "$WAN1_MACS" | while IFS= read -r m; do
    [ -n "$m" ] || continue
    ip6tables -t mangle -A "$CHAIN_M" -m mac --mac-source "$m" -j MARK --set-xmark "${WAN1_MK}/0xff"
    ip6tables -t mangle -A "$CHAIN_M" -m mac --mac-source "$m" -j RETURN
  done
fi
if [ -n "$EFFECTIVE_WAN2_MACS" ]; then
  printf '%s\n' "$EFFECTIVE_WAN2_MACS" | while IFS= read -r m; do
    [ -n "$m" ] || continue
    ip6tables -t mangle -A "$CHAIN_M" -m mac --mac-source "$m" -j MARK --set-xmark "${WAN2_MK}/0xff"
    ip6tables -t mangle -A "$CHAIN_M" -m mac --mac-source "$m" -j RETURN
  done
fi
if ! ip6tables -t mangle -C PREROUTING -i br0 -d 2000::/3 -j "$CHAIN_M" 2>/dev/null; then
  ip6tables -t mangle -A PREROUTING -i br0 -d 2000::/3 -j "$CHAIN_M"
fi

# Step 5: Optional strict ULA anti-leak guard in filter FORWARD.
if [ -n "$STRICT_ULA" ]; then
  ip6tables -N "$CHAIN_F" 2>/dev/null || ip6tables -F "$CHAIN_F"
  ip6tables -A "$CHAIN_F" -s "$STRICT_ULA/128" ! -o "$WAN2_IF" -j DROP
  if ! ip6tables -C FORWARD -i br0 -s "$STRICT_ULA/128" -d 2000::/3 -j "$CHAIN_F" 2>/dev/null; then
    ip6tables -I FORWARD 1 -i br0 -s "$STRICT_ULA/128" -d 2000::/3 -j "$CHAIN_F"
  fi
elif ip6tables -S "$CHAIN_F" >/dev/null 2>&1; then
  ip6tables -F "$CHAIN_F" 2>/dev/null || true
  ip6tables -X "$CHAIN_F" 2>/dev/null || true
fi

cat > "$STATE" <<EOF_STATE
WAN1_IF=$WAN1_IF
WAN1_MK=$WAN1_MK
WAN2_IF=$WAN2_IF
WAN2_MK=$WAN2_MK
WAN2_TB=$WAN2_TB
STRICT_ULA=$STRICT_ULA
EOF_STATE
printf '%s\n' "$DESIRED_FP" > "$FINGER"

W2_CNT=$(printf '%s' "$EFFECTIVE_WAN2_MACS" | awk 'NF{c++} END{print c+0}')
W1_CNT=$(printf '%s' "$WAN1_MACS" | awk 'NF{c++} END{print c+0}')
echo "dualwan-ipv6: 规则已同步 (WAN1=${WAN1_IF}/${WAN1_MK}, WAN2=${WAN2_IF}/${WAN2_MK}, WAN2设备=${W2_CNT}台, 主出口白名单=${W1_CNT}台, 清理原厂裸规则=${CLEANED_BUG}条)"
