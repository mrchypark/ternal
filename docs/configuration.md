# Configuration

Ternal's public configuration is named after stable responsibilities. Internal
implementations may change without requiring operators to rename environment
variables or Kubernetes Secret keys.

## Naming contract

| Prefix | Responsibility |
| --- | --- |
| `TERNAL_OIDC_*` | OpenID Connect client and claim mapping |
| `TERNAL_DATA_*` | Local or clustered control-plane storage |
| `TERNAL_OBJECT_STORE_*` | Rhiza-certified persistence authority |
| `TERNAL_RELAY_*` | Relay admission and connection settings |
| `TERNAL_TRANSPORT_*` | Transport helper selection and route inputs |
| `TERNAL_AGENT_*` | Device agent behavior |

Names such as Rhiza, Rauthy, and pigeons may still appear in source imports,
provider-specific development fixtures, binary filenames, licenses, or build
provenance. They do not define Ternal's runtime configuration contract.

One workload is exempt: the rhiza operator. Its Deployment runs the upstream
binary, which is configured with that binary's own variable names, and its
controller reads the target pod's environment for identity, membership, and
object-store location. The operator-owned chart files derive both surfaces from
Ternal's values (`data.clusterID`, `data.objectStore`, `secrets.existingSecret`),
so operators still configure `TERNAL_*` names and a storage-engine rename
cannot reach this contract. See [HA and the Rhiza operator](rhiza-ha.md).

## Server

| Variable | Default | Purpose |
| --- | --- | --- |
| `TERNAL_BIND` | `127.0.0.1:3000` | HTTP listen address |
| `TERNAL_RELAY_BIND` | disabled | Separate relay-callback listen address; keep it private |
| `TERNAL_OPERATOR_BIND` | disabled | Separate operator-management listen address; keep it private to the operator |
| `TERNAL_SESSION_KEY` | generated only for loopback development | Signs local sessions; production requires at least 32 bytes |
| `TERNAL_SESSION_TTL_SECONDS` | `3600` | Session lifetime, from 60 through 3600 seconds |
| `TERNAL_DEV_HEADERS` | `0` | Enables development identity headers; accepted only on a loopback bind |
| `TERNAL_CORS_ORIGIN` | redirect origin | Optional exact browser origin |
| `TERNAL_RELAY_ACCESS_TOKEN` | none | Relay callback bearer; required with `TERNAL_RELAY_BIND`, at least 32 bytes |

## OIDC

| Variable | Default | Purpose |
| --- | --- | --- |
| `TERNAL_OIDC_ISSUER` | loopback development issuer | Exact discovery issuer |
| `TERNAL_OIDC_CLIENT_ID` | `ternal` | Confidential client ID |
| `TERNAL_OIDC_CLIENT_SECRET` | none | Confidential client secret |
| `TERNAL_OIDC_REDIRECT_URL` | `http://127.0.0.1:3000/auth/callback` | Exact authorization callback |
| `TERNAL_OIDC_ADMIN_GROUP` | `ternal-admins` | Group that receives administrator access |
| `TERNAL_OIDC_GROUPS_CLAIM` | `groups` | ID-token claim containing group strings |
| `TERNAL_OIDC_POLICY_CLAIMS` | empty | Comma-separated allowlist of non-secret ID-token claims for `claim=value` policies; Helm: `oidc.policyClaims`. No arbitrary claims are copied by default. |

Non-loopback issuers and redirect URLs must use HTTPS. Discovery and advertised
authorization, token, device, and JWKS endpoints must remain on the configured
issuer origin.

OIDC account ownership is the verified `(issuer, sub)` pair, not `sub` alone.
Changing the issuer creates new local principals and invalidates existing
issuer-bound sessions. See the optional [GoAuthy integration](goauthy.md) for a
concrete standards-based provider example and its current Device Flow limit.

## CLI

