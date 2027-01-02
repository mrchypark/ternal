# Ternal HA + Rhiza

## Supported runtime

Ternal uses Rhiza v0.57.1 and Go 1.27.5. The application opens Rhiza in
process via `managedruntime.OpenAppFromEnvironment`. The chart selects
direct startup for one voter, or `data.mode=ha` for three voters. In HA,
`operator.enabled=true` selects the official managed Deployment and
`operator.enabled=false` selects a direct StatefulSet. Both use `emptyDir`
and shared object storage without a PVC. Require `before-ack` so write
acknowledgements depend on archive persistence.

Losing a Pod loses its WAL and voter identity. A container restart that retains
its data directory is different from a replacement Pod. The direct StatefulSet's
`OnDelete` is not fencing or recovery. Ordinary managed mode can repair one
voter at a time under a surviving quorum. In GuardOnly, after the
[explicit controller opt-in](#opt-in-to-guarded-scaling), the original
installer may scale the source RhizaCluster from 3 to 5 voters or back through its
`/scale` subresource, never the underlying Deployment or ReplicaSet. Enable
reconfiguration and wait for the operator's applied voter set to converge
before another step. Never overlap scaling and recovery. A new Pod alone is not a voter.

Ternal does not provide an in-place upgrade, mixed-version quorum, automatic
archive adoption, or downgrade path. Preserve the existing DataDir, archive,
and identity; use a new greenfield namespace for a new installation.
For [v0.57.1](https://github.com/mrchypark/rhiza/releases/tag/v0.57.1)
Ternal requires a fresh Local directory or new cluster and unused archive prefix.
No rolling upgrade or physical restore of previous-release data is supported.
Ternal qualifies only fresh v0.57.1 state and does not reuse v0.57.0 or earlier
WALs, materializations, checkpoints, archives, or Local backup archives. Mixed
v0.57.0/v0.57.1 peers are unsupported; use the previous release for any
logical export. Rhiza v0.57.1's optional archive compression and inline archive
tails remain disabled for Ternal; older readers cannot open those formats.

Direct Rhiza SQL uses policy 7. Managed SQL uses policy 9 and the
`rhiza-managed-request-append-only/v1` protocol. Never point the managed
profile at the direct cluster's archive or copy its WAL into a new Pod. State
from older policies, an unknown policy marker, or an incomplete history remains
rejected; do not stamp it with new metadata. Export application data through a
verified old runtime, then import it into a fresh cluster if migration is
required.

SQL policy 7 is not a native catalog version. Ternal's ordinary SQL-only SDK
path also opens the LatticeDB backing catalog. Rhiza v0.57.1 uses LatticeDB Go
v0.19.0. Its new native catalogs are rejected by the upstream v0.16.1 runtime.
This does not establish SQL-row corruption or the exact rewrite point
of an existing Ternal DataDir. Qualification must use a fresh DataDir and new
object-store prefix, not implicitly convert user state. Restarting an older
binary against new-SDK-written state is not a supported rollback.

The embedded SDK path supports S3, GCS, and Azure Blob configuration. Local
provider contract tests do not prove production cloud IAM, abrupt power-loss
durability, or a live three-voter recovery.

The external trust-anchor ConfigMap is intentionally outside the replicated
archive. The anchor identity, namespace, bounded `TMPDIR`, and distinct Service
Account are admission boundaries; do not reuse the API or historical Operator
ServiceAccount. Preserve the trust lifecycle evidence during rollback or
recovery. Unknown holder, trust, or archive continuity is a stop condition.

## Managed HA admission prerequisites

The [base trustguard](../deploy/security/render_trustguard.py) still requires
zero init containers on non-Local API workloads. **Do not apply that base
alone to a managed host.** For a fresh, dedicated namespace, the opt-in
[managed overlay](../deploy/security/render-managed-trustguard.sh) accepts
the v0.1.13 Operator's ordered `rhiza-prepare-identity` and
`rhiza-await-bootstrap-plan` pair on `rhiza-managed-host`. It pins their
image, invocation, identity inputs and mounts, including the replacement
writer's extra pin verification argument. It also validates the application
configuration and creator/owner chain. The Local initializer exception is
unrelated. Do not disable admission, omit the anchor, mislabel the workload
as Local, or grant broad ConfigMap permissions.

The official host Role alone does not grant access to the Ternal anchor.
The minimum *additional* namespaced Role rule for the host, bound to
`rhiza-managed-host` in the same isolated namespace, is:

```yaml
apiGroups: [""]
resources: ["configmaps"]
resourceNames: ["ternal-trust-floor"]
verbs: ["get", "update"]
```

This rule alone is **not** a complete deployment procedure. The external
guard must also enforce the named anchor's transition policy, approved
Ternal digest and direct anchor binding. Before rollout, qualify a dedicated
managed admission path pinning both official init containers, their image
digest, order, commands, identity inputs and mounts; reject arbitrary
workloads using the host account. Test the real controller-generated
Deployment, ReplicaSet and Pod as well as invalid variants. Restrict access
to this namespace, the CR and runtime profile: the controller and init
containers participate in the trust boundary. Do not reuse the managed
host account for another application.

### Authority boundary before enabling managed admission

The [official host template](https://github.com/mrchypark/rhiza/blob/v0.57.1/pkg/operator/bootstrap_members_v1alpha2.go)
sets `automountServiceAccountToken: true` for the **Pod**, not only for
`ternal-api`. The two initializers run under that same principal. Adding
the Role above grants both initializers the same anchor write authority as
the application. Kubernetes RBAC cannot distinguish the containers using
that credential. Pinning initializer names or allowing any Pod with a
`RhizaCluster` owner reference is insufficient.

The official [operator role](https://github.com/mrchypark/rhiza/blob/operator/v0.1.13/deploy/helm/rhiza-operator/templates/rbac.yaml)
can both mutate Deployments and create/delete Secrets. Use a dedicated
operator account and namespace. Restrict access to that account, including
impersonation, token issuance, exec and arbitrary workload creation; protect
the namespace labels and admission policies. Verify the controller identities
for each link of the chain. This profile expects separate Kubernetes
`deployment-controller` and `replicaset-controller` service accounts in
`kube-system`; a shared controller identity is not equivalent. If the initializer processes
must not have anchor write authority, use a separately authenticated anchor
service or a host contract with process-specific credentials; an exception
to the existing init-container rule cannot provide that isolation.

The following is a **render-only** configuration example, not authorization
to deploy. Set `image.digest` separately to an approved Ternal digest:

```yaml
serviceAccountName: rhiza-managed-host
operator:
  enabled: true
  guardOnly: true
  automaticRecovery: "A"
  runtimeProfileSecret: ternal-profile
secrets:
  existingSecret: ternal-app
data:
  mode: ha
  clusterID: ternal-ha
  trustAnchorConfigMap: ternal-trust-floor
  ha:
    peerPort: 9090
  objectStore:
    provider: s3
    endpoint: store.example.invalid:9000
    bucket: dedicated-ternal-bucket
    prefix: managed/ternal-ha
    durability: before-ack
```

Use the same `managed/ternal-ha` root in the external guard's storage
binding and in `runtime.json` as `Storage.objstore_prefix`. The managed
chart defaults to `managed/<clusterID>`, unlike the direct chart's
`clusters/<clusterID>`. Rhiza reserves the path component `clusters` and
appends its own UID, generation and assignment below the installation root.
Do not supply a previously derived physical path.

## GuardOnly inputs for isolated testing after admission qualification

This is not a validated production deployment. The example uses release
`ternal` and logical ID `ternal-ha`. Set the writer digest to a real build
of this Ternal revision; use the same repository and digest in Helm and the
private profile. Set `affinity: {}` (via a values file or `--set-json 'affinity={}'`; do not
use `--set affinity={}` because Helm parses `{}` as an empty list `[]`) only in
an isolated single-node lab:
three co-located voters do not exercise physical host loss.

Create an immutable Secret named `ternal-profile` with a single
`runtime.json` key following the [guarded embedded contract](https://github.com/mrchypark/rhiza/blob/v0.57.1/docs/guarded-before-ack-recovery.md).
Use these non-secret fields plus the matching private storage parameters:

```json
{
  "InitImage": "ghcr.io/mrchypark/rhiza-operator@sha256:6337f37d00fa8b36769416214e2bc44890c302173d4f7432276551ba4b130d9c",
  "ProfileSecretName": "ternal-profile", "PeerPort": 9090,
  "ApplicationProtocol": "rhiza-managed-request-append-only/v1",
  "EvidenceFormat": "rhiza-managed-request-append-only/v1",
  "WriterImage": "ghcr.io/mrchypark/ternal@sha256:<application-digest>",
  "Service": "ternal",
  "Policy": {"failureGraceSeconds":60,"cooldownSeconds":600,"maxRecoveriesPerDay":1}
}
```

Add `Storage` with `enable_reconfiguration:true`, a random dedicated
`admin_token` (at least 32 printable non-space bytes, distinct from Ternal
credentials), `objstore_durability:"before-ack"`, the provider, region,
endpoint, bucket, prefix, and isolated credentials. Verify conditional HEAD
support. Do not set removed legacy fields (`EmbeddedRuntime`, `GuardOnly`,
`SQLSecret`), expose the token in values, or inject generation variables.
Connected Helm installations check the Secret;
offline rendering alone cannot verify Secret immutability or contents.

### Generate and install the managed guard first

Use a private workspace (mode 0700, `umask 077`). Prepare the official
Operator/RBAC and profile Secret in the dedicated namespace, but **do not
create the source RhizaCluster yet**. Use the reviewed chart values and
controller identity, not a template supplied by the installing workload.
Prepare these JSON files privately:

- `base.json`: the base renderer's HA List, with `--data-mode ha`,
  `--service-account rhiza-managed-host`, a distinct recovery service
  account, the matching anchor, cluster and storage binding, and the single
  approved application digest. Never reapply a bootstrap anchor after use.
- `cluster.json`: the single offline Helm `RhizaCluster` (not a List)
  rendered from the exact approved install values.
- `profile.json`: the immutable Secret fetched from the installation
  namespace, with the base64-encoded `data["runtime.json"]`. Never print
  it, commit it, or include it in logs or CI artifacts.

```sh
sh deploy/security/render-managed-trustguard.sh \
  base.json cluster.json profile.json "$operator_service_account" "$installer_username" \
  > managed.json
```

Run the renderer from a checkout with the Go toolchain from `go.mod` and
`jq`. Its [helper](../scripts/managed-contract-src/main.go) uses the pinned
Rhiza SDK to decode the private profile and derive the source and recovery
Pod contracts before producing CEL. A substituted SDK or invalid profile stops
rendering. The SDK owns bootstrap arguments and identity injection; Ternal
still enforces image provenance, admission and rollback-resistant authorization.

Use the unqualified same-namespace Operator SA name `rhiza-operator` and
the exact authenticated Kubernetes username creating the source CR. The
launcher includes the [controller overlay](../deploy/security/managed-controller.jq)
automatically. Install and verify the pinned official `rhiza-operator`
Deployment **before** applying these policies: the overlay freezes this
Deployment, constrains its controller-created children, and blocks external
scaling of guarded workloads. Never install just one of the two filters.
Inspect the
generated policies, install the guarded List **instead of** the base and
verify every binding is active, without CEL errors, before installing the
approved CR. Test rejection of lookalike Pods with copied labels and owner
references and of unauthorized profile changes. The managed overlay
protects the already installed profile against replacement and restricts
source and recovery CR creation. Do not use Helm upgrades or uninstall to
replace this protected state. For disposable lab cleanup, first isolate the
namespace and stop its writers; remove only the test-specific protections
before deleting the protected resources. Remove all private input files.

Apply the [additional GuardOnly RBAC](https://github.com/mrchypark/rhiza/blob/operator/v0.1.13/deploy/operator/guarded-recovery-rbac.yaml)
only after review. Bind the actual dedicated namespace and Service, omit
reference SQL credential access and review controller TokenRequest privileges.
For the v0.1.10 BeforeAck test the controller needed namespace-wide
`rhizaclusters/create`, `configmaps/create`, `replicasets/list`, update
on the exact stable Service and `serviceaccounts/token` create only for
`rhiza-managed-host`. The host needed namespace ConfigMap reads, get on
that Service and permission to create SelfSubjectReview and
SelfSubjectAccessReview. Verify the combined grants; these are not all
provided by installing the operator chart alone.
Keep the official controller label `app.kubernetes.io/name=rhiza-operator`.
Enforce ingress policy and protect labels from spoofing. The authenticated
probe shares port 3000 with readiness; protect in-cluster traffic since
the operator transmits a bearer over HTTP. The default guarded policy allows
only this namespace's operator on 3000. For application clients, first qualify
a trusted L7 proxy that refuses `/recovery`, all its descendants and normalized aliases,
then opt in at initial install with `operator.trustedGuardProxy=true` and
label only that same-namespace proxy `ternal.dev/guard-proxy=ternal`. A
NetworkPolicy alone does not filter HTTP paths. Public Gateway and bundled
relay routing are rejected for this profile.

For a planned LiveBlueGreen change, leave the Service's `-handoff`
ConfigMap absent (HTTP 404, not forbidden). The
[Operator](https://github.com/mrchypark/rhiza/blob/operator/v0.1.13/pkg/operator/guard_live.go)
then uses the embedded
[Core middleware](https://github.com/mrchypark/rhiza/blob/v0.57.1/pkg/managedruntime/live_handoff.go)
on the application listener. No standalone gateway or duplicate traffic
controller is required. Middleware installation by itself does not authorize
a target generation, change admission policy or prove activation.
Keep `/recovery/drain`, `/recovery/drain-abort`, `/recovery/handoff` and
their normalized aliases off public routes alongside `/recovery/probe`.
The SDK keeps `/ready` and `/health` local during forwarding. During drain
they return 204, **not** proof of an active writer. Confirm authenticated
quorum, cutover and an actual application operation independently.

Rhiza classifies GET, HEAD and OPTIONS as reads. Key snapshot publication
uses `POST /agents/authorized-keys`; the OIDC browser callback GET only
prepares a form and the same-origin POST exchanges the single-use code.
No POST is on the SDK's read-retry list. Each in-flight write must finish
inside the Operator's 25-second drain call. New writes wait for verified
Green targets (five-minute lease, 256 pending, 1 MiB default body limit).
Budget client and ingress deadlines for queuing plus Green processing.
A timeout is not proof that a write failed; never blindly replay it.
Retain external anchor CAS and PendingWrite checks across both generations.

An existing `GET /events` stream stays on Blue. Its table wakeups are
coalesced, presence is best effort, and neither is a replay cursor.
Guarded streams check a linearizable read before opening and at each
25-second heartbeat (5-second check timeout). A failed check closes an
existing stream or returns 503 on a new one. After EventSource reconnects,
the portal uses the subsequent `ready` event to refresh its authorized view.
This is state resynchronization, not uninterrupted delivery of every event.
See the [first-revision handoff procedure](live-blue-green.md) before
changing a managed workload. Only temporary read unavailability is mapped
to 503 for SDK retry; writes are not replayed. Client deadlines still apply.

After the three original voters are Ready, render the independent Service
from the source CR's live UID, review it and create it **once**:

```sh
kubectl -n "$ns" get rhizacluster ternal -o json |
  sh deploy/vind/render-guard-service.sh "$ns" ternal
```

Use `kubectl create` for the reviewed Service, never Helm reconciliation or
`apply` over a live selector. Verify the operator's
`rhiza.mrchypark.dev/embedded-guard-armed` annotation for automatic A/B
modes before testing quorum loss. Do not manufacture that annotation.
The bootstrap admission rule only permits the initial CR. For **A
(BeforeAck)**, after all three original voters are healthy, bind the policy
once to the original source and the live armed Service. Use the reviewed
managed List from bootstrap and the platform policy owner. Do this before
any scale or fault. Do not combine this rule with handoff. This opt-in
does not cover async mode B.

```sh
set -eu
umask 077
kubectl -n "$ns" get rhizacluster ternal -o json >source.json
kubectl -n "$ns" get service ternal -o json >service.json
jq -e --slurpfile source source.json --slurpfile service service.json \
  -f deploy/security/managed-recovery-opt-in.jq managed.json >dr-patch.json
policy=ternal-managed-cluster-$ns
kubectl patch validatingadmissionpolicy "$policy" --type=json -p "$(jq -c .policy dr-patch.json)"
kubectl patch validatingadmissionpolicybinding "$policy-binding" --type=json -p "$(jq -c .binding dr-patch.json)"
kubectl get validatingadmissionpolicy "$policy" -o json |
  jq -e '.status.observedGeneration==.metadata.generation and (.status.typeChecking.expressionWarnings|length)==0'
```

If either patch or the status check fails, stop and inspect live policy
and binding before proceeding. Until bound, a missing Service parameter
denies creation. The policy pins both UIDs and the armed marker, verifies
the Service's recovery-source and target's parent UID against the original
UID during quorum loss, and denies chaining after cutover. The target's
recovery-source is a separate operator request ID: admission checks its
format and its 40-character prefix against the target name, not its
derivation. The operator remains responsible
for authenticated probes, grace, archive fencing and certified evidence;
admission alone does not prove them. Never roll back the Service selector
or restore the bootstrap policy to retry a sealed source.

Confirm the same Service UID switches to a new cluster UID only after the
old HEAD is sealed, authenticated target probes pass, and the certified cut
is applied. Check acknowledged application records, failed old-writer
mutations and a new write. No concurrent scaling, ordinary Pod replacement, PVC or
automatic recovery chaining. Sustained operator isolation can trigger
recovery even with a healthy writer quorum.

### Opt in to guarded scaling

By default the installer can request a new desired count on the source CR,
but the fixed-scale policy blocks the controller's Deployment scale steps.
Do not change the desired count before opting in. Start from three healthy
genesis voters with reconfiguration enabled, the Service armed and still
selecting this source, no pending repair, recovery or trust-anchor write.
Use the original reviewed `managed.json`, a private working directory and
the exact source Deployment name verified against its owner and genesis UID.
Only the platform policy owner should apply this cluster-scoped patch.

```sh
set -eu
umask 077
policy="ternal-managed-fixed-scale-$ns"
kubectl -n "$ns" get rhizacluster ternal -o json >source.json
kubectl -n "$ns" get deployment "$writer" -o json >writer.json
jq -e --slurpfile source source.json --slurpfile writer writer.json \
  -f deploy/security/managed-scale-opt-in.jq managed.json >scale.patch
jq -e '[.[0], (.[2] | .op="test"), (.[1] | .op="replace")]' scale.patch >restore.patch
kubectl patch validatingadmissionpolicy "$policy" --type=json --patch-file=scale.patch
```

Inspect the active policy and binding for CEL errors before proceeding.
The exception permits only the namespace's official operator account to
update the specified Deployment name and UID via `/scale`, by one replica
within 3–5. It does not authorize user Deployment or ReplicaSet scaling.
The **operator**, not this admission rule, validates the ReplicaStep proof,
expiry, voter membership and sequencing. The installer requests the final
count via `kubectl -n "$ns" scale rhizacluster/ternal --current-replicas=3 --replicas=5`.
Wait for the applied count, distinct voter IDs and readiness to converge and
the step to clear before requesting 5→3 by the same route.

After convergence, restore the original rule before a DR exercise with
`kubectl patch validatingadmissionpolicy "$policy" --type=json --patch-file=restore.patch`.
This removes permission; it does **not** undo membership changes. Never
restore mid-step, force a failed patch, mutate a writer directly or reuse
an exception after cutover. If a step stalls, preserve the CR, step,
Service and admission evidence and reconcile with the operator first.

## Managed HA installation after guard qualification

For a new, isolated namespace, install the [official v0.1.13 Operator
chart](https://github.com/mrchypark/rhiza/tree/operator/v0.1.13/deploy/helm/rhiza-operator)
once, including the v1alpha2 CRDs, namespaced RBAC and controller. Do not
install the historical Ternal controller, or manage the same resources through
both Helm and Kustomize. Use the matching v0.1.13 Operator and init images
pinned to the index digest shown above. The official chart renders
`repository:tag` and has no `image.digest` input; set the quoted `image.tag`
value to
`"v0.1.13@sha256:6337f37d00fa8b36769416214e2bc44890c302173d4f7432276551ba4b130d9c"`
so the rendered image matches this admission overlay. Use
`oci://ghcr.io/mrchypark/charts/rhiza-operator` version `0.1.13` (OCI manifest
`sha256:78bc3eadac3617121e96dfea3ec0eea833226ac80f23f2bfae673cb4a695b616`).
Review the Operator v0.1.13
CRDs separately:
Helm does not upgrade existing CRDs. Do not mutate shared schemas for tests.

Use the matching chart CRD and Role (including `delete` on
`policy/poddisruptionbudgets`). Keep the default writer PDB enabled:
on a fresh NoPVC install it is owned by the generation's Deployment and
allows one unavailable Pod. **Omit `spec.podDisruptionBudget` entirely.**
Although the v0.1.13 CRD accepts this field, Ternal's Core v0.57.1
strict decoder rejects it even with `enabled: true`. An isolated run
with `enabled: false` put the application in a crash loop with
`unknown field "podDisruptionBudget"`. Filtering the field in the
admission renderer would not change what the application reads from
Kubernetes. Initial and recovery admission therefore require its absence;
the Operator default applies. PDB opt-out is not supported.

1. Prepare a private runtime profile Secret in that namespace following the
   [Operator guide](https://github.com/mrchypark/rhiza/blob/v0.57.1/docs/operator-guide-ko.md).
   Its `runtime.json` must use the flattened v0.57.1 schema, the matching protocol
   and evidence format, an isolated archive with before-ack durability, and
   the correct profile Secret name. Keep credentials out of chart values.
2. Configure a fresh Ternal release with `data.mode=ha`, `operator.enabled=true`
   and `operator.runtimeProfileSecret` pointing at that Secret. This is a
   separate binding from `secrets.existingSecret` for the application. Set
   `serviceAccountName=rhiza-managed-host`, bind its access to the named
   Ternal trust ConfigMap, pin `image.digest`, and match `data.ha.peerPort`
   to the profile. Leave `image.pullSecrets` empty and keep `anchor.enabled`
   false. Outside GuardOnly set `operator.automaticRecovery` to `"OFF"`.
   Review the generated `RhizaCluster`
   and verify the profile matches storage, cluster and trust settings.
3. Confirm the controller has initialized the cluster, the three Pods have
   completed identity handoff, and all three report ready. Verify a Ternal
   write and read through the Service. A rendered CR, a ready controller
   or successful profile creation is not evidence of application readiness.

Outside GuardOnly the official [embedded runtime](https://github.com/mrchypark/rhiza/blob/v0.57.1/docs/embedded-operator.md)
owns bootstrap, membership and learner repair. A managed Pod loss with quorum
should be validated by checking the replacement's new identity, completed
catch-up and promotion, then reading prior writes and committing new ones.
Do not manufacture replacement identities or rewrite membership in Ternal.

## Direct HA

For a separate direct-mode deployment with `operator.enabled=false`:

    helm template ternal deploy/helm/ternal \
      --namespace ternal \
      --set image.tag=YOUR_UPDATED_TERNAL_IMAGE_TAG \
      --set data.mode=ha \
      --set-string data.clusterID=ternal-ha \
      --set data.objectStore.provider=gcs \
      --set data.objectStore.bucket=your-bucket \
      --set-string data.trustAnchorConfigMap=ternal-trust \
      --set-string serviceAccountName=ternal-runtime \
      --set-string secrets.existingSecret=ternal-secrets

## What a restore requires

Keep the Rhiza object-store provider, endpoint, bucket/container, prefix,
cluster ID, and trust-anchor binding unchanged across recovery. Preserve
application credentials and encryption keys separately. An empty data volume
is not permission to initialize a different cluster over the same archive.

* Durable standalone: fence the old writer first. Reopen the same archive
  with an empty DataDir and the existing anchor. Rhiza checks the checkpoint
  and replays the archived history. Verify readiness and previously committed
  records before resuming traffic.
* GuardOnly HA: use the qualified independent Service and guarded transition
  above. Do not initialize substitute voters or copy another generation's WAL.
* Other HA: a quorum and an archive protect against different failures. Without
  quorum, stop writes and fence old writers. Preserve the archive, trust
  anchor and cluster metadata for a separately qualified recovery.
  Creating a `RhizaRecovery` object does not
  execute that recovery. Do not delete surviving voters, switch modes or
  scale replicas to force a cold start.

The Ternal provider contract exercises graceful reopen and empty-cache
restore with the embedded SDK, not simultaneous loss of three voters.

## Local and durable standalone boundary

`data.mode=standalone` keeps an embedded one-voter profile. Its optional
durable variant requires an object store, stable cluster identity, an immutable
image digest, and an external trust anchor. `data.mode=local` is a distinct,
single-writer, seeded Local archive path with no peer membership and no
Operator. See [local-single-node.md](local-single-node.md) for its restore and
writer-quiescence contract.

Rhiza Local archive format 2 is retained. Old, partial, unknown, or mixed-mode
archives remain fail-closed; Ternal does not rewrite them.

## Trust Anchor `pendingEpoch` Recovery

Every fenced write reserves `pendingEpoch = epoch + 1` and `pendingID` in the
external trust-anchor ConfigMap before executing the SQL mutation with a
matching `trust_state` tail update. If a transient `before-ack` archive error
or conditional-write conflict leaves `pendingEpoch` set:

1. **Automatic reconciliation**:
   - The proposing voter retries the exact same `RequestID` briefly inside the
     fenced write so Rhiza can re-verify the `before-ack` durability barrier
     without double-applying the mutation.
   - If `pendingEpoch` still remains set, all active voters wake a background
     trust reconciler (`runTrustReconciler`) as soon as any read, write, or
     `/ready` probe observes the unsettled epoch.
   - Once Rhiza reports the request as `committed` (and `trust_state` holds
     `(pendingEpoch, pendingID)`), the reconciler finalizes the ConfigMap via
     compare-and-swap and `/ready` recovers automatically. If Rhiza reports
     `rejected` (and `trust_state` still holds `(epoch, token)`), the
     reconciler clears `pendingEpoch` and `pendingID`.
2. **Diagnostics**:
   - While `/ready` returns `503 {"error":"store unavailable"}`, voter logs emit
     rate-limited `readiness check failed: trust anchor has unresolved pending
     write (epoch=... pending_epoch=...)` and `trust anchor pending
     reconciliation deferred: ...` lines without logging tokens or secrets.
3. **Safe manual operator recovery (only if `request_status=unknown_or_expired`
   persists after object-store health is restored)**:
   - Inspect the trust-anchor ConfigMap (`kubectl get cm <anchor> -o yaml`) to
     confirm `epoch`, `pendingEpoch`, and `pendingID`, and confirm all voters
     report healthy storage and checkpoints.
   - Never delete the ConfigMap or reset `epoch` to `0`.
   - Confirm no fenced writes are in flight, verify the durable `trust_state`
     row `(epoch, token)` on a healthy voter, and only update the ConfigMap
     matching that proven durable state (clearing `pendingEpoch`/`pendingID` if
     `trust_state` remained at `epoch`, or advancing `epoch`/`token` to
     `pendingEpoch`/`pendingID` if `trust_state` committed `pendingEpoch`).
   - Remember that composite anchor ConfigMaps also store `recoveryEvidence`
     (base64 JSON) which must stay consistent with the flat fields; prefer
     letting a healthy voter restart or reconcile against the committed/rejected
     state whenever possible.
