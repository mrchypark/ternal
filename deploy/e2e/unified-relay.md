# Isolated managed-relay integration fixture

`unified-relay-container.sh` runs only inside a disposable Docker container
with no default route and its own network namespace. It changes the container's
root password and firewall; never run it against a host or shared container.
It requires `NET_ADMIN`, OpenSSH client and server, iproute2, iptables, curl,
jq, and GNU coreutils. Supply a fresh `/work` containing the script as `run.sh`,
`unified-relay.toml` as `relay.toml`, Linux builds of `ternalctl`, `ternal-api`,
`ternal-agent`, and `scripts/e2e-relay-observer-src` as `observer`. Mount a
verified Ternal transport bridge and iroh relay as `/fixture/bridge` and
`/fixture/iroh-relay`. Keep `/fixture` read-only. Run the container with
`--network none --cap-add NET_ADMIN` and no published ports.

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
grant ID; it does not directly bind that grant to the client relay grant ID.
Only the client callback must be fresh; the server callback may be from the
earlier scenario. The IPv4-wide UDP drop increase alone does not prove the
selected path, and IPv6 has not been verified. The two scenarios write separate
output and result markers. The second scenario is prepared but NOT RUN: no
qualified transport candidate is currently available.
The fixture records output in `/work`; it does not establish
OIDC authentication, production deployment parity, reverse half-close, or the
failure matrix. After saving sanitized logs, destroy the owned container and
remove its disposable private keys and database when the applicable cleanup
policy permits; the current no-delete hold requires preserving existing data.

For an arm64 Linux container, build and copy the observer from the repository
root with `cd scripts/e2e-relay-observer-src && GOOS=linux GOARCH=arm64
CGO_ENABLED=0 go build -o "$WORK/observer" .`; set `WORK` to an absolute,
fresh private directory first. Build the three Ternal binaries with
`GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o "$WORK/ternal-api"
./cmd/ternal-api`, repeating for `ternal-agent` and `ternalctl`. Copy this
fixture script to `$WORK/run.sh` and the TOML file to `$WORK/relay.toml`.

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
