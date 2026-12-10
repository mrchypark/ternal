# Isolated managed-relay integration fixture

`unified-relay-container.sh` runs only inside a disposable Docker container
with no default route and its own network namespace. It changes the container's
root password and firewall; never run it against a host or shared container.
It requires `NET_ADMIN`, OpenSSH client and server, iproute2, iptables, ip6tables, curl,
jq, xmllint and GNU coreutils. Supply a fresh `/work` containing the entry as
`run.sh`, the function-only `unified-relay-common.sh`,
`unified-relay.toml` as `relay.toml`, Linux builds of `ternalctl`, `ternal-api`,
`ternal-agent`, and `scripts/e2e-relay-observer-src` as `observer`. Mount a
verified Ternal transport bridge and iroh relay as `/fixture/bridge` and
`/fixture/iroh-relay`. Keep `/fixture` read-only. Run the container with
`--network none --cap-add NET_ADMIN` and no published ports.
An external owner must verify container identity and exclusive disposable
network namespace before execution; in-container checks cannot prove ownership.
The script rejects IPv4 or IPv6 default routes, a non-read-only `/fixture`
mount, and unexpected or symlinked `/work` inputs. It installs and checks
IPv4 and IPv6 UDP drop rules, failing if either cannot be configured. These
new guards have not yet been exercised inside a container.

`unified-relay-k8s.sh` is a separate Kiri entry and must not be used as a
substitute for the Docker entry. The external owner must first verify and keep
watching the exact namespace, Pod and node UIDs, labels, image digest, mounts,
capabilities, `hostNetwork: false`, and NetworkPolicy. Downward API files are
additional checks, not ownership proof. The entry currently accepts only a
verified private IPv4 relay Service address and requires private IPv4 Pod IP,
no mounted service-account token, a read-only `/fixture`, and fresh `/work`.
Stage it as `/work/run.sh`, with the common library alongside it. The API binds
app loopback ports 3000 and 24381; the observer API proxy binds loopback 24383,
and its callback binds the app Pod IP at 24382 and forwards to loopback 24381.
Invoke the K8s entry with the verified relay Service IPv4 followed by a hold
duration in seconds from 300 through 600. The relay Service exposes only port
3340. The relay Pod's resolved config must
point its callback to the verified app Pod IP at 24382. After API and observer
readiness the app writes `/work/app-ready`; the external owner may then start
the relay Pod. The app waits at most 90 attempts for relay HTTP readiness
before starting the agent. After the baseline succeeds, the app keeps its
API, agent, observer and sshd running and atomically writes
`/work/ready-for-chaos` with the run ID, Pod UID and monotonic start/deadline.
The external owner must verify the exact Pod UID and run/role labels, conduct
and independently verify the fault and recovery, then atomically rename a
regular file to `/work/owner-finish` containing exactly `run_id=<run ID>` and
`pod_uid=<Pod UID>` on separate lines. A matching marker requests cleanup; it
is not itself proof that fault or recovery succeeded. A missing marker at the
monotonic deadline fails with exit 124; TERM also triggers cleanup. The owner
must verify the owned Pod and its disposable volume are removed after saving
sanitized logs. These K8s checks and startup ordering are untested.
The caller must still verify the container ID, labels, mounts and network
namespace before execution; the in-container checks do not replace that gate.

Provide `/work/source-provenance.txt` from the exact clean Ternal checkout used
to build the binaries, with one line each: `source_head=<git rev-parse HEAD>`,
`source_tree=<git rev-parse HEAD^{tree}>`, and `build_provenance=<build and
dependency provenance>`. Verify `git status --porcelain` is empty, including
untracked files, before recording these values and building. Record the bridge
and relay source revisions, dependency pins, toolchains, and build commands in
the build provenance; do not put credentials or keys in this file. The fixture
rejects missing or malformed provenance and records it together with SHA-256
hashes of the mounted bridge and relay, Ternal executables, SSH executables,
script, and configuration in `execution-provenance.log` before running. These
records identify the supplied inputs; they do not independently prove that the
executables were built from the stated source. Preserve the build logs and
verify that binding separately.

