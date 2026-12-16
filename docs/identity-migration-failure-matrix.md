# Identity migration failure-path matrix

Scope: disposable local Ternal identity/CLI/agent fixtures. Direct execution in this slice was on macOS arm64; the isolated Linux combined scenario is reported separately by the root session. No production identity, operator credentials, managed cloud, or deployment was used. Passing unit and fixture tests do not stand in for a combined live path.

This file preserves the earlier slice's evidence and NOT RUN states. Later exact-source
Linux/macOS, combined relay, and Kiri results are recorded in
[`pigeons-integration-verification.md`](pigeons-integration-verification.md); consult that
handoff for current qualification rather than treating this historical snapshot as current.

## Results

| Scenario | Result | Evidence / limit |
|---|---|---|
| Corrupt private key; orphan/corrupt public key | PASS | `go test ./internal/transportidentity`: malformed files fail closed and their contents remain unchanged. |
| Concurrent key creation | PASS | Same package test covers 32 goroutines and 8 processes; all observe one ID and no temp files remain. |
| Key permissions and read-only load | PASS | Same package checks restrictive mode, rejects broader modes, and reads a complete identity from a read-only directory. |
| Process restart identity | PASS (unit) | `TestRoostEndpointIDIsPersistent` reloads through a fresh helper-cache key and gets the same ID; not a full agent process restart. |
| Wrong expected client endpoint ID | PASS (unit) | `cargo test --locked --offline --bin ternal-transport public_vector_and_wrong_expected_id -- --nocapture`; mismatch is rejected before network use. |
| Wrong remote endpoint at a live direct address | PASS (real loopback network) | `wrong_remote_endpoint_at_live_address_exits_without_ssh_connection`: app exits 1, writes no stdout/banner, and the local SSH listener receives no bridge connection. |
| Wrong direct UDP address | PASS (real loopback network) | `wrong_direct_address_exits_without_ssh_connection`: app exits 1, writes no stdout/banner, and the listener receives no bridge connection. The requested address is reserved then released; no firewall is changed. |
| Unavailable relay on initial connect | PASS (real loopback network) | `unavailable_relay_initial_connect_exits_without_banner`: client points to a just-released localhost TCP port, exits 1, and emits no banner. This is initial unavailability, not outage injection/recovery. |
| Policy denial / disallowed SSH account | PASS (API fixture) | `internal/api` denial audit and account authorization tests pass. This covers Ternal API policy, not a real external identity provider. |
| Policy denial creates no SSH grant | PASS (API fixture) | `TestFailureMatrixPolicyDenialCreatesNoSSHGrant` posts to the local authenticated API route without an allowing policy, expects the denial response, and verifies the store has no access grant. |
| Missing, wrong-ID, or malformed relay authorization | PASS (API fixture) | `TestRelayAdmissionRequiresBearerAndActiveGrant` denies missing/wrong bearer, malformed ID, and ungranted endpoint; active grant is accepted. |
| Expired relay grant | PASS (new API test) | `TestFailureMatrixExpiredRelayGrantIsDenied` creates a 1-second grant in a disposable DB, waits for expiry, and observes HTTP 403 / `false`. |
| Key installation failure does not ACK | PASS (agent HTTP fixture) | `TestFailureMatrixInstallFailureDoesNotAcknowledge` makes the isolated destination invalid between fetch and install; synchronization returns an error and sends no ACK. |
| Agent signs ACK and rejected ACK blocks success | PASS (agent HTTP fixture) | `TestFailureMatrixRejectedSignedAckBlocksSuccess` cryptographically verifies the emitted ACK against the configured device public key; a 401 response makes synchronization fail. This does not exercise production API transport. |
| Stalled ACK is bounded by request context | PASS (agent HTTP fixture) | `TestFailureMatrixStalledAckHonorsContextDeadline` deliberately stalls the ACK response, verifies synchronization returns an error within two seconds of its request-context deadline, then explicitly releases the fixture handler during cleanup; `go test` also runs with an explicit package timeout. |
| Invalid ACK signature cannot mark keys installed | PASS (API fixture) | `TestFailureMatrixInvalidAckSignatureDoesNotInstallGrant` starts with an uninstalled grant and matching published snapshot, sends a validly encoded signature over the wrong payload, expects 401, and verifies `KeyInstalled` remains false. |
| Wrong-user SSH key excluded from snapshot | PASS (API/store fixture) | `TestFailureMatrixInvalidAckSignatureDoesNotInstallGrant` publishes a real snapshot with one granted user's key and a distinct ungranted user's generated key; only the granted user's key is present. This is local store/API-fixture evidence, not live agent installation. |
| Relay access denial | PASS (API callback fixture) | Missing bearer, invalid endpoint, and absent grant receive denial. This does not exercise the relay daemon's policy integration. |
| Relay interruption / recovery (Chaos) | NOT RUN | Latest read-only Kiri preflight observed API readiness on arm64 with containerd 2.3.4 and found no Chaos-related shared objects at that time. Runtime socket existence was not checked; no install, pod, or experiment occurred. Private plan `/private/tmp/ternal-chaos-preflight-20261203/isolated-chaos-preflight.md` (SHA256 `76449649b900a44186b8b9fa53a56450343de3f791598934a1cabc85cceaa01a`) was reviewed for annotations, ownership/UID watches and recovery oracles; plan review is not runtime evidence. |
| Wrong SSH host key | PASS (real local OpenSSH + bridge) | `direct_ssh_enforces_host_key` rejects the wrong key and accepts the expected key. |
| Wrong SSH user key cannot run command | PASS (new real local OpenSSH + bridge test) | `denied_ssh_identity_never_runs_remote_command` denies authentication and verifies the marker command did not run. |
| Bridge server-first and forward half-close | PASS (real local TCP + bridge) | `direct_bridge_preserves_server_first_and_half_close` passes. |
| Reverse half-close with later client bytes | PASS (new real local TCP + bridge test) | `server_half_close_does_not_discard_later_client_data` requires payload after server write-half-close to reach the local peer. |
| Transport RESET / STOP / copy-error cleanup | Owner-reported exact-pin suite PASS; not rerun here | Owner-reported exact `eefc24f9d4a5c35a25f0c82314fa51bc73b19507` macOS suite includes 48 library, 9 CLI, 11 integration and 2 stdio tests plus strict Clippy. Exact Linux owner run reported 68 pass / 2 ignored and strict Clippy exit 0, but a resource guard later saw another Cargo/rustc process, so exclusive-phase qualification is not claimed. On macOS, `cancelled_partial_copy_resets_instead_of_finishing` requires remote `ReadError::Reset`; worker-drop and active-bridge explicit-close are separate tests. Owner evidence only; no Ternal-level QUIC fixture. |
| Reverse RESET alone during local-writer backpressure after FIN ACK | STATIC CANDIDATE / RUNTIME UNVERIFIED | Owner reports local-only, clean, unpushed commit `323645544ea0c050fbbfd5980652f0631ab43b9a`, tree `73ead3b26573e92a4bc0425d76dd4324d16e3166`, branch `steward/r1-observer-static-20261203`; only `src/tunnel.rs` changed (31+/12-). Reported behavior observes typed `received_reset` while output is pending and preserves existing write/flush, connection-close and FIN residual drain; API/lock/auth/identity/ALPN/address are unchanged. Archive SHA256 `7d286bbed05b66385314d243d1378e75ac20e26768416428f118f24f5714a621`; lock SHA256 `df06d4cad52e2c65bc695a6cdb7f5add3913cd29930d47287dcdf14466fc8b29`. Reported fmt/diff check, Rust 1.98 `cargo check --locked --offline --lib --jobs 1` (exit 0, 3s), and independent read-only review passed; none is runtime proof. Baseline/after-fix/normal-FIN, old tests-only/new unit/integration/full-suite/Clippy/Linux and actual bridge/E2E/Chaos all remain NOT RUN on this candidate. The separate 138-line tests-only diff and earlier product patch are distinct. Ternal remains on review-only public `eefc24f` tree `4c3189c6fb05fa636bb109786811da53b5695901`; do not reuse its old codeload hash as the new candidate's. No push/merge/deploy/release. |
| Prepared actual `ternalctl ssh` command path | PREPARED / RUNTIME NOT RUN | Preparation based on Ternal source commit `56b4f4d` updates `deploy/e2e/unified-relay-container.sh` with a noninteractive command path alongside existing raw-SSH and `ternalctl proxy` paths. `sh -n`, ShellCheck, `git diff --check`, and same-jq fixture checks (old grant false/new grant true) passed. The intended runtime assertions are stdin-noninteractive command, exact output/exit, new SSH grant, client callback and IPv4 global UDP packet count. This is old-raw-fixture preparation, not final-candidate combined success. |
| SSH grant / client callback linkage and IPv4 path observation | NOT VERIFIED | Server-callback accumulation and its direct relation to the SSH grant/client relay callback remain unverified. IPv6 and actual inner transport path are separate gaps; the prepared command path has not run. |
| Child shutdown / process cleanup | PASS (unit + new tests) | Agent supervisor tests stop/reap the child; Rust tests kill/wait the temporary `sshd`; temporary directories use test cleanup. |
| Internal `transport-proxy` signal stops direct transport child | PASS (macOS subprocess fixture) | `TestTransportProxyTermination` reproduced a surviving direct child before the context/signal fix. The tested fix maps SIGINT/SIGTERM/SIGHUP to 130/143/129 and stops the child with stdin open. This does not establish descendant cleanup, QUIC reset or the separate public `proxy` path. |
| Internal `transport-proxy` preserves status and streams | PASS (macOS subprocess fixture) | `TestTransportProxyPreservesExitStatus` observes exit code 37 through the real main dispatch; stream forwarding and provisioned-identity success tests also pass. |
| Public `proxy` signal stops direct transport child | PASS (focused Go fixture; bounded scope) | The exact-source shared-runner/public-route subset is included in the Go lifecycle evidence below. It is not actual transport bridge or relay coverage. |
| Outer `ternalctl ssh` signal and mock-descendant cleanup | PASS (matched installed-OpenSSH/mock-ProxyCommand fixture) | Old raw `cmdSSH` baseline failed the specific pre-cleanup oracle for all 3 signals; exact current source observed stdin EOF before cleanup for all 3 and owned mock descendants were gone. It does not establish Ternal's actual inner ProxyCommand/native Rust bridge, relay, PTY behavior, or forced-kill cleanup of every descendant. |
| Earlier full outer-SSH B run | INTERRUPTED / UNVERIFIED | Interrupted with exit 143 after TERM/INT assertions; the HUP case was incomplete. Do not count it as a whole-test pass or failure. The bounded A and matched fixture controls below are separate evidence. |
| Direct child TERM-ignore forced fallback | PASS (direct child only) | `TestTransportProxyTermination` fixture reached the 5s forced fallback and passed (package 11.717s; fallback observed at 5.47s). This is not a `cmdSSH` descendant-fallback test and does not establish cleanup of all ProxyCommand/bridge descendants. |
| Native packaging/build evidence | PASS on macOS arm64 | `GOOS=darwin GOARCH=arm64`; native `ternalctl` package test passed, `ternal-agent` built natively, and Linux agent package fixture test passed for amd64/arm64. There is no separate macOS agent package script. |

