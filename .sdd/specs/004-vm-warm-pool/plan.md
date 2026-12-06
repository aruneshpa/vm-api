# Implementation plan: 004-vm-warm-pool

This plan is generated from [spec.md](spec.md) and turns it into a build sequence. [tasks.md](tasks.md) breaks each phase into tasks. **The spec wins any disagreement.** If the plan or the tasks contradict it, fix them to match.

## 1. Technical context

| | Core (this repo) | KubeVirt provider (`../vm-api-provider-kubevirt`) |
|---|---|---|
| Modules | `github.com/vm-api/vm-api` (`api/`, root) and `github.com/vm-api/vm-api/controller` | `github.com/vm-api/vm-api-provider-kubevirt`. Its `go.mod` replaces the core modules with a sibling path. For this work the replace points to `../vm-api_features-warm-pool`. |
| Go and dependencies | Go 1.23, apimachinery v0.31, controller-runtime v0.19 | Go 1.26, k8s v0.36, controller-runtime v0.24 (R4.7) |
| Codegen | `make generate`: controller-gen, then **`controller/hack/crdstrip`** (new, FR-1.4) | `make generate` |
| Tests | Unit tests; envtest (`make -C controller test`); smoke (`make test-smoke`) | Unit tests; envtest; e2e on the existing kind cluster `vmapi-kubevirt` (Podman, `KIND_EXPERIMENTAL_PROVIDER=podman`) |
| Lint | `make lint-go-full`, markdown lint, typos | golangci-lint |

## 2. Design-rule gate

These rules come from `api/v1alpha1/*_types.go`. Each PR description answers every row.

| Rule | How it is checked |
|---|---|
| Reject at admission only what is never valid | Template rules (FR-1.3) reject only values that are invalid for every member on every platform: duplicated identity, and power the template does not own. |
| Provider-dependent validity goes to conditions | Suspend support is reported through `SuspendSupported` and `Suspended=False/UnsupportedByProvider`. It is never rejected at admission. |
| Immutability needs a reason | `poolRef` is immutable because a claim is bound to one pool's template. `status.virtualMachineName` is write-once because it is the claim's identity. |
| Additive to `v1alpha1` | The new kinds and constants are additive. The `virtualmachines` CRD changes in descriptions only (SC-4). |
| The core never imports provider types | `internal/stamp` and both controllers use `unstructured` and `PartialObjectMetadata` only. |

## 3. Architecture

```
controller/
  controllers/
    virtualmachine/          (existing core; unchanged except that main.go registers the new controllers)
    warmpool/                pool reconciler       ── uses ──▶ internal/stamp
    claim/                   claim reconciler      ── uses ──▶ internal/stamp, internal/reservation
  internal/
    stamp/                   resolve, allow-list, name, stamp, re-stamp, hash, expectations
    reservation/             in-memory UID reservation set with TTL
    contract/                (existing)
  config/crd/                stub-provider.yaml (+ vm-api.io/provider label), stub-template.yaml (new), unlabelled-template.yaml (new, for US12)
controller/hack/crdstrip/    Go program that strips oldSelf rules under the pool's spec.template (controller module)
api/v1alpha1/
  warmpool_types.go          VirtualMachineWarmPool, VirtualMachineTemplateSpec, TemplateMetadata
  claim_types.go             VirtualMachineClaim
  common_types.go            + reason, label, annotation, and finalizer constants (FR-3.3, FR-L)
```

### 3.1 Key implementation choices

1. **Transition-rule stripping (FR-1.4).** `controller/hack/crdstrip` edits `config/crd/bases/vm-api.io_virtualmachinewarmpools.yaml` as text, tracking the key path by indentation, so the rest of the file is byte-for-byte what controller-gen wrote (a typed round-trip reformatted the whole file). It walks every `spec.versions[].schema.openAPIV3Schema.properties.spec.properties.template` subtree. The walk includes the `template.spec` node itself, which holds the firmware rule. In that subtree it removes the `x-kubernetes-validations` items whose `rule` contains `oldSelf`, and drops the key once it is empty. Then it writes the file back. The program is idempotent, and `make generate-manifests` runs it right after controller-gen. Its tests check the exact list of stripped rules, and, with a typed oracle, that the remaining rule set equals the `VirtualMachine` spec's non-transition rules.

2. **Template resolution and the allow-list.**
   - `stamp.Resolver` maps the template's `{group, kind}` to a resource through the manager's RESTMapper.
   - It derives the CRD name `<plural>.<group>` and reads that CRD's labels and annotations from a **metadata-only informer** on `apiextensions.k8s.io/v1 CustomResourceDefinition`. That informer uses `PartialObjectMetadata`, so it needs no apiextensions scheme or typed client.
   - Template objects and provider-object existence checks are read with `mgr.GetAPIReader()`, uncached. These kinds are not known at startup, the reads are off the hot path (fill only), and caching arbitrary kinds would need dynamic informers.

