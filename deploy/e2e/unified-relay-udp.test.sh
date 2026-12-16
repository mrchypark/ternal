#!/bin/sh
set -eu
script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
# The fixture library only defines functions when sourced.
# shellcheck disable=SC1091
. "$script_dir/unified-relay-common.sh"
check() {
  actual=$(printf '%s\n' "$1" | udp_drops /dev/stdin)
  [ "$actual" = "$2" ] || { echo "unexpected UDP drop count: $actual" >&2; exit 1; }
}
check '9 567 DROP 17 -- * * 0.0.0.0/0 0.0.0.0/0' 9
check '9 567 DROP udp -- * * 0.0.0.0/0 0.0.0.0/0' 9
check '0 0 DROP 17 -- * * 0.0.0.0/0 0.0.0.0/0' 0
check '9 567 DROP tcp -- * * 0.0.0.0/0 0.0.0.0/0' 0
