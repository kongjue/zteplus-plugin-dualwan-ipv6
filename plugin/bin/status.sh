#!/bin/sh
set -eu
PATH=/bin:/sbin:/usr/bin:/usr/sbin
RT="${RPKG_RUNTIME_DIR:-}"
STATE="$RT/dw6-state"
CHAIN_M="ZTEPLUS_PLUG_DW6_M"
CHAIN_N="ZTEPLUS_PLUG_DW6_N"
CHAIN_F="ZTEPLUS_PLUG_DW6_F"

if [ -f "$STATE" ]; then
  echo "=== 已探测双 WAN 出口 ==="
  cat "$STATE"
  WAN2_TB=$(awk -F= '$1=="WAN2_TB"{print $2}' "$STATE" 2>/dev/null || true)
  if [ -n "$WAN2_TB" ]; then
    echo "=== WAN2 IPv6 默认路由 ($WAN2_TB) ==="
    ip -6 route show table "$WAN2_TB" 2>/dev/null | grep '^default ' || echo "无默认 IPv6 路由"
  fi
fi
echo "=== 原厂 V6LanBindWan ==="
ip6tables -t mangle -nvL V6LanBindWan 2>/dev/null || true
echo "=== $CHAIN_M 分流计数 (mangle) ==="
ip6tables -t mangle -nvL "$CHAIN_M" 2>/dev/null || echo "未启用"
echo "=== $CHAIN_N 出站伪装计数 (nat) ==="
ip6tables -t nat -nvL "$CHAIN_N" 2>/dev/null || echo "未启用"
if ip6tables -S "$CHAIN_F" >/dev/null 2>&1; then
  echo "=== $CHAIN_F ULA 防回落保护 (filter) ==="
  ip6tables -nvL "$CHAIN_F" 2>/dev/null || true
fi
for family in 4 6; do
  tool=iptables
  if [ "$family" = 6 ]; then tool=ip6tables; fi
  for tag in M F; do
    table=mangle
    if [ "$tag" = F ]; then table=filter; fi
    for slot in A B; do
      "$tool" -t "$table" -nvL "ZTEPLUS_PLUG_DW${family}${tag}${slot}" 2>/dev/null || true
    done
  done
done
