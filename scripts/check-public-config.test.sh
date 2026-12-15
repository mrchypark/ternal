#!/bin/sh
set -eu

repo=$(CDPATH='' cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT HUP INT TERM
mkdir -p "$work/scripts" "$work/internal/store" "$work/deploy/security"
guard=deploy/security/managed-trustguard.jq
cp "$repo/$guard" "$work/$guard"
cp "$repo/scripts/check-public-config.sh" "$work/scripts/"
cp "$repo/internal/store/local_config.go" "$work/internal/store/"
git init --quiet "$work"
git -C "$work" add scripts internal

check() { sh "$work/scripts/check-public-config.sh" >"$work/result.log" 2>&1; }
reject() {
	if check; then
		echo "public configuration gate accepted $1" >&2
		cat "$work/result.log" >&2
		exit 1
	fi
}

check
# Construct fixture names exactly as the gate's existing pattern self-test does.
engine=RHIZA
printf '\n%s_ADMIN_TOKEN\n' "$engine" >>"$work/$guard"
reject 'an extra operator name in the managed guard'
sed "/${engine}_CLUSTER_UID/s/$/ ${engine}_CLUSTER_UID/" "$repo/$guard" >"$work/$guard"
reject 'a duplicate operator name on an approved line'
sed "s/${engine}_CLUSTER_UID/${engine}_CLUSTER_UID_EXTRA/g" "$repo/$guard" >"$work/$guard"
reject 'an operator name with an unapproved suffix'
sed "/${engine}_CLUSTER_NAME/d" "$repo/$guard" >"$work/$guard"
reject 'a missing operator identity comparison'
cp "$repo/$guard" "$work/$guard"
git -C "$work" add "$guard"
check
printf '\n%s_CLUSTER_NAME\n' "$engine" >"$work/deploy/security/other.jq"
reject 'a controller field outside the managed guard'
rm "$work/deploy/security/other.jq"
printf 'package fixture\nvar setting = os.Getenv("%s_CLUSTER_ID")\n' "$engine" >"$work/positive.go"
reject 'untracked positive use'
git -C "$work" add positive.go
reject 'tracked positive use'
git -C "$work" rm --cached --quiet -- positive.go
rm "$work/positive.go"

printf '\nfunc positive() string { return os.Getenv("%s_NODE_ID") }\n' "$engine" >>"$work/internal/store/local_config.go"
reject 'positive use next to the Local deny-list'
cp "$repo/internal/store/local_config.go" "$work/internal/store/local_config.go"

sed "/\"${engine}_NODE_ID\",/d" "$repo/internal/store/local_config.go" >"$work/internal/store/local_config.go"
reject 'an incomplete Local deny-list'
cp "$repo/internal/store/local_config.go" "$work/internal/store/local_config.go"

printf 'env: TERNAL_DATA_%s_URL\n' "$engine" >"$work/unsafe.yaml"
reject 'an untracked dependency-named public setting'
rm "$work/unsafe.yaml"
check
echo 'Public configuration regression checks passed'