`ternalctl` stores its local session at `ternal/session.json` below the native
user configuration directory. Set `TERNAL_CONFIG_DIR` to use a different
configuration root, such as an isolated test directory; the session remains at
`$TERNAL_CONFIG_DIR/ternal/session.json`.

## Data

| Variable | Default | Purpose |
| --- | --- | --- |
| `TERNAL_DATA_DIR` | `ternal-data` | Persistent data directory |
| `TERNAL_DATA_ADMIN_TOKEN` | none | Internal voter authentication token; must be absent in Local mode |
| `TERNAL_REQUIRE_DATA_ADMIN_TOKEN` | `0` | Set to `1` for production voters to require a token of at least 32 bytes; must be `0` in Local mode |
| `TERNAL_DATA_LOCAL` | `0` | Explicit `1` selects the separate single-node SDK Local path; incompatible with HA, peer, membership, and data-admin settings |
| `TERNAL_DATA_CLUSTER_ID` | `ternal` | Cluster identity |
| `TERNAL_DATA_SCHEMA_VERSION` | binary schema version | Must match the running binary |
| `TERNAL_DATA_NODE_ID` | `node-1` | Node identity |
| `TERNAL_DATA_BIND_ADDR` | `127.0.0.1:0` | Data-node listen address |
| `TERNAL_DATA_PEER_ADDR` | `127.0.0.1:0` | Address advertised to peers |
| `TERNAL_DATA_CLUSTER_MEMBERS` | empty | JSON member list carrying each member's `public_key` |
| `TERNAL_DATA_MULTI_NODE` | `0` | Requires exactly three configured members when `1` |
| `TERNAL_DATA_EXPECTED_MEMBER_IDS` | empty | Optional comma-separated exact member-ID set |
| `TERNAL_DATA_CHECKPOINT_INTERVAL` | `15m` | Interval for native certified checkpoints; must be positive |

Optional object-store settings use the same suffixes under
`TERNAL_OBJECT_STORE_`: `ENDPOINT`, `BUCKET`, `PROVIDER`, `DIR`, `PREFIX`,
`REGION`, `INSECURE`, `ACCESS_KEY`, `SECRET_KEY`, `SESSION_TOKEN`, `DURABILITY`,
`SYNC_INTERVAL`, and `BATCH_DELAY`.

Azure Blob uses `PROVIDER=azure` and `BUCKET` as the container name. Its
additional suffixes are `AZURE_STORAGE_ACCOUNT` (required),
`AZURE_BLOB_ENDPOINT`, `AZURE_STORAGE_ACCOUNT_KEY`, `AZURE_CONNECTION_STRING`,
`AZURE_TENANT_ID`, `AZURE_CLIENT_ID`, `AZURE_CLIENT_SECRET`, and
`AZURE_USER_ASSIGNED_ID`. The public effective Blob URL defaults to
`https://<account>.blob.core.windows.net`. URLs must be canonical: no userinfo,
query/SAS, fragment, whitespace, path, empty/out-of-range port, or trailing slash.
Generic `ENDPOINT` and `INSECURE` overrides are rejected for Azure.

Use exactly one authentication form: storage account key; account-key connection
string; complete tenant/client/client-secret tuple; user-assigned identity; or
the SDK default credential chain with all explicit forms absent. Connection
strings must declare the same account and effective Blob endpoint; SAS and
implicit development shortcuts are rejected. Account keys, connection strings
and client secrets belong only in the external runtime Secret, never in Helm
values, ConfigMaps, annotations, or storage identity. Ternal's application and
recovery readers use the same canonical Azure configuration.

### Local, standalone, and HA

The Helm chart exposes three explicit storage modes:

- `data.mode=local` uses Rhiza `Local:true`, one application writer, and a
  `ternal-api local-restore` init container that verifies authority, opens and
  closes the SDK on the same DataDir before main reopens it. It requires a seeded
  compatible S3/GCS/Azure archive, a dedicated data directory, a mode-separated
  Kubernetes trust anchor, and explicit external writer/GC quiescence
  acknowledgement. It is not an HA mode or an automatic archive bootstrap.
  See [Local single-node operations](local-single-node.md) before enabling it.

