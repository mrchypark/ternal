#!/bin/sh
set -eu
umask 077
LC_ALL=C
export LC_ALL

base=${TERNAL_API_URL:-https://ternal.ternal-oidc-e2e-20261204.svc.cluster.local:3000}
issuer=${TERNAL_OIDC_ISSUER:-https://goauthy.goauthy-ternal-e2e-20261204.svc.cluster.local:8080}
redirect=${TERNAL_OIDC_REDIRECT_URL:-$base/auth/callback}
ca=/run/ca/ca-certificates.crt
scratch=$(mktemp -d /work/kiri-oidc.XXXXXX)
evidence=/evidence/oidc-sanitized.txt
phase=preflight
record() { printf '%s=%s\n' "$1" "$2" >>"$evidence"; }
finish() {
	status=$?
	trap - EXIT
	printf 'phase=%s\n' "$phase" >>"$evidence"
	printf 'exit=%s\n' "$status" >>"$evidence"
	rm -rf "$scratch"
	exit "$status"
}
trap finish EXIT
trap 'exit 143' HUP INT TERM

for tool in curl grep jq sed tr; do
	command -v "$tool" >/dev/null 2>&1 || { echo "missing test-client tool: $tool" >&2; exit 127; }
done
[ -r "$ca" ] || { echo 'test CA bundle is unavailable' >&2; exit 1; }
contract=/run/oidc-contract
for file in invalid-credentials-http-status invalid-credentials-marker bad-interaction-http-status bad-interaction-marker; do
	[ -r "$contract/$file" ] || { echo 'provider rejection contract is unavailable' >&2; exit 1; }
done
IFS= read -r invalid_credentials_status <"$contract/invalid-credentials-http-status" || [ -n "$invalid_credentials_status" ]
IFS= read -r invalid_credentials_marker <"$contract/invalid-credentials-marker" || [ -n "$invalid_credentials_marker" ]
IFS= read -r bad_interaction_status <"$contract/bad-interaction-http-status" || [ -n "$bad_interaction_status" ]
IFS= read -r bad_interaction_marker <"$contract/bad-interaction-marker" || [ -n "$bad_interaction_marker" ]
case "$invalid_credentials_status:$bad_interaction_status" in
	401:403) ;;
	*) echo 'provider rejection statuses must be 401 for invalid credentials and 403 for invalid interaction' >&2; exit 1 ;;
esac
[ -n "$invalid_credentials_marker" ] && [ -n "$bad_interaction_marker" ] || { echo 'provider rejection markers must not be empty' >&2; exit 1; }
for file in invalid-credentials-http-status invalid-credentials-marker bad-interaction-http-status bad-interaction-marker; do
	[ "$(awk 'END { print NR }' "$contract/$file")" = 1 ] || { echo 'provider rejection value must be one line' >&2; exit 1; }
	if grep -q '[[:cntrl:]]' "$contract/$file"; then echo 'provider rejection marker must not contain controls' >&2; exit 1; fi
done
: >"$evidence"
record run_id kiri-oidc-e2e-20261204
record review_head "${TERNAL_REVIEW_HEAD:-not-provided}"
record api_binary_sha256 "${TERNAL_API_BINARY_SHA256:-not-provided}"
record pod_uid "${POD_UID:-not-provided}"
phase=service-readiness
i=0
while :; do
	if status=$(curl --cacert "$ca" --silent --show-error --max-time 3 -o /dev/null -w '%{http_code}' "$base/ready" 2>/dev/null); then
		:
	else
		status=000
	fi
	[ "$status" = 200 ] && break
	i=$((i + 1))
	[ "$i" -lt 30 ] || { echo 'TLS Service did not become ready within 30 seconds' >&2; exit 1; }
	sleep 1
done
record service_readiness_http_status "$status"
phase=preflight
config=$(curl --cacert "$ca" --fail --silent --show-error --max-time 10 "$base/auth/oidc-config")
printf '%s' "$config" | jq -e --arg issuer "$issuer" --arg redirect "$redirect" '
	.issuer == $issuer and .client_id == "ternal-kiri-e2e" and
	.redirect_url == $redirect and .admin_group == "ternal-admins" and
	.groups_claim == "groups" and .dev_headers == false
' >/dev/null
record config exact-https-dev-headers-off
phase=dev-header-negative
status=$(curl --cacert "$ca" --silent --show-error --max-time 10 -o "$scratch/forged-session.json" -w '%{http_code}' \
	-H 'X-Ternal-User: forged-admin' -H 'X-Ternal-Groups: ternal-admins' "$base/auth/session")
