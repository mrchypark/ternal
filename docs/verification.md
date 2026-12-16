# Verification

The latest isolated transport results and remaining gates are recorded in
[`pigeons-integration-verification.md`](pigeons-integration-verification.md).
That evidence does not replace the repository checks or environment-bound checks below.

## Deterministic repository checks

Run `./scripts/run-all-tests.sh`. It verifies:

- copied local branding assets and a clean asset diff;
- Go formatting, race-enabled tests, vet, and all three binaries;
- data-store reopen, empty-cache recovery from object storage, and offline
  archive readback (not trust-state reactivation);
- `html/template` rendering, escaping, htmx fragments, and exact Ely asset responses;
- OIDC state/session integrity and old-origin rejection;
- S256 PKCE, issuer-bound sessions, and distinct `(issuer, sub)` principals;
- persistent logout revocation and captured-cookie replay rejection;
- strict host-key acceptance/rejection and endpoint-ID-only route rejection;
- 300-second relay grant admission and ungranted denial;
- signed device requests, batch enrollment, authorized-key monotonic generation,
  exact current-snapshot acknowledgement, and agent rollback/equivocation state;
- live-scenario entrypoint syntax, executability, and parent orchestration;
- pinned pigeons fork source/lock checks, packaging, and isolated-route evidence;
- Helm lint/render checks when Helm is installed.

## Verification that remains environment-bound

Windows functional qualification is deferred by user decision. Windows release
packaging does not run the upstream pigeons test suite. [v0.3.26 only](releasing.md)
omits both Windows ZIPs; its CLI targets are Linux and macOS on amd64 and arm64.
For other releases both Windows ZIPs remain required, with pinned source/lock
checks, locked release builds, PE architecture
validation, reproducible archives and checksums. The bundled README discloses
the unqualified runtime status. Linux/macOS upstream tests remain mandatory.
Restore Windows test execution when Windows functional qualification resumes;
successful Windows packaging alone is not a functional pass.

These checks require an isolated provider, relay, SSH server, and cluster. They
must be run against artifacts built from the exact reviewed commit:

- authorization-code login and CLI device flow;
- wrong issuer/audience/nonce/state/refresh/device token rejection;
- absence of runtime traffic to the legacy provider;
- managed and direct pigeons routes;
- relay callback bearer plus exact endpoint subject;
- strict wrong-key rejection and correct-key SSH banner/session;
- bidirectional stream drain, half-close, and process exit semantics;
- GCS Workload Identity principal/audit verification and denied-write
  fail-closed behavior;
- zero-replica cutover, workload health, and fail-closed rollback.

Passing repository tests is not evidence of those live behaviors. Roost startup
alone is not SSH compatibility evidence.

`GOAUTHY_ROOT=/path/to/goauthy ./deploy/e2e/goauthy-standalone.sh` is an
independent-process live gate for GoAuthy discovery/JWKS and browser
Authorization Code integration. It does not use Dory. The Device path remains
blocked until the provider supports the generic OIDC Device contract described
in [GoAuthy integration](goauthy.md).

The Go greenfield release rebuilds an empty local cache from the current
certified object-store state, but deliberately rejects rolling back to an older
trust database. Offline archive readback proves storage readability only; it
does not prove that revocations, grants, or authorized-key generations remain
monotonic after rollback. Any older-point restore requires a separately
reviewed security-epoch protocol and adversarial post-restore tests.
