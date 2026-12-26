#!/bin/sh
set -eu
PATH=/bin:/sbin:/usr/bin:/usr/sbin

RT="${RPKG_RUNTIME_DIR:?}"
STATE="$RT/dw6-state"
FINGER="$RT/dw6-fp"
CHAIN_M="ZTEPLUS_PLUG_DW6_M"
CHAIN_N="ZTEPLUS_PLUG_DW6_N"
CHAIN_F="ZTEPLUS_PLUG_DW6_F"

WAN2_IF=""
WAN2_MK=""
STRICT_ULA=""
if [ -f "$STATE" ]; then
  WAN2_IF=$(awk -F= '$1=="WAN2_IF"{print $2}' "$STATE" 2>/dev/null || true)
  WAN2_MK=$(awk -F= '$1=="WAN2_MK"{print $2}' "$STATE" 2>/dev/null || true)
  STRICT_ULA=$(awk -F= '$1=="STRICT_ULA"{print $2}' "$STATE" 2>/dev/null || true)
fi

while ip6tables -t mangle -C PREROUTING -i br0 -d 2000::/3 -j "$CHAIN_M" 2>/dev/null; do
  ip6tables -t mangle -D PREROUTING -i br0 -d 2000::/3 -j "$CHAIN_M" 2>/dev/null || break
done
if ip6tables -t mangle -S "$CHAIN_M" >/dev/null 2>&1; then
  ip6tables -t mangle -F "$CHAIN_M" 2>/dev/null || true
  ip6tables -t mangle -X "$CHAIN_M" 2>/dev/null || true
fi

if [ -n "$WAN2_IF" ] && [ -n "$WAN2_MK" ]; then
  while ip6tables -t nat -C POSTROUTING -o "$WAN2_IF" -m mark --mark "${WAN2_MK}/0xff" -j "$CHAIN_N" 2>/dev/null; do
    ip6tables -t nat -D POSTROUTING -o "$WAN2_IF" -m mark --mark "${WAN2_MK}/0xff" -j "$CHAIN_N" 2>/dev/null || break
  done
fi
if ip6tables -t nat -S "$CHAIN_N" >/dev/null 2>&1; then
  ip6tables -t nat -F "$CHAIN_N" 2>/dev/null || true
  ip6tables -t nat -X "$CHAIN_N" 2>/dev/null || true
fi

if [ -n "$STRICT_ULA" ]; then
  while ip6tables -C FORWARD -i br0 -s "$STRICT_ULA/128" -d 2000::/3 -j "$CHAIN_F" 2>/dev/null; do
    ip6tables -D FORWARD -i br0 -s "$STRICT_ULA/128" -d 2000::/3 -j "$CHAIN_F" 2>/dev/null || break
  done
fi
if ip6tables -S "$CHAIN_F" >/dev/null 2>&1; then
  ip6tables -F "$CHAIN_F" 2>/dev/null || true
  ip6tables -X "$CHAIN_F" 2>/dev/null || true
fi

rm -f "$STATE" "$FINGER"
