#!/bin/sh
set -eu
umask 077
dir=$(mktemp -d "${TMPDIR:-/tmp}/ternal-audit-test.XXXXXX")
trap 'rm -rf "$dir"' EXIT HUP INT TERM
script=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)/unified-relay-container.sh
host=aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa
endpoint=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
grant=cccccccc-cccc-4ccc-8ccc-cccccccccccc
printf '<html><body><table><tr><td>time</td><td>device:TEST-UNIFIED</td><td>relay.grant.renewed</td><td>host / %s</td><td>%s</td><td>%s</td><td>200</td><td>99</td></tr></table></body></html>\n' "$host" "$grant" "$endpoint" >"$dir/old.html"
printf '<html><body><table><tr><td>time</td><td>device:TEST-UNIFIED</td><td>relay.grant.renewed</td><td>host / %s</td><td>%s</td><td>%s</td><td>200</td><td>101</td></tr></table></body></html>\n' "$host" "$grant" "$endpoint" >"$dir/new.html"
[ "$(sh "$script" --check-server-audit "$dir/old.html" "$host" "$endpoint" 100 100 150)" = 0 ]
[ "$(sh "$script" --check-server-audit "$dir/new.html" "$host" "$endpoint" 100 100 150)" = 1 ]
[ "$(sh "$script" --check-server-audit "$dir/new.html" "$host" "$endpoint" 100 100 200)" = 0 ]