[ "$status" = 200 ] || { echo "forged dev headers session returned HTTP $status, expected 200" >&2; exit 1; }
jq -e '.authenticated == false and .is_admin != true' "$scratch/forged-session.json" >/dev/null
record forged_dev_headers unauthenticated

header() {
	awk -v key="$1" 'tolower($1) == tolower(key ":") { sub(/^[^:]*:[[:space:]]*/, ""); sub(/\r$/, ""); value=$0 } END { print value }' "$2"
}
has_query() {
	case "&$1&" in *"&$2&"*) return 0 ;; *) return 1 ;; esac
}
query_of() { printf '%s\n' "${1#*\?}" | tr '&' '\n'; }
query_value() { query_of "$1" | sed -n "s/^$2=//p" | sed -n '1p'; }
curl_config_url_is_safe() {
	case "$1" in ''|*[!A-Za-z0-9:/?\&=._~%+-]*) return 1 ;; *) return 0 ;; esac
}
write_curl_url_config() {
	if ! curl_config_url_is_safe "$2"; then echo 'URL contains characters unsafe for curl config quoting' >&2; return 1; fi
	printf 'url = "%s"\n' "$2" >"$1"
}
if ! curl_config_url_is_safe 'https://provider.invalid/authorize?state=abc_123&nonce=xyz_789&redirect_uri=https%3A%2F%2Fternal.invalid%2Fcallback'; then
	echo 'curl config URL validator rejected its safe control' >&2; exit 1
fi
unsafe_url=$(printf 'https://provider.invalid/authorize?state=ok\nurl = "file:///etc/passwd"')
if curl_config_url_is_safe "$unsafe_url" || curl_config_url_is_safe 'https://provider.invalid/path" url = "file:///etc/passwd'; then
	echo 'curl config URL validator accepted config injection input' >&2; exit 1
fi
token_is_safe() { case "$1" in ''|*[!A-Za-z0-9_-]*) return 1 ;; *) return 0 ;; esac; }
code_is_safe() {
	printf '%s' "$1" | grep -Eq '^([A-Za-z0-9._~-]|%[0-9A-Fa-f]{2})+$'
}
write_csrf_header_file() {
	if ! token_is_safe "$2"; then echo 'CSRF token has an invalid header form' >&2; return 1; fi
	printf 'X-CSRF-Token: %s\n' "$2" >"$1"
}

