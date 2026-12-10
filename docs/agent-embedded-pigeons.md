# Ternal Agent and bundled pigeons

Ternal uses one `pigeons` binary as its SSH data plane. `ternal-agent`
supervises `pigeons roost`; OpenSSH reaches it through `ternalctl proxy` and
`pigeons fly`. The binary is a Ternal-owned Rust bridge over the pigeons
library. Ternal owns persistent identity, explicit addresses, inventory, policy,
300-second grants, audit, route selection, and strict SSH host-key trust.

The bridge uses `mrchypark/pigeons` `v0.2.5` commit
`7b84abc613d4ce143452df4793981324d8dc5925`. It pins iroh/noq `1.6.0`,
netwatch `0.20.3`, postcard `1.1.3`, iroh-services `2.0.0`, and serde_json
`1.0.157` for the current JSON deserialization advisories. Its transport changes
retain:

- [n0-computer/pigeons#21](https://github.com/n0-computer/pigeons/pull/21):
  versioned `/pigeons/1` stream preface and bidirectional half-close/drain.
Ternal provisions the existing key format, injects the selected identity, and
assembles the remote `EndpointAddr` from direct and relay candidates. The
transport library owns iroh endpoints, QUIC streams, and their lifecycle.

## Runtime contract

```text
systemd -> ternal-agent run -> pigeons roost
OpenSSH -> ternalctl proxy -> pigeons fly -> pigeons roost -> sshd
```

`ternal-agent` resolves the helper from `TERNAL_TRANSPORT_BIN`, a bundled
sibling, then `PATH`. Server identity persists in its home. Client identity
persists in the client's pigeons key directory. They must remain distinct
because iroh rejects self-connections. Ternal rejects EndpointId-only SSH
commands: every issued proxy command includes at least one validated relay or
direct address.

The `/pigeons/1` ALPN is intentionally incompatible with `/pigeons/0`: the
preface wakes lazy stream establishment before server-first SSH bytes, and the
bridge propagates one side's EOF while draining the other side before exit.

Managed SSH always uses Ternal-provided pinned trust with
`StrictHostKeyChecking=yes`.

The source archive and Cargo lockfile are SHA-256 pinned in
`deploy/agent/pigeons-build.env`; native builders verify both before running
upstream tests and producing the bundled binary. The selected MIT license is
included in every archive.

The production chart pins the official multi-architecture
`n0computer/iroh-relay:v1.1.0` manifest by digest. Its HTTP access callout still
authenticates the relay's outbound request to Ternal; it is not a client relay
token.

Route verification is described in
[pigeons-transport-diagnostics.md](pigeons-transport-diagnostics.md).