On exit the fixture sends TERM to its own recorded children, waits up to three
seconds, then sends KILL and waits up to three more seconds. Any child still
present is recorded as `cleanup_leftover_pid` and a successful run becomes a
failure. HUP, INT, and TERM exit with 129, 130, and 143 respectively. Container
removal remains necessary to clean up descendants and disposable data.

The fixture uses loopback-only development authentication and disposable keys.
Actual API policy evaluation and CLI SSH/client-relay grant issuance are
followed by the agent's signed authorized-keys installation and ACK, relay
callbacks for both endpoint IDs, and real OpenSSH authentication. UDP drop
counters and byte-for-byte verification cover client EOF followed by a 2 MiB
server response. This first scenario invokes raw `ssh` with `ternalctl proxy`.
The second invokes `ternalctl ssh` by the uniquely resolved host name, sends a
noninteractive shell command on stdin, and checks its exact output and exit
status, a newly installed SSH grant, a fresh client relay callback, and an
increased UDP drop counter. It also retains the server endpoint callback check.
The new-grant check establishes only the host, installed-key state, and a new
grant ID; SSH and relay grants are separate records. For the outer scenario,
the loopback observer proxies the actual CLI API requests and records only
the returned relay grant's public ID, host ID and client endpoint ID. The
fixture checks those fields against the actual host and client endpoint and
requires an established TCP connection to the relay owned by a bridge
descended from the outer CLI process. It
does not record response bodies, credentials or keys. The fixture also checks
typed cells in the existing administrator audit page for the returned client
grant ID and endpoint, and for an unexpired server renewal event whose endpoint
matches the enrolled server and whose actor matches the device serial. The
fixture records its start time after checking the fresh work directory, and
requires a renewal created during this run and after a pre-outer boundary.
The server heartbeat is signature-verified before renewal. The fixture also
checks an agent-descendant bridge TCP connection and probes current admission
for the server endpoint before the outer attempt. The probe is not a relay
daemon callback. An earlier accepted callback for the same endpoint is
correlated separately; a callback does not identify the particular grant that
authorized it. These new checks are not yet run.
Only the client callback must be fresh; the server callback may be from the
earlier scenario. UDP drop rules and the IPv4-wide counter increase alone do
not prove the selected path; IPv6 packet denial has not been verified at runtime.
The two scenarios write separate
output and result markers. The second scenario is prepared but NOT RUN: no
qualified transport candidate is currently available.
The new policy-denial/no-SSH-grant, missing-token/ungranted-endpoint relay
callback, and wrong-user-key/no-command-marker cases are also prepared but
NOT RUN. Relay callback denial is not a live relay-daemon denial test. The
fixture records output in `/work`; it does not establish
OIDC authentication, production deployment parity, reverse half-close, or the
failure matrix. After saving sanitized logs, destroy the owned container and
remove its disposable private keys and database when the applicable cleanup
policy permits; the current no-delete hold requires preserving existing data.

## Coverage boundary

The following nine top-level focused Go tests passed on the recorded dirty
Ternal source snapshot, not on a built image or a live bridge. The first
offline attempts for `web` and `api` failed because locked modules were not
cached; the exact missing versions were fetched through the official Go proxy
with checksum verification before the offline retries. Commands used
`GOMAXPROCS=2 GOPROXY=off GOTOOLCHAIN=local`, `nice -n 19`, `-mod=readonly`,
`-p 1`, package timeout 120 seconds and an outer 180-second timeout. Full
commands, output, source hashes and retry history are preserved in
`/private/tmp/ternal-go-verified.fr3abv/`:

- Store: `TestCreateRelayAccessGrantWritesGrantAndAuditAtomically`,
  `TestRenewRelayAccessGrantReplacesPriorEndpointGrant`,
  `TestRelayGrantAuditFailureRollsBackCreateAndRenew`.
- Web: `TestAuditRelayFieldsAreBoundedAndEscaped`,
  `TestPortalRejectsAdminViewsForRegularUsers`.
- API: `TestSignedDeviceHeartbeatAndAuthorizedKeys`,
  `TestRelayAdmissionRequiresBearerAndActiveGrant`.
- Device authentication: `TestSignedPayloadAndFreshness`,
  `TestFreshRejectsExtremeTimestamps`.

