#!/bin/sh
set -eu
PATH=/bin:/sbin:/usr/bin:/usr/sbin
DIR="${0%/*}"
[ "$DIR" = "$0" ] && DIR="."
trap 'exit 0' TERM INT
while :; do
  /bin/sh "$DIR/sync.sh" >/dev/null 2>&1 || true
  sleep 15 &
  wait $!
done