start_login() {
	jar=$scratch/$1.cookies
	: >"$jar"
	headers=$scratch/$1.start.headers
	status=$(curl --cacert "$ca" --silent --show-error --max-time 15 -b "$jar" -c "$jar" -D "$headers" -o /dev/null -w '%{http_code}' "$base/auth/login")
	[ "$status" = 302 ] || { echo 'Ternal login did not return HTTP 302' >&2; return 1; }
	record "$1_login_http_status" "$status"
	grep -Eiq '^set-cookie:[[:space:]]*ternal_oidc_state=.*;.*httponly' "$headers" || { echo 'OIDC state cookie lacks HttpOnly' >&2; return 1; }
	grep -Eiq '^set-cookie:[[:space:]]*ternal_oidc_state=.*;.*secure' "$headers" || { echo 'OIDC state cookie lacks Secure' >&2; return 1; }
	grep -Eiq '^set-cookie:[[:space:]]*ternal_oidc_state=.*;.*samesite=lax' "$headers" || { echo 'OIDC state cookie lacks SameSite=Lax' >&2; return 1; }
	start_location=$(header Location "$headers")
	case "$start_location" in "$issuer"/*) ;; *) echo 'login redirect origin differs from configured issuer' >&2; return 1 ;; esac
	if ! curl_config_url_is_safe "$start_location"; then echo 'authorization URL is unsafe for curl config' >&2; return 1; fi
	start_query=$(query_of "$start_location" | tr '\n' '&')
	redirect_encoded=$(jq -nr --arg value "$redirect" '$value|@uri')
	has_query "$start_query" 'response_type=code' || { echo 'authorization request is not code flow' >&2; return 1; }
	has_query "$start_query" 'client_id=ternal-kiri-e2e' || { echo 'authorization request client ID mismatch' >&2; return 1; }
	has_query "$start_query" "redirect_uri=$redirect_encoded" || { echo 'authorization request redirect URI mismatch' >&2; return 1; }
	case "$start_query" in *'scope=openid+groups'*|*'scope=openid%20groups'*) ;; *) echo 'authorization request scope mismatch' >&2; return 1 ;; esac
	grep -Eq '(^|&)state=[^&]+' <<EOF >/dev/null
$start_query
EOF
	grep -Eq '(^|&)nonce=[^&]+' <<EOF >/dev/null
$start_query
EOF
	grep -Eq '(^|&)code_challenge=[^&]+' <<EOF >/dev/null
$start_query
EOF
	has_query "$start_query" 'code_challenge_method=S256' || { echo 'S256 PKCE is missing' >&2; return 1; }
	case "$start_query" in *code_verifier*) echo 'authorization request leaked PKCE verifier' >&2; return 1 ;; esac
	case "$start_location" in *client_secret*) echo 'authorization URL leaked client secret' >&2; return 1 ;; esac
	record "$1.authorization" state-nonce-pkce-s256-secure-cookie
}

provider_login() {
	name=$1; user_file=$2; password_file=$3
	jar=$scratch/$name.cookies
	provider_headers=$scratch/$name.provider.headers
	provider_body=$scratch/$name.provider.html
	authorize_config=$scratch/$name.authorize.curl
	write_curl_url_config "$authorize_config" "$start_location"
	status=$(curl --cacert "$ca" --silent --show-error --max-time 15 -b "$jar" -c "$jar" -D "$provider_headers" -o "$provider_body" -w '%{http_code}' --config "$authorize_config")
	[ "$status" = 200 ] || { echo 'GoAuthy authorization page did not return HTTP 200' >&2; return 1; }
	record "${name}_provider_authorize_http_status" "$status"
	interaction=$(sed -n 's/.*name="interaction" value="\([A-Za-z0-9_-][A-Za-z0-9_-]*\)".*/\1/p' "$provider_body" | sed -n '1p')
	[ -n "$interaction" ] || { echo 'GoAuthy login form omitted interaction token' >&2; return 1; }
	token_is_safe "$interaction" || { echo 'GoAuthy interaction token has an invalid form' >&2; return 1; }
	interaction_file=$scratch/$name.interaction
	case "${4:-valid}" in
		valid) printf '%s' "$interaction" >"$interaction_file" ;;
		invalid) printf '%s' 'invalid-kiri-interaction' >"$interaction_file" ;;
		*) echo 'unknown interaction test mode' >&2; return 1 ;;
	esac
	status=$(curl --cacert "$ca" --silent --show-error --max-time 15 -b "$jar" -c "$jar" -D "$provider_headers" -o "$provider_body" -w '%{http_code}' \
		-H 'Content-Type: application/x-www-form-urlencoded' -H 'Sec-Fetch-Site: same-origin' \
		--data-urlencode "interaction@$interaction_file" --data-urlencode "username@$user_file" --data-urlencode "password@$password_file" \
		"$issuer/auth/login")
	location=$(header Location "$provider_headers")
	provider_status=$status
	record "${name}_provider_login_http_status" "$status"
	case "$provider_status" in [1-5][0-9][0-9]) ;; *) echo 'GoAuthy login returned an invalid HTTP status' >&2; return 1 ;; esac
	case "$location" in "$redirect"*)
		case "$location" in *code=*) code=$(query_value "$location" code) ;; *) code= ;; esac
		case "$location" in *state=*) state=$(query_value "$location" state) ;; *) state= ;; esac
		;;
	*) code=; state= ;;
	esac
}

callback() {
	name=$1; callback_state=$2
	jar=$scratch/$name.cookies
	token_is_safe "$callback_state" || { echo 'callback state has an invalid form' >&2; return 1; }
	code_is_safe "$code" || { echo 'authorization code has an invalid URL form' >&2; return 1; }
	callback_url="$redirect?code=$code&state=$callback_state"
	callback_config=$scratch/$name.callback.curl
	write_curl_url_config "$callback_config" "$callback_url"
	status=$(curl --cacert "$ca" --silent --show-error --max-time 15 -b "$jar" -c "$jar" -D "$scratch/$name.landing.headers" -o "$scratch/$name.landing.html" -w '%{http_code}' --config "$callback_config")
	if [ "$status" != 200 ] || ! grep -Fq '<form method="post" action="/auth/callback">' "$scratch/$name.landing.html"; then
		echo 'OIDC landing did not return a POST form' >&2
		return 1
	fi
	if grep -Eiq '^set-cookie:' "$scratch/$name.landing.headers"; then echo 'OIDC landing modified cookies' >&2; return 1; fi
	# Emulate the browser's same-origin form submit; keep the code off argv.
	status=$(printf 'code=%s&state=%s' "$code" "$callback_state" |
		curl --cacert "$ca" --silent --show-error --max-time 15 -b "$jar" -c "$jar" -D "$scratch/$name.callback.headers" -o /dev/null -w '%{http_code}' --data-binary @- "$redirect")
	printf '%s' "$status"
}