Observer tests `TestObserveGrant`, `TestPrivateEndpoint` and `TestSafeEndpoint`
passed separately; see `observer-k8s.log` in the same evidence directory. The
later common-body and K8s-entry edits have not been exercised in a container.

| Case | Existing focused evidence | Combined fixture status |
| --- | --- | --- |
| Policy denial without SSH grant | `TestFailureMatrixPolicyDenialCreatesNoSSHGrant` | Prepared, not run |
| Agent install, signed ACK and invalid ACK | `TestFailureMatrixInstallFailureDoesNotAcknowledge`, `TestFailureMatrixRejectedSignedAckBlocksSuccess`, `TestFailureMatrixInvalidAckSignatureDoesNotInstallGrant` | Not implemented |
| Missing, expired or wrong-ID relay authorization | `TestRelayAdmissionRequiresBearerAndActiveGrant`, `TestFailureMatrixExpiredRelayGrantIsDenied` | Missing token and ungranted ID prepared; expired grant and relay-daemon denial not implemented |
| Wrong SSH host or user key | `direct_ssh_enforces_host_key`, `denied_ssh_identity_never_runs_remote_command` | Wrong user key prepared; wrong host key not implemented |
| Initial unavailable relay | `unavailable_relay_initial_connect_exits_without_banner` | Not implemented |
| Server-first, half-close and residual data | `direct_bridge_preserves_server_first_and_half_close`, `server_half_close_does_not_discard_later_client_data` | Raw SSH client EOF and residual output only in historical run; new candidate not run |

For an arm64 Linux container, build and copy the observer from the repository
root with `cd scripts/e2e-relay-observer-src && GOOS=linux GOARCH=arm64
CGO_ENABLED=0 go build -o "$WORK/observer" .`; set `WORK` to an absolute,
fresh private directory first. Build the three Ternal binaries with
`GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o "$WORK/ternal-api"
./cmd/ternal-api`, repeating for `ternal-agent` and `ternalctl`. Copy this
fixture entry to `$WORK/run.sh`, the common library to
`$WORK/unified-relay-common.sh`, and the TOML file to `$WORK/relay.toml`.

The server grant is not fixture-inserted: the API verifies the agent heartbeat,
then a healthy heartbeat calls `RenewRelayAccessGrant` for its verified endpoint
ID. The client grant is issued by `ternalctl proxy` after SSH key installation.

## Sanitized execution record

This historical run predates the current fixture and its provenance capture.
The bridge and relay hashes below are reported historical values; their binding
to the stated source was not independently verified.

The 2026-12-02 isolated run exited 0; SSH exited 0, 41 UDP packets were
dropped, both actual endpoint IDs received callback HTTP 200, and `cmp` verified
4,194,319 bytes. Agent shutdown reported stopped. This record does not include
keys, tokens or endpoint identifiers. The source tree was dirty at HEAD
`970c01065a92e80ebff52e06f8f4d43b96df0da1`; tracked diff SHA256 was
`c84178bd2b05251962020286cb8d2f1f89b25eaeda4d82f5fa01f94d472b7871`
(untracked files excluded). Fixture SHA256:
`e176d62e324de50736cf6de2c8095e82647d33606de22544556bcef7ea7af2e9`;
observer source SHA256:
`c06bee939f5a4dd6137aa4b183ec613c88fddcbc70578ea5b443150b3c60da1d`.
Linux binary SHA256: API `c29e9478a148ce4c2b0d7d3c185f3d406eda17a0ec6aeea0e49fdc821847a9fc`,
agent `d2dd064d79d38ee173a4cd63fc166a1639a8e02ba17686cb4a7019b4355775bb`,
CLI `4b03784e2dbbd57b87a8908d4071c719151054a98f1f406c1fa1663b1dd25c48`,
observer `c375c651cfee33f9c5c02ab9d577a1112b021b2acca066c373901b9d15cf70e9`,
bridge `b8205246e5f66628fd6192a6fd224f0867e1d7c726ffd82c749294ecd051fa1b`,
relay `174f34fc149ff47679d5fa3e9a4fbdf8d0e7c32130da3e2ffd04c1913704d129`.
