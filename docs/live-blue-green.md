# Review one managed LiveBlueGreen handoff

Only for a fresh, dedicated GuardOnly installation (Core v0.57.2,
Operator v0.1.13, three voters, BeforeAck, automatic recovery A). Enable
`operator.liveBlueGreen` before bootstrap. This procedure changes only the
first Pod-template revision annotation, **not** the writer image, app
configuration or credentials. Use Rhiza's Pod-native handoff, without a
`<service>-handoff` ConfigMap. Restrict all recovery controls to the trusted
operator; deny public access to `/recovery` and aliases.

Use a trusted platform reviewer independent of application authors. Review
the Kubernetes context and CA, operator identity and image, actual admission
policies/bindings, healthy authenticated membership, Deployment/ReplicaSet/Pod
ownership and the external trust anchor before changing the source. Retain
an independently approved, access-controlled, read-only directory with:

* `managed.json`: original reviewed managed TrustGuard List, not an arbitrary
  policy fragment. Use the default `rhiza-operator` service account.
* `source.json`, `service.json`, `profile.json`: unmodified trusted GETs of
  the healthy, armed generation-one CR (metadata.generation 1; Rhiza data
  generation 0), stable Service and immutable source profile Secret.
* `approval.json`: the independently approved context, installer username and
  annotation value, e.g. `{"context":"isolated","installer":"installer","revision":"green-1"}`.
  Preserve the originals; bind later additions to the same approval.

Keep this material and outputs private (umask 077, protected temporary
storage, no shell tracing or logging). The reviewer needs GET on the CRs,
Service, handoff ConfigMap, named Secrets, namespace, admission policies
and their bindings. The renderer
only reads; never pipe its output directly to kubectl. Example:

```sh
sh deploy/security/authorize-managed-live.sh revision "$context" "$approved"
```

1. Review the returned JSON patches for the cluster policy, binding, and CR
   (`policy`, `binding`, `revision`), in that order. For each stage separately
   inspect and server-dry-run before applying; verify observed generation,
   zero type warnings and rejection of an unapproved revision before modifying
   the CR. Keep the writer workload managed by Rhiza.
2. Once the operator creates the immutable successor Secret, independently
   approve its name, UID and resourceVersion as strings `targetName`,
   `targetUID`, `targetRV` in the approval record. Run the same command with
   `target`. It requires the official SDK to verify the committed typed
   template and compare the profiles before emitting a resourceVersion-bound
   policy patch. It does not compute Rhiza request IDs or prove a seal.
3. After target CR creation approve the observed UID as `greenUID`, then run
   `workload`. Review the `pods` and `workloads` patches separately. Permit
   Blue-to-Green TCP 3000 forwarding only between those generations in this
   namespace. Verify the actual Service cutover, storage fence, authenticated
   read/write results and SSE reconnection with a fresh view.

Recheck all identities just before each write. GETs are not atomic and policy
patches cannot lock other objects. On drift or an unexpected transition stop
and reconcile. This planned path temporarily replaces ordinary recovery
admission; it is **not** concurrent automatic DR. Before any reservation or
seal, abandoning a change requires separately reviewing the original recovery
policy and current state. After reservation or seal never force rollback,
unseal or clear the operation. Preserve the evidence and reconcile the same
operation. Do not assume chained recovery or another handoff is supported.