session() {
	name=$1
	body=$scratch/$name.session.json
	if status=$(curl --cacert "$ca" --silent --show-error --max-time 10 -b "$scratch/$name.cookies" -o "$body" -w '%{http_code}' "$base/auth/session"); then
		:
	else
		curl_status=$?
		echo "$name session request failed with curl exit $curl_status" >&2
		return 1
	fi
	[ "$status" = 200 ] || { echo "$name session endpoint returned HTTP $status, expected 200" >&2; return 1; }
	jq -se 'length == 1 and (.[0] | type == "object")' "$body" >/dev/null || { echo "$name session endpoint returned invalid JSON" >&2; return 1; }
	cat "$body"
}

session_helper_selftest() {
	curl() {
		output=
		while [ "$#" -gt 0 ]; do
			case "$1" in
				-o) output=$2; shift 2 ;;
				-w) shift 2 ;;
				*) shift ;;
			esac
		done
		printf '%s' '{"authenticated":false}' >"$output"
		case "$fake_curl_mode" in
			nonzero) printf '200'; return 22 ;;
			valid) printf '200'; return 0 ;;
			wrong-http) printf '401'; return 0 ;;
			*) return 99 ;;
		esac
	}
	fake_curl_mode=valid
	json=$(session __helper-selftest-valid) || { echo 'session helper rejected valid HTTP 200 JSON' >&2; return 1; }
	printf '%s' "$json" | jq -e '.authenticated == false' >/dev/null || { echo 'session helper valid control JSON mismatch' >&2; exit 1; }
	fake_curl_mode=nonzero
	if json=$(session __helper-selftest-nonzero 2>/dev/null); then echo 'session helper accepted curl failure with valid JSON' >&2; return 1; fi
	fake_curl_mode=wrong-http
	if json=$(session __helper-selftest-wrong-http 2>/dev/null); then echo 'session helper accepted non-200 HTTP response' >&2; return 1; fi
	rm -f "$scratch"/__helper-selftest-*.session.json
	unset -f curl
	unset fake_curl_mode
}

session_helper_selftest || exit 1

assert_no_session() {
	name=$1
	json=$(session "$name") || return 1
	printf '%s' "$json" | jq -e '.authenticated == false and .is_admin != true' >/dev/null || { echo "$name unexpectedly has a session" >&2; return 1; }
}

assert_provider_rejection() {
	name=$1 expected_status=$2 expected_marker=$3
	[ "$provider_status" = "$expected_status" ] || { echo "$name provider returned HTTP $provider_status, expected provider-specific denial" >&2; return 1; }
	printf '%s\n' "$expected_marker" >"$scratch/$name.expected-marker"
	grep -F -f "$scratch/$name.expected-marker" "$provider_body" >/dev/null || { echo "$name provider denial marker was absent" >&2; return 1; }
	[ -z "$code" ] || { echo "$name provider rejection returned an authorization code" >&2; return 1; }
	assert_no_session "$name"
}

phase=bad-interaction
start_login bad-interaction
provider_login bad-interaction /run/oidc-users/admin-username /run/oidc-users/admin-password invalid
assert_provider_rejection bad-interaction "$bad_interaction_status" "$bad_interaction_marker"
record bad_interaction rejected-invalid-interaction

phase=bad-password
start_login bad-password
printf '%s' 'deliberately-invalid-kiri-e2e-password' >"$scratch/wrong-password"
provider_login bad-password /run/oidc-users/admin-username "$scratch/wrong-password"
record bad_password_http_status "$provider_status"
assert_provider_rejection bad-password "$invalid_credentials_status" "$invalid_credentials_marker"
record bad_password provider-specific-rejection-no-code-no-session

phase=wrong-state
start_login wrong-state
provider_login wrong-state /run/oidc-users/admin-username /run/oidc-users/admin-password
[ -n "$code" ] && [ -n "$state" ] || { echo 'valid provider login did not return a callback' >&2; exit 1; }
status=$(callback wrong-state deliberately-invalid-kiri-state)
[ "$status" = 401 ] || { echo "wrong-state callback returned HTTP $status, expected 401" >&2; exit 1; }
record wrong_state_callback_http_status "$status"
wrong_state_session=$(session wrong-state)
printf '%s' "$wrong_state_session" | jq -e '.authenticated == false' >/dev/null
record wrong_state http-401-no-session