- `data.mode=standalone` runs one embedded voter. It rejects cluster membership
  unless `TERNAL_DATA_MULTI_NODE=1` is explicitly selected outside Helm. With
  no object store it is intentionally ephemeral and suitable only for local
  development.
- `data.mode=ha` runs exactly three voters with parallel bootstrap, stable pod
  DNS, `emptyDir`-backed local WAL and voter identity, required hostname
  anti-affinity, a two-voter disruption budget, and `OnDelete` updates.

Durable standalone sets `data.requireObjectStore=true`. Local and HA imply that setting.
For a **new** cluster, choose the voter topology with `data.mode`:

| Mode | Workload | Recovery with an empty data directory |
| --- | --- | --- |
| `standalone` + object store | Deployment, 1 replica, Recreate | Fence the old writer first. Rhiza opens the certified archive using the same cluster ID, bucket and prefix. |
| `ha` | StatefulSet, 3 voters, OnDelete | Fence lost members. Use Rhiza member replacement with quorum or whole-generation recovery without quorum. |

Both use Rhiza's own before-ack storage and checkpoint machinery. Neither
needs a PVC, a file-copy sidecar or an application restore job. The chart
pins public storage, mode and trust settings directly in voter containers,
so stale runtime Secret values cannot redirect those settings. A healthy
archive alone does not authorize another writer or recover a lost trust anchor.

