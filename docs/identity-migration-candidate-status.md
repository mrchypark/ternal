# Transport identity migration candidate

This is a review candidate, not a release or deployment qualification.

Ternal owns persistent z32 Ed25519 key management and remote endpoint address
construction. The Rust adapter injects that key into the pinned pigeons library
and checks the public endpoint ID before use. Windows and mixed-version support
are outside the current qualification scope; Windows identity use remains
fail-closed.

The current transport pin `62e65bd0bb99fcb43dd4e506e554bfa88766dd46`
has subsequently reported STOP/cancellation and shutdown defects. Its successor
is being verified by the pigeons owner. Do not merge, deploy, or publish this
candidate until that pin is replaced and the affected tests pass.
The native release matrix still includes Windows while its transport build
deliberately fails closed; this snapshot is not suitable for a release run.

Reproducible combined Linux test and sanitized evidence:
[`unified-relay.md`](../deploy/e2e/unified-relay.md).
Stage-by-stage failures, commands, evidence scope and remaining gaps:
[`identity-migration-failure-matrix.md`](identity-migration-failure-matrix.md).

The combined test uses loopback development authentication, not production OIDC.
Relay outage/recovery and transport STOP/cancellation are not qualified by the
current test record. Kiri responds through its explicit context, but has no
Chaos Mesh controller or NetworkChaos CRD, so no outage experiment was run.
Runtime shutdown with stdin open has a separate Ternal
regression test. Existing test evidence must not be relabeled as proof for a
different source revision or binary.

A development-only dependency trial used the owner-delivered `66972b5` source
archive, not the declared pin. On macOS it passed opened-stdin peer STOP and
connection-close exit tests, server-first, half-close and five connection-failure
tests. See the failure matrix for its exact input hashes. Caller-future
cancellation/reset and the exact final successor source remain unqualified.
Further large builds are on hold for shared-disk coordination; no test process
from this trial remains running.

Test containers and tracked daemons were removed. Some temporary build/evidence
directories remain because their cleanup commands were rejected by the execution
guard; they are not part of this candidate. No production credentials or keys
are included in the committed evidence.
