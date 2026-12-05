# pigeons route verification

Ternal does not patch pigeons to expose internal path telemetry. The Linux
transport test proves route behavior with independent network isolation:

- relay-only blocks UDP while permitting the relay TCP connection;
- direct-only blocks the relay TCP connection while permitting UDP;
- both-blocked blocks both paths and must not produce an SSH banner;
- recovery restores the relay path without changing endpoint identity.

Connected states must produce a real `SSH-` banner. The driver re-reads the
live firewall rules before every probe, so a banner can be attributed to the
only path still available. No addresses, relay URLs, endpoint IDs, grants, or
SSH payloads are emitted as transport diagnostics.

The matching `ternalctl` provisions and reads persistent identities. For manual
diagnostics, use distinct directories for the server and client:

```sh
server_id=$(ternalctl transport-identity --key-dir /var/lib/ternal/server)
pigeons roost --key-dir /var/lib/ternal/server --expected-id "$server_id" \
  --relay-url https://relay.example.com
```

In another terminal, use the printed server ID and the client identity:

```sh
server_id='SERVER_ENDPOINT_ID'
client_id=$(ternalctl transport-identity --key-dir "$HOME/.ssh")
pigeons fly "$server_id" \
  --key-dir "$HOME/.ssh" --expected-id "$client_id" \
  --relay-url https://relay.example.com \
  --direct-address 192.0.2.10:4242
```

Repeated `--relay-url` and `--direct-address` inputs form the remote
`EndpointAddr`. Ternal validates every value and rejects EndpointId-only proxy
commands before starting pigeons. Grant authorization remains bound to the
persistent client endpoint ID.

`ternalctl` supplies strict pinned OpenSSH host-key trust for managed SSH.
`ternalctl transport-proxy` does not issue a relay grant; managed SSH uses
`ternalctl proxy` so grant authorization remains in effect.