## Commands run

```sh
go test ./internal/transportidentity ./cmd/ternalctl ./cmd/ternal-agent
go test ./internal/store ./internal/web ./cmd/ternal-api
go test ./internal/api -run 'TestFailureMatrixExpiredRelayGrantIsDenied|TestAuthenticatedPolicyDenialsAreAuditedWithoutChangingResponse|TestPolicyDenialActorValidationFailureFailsClosed|TestRelayAdmissionRequiresBearerAndActiveGrant|TestSignedDeviceHeartbeatAndAuthorizedKeys|TestPolicyDeletionRefusesNewSSHGrants|TestRelayGrantAuthorizesRequestedAccount' -count=1 -v
go test ./cmd/ternal-agent -run 'TestFailureMatrix' -count=1 -v
cargo test --locked --offline --test direct -- --nocapture
cargo test --locked --offline --test direct direct_ssh_enforces_host_key -- --ignored --nocapture
cargo test --locked --offline --test failure_matrix -- --nocapture
cargo test --locked --offline --test failure_matrix -- --nocapture --test-threads=1
cargo test --locked --offline --bin ternal-transport public_vector_and_wrong_expected_id -- --nocapture
```

Native/package command: `GOOS=darwin GOARCH=arm64`; built `ternalctl` and `ternal-agent`, ran `TERNALCTL_TEST_BIN=<built-ternalctl> sh deploy/cli/package-unix.test.sh`, and ran `sh deploy/agent/package-linux-amd64.test.sh`.

