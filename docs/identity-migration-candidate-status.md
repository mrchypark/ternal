# Transport identity migration candidate

This is a review candidate, not a release or deployment qualification.

Ternal owns persistent z32 Ed25519 key management and remote endpoint address
construction. The Rust adapter injects that key into the pinned pigeons library
and checks the public endpoint ID before use. Windows and mixed-version support
are outside the current qualification scope; Windows identity use remains
fail-closed.

The current transport pin is `eefc24f9d4a5c35a25f0c82314fa51bc73b19507`.
The former `62e65bd` pin had reported STOP/cancellation and shutdown defects;
the successor includes fixes, but exact-pin Linux, bridge, end-to-end and
caller-cancellation requalification remains pending. Do not merge, deploy, or
publish this candidate until the required verification is complete.
The pigeons owner subsequently reported an unconfirmed static risk: after FIN
ACK, a reverse RESET alone may not be noticed while the local writer is
backpressured and the connection remains open. A bounded regression and possible
successor are pending; `eefc24f` remains a development pin, not final adoption.
The native release matrix still includes Windows while its transport build
deliberately fails closed; this snapshot is not suitable for a release run.

Historical combined Linux test and sanitized evidence:
[`unified-relay.md`](../deploy/e2e/unified-relay.md).
Stage-by-stage failures, commands, evidence scope and remaining gaps:
[`identity-migration-failure-matrix.md`](identity-migration-failure-matrix.md).

The combined test uses loopback development authentication, not production OIDC.
Relay outage/recovery and transport STOP/cancellation are not qualified by the
current test record. Kiri responds through its explicit context, but has no
Chaos Mesh controller or NetworkChaos CRD, so no outage experiment was run.
On 2026-12-03 KST the user approved installing the privileged Chaos Mesh daemon
with the Kiri runtime socket and targeting only a new test namespace. This is
not installation or execution evidence: the Ternal slot and runtime checks are
still required. Existing workloads/data and production promotion remain out of
scope.
Runtime shutdown with stdin open has a separate Ternal
regression test. Existing test evidence must not be relabeled as proof for a
different source revision or binary.

A development-only dependency trial used the owner-delivered `66972b5` source
archive, not the declared pin. On macOS it passed opened-stdin peer STOP and
connection-close exit tests, server-first, half-close and five connection-failure
tests. See the failure matrix for its exact input hashes. Caller-future
cancellation/reset and the exact current pinned source remain unqualified.
Further large builds are on hold for shared-disk coordination; no test process
from this trial remains running.

The recent unified-run container was removed. Older stopped build/test fixtures
and temporary artifacts are retained under the shared no-deletion hold; some
earlier directory cleanup was also rejected by the execution guard. They are
not part of this candidate. No production credentials or keys are included in
the committed evidence.