3. **Expectations (FR-4.2.4).** Each pool's key maps to `{adds, dels int; expiresAt time.Time}` under a mutex. A batch raises the counts before it is issued. The pool's VM event handler lowers them on a matching create or delete event for a member that carries the pool label. Reconcile proceeds only when both counts are zero or the entry has expired. This mirrors `k8s.io/kubernetes/pkg/controller.ControllerExpectations` without importing it.

4. **Reservations (FR-4.4.2).** `reservation.Set` is a map from UID to expiry, with `TryReserve(uid) bool` and `Release(uid)`. There is one set per claim controller, shared by its workers.

5. **The conditional adopt (FR-4.4.3).** This is a merge patch carrying `metadata.resourceVersion`, built with `client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})`:

   ```json
   {"metadata": {"resourceVersion": "<rv>",
                 "labels": {"vm-api.io/warm-pool": null, "vm-api.io/warm-pool-template-hash": null, "vm-api.io/claim": "<claim>"},
                 "ownerReferences": [<claim controller ref>, <kept non-controller refs>...]},
    "spec": {"powerState": "<ps>"}}
   ```

   A merge patch replaces lists wholesale, so `ownerReferences` is exact. A stale `resourceVersion` gives a clean 409. Any other error requeues without trying another candidate (FR-4.4.3).

6. **The Lease (FR-5.3).** The Lease is neither cached nor watched. At bind, the claim controller creates it. On every transition to `Running`, it bumps `renewTime`. At the idle deadline (`RequeueAfter`), it makes one `APIReader` GET. This avoids a second cache, and it never caches unrelated Leases, such as those in `kube-node-lease`.

7. **Watches.**
   - **Pool controller:**
     - `For(VirtualMachineWarmPool)`.
     - `Watches(VirtualMachine)`, mapped through the controller reference and also feeding expectations.
     - `Watches(CRD metadata)`, re-enqueuing pools whose `TemplateResolved` is False.
     - Claims that are Pending wake their pool through the claim controller, not this one.
   - **Claim controller:**
     - `For(VirtualMachineClaim)`.
     - `Owns(VirtualMachine)`.
     - `Watches(VirtualMachine)` where the VM carries `vm-api.io/warm-pool`, mapped to the Pending claims of that pool through a field index on `spec.poolRef.name`.

8. **Power and status ordering (§7.3).** Within one reconcile, the actuating VM patch comes first, then the claim status patch. **Power decisions read only three things:** the claim spec, the VM (spec, observed status, and the `vm-api.io/suspend-fallback` annotation), and the stamped kind's CRD labels. They never read the claim status, so a lost status write can't drop or repeat an actuation. The fallback marker (FR-4.7) and the idle timer (FR-5.3) live on the VM and the Lease for exactly this reason.

8a. **Deletes with preconditions (FR-4.2.6).** All pool-side deletes use `client.Preconditions{UID, ResourceVersion}` taken from the cached object. A 409 response means "skip, then re-list".

8d. **Flags.** `controllers.AddAll` takes `Options{WarmClaimGracePeriod (2s), MaxConcurrentReconciles (10), LeaderElection hint}`. The core's `main.go` exposes `--warm-claim-grace-period` and `--max-concurrent-reconciles`, and the provider maps its own flags onto them.

8b. **Single host (D12).** The core's `controller/main.go` gains `--leader-elect` and `--leader-election-id`. Pool and claim registration sits in a new `controllers.AddAll(mgr, opts)` that also registers the core. The provider calls it where it calls `vmcore.AddToManager` today, behind `SkipCore`, synchronously.

8c. **Suspend capability (D11).** `stamp.Resolver` also returns the stamped kind's `supports-suspend` label value, cached with the other CRD metadata.

9. **Metrics (FR-8).** Histograms are registered on `sigs.k8s.io/controller-runtime/pkg/metrics.Registry`. The time a mode change was observed is kept in memory, keyed by claim UID and generation. After a restart, only in-flight samples are lost.

10. **Compatibility with controller-runtime v0.19 and v0.24 (K7).**
    - Use only the APIs common to both: `builder.Watches(obj, handler)`, `source.Kind(cache, obj, handler, preds...)` with typed generics (v0.19 introduced them), `handler.EnqueueRequestForOwner`, `handler.EnqueueRequestsFromMapFunc`, and `cache.New`.
    - Phase 6 builds the provider against this tree, which catches any break.

### 3.2 envtest harness

- **CRDs.** `controller/config/crd/` gains these files:
  - `stub-template.yaml`: `StubVirtualMachineTemplate`, labelled `vm-api.io/provider-template: "true"`, with an open `spec.template.spec`.
  - The stub provider CRD also gets `vm-api.io/supports-suspend: "true"`. A second pair, `StubNoSuspendMachine` and `StubNoSuspendMachineTemplate`, carries the contract labels but not `supports-suspend`, for US6. No test mutates shared CRDs.
  - `unlabelled-template.yaml`: `RogueTemplate`, for US12.
  - The existing `stub-provider.yaml` gains the `vm-api.io/v1alpha1: v1alpha1` label.