## Bounded Go process-lifecycle evidence

These are macOS arm64 fixture results, not whole application or actual bridge
qualification. Current positive source is commit
`fb0799fa8bbba15ec660edde0f06409e0d9a93b9`, tree
`95d9ce8efde3c509b2a208bfdf971a0738e5be21`, main SHA256
`014f347e42d7d154bcc0163f40c9d897eae5233c1661f53071bda5760c5cd0da`. Fixture
SHA256 `3b5ce9c95877a1a37c8c584c6fd30571ac55d8d0f1925dff0231e435f1d8f385`
records initial `signal.Ignored` flags as false and observes causal stdin
EOF/signal before manual cleanup. `Notify` changes signal dispositions; it
does not prove default behavior. Test-binary hashes: negative
`8bc455d814319c565dc7c2a8e12f33ee5c1f782e3c1a056174850ab74139f04e`, positive
`67f8811be339f8df17e49101573801fef00fa9e9dadd683dcb338b3abb9b6730` (neither
is the production CLI/bridge binary).

Matched negative baseline: private base commit
`627ef6d490e69c6e6a46b99d9d58c227de8345db`, tree
`7c5fc6453122d7234a1fea9d4e796576dcabb03b`, with the same full fixture patch
applied (modified baseline, not an unmodified commit). Baseline main SHA256
`0707870c3c8154ea40b4989c1c02554a919532b43d6aab45ef9371e88bdd9998`. It
exited 1 on the intended oracle: all 3 signals had no pre-cleanup EOF/signal
event, SSH remained alive, and `Wait` had not completed (48.42s test / 49.108s
package). This was not a compile error or timeout.