Use `deploy/helm/ternal/values-single-node.yaml` for the supported durable
standalone profile: `data.singleNode.enabled=true`, exactly one replica,
BeforeAck, an immutable image digest, an external runtime Secret, no PVC and
no Operator or recovery-anchor Deployment. The default values remain unchanged.
Credentials remain only in the
external Secret. Provision the external guard with `--data-mode=standalone
--standalone-workload-name=<Helm-release-name>`. Limit the Deployment and
its scale subresource to zero or one replica. This is not fencing and does
not prevent another controller or namespace from using the same archive.
Normal standalone omits `--anchor-service-account` and renders no recovery
RBAC. Supplying that existing argument explicitly enables a separate recovery
authority; HA/Local retain their existing requirement and cannot use the API
ServiceAccount for recovery. Anchor rollback and API image/binding guards remain
active when recovery is omitted.
See [single-node operations](local-single-node.md#durable-standalone-profile)
for first start, graceful restart and empty-cache recovery.
Every configured object store requires `before-ack` durability; durable
standalone and HA also require a unique, stable `data.clusterID`, shared
S3-compatible, GCS or Azure Blob storage, `secrets.existingSecret`, an existing
`serviceAccountName`, and `data.trustAnchorConfigMap`. The external ConfigMap
records a monotonic trust epoch independently of object storage. Restoring an
old bucket snapshot cannot restore a logged-out session or revoked device:
the database and external epoch must match before reads or writes succeed.
Provision the anchor and release admission guard outside Helm using
[`deploy/security/render_trustguard.py`](../deploy/security/render_trustguard.py).
Public releases include the same helper as `ternal-trustguard.py`, covered by
their checksum and provenance inventory.
The API service account needs only `get` and `update` on that exact anchor.
The chart projects its service-account token when the anchor is configured.
HA's Secret
must contain the normal Ternal keys plus
`TERNAL_DATA_CLUSTER_MEMBERS`. That key is a JSON array for `ternal-0`,
`ternal-1`, and `ternal-2`; each member needs its matching
`quic://<pod>.ternal-data.<namespace>.svc.cluster.local:9090` peer URL and a
different random token of at least 32 bytes. Voter tokens must also differ from
`TERNAL_DATA_ADMIN_TOKEN`. Store the object-store access key, secret key, and
optional session token in the same Secret as `TERNAL_OBJECT_STORE_ACCESS_KEY`,
`TERNAL_OBJECT_STORE_SECRET_KEY`, and `TERNAL_OBJECT_STORE_SESSION_TOKEN`.
Never put member tokens or object-store credentials in Helm values.

Each entry also carries `public_key`, the official derivation of that member's
own token for the configured cluster ID. Prepare the value rather than writing
it by hand: `ternalctl prepare-members <cluster-id>` reads the same array with
its `token` fields on stdin and writes it back with a `public_key` per member,
refusing a key that is already present but does not match its credential. The
recovery operator reads this exact key from the same Secret entry and rejects a
membership without it, and Ternal refuses a mismatched key at startup instead of
replacing it.

The output still contains private member tokens. Set `umask 077` before
redirecting it to a file, keep it out of version control, and install it only in
the runtime Secret.

For GCS on GKE, set `serviceAccountName` to an existing Kubernetes
ServiceAccount bound through Workload Identity. Rhiza then uses Application
Default Credentials. Ternal deliberately does not expose service-account JSON
through Helm values or environment variables.

Storage values are shared by the durable modes and contain only non-secret
routing metadata:

```yaml
serviceAccountName: ternal-data
data:
  mode: ha
  clusterID: ternal-production-a1
  requireObjectStore: true
  trustAnchorConfigMap: ternal-trust-floor
  checkpointInterval: 15m
  objectStore:
    provider: s3
    endpoint: object-store.example:9000
    bucket: ternal
    # Defaults to clusters/<clusterID> when omitted.
    prefix: ""
    region: ""
    insecure: false
    durability: before-ack
  ha:
    peerPort: 9090
secrets:
  existingSecret: ternal-runtime
```

For native GCS, omit `endpoint`, `region`, and `insecure` and use:

```yaml
serviceAccountName: ternal-data
data:
  mode: ha
  clusterID: ternal-production-a1
  trustAnchorConfigMap: ternal-trust-floor
  objectStore:
    provider: gcs
    bucket: ternal-checkpoints
    durability: before-ack
```

For Azure, the public storage block is:

```yaml
data:
  objectStore:
    provider: azure
    bucket: ternal-checkpoints
    azure:
      storageAccount: yourstorageaccount
      # Optional; this is the default effective URL. No trailing slash.
      blobEndpoint: https://yourstorageaccount.blob.core.windows.net
      # Optional public identifiers for the selected authentication form:
      tenantID: ""
      clientID: ""
      userAssignedID: ""
secrets:
  existingSecret: ternal-runtime
```

The Secret keys are `TERNAL_OBJECT_STORE_AZURE_STORAGE_ACCOUNT_KEY`,
`TERNAL_OBJECT_STORE_AZURE_CONNECTION_STRING`, and
`TERNAL_OBJECT_STORE_AZURE_CLIENT_SECRET`; set only the selected authentication
form. The chart cannot inspect the external Secret, so the runtime also rejects
mixed/incomplete forms. Local init projects only these three optional Secret
references and the public data configuration, not OIDC/session/admin credentials.
The same account/effective URL is passed directly to main, init and the legacy
non-Local anchor. The Helm chart never enables `AZURE_EMULATOR`; HTTP loopback
path-style connection strings require explicit `TERNAL_OBJECT_STORE_AZURE_EMULATOR=1`
in isolated local tests only. The chart rejects `operator.enabled=true` for all
providers while its legacy Operator contract is unqualified for the embedded Rhiza SDK;
this does not relax fencing.
Managed/default identity is configuration wiring, not a real-cloud qualification.
In particular, the minimal Local admission envelope does not admit arbitrary
webhook-added environment variables or extra federated-token audiences; Azure
federated workload-identity injection is not qualified by this change.

The regular Service sends API traffic only to ready voters. `/ready` performs a
linearizable read, so an isolated voter remains alive but leaves Service
endpoints when it cannot reach quorum.

Do not implement an HA upgrade by deleting voter pods. Losing
an `emptyDir` loses the local WAL and voter identity; the registered voter then
fails closed with `ErrVoterStateLost`. A surviving quorum requires fencing the
lost voter and replacing it with a fresh learner; lost quorum requires fenced
whole-generation recovery. Follow [Rhiza recovery](rhiza-ha.md)
before replacing pods. `OnDelete` prevents rolling updates; it does not
provide that recovery. A container restart within the same pod retains its
`emptyDir` and is a different operation.

The data mode, cluster ID, voter IDs, object-store location/prefix, schema
version, and Secret name form one immutable data identity. With live cluster
lookup, Helm rejects in-place changes even across workload kinds. Offline
rendering cannot perform that check. The selector also prevents same-kind
in-place changes at the Kubernetes API. Create a new greenfield Helm
release with a new cluster ID and object-store prefix for standalone/HA
conversion or other identity changes; never use `helm upgrade --force` to bypass
this boundary. Voter IDs, peer tokens, and peer URLs are fixed for the lifetime
of an HA cluster.

The chart never creates a PVC. Certified object-store state does not replace
the continuity proof supplied by an HA voter's local WAL and identity. A
single-voter archive restore requires permanent fencing of the old instance;
HA requires the recovery procedure above. `persistence.enabled=true` is retained
only as a fail-closed guard for the retired setting and is rejected during rendering.

The trust anchor must not be restored with the bucket or managed by a Helm
rollback. Its one-time bootstrap permit binds the initial database to the
external epoch. An unresolved write keeps the anchor pending and readiness
fails closed; restart can recover only a durably proven result. Do not clear
pending state or re-enable bootstrap to force an old snapshot online.
Once a fenced write starts, it has a 30-second internal deadline independent
of client disconnects. Local reads wait for that write to finalize; uncertain
commit outcomes still fail closed. Device state lookup failures return 503,
while invalid or revoked device credentials return 401.
The separately installed admission guard allows only explicitly approved API
image digests and the configured anchor binding, preventing rollback to an
older binary that does not enforce this check. Operators controlling these
external guards remain trusted. Local development without object storage
does not require an anchor.

After verifying the public release assets and image signature, render the guard
with the exact effective object-store prefix (including the chart's default
`clusters/<clusterID>` when no prefix was supplied):

```sh
python3 ternal-trustguard.py \
  --namespace ternal --service-account ternal-data \
  --anchor-service-account ternal-anchor \
  --anchor-configmap ternal-trust-floor --cluster-id ternal-production-a1 \
  --provider gcs --bucket YOUR_BUCKET --prefix clusters/ternal-production-a1 \
  --approved-api-image ghcr.io/mrchypark/ternal@sha256:VERIFIED_DIGEST \
  > trustguard.json
kubectl apply --dry-run=server -f trustguard.json
kubectl apply -f trustguard.json
```

The helper prints resources only; it neither creates a bucket nor applies them.
For Azure replace the storage arguments with `--provider azure
--azure-storage-account YOUR_ACCOUNT --azure-blob-endpoint
https://YOUR_ACCOUNT.blob.core.windows.net --bucket YOUR_CONTAINER --prefix
YOUR_PREFIX`. The Blob endpoint may be omitted only for its default URL.
The helper hashes `["azure", account, effectiveBlobURL, container, prefix,
clusterID]`; credentials never enter this tuple. S3/GCS retain their original
five-field identity. Local first applies its mode-separated namespace and then
the existing `ternal-local-v1` domain. The helper and SDK both reject trailing
slashes rather than silently canonicalizing to different identity bytes.
The helper's `--azure-emulator` option is identity generation for an explicitly
declared loopback test endpoint, not a production Helm option or a cloud bypass.
It requires Kubernetes ValidatingAdmissionPolicy v1 support. Create the named
API service account separately and grant its object-store access. The recovery
service account must be distinct; the anchor chart creates it when enabled.
Grant it the same required object-store read access independently (including
Workload Identity configuration for GCS). Review the
generated namespace label and cluster-scoped policy names before applying.
Each initial render generates a fresh bootstrap token: retain the original
manifest, and never reapply its initial anchor over an advanced epoch. For a
release upgrade, render with both the current and candidate verified digests
by repeating `--approved-api-image`. Keep the original source cluster ID,
namespace and service-account names when rendering, even after a recovery
has advanced the live binding. Apply **all rendered resources except the
ConfigMap**, leaving its UID, epoch and evidence untouched. This upgrades the
anchor transition policy and installs the recovery service-account Role and
RoleBinding before the new application attempts format migration. The guard
embeds these values directly in its CEL expressions; it does not depend on a
ConfigMap parameter cache.

Extract the guard and RBAC update with the standard Python JSON library:

```sh
python3 -c 'import json,sys; d=json.load(sys.stdin); d["items"]=[x for x in d["items"] if x["kind"]!="ConfigMap"]; print(json.dumps(d))' \
  < trustguard.json > guard-update.json
kubectl apply --dry-run=server -f guard-update.json
kubectl apply -f guard-update.json
```

Guard resource names embed a readable cluster prefix plus a hash of the full
cluster ID. Manifests rendered before this naming change use the raw ID
suffix and no longer match: delete those guard resources before applying a
re-rendered manifest.

For recovery, provision the anchor TLS and bearer-token Secrets and configure
`anchor.enabled` and its distinct service account as described in
[rhiza-ha.md](rhiza-ha.md). Verify the anchor Deployment and RBAC are present.
Do not delete, recreate or bootstrap-reset the existing ConfigMap: the first
application CAS performs its eight-to-twelve-key migration with all eight
existing values preserved. A pending application write must settle before
recovery activation.

Verify a server dry-run accepts the candidate StatefulSet, then upgrade Helm
with `image.digest` set to that same verified digest. It renders
`repository@digest` and takes precedence over `image.tag`. Once the candidate
is Ready and its running image digest matches, repeat the guard/RBAC update
with just the candidate digest and verify the former image is rejected. Keep
the existing and candidate digests admitted while a rollout is incomplete;
never admit an image that does not enforce the external trust floor.
Removing a disposable installation requires deleting its admission bindings
before its protected anchor ConfigMap.

The current schema is version 1 and is unchanged by this storage-mode work.
Changing the schema version is deliberately not a rolling upgrade: the chart
and binary reject a mismatch, and the immutable data identity blocks mixed
schema generations. A future compatible expand/contract procedure must be
qualified explicitly before this restriction is relaxed.

## Transport and agent

The signed snapshot request uses `POST /agents/authorized-keys`, including
long polls: publishing the snapshot can advance its generation. GET is not
supported. Use the matching agent and API together. Installation still requires
the separate signed `POST /agents/authorized-keys/ack`.

| Variable | Purpose |
| --- | --- |
| `TERNAL_TRANSPORT_BIN` | Override the bundled or adjacent transport helper |
| `TERNAL_DIRECT_ADDRESSES` | Comma-separated direct addresses published during enrollment |
| `TERNAL_AGENT_RELAY_URLS` | Primary relay URLs published by the agent |
| `TERNAL_AGENT_EXTRA_RELAY_URLS` | Additional relay URLs |
| `TERNAL_AGENT_AUTHORIZED_KEYS_PATH` | Authorized-keys file managed atomically by the agent |
| `TERNAL_AGENT_SSH_USER` | SSH account managed on the device |
| `TERNAL_DEVICE_KEY_FILE` | Device signing key path |
| `TERNAL_DEVICE_IDENTITY_FILE` | Persistent transport identity metadata path |
| `TERNAL_MANUFACTURING_TOKEN_FILE` | One-time enrollment token file |

The CLI and agent also use `TERNAL_API_URL`. Secret enrollment material must be
supplied through files rather than command arguments.