- **No GC in envtest.** Tests assert owner references and finalizer behaviour. Cascading deletion is asserted in smoke or e2e.
- **Restarting managers in one process (T033)** sets `controller.Options{SkipNameValidation: ptr.To(true)}`, which exists in v0.19, through a test-only option on `AddToManager`.
- **`stubprovider` test helper.** A goroutine in the envtest suite that lists `StubVirtualMachine` objects every 20 ms. For each one, it does two things:
  1. It writes `status.powerState` from the linked generic VM's `spec.powerState`, and sets `InfrastructureReady=True` and an address.
  2. Knobs: report `UpToDate=False/PowerStateUnsupported` for `Suspended`; report `UpToDate=False/UnsupportedByProvider` for an unrelated field, which must not trigger the fallback; simulate a lost suspend by reporting `PoweredOff` while `Suspended` is desired; or delay the writes.

  Polling in a *test double* is fine. SC-2 subtracts its period by measuring with the poll at 5 ms.
- **The core's VM reconciler runs in the same manager**, so adoption and A5 mirroring behave as in production.

## 4. Phases

Each phase ends green on its own checks. Phases 1–5 are in this repo. Phase 6 is in the provider repo.

### Phase 0: power-latency baseline (cluster)

**Goal.** Measure today's `spec.powerState` round trip on KubeVirt, `PoweredOn` → `Suspended` → `PoweredOn`, at two memory sizes, before any pool code exists (SC-5).

**How.** `controller/hack/bench/powerbench` is a small client program. For each iteration it patches a VM's `spec.powerState` and timestamps four events:

1. the patch is acknowledged;
2. the provider object's `status.powerState` changes;
3. the generic VM's `status.powerState` changes;
4. the VMI `Paused` condition changes.

It runs on the existing `vmapi-kubevirt` cluster, with the manager built from this branch.

**Exit.** `bench-kubevirt.md` is checked in, with p50 and p99 for each hop.

### Phase 1: API

**Goal.**
- The new types, CEL rules, constants, the strip step, and codegen.
- Samples, with smoke positive and negative cases.

**Exit.**
- `make generate verify build test lint-go-full` and `make test-smoke` pass.
- The `virtualmachines` CRD diff is empty (SC-4).
- The CEL envtest tests (FR-1.3, FR-1.4, FR-2.4, FR-3.1) pass.

### Phase 2: `internal/stamp`

**Goal.** Resolution, the allow-list, naming, stamping, re-stamping, the hash, and expectations, all as a library with envtest coverage. No controller yet.

**Exit.**
- Envtest tests cover the following:
  - each `TemplateResolved` reason;
  - VM-first ordering;
  - a non-controller owner reference that the core upgrades to controller;
  - `AlreadyExists` retries;
  - re-stamping a VM whose provider object is missing;
  - US12.

### Phase 3: Pool controller

**Goal.** FR-4.2 and FR-4.3: fill, scale, both update strategies, warm state, `SuspendSupported`, the member timeout, and status.

**Exit.**
- US1, US9 and US11 (the unclaimed half) pass.
- The pool part of US6 passes.
- Scale-up under a killed and restarted manager never exceeds `replicas`.

### Phase 4: Claim controller and idle timeout

**Goal.** FR-4.4 to FR-4.10 and FR-5.

**Exit.**
- US2–US8, US10 and US11 (the claimed half) pass.
- SC-3 passes: 100 randomized runs.

### Phase 5: Contract, policy, observability, docs

**Goal.**
- FR-6.1–6.5 in `docs/implementing-a-provider.md`, and FR-7 in `config/policy/`.
- FR-8 metrics and events.
- The user guide `docs/warm-pools.md`, listed in the book's `SUMMARY.md`.
- The SC-2 latency suite.

**Exit.**
- SC-2 passes.
- Markdown lint and typos are clean.

### Phase 6: KubeVirt provider and e2e (provider repo, branch `features/warm-pool`)

**Goal.** FR-6.6:
- `KubeVirtMachineTemplate`, with its CRD labels and RBAC.
- The pool and claim controllers registered next to the core.
- A replace directive pointing to this worktree.
- e2e tests for US1–US5 and US7 on `vmapi-kubevirt`.

**Exit.**
- `make build test` and `make e2e` (warm-pool focus) pass on the cluster.
- The Phase 0 benchmark is re-run through claims, and the results are appended to `bench-kubevirt.md`.

## 5. Risks carried from the spec

| Risk | Where it is handled |
|---|---|
| K4: stripping depends on controller-gen output paths | Phase 1. A strip unit test, plus `make verify`. |
| K5: drift from 003 | Phase 2. `internal/stamp` doc comments cite 003's FR numbers. |
| K7: controller-runtime skew | Phase 6. The provider build. |
| The Podman kind cluster may be down or stale | Phase 0 and Phase 6 start with a cluster health check. Recreating the cluster uses the provider's `hack/e2e/up.sh`. |