Matched positive on the exact current source exited 0: all 3 signals caused
stdin EOF before cleanup, parent exits were 143/130/129, and owned mock
descendants were gone (0.25s test / 1.029s package). Both controls' initial
`signal.Ignored` flags for HUP/INT/TERM were false. Environment: Go 1.27.4 darwin/arm64, OpenSSH 10.3p1,
LibreSSL 3.3.6. Both used `GOMAXPROCS=2`, `GOPROXY=off`, `nice -n 19`,
`gtimeout -k 10s 150s`, `-p 1`, package timeout 120s and test
`TestSSHDescendantSignalCleanup`. Full command, logs, timing, build info,
binary hashes, memory and disk observations are retained in
`/private/tmp/ternal-control-run.ZlyBwZ`; preparation artifacts are in
`/private/tmp/ternal-control-prep.6ad6lt` (archive SHA256
`be6803c99ae463dcb9a56602b51d3687b441096347bb2a828a2687a9410a361b`, patch
SHA256 `65342430b6790654760608bf06a1e42af186229bfced1b51045c8e2423a3916f`).
Older raw baseline run `/private/tmp/ternal-go-B-direct.z9A8vY` on base commit
`627ef6d490e69c6e6a46b99d9d58c227de8345db` failed all 3 signals with exit 1;
this is separate historical evidence. The earlier
whole-B invocation was interrupted with exit 143 after TERM/INT assertions;
its HUP case was incomplete. It is neither a whole pass nor a whole-run failure.

Separate A shared-runner `-race` subset passed signal exits 143/130/129,
normal exit 37, stream forwarding, and ID/grant/argument behavior. It ran on
commit `044ec899f1174f8eeb43991a5c75ac38fab0f696`, tree
`5a2d12f3effde490bc0670a78078457ba4df4625`; fixture-only follow-up commit
`fb0799fa8bbba15ec660edde0f06409e0d9a93b9` retained the same main SHA256.
Direct-child TERM-ignore fallback passed (package 11.717s; fallback observed
at 5.47s). Full command and logs are in `/private/tmp/ternal-go-ab-direct.DdRMt0`:

```sh
GOPROXY=off go test -work -race -p 1 -timeout=60s ./cmd/ternalctl -run '^(TestTransportProxyTermination|TestTransportProxyPreservesExitStatus|TestTransportProxyPreservesStreams|TestTransportProxyUsesProvisionedIdentity|TestProxyUsesGrantedHomeIdentityForEndpointAndFly)$' -count=1 -v
```

Matched descendant-control command (run for both the modified baseline and
positive source):

```sh
GOMAXPROCS=2 GOPROXY=off nice -n 19 gtimeout -k 10s 150s go test -work -p 1 -timeout=120s ./cmd/ternalctl -run '^TestSSHDescendantSignalCleanup$' -count=1 -v
```

The fixture runs installed OpenSSH with a mock ProxyCommand. The fixture's
earlier mock ignored stdin EOF, so after the fix SSH exited while
the mock remained until cleanup. That is a mock-fidelity issue, not evidence of
an actual Ternal bridge leak. The newer matched fixture observes stdin
EOF/signal before cleanup. It still does not establish actual Ternal inner
ProxyCommand/native bridge behavior, full relay E2E, interactive PTY, or
forced-kill cleanup of all descendants.
Owned process groups exited. The old diagnostic socket
`/tmp/ternal-ssh-lifecycle-111621409/control` was retained under no-delete;
positive individual filesystem socket paths and the earlier interrupted B
run's Unix-socket filesystem cleanup were not verified. Do not claim all
temporary files were removed or that the retained diagnostic socket was the
only leftover.

The full store/web/API package run passed. The focused API suite, agent failure suite, direct bridge suite, ignored real-sshd host-key test, and new failure matrix suite passed. The final corrected serial failure-matrix run reported 5 passed, 0 failed in 74.14 seconds. Earlier isolated reruns also passed: wrong direct address in 34.38s and wrong endpoint in 4.13s. Package scripts and native builds were run separately as described above.

One intervening full rerun overlapped another Cargo build in the shared target directory and two test subprocess spawns returned ENOENT; those are not counted as network results. Subsequent isolated runs and the final full serial run passed. An initial 15-second probe timed out and was superseded by the bounded 45-second process wait; only application exit code 1 in the passing runs is counted as network rejection.

## Sanitized execution record

Host: macOS arm64 (`GOOS=darwin`, `GOARCH=arm64`); Rust tests used `--locked --offline`.

```text
go test ./internal/transportidentity ./cmd/ternalctl ./cmd/ternal-agent -count=1
ok internal/transportidentity 1.450s
ok cmd/ternalctl 19.678s
ok cmd/ternal-agent 9.199s

go test ./internal/store ./internal/web ./cmd/ternal-api
ok internal/store 183.099s
ok internal/web 28.627s
ok cmd/ternal-api 4.030s

go test ./internal/api -run 'TestFailureMatrixExpiredRelayGrantIsDenied|TestAuthenticatedPolicyDenialsAreAuditedWithoutChangingResponse|TestPolicyDenialActorValidationFailureFailsClosed|TestRelayAdmissionRequiresBearerAndActiveGrant|TestSignedDeviceHeartbeatAndAuthorizedKeys|TestPolicyDeletionRefusesNewSSHGrants|TestRelayGrantAuthorizesRequestedAccount' -count=1 -v
PASS; all seven selected tests passed

cargo test --locked --offline --test failure_matrix -- --nocapture
test denied_ssh_identity_never_runs_remote_command ... ok
test server_half_close_does_not_discard_later_client_data ... ok
test result: ok. 2 passed; 0 failed
```

An earlier reverse-half-close draft timed out because it waited for server EOF before providing client input. That ordering was removed; only the corrected sequence above counts as evidence.

Kiri inspection commands: `kiri --help`, `kind get clusters`, `kubectl config current-context`, and `kiri k8s status` (reported k3s v1.37.1 at 127.0.0.1:6443). No Kiri/Kubernetes resources were changed.