phase=admin-login
start_login admin
provider_login admin /run/oidc-users/admin-username /run/oidc-users/admin-password
[ -n "$code" ] && [ -n "$state" ] || { echo 'admin provider login did not return a callback' >&2; exit 1; }
status=$(callback admin "$state")
[ "$status" = 303 ] || { echo "admin callback returned HTTP $status, expected 303" >&2; exit 1; }
grep -Eiq '^set-cookie:[[:space:]]*ternal_session=.*;.*httponly' "$scratch/admin.callback.headers" || { echo 'admin session cookie lacks HttpOnly' >&2; exit 1; }
grep -Eiq '^set-cookie:[[:space:]]*ternal_session=.*;.*secure' "$scratch/admin.callback.headers" || { echo 'admin session cookie lacks Secure' >&2; exit 1; }
record admin_callback_http_status "$status"
admin_session=$(session admin)
printf '%s' "$admin_session" | jq -e '.authenticated == true and .is_admin == true and (.user.groups | index("ternal-admins") != null) and (.csrf_token | type == "string" and length > 0)' >/dev/null
record admin_login callback-session-admin-group
admin_csrf=$(printf '%s' "$admin_session" | jq -er .csrf_token)
admin_csrf_header=$scratch/admin.csrf.header
write_csrf_header_file "$admin_csrf_header" "$admin_csrf"
status=$(curl --cacert "$ca" --silent --show-error --max-time 10 -b "$scratch/admin.cookies" -c "$scratch/admin.cookies" -o /dev/null -w '%{http_code}' -X POST -H "@$admin_csrf_header" "$base/auth/logout")
[ "$status" = 200 ] || { echo "admin logout returned HTTP $status, expected 200" >&2; exit 1; }
record admin_logout_http_status "$status"
admin_logged_out_session=$(session admin)
printf '%s' "$admin_logged_out_session" | jq -e '.authenticated == false' >/dev/null
record admin_logout revoked-session

phase=nonadmin-login
start_login member
provider_login member /run/oidc-users/member-username /run/oidc-users/member-password
[ -n "$code" ] && [ -n "$state" ] || { echo 'member provider login did not return a callback' >&2; exit 1; }
status=$(callback member "$state")
[ "$status" = 303 ] || { echo "member callback returned HTTP $status, expected 303" >&2; exit 1; }
grep -Eiq '^set-cookie:[[:space:]]*ternal_session=.*;.*httponly' "$scratch/member.callback.headers" || { echo 'member session cookie lacks HttpOnly' >&2; exit 1; }
grep -Eiq '^set-cookie:[[:space:]]*ternal_session=.*;.*secure' "$scratch/member.callback.headers" || { echo 'member session cookie lacks Secure' >&2; exit 1; }
record member_callback_http_status "$status"
member_session=$(session member)
printf '%s' "$member_session" | jq -e '.authenticated == true and .is_admin == false and (.user.groups | index("ternal-e2e-users") != null) and (.csrf_token | type == "string" and length > 0)' >/dev/null
record nonadmin_login callback-session-not-admin
member_csrf=$(printf '%s' "$member_session" | jq -er .csrf_token)
member_csrf_header=$scratch/member.csrf.header
write_csrf_header_file "$member_csrf_header" "$member_csrf"
status=$(curl --cacert "$ca" --silent --show-error --max-time 10 -b "$scratch/member.cookies" -o /dev/null -w '%{http_code}' \
	-H "@$member_csrf_header" -H 'Content-Type: application/json' -d '{}' "$base/hosts/")
[ "$status" = 403 ] || { echo "non-admin host creation returned HTTP $status, expected 403" >&2; exit 1; }
record nonadmin_admin_route_http_status "$status"
record nonadmin_admin-route http-403
status=$(curl --cacert "$ca" --silent --show-error --max-time 10 -b "$scratch/member.cookies" -c "$scratch/member.cookies" -o /dev/null -w '%{http_code}' -X POST \
	-H "@$member_csrf_header" "$base/auth/logout")
[ "$status" = 200 ] || { echo "member logout returned HTTP $status, expected 200" >&2; exit 1; }
record member_logout_http_status "$status"
member_logged_out_session=$(session member)
printf '%s' "$member_logged_out_session" | jq -e '.authenticated == false' >/dev/null
record member_logout revoked-session
phase=complete
record result pass
