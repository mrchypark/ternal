# Transport identity migration candidate

This is a review candidate, not a release or deployment qualification.

Ternal owns persistent z32 Ed25519 key management and remote endpoint address
construction. The Rust adapter injects that key into the pinned pigeons library
and checks the public endpoint ID before use. Windows and mixed-version support
are outside the current qualification scope; Windows identity use remains
fail-closed.

The current transport pin is `eefc24f9d4a5c35a25f0c82314fa51bc73b19507`.
The former `62e65bd` pin had reported STOP/cancellation and shutdown defects;
the successor includes fixes. Owner-reported exact-eefc Linux all-target tests
(68 passed, 2 ignored) and strict Clippy passed as individual commands, but a
resource guard later observed another Cargo/rustc process, so exclusive-phase
qualification is not claimed. Exact-pin bridge/end-to-end and complete
caller-cancellation requalification remain pending. Do not merge, deploy, or
publish this candidate until required verification is complete.
The pigeons owner reports a fresh R1 static candidate, local-only, clean and
unpushed:
commit `323645544ea0c050fbbfd5980652f0631ab43b9a`, tree
`73ead3b26573e92a4bc0425d76dd4324d16e3166`, branch
`steward/r1-observer-static-20261203`. Its only product change is in
`src/tunnel.rs`; the source archive SHA256 is
`7d286bbed05b66385314d243d1378e75ac20e26768416428f118f24f5714a621` and
Cargo.lock SHA256 remains
`df06d4cad52e2c65bc695a6cdb7f5add3913cd29930d47287dcdf14466fc8b29`.
The reported change observes typed `received_reset` while output is pending,
preserving the existing pinned write/flush, connection-close, and FIN residual
drain behavior; the public API and identity/address/auth contracts are
unchanged.
The owner reports formatting, diff check, Rust 1.98 locked/offline library
check and independent read-only review passed, but these are not runtime
evidence. Baseline, after-fix, held-output/normal-FIN, prior test-only and new
unit/integration/full-suite/Clippy/Linux/bridge/E2E/Chaos cases remain
unrun on this candidate; prior `eefc24f` results do not transfer. The separate
138-line tests-only diff and the earlier unapplied product patch are distinct
artifacts. Ternal remains pinned to public `eefc24f` (tree
`4c3189c6fb05fa636bb109786811da53b5695901`) for review only; do not substitute
the old `152622...` codeload hash for the new archive hash or treat the R1
candidate as final. No merge, push, deployment or release occurred.
The native release matrix still includes Windows while its transport build
deliberately fails closed; this snapshot is not suitable for a release run.

Historical combined Linux test and sanitized evidence:
[`unified-relay.md`](../deploy/e2e/unified-relay.md).
Stage-by-stage failures, commands, evidence scope and remaining gaps:
[`identity-migration-failure-matrix.md`](identity-migration-failure-matrix.md).

The combined test uses loopback development authentication, not production OIDC.
Relay outage/recovery and transport STOP/cancellation are not qualified for the
combined Ternal path. At the recorded preflight, Kiri had no Chaos Mesh
controller or NetworkChaos CRD, so no outage experiment was run.
On 2026-12-03 KST the user approved installing the privileged Chaos Mesh daemon
with the Kiri runtime socket and targeting only a new test namespace. This is
not installation or execution evidence: installation and runtime verification
remain pending. Existing workloads/data and production promotion remain out of
scope.
Runtime shutdown with stdin open has a separate Ternal
regression test. Existing test evidence must not be relabeled as proof for a
different source revision or binary.

Preparation based on Ternal source commit `56b4f4d` updates
`deploy/e2e/unified-relay-container.sh` with a distinct noninteractive
`ternalctl ssh` command path alongside the existing raw-SSH and
`ternalctl proxy` paths. `sh -n`, ShellCheck, `git diff --check`, and same-jq
fixture checks (old grant false/new grant true) passed. This is preparation
only: the new path has not run against the actual runtime and is not evidence
of combined candidate success. Server-callback accumulation and its direct
relationship to SSH/client relay grants remain unverified; IPv6 and the actual
inner transport path are also separate gaps.

The latest read-only Kiri preflight observed API readiness on arm64 with
containerd 2.3.4 and found no Chaos-related shared objects at that time. The
runtime socket's existence was not checked; no Chaos installation, pod, or
fault experiment occurred. A private preflight plan was reviewed for
annotations, cluster/ownership/UID watching, and recovery oracles:
`/private/tmp/ternal-chaos-preflight-20261203/isolated-chaos-preflight.md`
(SHA256 `76449649b900a44186b8b9fa53a56450343de3f791598934a1cabc85cceaa01a`).
Plan review is not execution evidence; installation and runtime verification
remain pending.

A focused Go subprocess qualification is now recorded, but it is not a whole-B
pass and does not qualify the actual Ternal bridge/relay path. The A `-race`
subset and direct-child TERM-ignore fallback ran on exact source
`044ec899f1174f8eeb43991a5c75ac38fab0f696` (tree
`5a2d12f3effde490bc0670a78078457ba4df4625`). The later matched fixture-only
follow-up is on `fb0799fa8bbba15ec660edde0f06409e0d9a93b9` (tree
`95d9ce8efde3c509b2a208bfdf971a0738e5be21`); its main SHA256
`014f347e42d7d154bcc0163f40c9d897eae5233c1661f53071bda5760c5cd0da` is
unchanged from the A source.
For descendant signal behavior, a matched private control using the same
fixture failed on the old raw `cmdSSH` path at the specific pre-cleanup
no-stdin-EOF/no-signal/SSH-still-alive oracle, while the current source passed
that oracle for all three signals. This establishes the tested fixture's
causal EOF/signal distinction. The fixture uses installed OpenSSH with a mock
ProxyCommand; it does not qualify Ternal's actual inner ProxyCommand/native
Rust bridge, relay, or interactive PTY. The earlier whole-B invocation was
interrupted with exit 143 after the TERM/INT assertions; its HUP case was
incomplete. It is neither a whole pass nor a whole-run failure.
Exact commands, source/fixture/test-binary hashes, timings and retained
artifacts are in the failure matrix. Owned processes/groups exited, but
individual positive-run filesystem socket cleanup was not independently
verified; the earlier interrupted B run's Unix-socket filesystem cleanup is
also unverified. Forced-kill cleanup of all descendants remains unqualified.

See the preceding exact-pin qualification summary for the owner-reported Linux
suite/Clippy evidence and its exclusive-phase limitation. The earlier
`66972b5` development trial remains historical evidence only, not a substitute
for the declared pin. No merge, deployment or release occurred.

The recent unified-run container was removed. Older stopped build/test fixtures
and temporary artifacts are retained under the shared no-deletion hold; some
earlier directory cleanup was also rejected by the execution guard. They are
not part of this candidate. No production credentials or keys are included in
the committed evidence.