Source/binary binding for this slice: Ternal worktree base `970c01065a92e80ebff52e06f8f4d43b96df0da1` (dirty during tests); Cargo.lock resolves `iroh-pigeons` revision `62e65bd0bb99fcb43dd4e506e554bfa88766dd46`. Cargo.lock SHA256 `b77c9be3d0dcc54059a56fc98ccc5a637289f16640d314aec45fbf374e59be9f`; local `ternal-transport` binary SHA256 `fec742ec25a1af237f9d4dbc997cc753e83a43707c31d809aaadef5f21bcf9c1`. Added test source hashes: agent `844b748dd46adbe6a5bac58bc3f4a4fd734faf1340aa710de938ee8e35bcc143`, API `a5ee91f9db8e3124965fea0dc5be53d2a6c549979045b6c5a6ea5c520251a312`, bridge `fd2c37333eeb3eb81e621078957fb4d7a6cec088e4ffb379df2b304cc4bf5e3f`. The shared integrated fixture's source/binary hashes are recorded separately in `deploy/e2e/unified-relay.md`.

Root-session report (not independently rerun in this slice): an isolated Linux container completed policy/grant issuance, real agent signed install/ACK, both relay callbacks, UDP DROP, real SSH command, and a 4,194,319-byte client-EOF/server-residual drain. The reverse-half-close test above is separate. RESET/STOP/cancel remains pending in the owning transport/runtime work; do not claim it passed.

## Development dependency runtime trial (not final-pin qualification)

On macOS, a disposable copy of the Ternal bridge used the owner-delivered
`66972b5c071815c4e5c3314680c1458c41518847` source archive through a local Cargo
patch. The declared repository pin and Cargo files were unchanged. The archive
SHA256 was `cb7bf1ef31fb07cf6b26e351573ebc865c41fea3abf4d04fd36920e7abfe28fa`;
its Cargo.lock SHA256 was `df06d4cad52e2c65bc695a6cdb7f5add3913cd29930d47287dcdf14466fc8b29`.

`cargo test --offline --config 'patch."https://github.com/mrchypark/pigeons".iroh-pigeons.path="<extracted-source>"' --test runtime_shutdown --test direct --test failure_matrix`
passed two opened-stdin failure exits (peer STOP alone and connection close),
the active direct server-first/half-close test and all five failure-matrix tests.
Both failure-exit tests required non-success termination within five seconds.
The ignored real-sshd direct test was not selected by this command.
Bridge main source SHA256 was `6605910e2a63366e2e7ecc98e90d730a41f72e7d2bc02c846f74362e9a01411d`;
the trial binary SHA256 was `313fd10dbc542f620c5eb3307dfbf13fa29f72fc3098a968d900076c29b19ed6`.

No process from this trial remains running. Its 832 MB temporary directory was
retained under the shared-disk no-deletion instruction. Caller-future
cancellation/reset and exact final-source `08a244a` requalification were not run;
the trial is not proof for either the declared old pin or the final successor.

## Caller-future cancellation boundary (owner evidence)

Ternal's production Fly path directly awaits `tunnel.fly_stdio(remote_addr)`;
it does not spawn, select against, or otherwise cancel that future in-process.
The `66972b5` development trial's `runtime_shutdown` tests observed bounded
nonzero exits with stdin open after peer STOP/disconnect; an exact-eefc rerun is
still pending. Neither that exit status nor an OS kill
proves QUIC RESET rather than normal EOF. A Ternal-level caller-cancellation
case is therefore unreachable through the current CLI path. The pigeons owner
owns the actual future-drop/reset contract; process termination is not a
substitute for its stream-level oracle.

The owner subsequently reported exact-eefc macOS evidence:
`cancelled_partial_copy_resets_instead_of_finishing` requires a real remote
`ReadError::Reset` (`macos-final-test-retry.log`, line 34).
`close_after_cancellation_drops_running_worker` checks worker drop (line 36),
while `close_after_cancellation_requires_explicit_close_for_active_bridge`
checks the separate explicit-close requirement for an active bridge (line 41).
These are owner-run results, not Ternal executions. The corresponding Linux
results were on identical-product `08a244a`, not exact `eefc24f`.
The handoff is `caller-cancellation-evidence-eefc24f.md` under the pigeons
owner's `outputs/transport-62e65bd-review/` directory. Exact-pin Linux and Ternal
requalification, and the newly reported RESET-only/backpressure case, remain
pending; do not treat this scoped evidence as whole-candidate qualification.
