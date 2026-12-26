#!/bin/sh
set -eu
DIR="${0%/*}"
[ "$DIR" = "$0" ] && DIR="."
exec /bin/sh "$DIR/sync.sh"
