# Feature spec: VM warm pools, claims, and suspend/resume

| | |
|---|---|
| Spec ID | `004-vm-warm-pool` |
| Status | **Approved for implementation** (revision 4). Round-2 review: "approve once B1–B3 are fixed"; they are fixed, along with all majors and minors (§13). Round-3 implementation review: F1–F9 and P1 fixed (§13). |
| Date | 2026-12-05 |
| Branch (this repo) | `features/warm-pool`, rebased onto `feature/kubevirt-provider` (`fa60200`), which carries 001's A5 and A6 |
| Companion | [research.md](research.md): every external fact relied on here, cited as `R…` |
| Sibling | `003-virtualmachineset` (branch `features/replicaset`, draft, no code). This spec **implements the stamping machinery and the provider template contract defined there** (its §6.3 and §7) as a shared package. See D3. |
| Prior art | kubernetes-sigs/agent-sandbox (`SandboxWarmPool`, `SandboxClaim`, `operatingMode`), Agent Substrate (`SuspendActor`, `ResumeActor`), Cluster API `MachineSet` |

## 1. Summary

Agent workloads need a machine *now*. They use it in bursts and sit idle in between. This spec adds two resources to `vm-api.io/v1alpha1`:

- **`VirtualMachineWarmPool`**: an administrator creates it once. It keeps `replicas` **unclaimed** VMs, stamped from an inline template, either running or suspended.
- **`VirtualMachineClaim`**: a consumer creates one per use. It takes one VM from the pool and carries the **suspend and resume signal**, `spec.operatingMode: Running | Suspended`.

The signal is explicit and declarative. The two closest prior systems work the same way: neither detects idleness (R1.3, R2.2). An optional idle timeout, driven by a `coordination.k8s.io` Lease that the consumer renews, turns missing heartbeats into the same signal.

Suspend and resume go through the **existing** `VirtualMachine.spec.powerState`. The claim controller is that field's only writer on a claimed VM. Providers need **no new power code**. Their only new work is a provider template kind (FR-6).

```
Admin, once:      <Provider>MachineTemplate ◀─template.spec.infrastructureRef─ VirtualMachineWarmPool (replicas: N)
                                                                                │ pool controller stamps N members
                                                                                ▼
                                                      VirtualMachine ↔ <Provider>Machine (unclaimed, owned by pool)

Consumer, per use: VirtualMachineClaim{poolRef, operatingMode}
                     ──▶ claim controller adopts one member and owns it from then on; the pool refills
                     status.virtualMachineName ──▶ the claimed VirtualMachine
                     operatingMode Running   ──▶ VM spec.powerState: PoweredOn
                     operatingMode Suspended ──▶ VM spec.powerState: Suspended ──▶ provider
```

## 2. Decisions

| ID | Decision | Rationale |
|---|---|---|
| D1 | **The suspend/resume signal is `VirtualMachineClaim.spec.operatingMode` (`Running` or `Suspended`).** The claim controller translates it into `VirtualMachine.spec.powerState` and is that field's **only writer** on a claimed VM. | User decision. The claim is the consumer's stable handle, and a single writer means the consumer and the idle timer can't fight over the field. agent-sandbox has the same shape (R1.1), and its KEP rejected `replicas: 0` and a `suspend` boolean. The cost is one extra watch hop (§7). |
| D2 | **v1 uses the existing `Suspended` power state.** There is no `PowerState` enum change. What each provider's suspend frees is documented, not normalized. A `Paused` tier and an idle ladder are deferred until Phase 0 data exists. | User decision. KubeVirt's `Suspended` is a pause: it frees CPU and keeps memory (R4.4). Elsewhere, suspend frees memory, but resume takes time proportional to RAM. An enum change ripples into every provider. |
| D3 | **Stamping members follows 003's contract exactly** (R5): an inline portable template, `template.spec.infrastructureRef` naming a provider `<Kind>Template`, VM-first creation, controller-generated names, a non-controller owner reference from the provider object to its VM, crash-safe re-stamping, and CRD-label allow-listing. It is implemented once as `controller/internal/stamp`, which the future Set controller reuses. | User decision (provider template CRD). Keeping one stamping contract and one implementation means providers implement one template kind for both the Set and the pool. 003's decisions were settled with the user on 2026-11-29. |
| D4 | **`spec.template` on the pool is inline and mutable.** A change re-hashes the template. Unclaimed members follow `updateStrategy`, and claimed members are never touched. The `oldSelf` transition rules inside `VirtualMachineSpec` are **stripped from the pool CRD's template schema** by a deterministic post-generation step (FR-1.4). | Same as 003 FR-4 and FR-5. A separate `VirtualMachineTemplate` kind is out of scope there, and the pool follows suit. Stripping transition rules is the plan-level answer to 003 FR-5: it avoids duplicating every spec struct without its markers. |
| D5 | **A claimed VM leaves the pool for good.** Its controller owner reference moves from the pool to the claim. The pool counts only unclaimed members and refills. Deleting the claim deletes the VM. A VM is never returned to the pool. | After it is claimed, the VM carries stateful guest state that belongs to one consumer, so it is no longer interchangeable with other members. Returning it would leak that state between consumers. This is also what makes a pool unlike a ReplicaSet (§3). |
| D6 | **Claims cannot customize the VM.** No per-claim cloud-init, keys, disks, sizing or env. Per-instance fields are rejected in the template (FR-1.3). | The members have already booted. agent-sandbox forces a cold start for customized claims (R1.8). v1 has no customization at all, so there is no silent latency cliff. |
| D7 | **When the pool is empty, a claim falls back to a cold start** after a grace period (`--warm-claim-grace-period`, default 2 s). `spec.coldStart: Disallowed` opts out. | Matches agent-sandbox (R1.7). The opt-out is for pools with a capacity cap. |
| D8 | **When the idle timeout fires, the controller writes `claim.spec.operatingMode: Suspended`.** | That keeps `spec` the single statement of the current desired mode. Resume is always "set `Running`". The HPA writing `/scale` is the precedent. Optimistic locking handles races (FR-5.4), and declarative consumers are warned (FR-5.6). |
| D9 | **The controllers live in the core `controller` module** and handle provider objects only as `unstructured`. Each exposes its own `AddToManager` so that a provider binary hosting the core can register them. | Same boundary as the core (R3.2). The KubeVirt provider hosts the core in-process (R4.7). |
| D11 | **Suspend capability is static, declared by a CRD label on the stamped kind, `vm-api.io/supports-suspend: "true"`. A per-instance refusal uses a dedicated contract reason, `PowerStateUnsupported`.** The fallback and `SuspendSupported` act **only** on these two signals, never on `UpToDate=False/UnsupportedByProvider`. | That reason covers any field a provider can't honor, such as tags, addresses or firmware (KubeVirt `intent.go:344-517`). KubeVirt never uses it for power (round-1 review, finding 2). A static label is known before anything is stamped and fits D10. The reason covers platforms where support is decided per instance, for example EC2 without hibernation configured (R3.1). |
| D12 | **Exactly one active host runs the pool and claim controllers, and it must use leader election.** They are registered together with the core, behind the same switch: the provider's `SkipCore` (R4.7). The core's standalone `main.go` gains `--leader-elect`. | Expectations and reservations are in-memory optimizations, so two hosts would double-stamp members. Correctness against races still comes from preconditions (FR-4.2.6, FR-4.4.3). **The cold path is the exception:** "one claim, one VM" also relies on the in-memory recovery record being invalidated on every cold-start name write and every cold-start or adopt failure (FR-4.4.1), so the next bind re-lists uncached. The single host alone is not enough. |
| D10 | **The provider template allow-list comes from CRD labels** (003 FR-32, open question 2, recommended answer). A stamped kind's CRD must carry the **contract-version label** `vm-api.io/v1alpha1`, which the KubeVirt CRD already carries as `vm-api.io/v1alpha1: v1alpha1` (R4.12). That is also 003 C-3's proposal. A template kind's CRD carries the same label, plus `vm-api.io/provider-template: "true"`. | RBAC alone fails open if an admin over-grants permissions. Labels require `get;list;watch` on CRDs, which is acceptable for a cluster controller. |

## 3. Scope

### In scope

- `VirtualMachineWarmPool` and `VirtualMachineClaim`: types, CRDs, CEL rules, printer columns, `/scale`, samples, and smoke-test fixtures.
- `controller/internal/stamp`: template resolution, the allow-list, naming, stamping, crash-safe re-stamping, the template hash, and expectations. It is shared with the future Set.
- The pool controller and the claim controller, including the Lease-driven idle timeout.
- Additions to the provider contract in `docs/implementing-a-provider.md`: the template kind, CRD labels, RBAC, and a power-latency `SHOULD`.
- A stub provider template CRD for envtest.
- Metrics and a benchmark harness.
- A user guide.
- **KubeVirt provider follow-up** in the provider repo, needed for e2e: `KubeVirtMachineTemplate`, CRD labels, RBAC, and controller registration (FR-6.6).

### Out of scope / non-goals

| Item | Why |
|---|---|
| Traffic-triggered resume (a router that resumes on request) | It needs a separate component and builds on FR-4.6. It is the obvious v2 (R2.3). |
| A `Paused` power state and an idle ladder | D2. |
| Memory snapshots stored by VM API | Replaced by platform suspend. |
| Per-claim customization, and returning VMs to the pool | D6, D5. |
| `VirtualMachineSet` itself | Spec 003. This spec only builds the shared package. |
| Adopting orphans and releasing on selector mismatch | The pool has no user selector. Membership is the pool label plus the controller reference, and it is never adopted from outside. Anyone who can create VMs in the namespace can still forge both (K12). |
| Built-in autoscaling | `/scale` lets an HPA or KEDA drive `replicas`. |

### Why this is not a ReplicaSet

A ReplicaSet keeps N **interchangeable** replicas and replaces them freely. A warm pool keeps N **unclaimed** members. A member that is claimed leaves the pool. After that it is stateful and no longer interchangeable, it is owned by its claim, and it is suspended and resumed on its own. The pool never touches it again.

The pool and the Set share only the stamping machinery (D3).

## 4. User scenarios and acceptance

Each scenario becomes an envtest or e2e test (§11).

- **US1, fill.** An admin applies a `KubeVirtMachineTemplate` (or the stub) and a pool with `replicas: 3, warmState: Running`.
  - Three VM/provider pairs named `<pool>-xxxxx` appear.
  - Each VM is labelled `vm-api.io/warm-pool=<pool>`, carries `vm-api.io/warm-pool-template-hash`, and is controller-owned by the pool.
  - Each provider object carries the backlink annotation and has a non-controller owner reference to its VM, which the core upgrades on adoption.
  - `status.readyReplicas` reaches 3.
- **US2, warm claim.** A consumer creates a claim with `operatingMode: Running`.
  - It gets `Bound=True/Warm` and `status.virtualMachineName`, then `Ready=True` with addresses, within SC-2.
  - The VM's controller owner is now the claim, and the VM has lost the pool labels.
  - The pool stamps a replacement.
- **US3, suspend.** The consumer sets `operatingMode: Suspended`.
  - The VM's `spec.powerState` becomes `Suspended`.
  - The claim goes through phase `Suspending` to `Suspended`, with `Suspended=True/Requested`.
- **US4, resume.** The consumer sets `operatingMode: Running`.
  - The claim is `Ready=True` only after the VM reports `status.powerState: PoweredOn` and has addresses.
  - `status.addresses` is refreshed.
- **US5, idle timeout.** The claim has `idle.timeout: 30s`, and the consumer stops renewing the Lease.
  - About 30 s after the last renewal, `spec.operatingMode` becomes `Suspended`, with `Suspended=True/IdleTimeout`.
  - Renewing the Lease alone does not resume the VM. Setting `Running` does, and it restarts the timer.
- **US6, the provider cannot suspend.** The stamped kind's CRD lacks `vm-api.io/supports-suspend`, or the VM reports `UpToDate=False/PowerStateUnsupported` (D11). A pool whose template triggers an unrelated `UnsupportedByProvider`, for example `tags`, is **not** affected.
  - With `suspendFallback: PowerOff`, the VM is powered off, and the claim shows `Suspended=True/FellBackToPowerOff`.
  - With `None`, the VM stays on, and the claim shows `Suspended=False/UnsupportedByProvider`.
  - Neither case loops.
  - A pool with `warmState: Suspended` keeps its members on and sets `SuspendSupported=False`.
- **US7, empty pool.**
  - With `replicas: 0`, or with every member taken, a claim cold-starts after the grace period with `Bound=True/ColdStart`.
  - With `coldStart: Disallowed`, the claim shows `Bound=False/PoolExhausted` and binds once a member becomes ready.
- **US8, concurrent claims.** Ten claims race for five Ready members. Every claim is bound, no VM is bound to two claims, and no claim owns two VMs. Some claims may bind to refills rather than cold-start; the split is not asserted.
- **US13, delete vs. adopt race.** A claim adopts a member between the pool's cache read and its delete. The delete fails its `resourceVersion` precondition, and the claimed VM survives.
- **US14, lost suspend.** An unclaimed `warmState: Suspended` member's platform suspend is lost, so the observed power is `PoweredOff`. The pool powers it on and suspends it again. A claimed VM in the same state reports `Suspended=True/SuspendLost`.
- **US9, template change.** The admin edits `spec.template`, for example the boot image or the provider template name.
  - With `OnReplenish`, stale unclaimed members stay claimable. New members get the new hash.
  - With `Recreate`, stale unclaimed members are deleted and replaced.
  - Claimed VMs are never touched.
  - The edit is accepted even though it changes `bootDisk.source`, which is immutable on a `VirtualMachine`.
- **US10, expiry.** A claim's `lifecycle.shutdownTime` passes.
  - With `Delete`, the claim and its VM are deleted.
  - With `Retain`, the VM is deleted, and the claim stays with phase `Expired`.
- **US11, member loss.**
  - An unclaimed member that disappears is replaced.
  - A claimed VM that disappears leaves its claim with `Ready=False/VirtualMachineLost` and phase `Failed`. The claim is never re-bound.
- **US12, no privilege escalation.** The template ref names a kind whose CRD lacks `vm-api.io/provider-template`, for example a `RoleBinding`, or a `*Template` CRD without the label. The pool stamps nothing and reports `TemplateResolved=False/TemplateKindNotAllowed`.

---

## 5. API

Both types are namespaced, in `vm-api.io/v1alpha1`, in category `vm-api`, with a `status` subresource. All references are same-namespace (R3.6).

### FR-1 The pool template

```go
// VirtualMachineTemplateSpec is the inline portable template shared with
// VirtualMachineSet (spec 003). Its Spec.InfrastructureRef names a provider
// *template* object, not a provider object.
type VirtualMachineTemplateSpec struct {
    // +optional
    Metadata TemplateMetadata `json:"metadata,omitempty"` // labels, annotations only
    // +required
    Spec VirtualMachineSpec `json:"spec"`
}
type TemplateMetadata struct {
    // +kubebuilder:validation:MaxProperties=64
    // +optional
    Labels map[string]string `json:"labels,omitempty"`
    // +kubebuilder:validation:MaxProperties=64
    // +optional
    Annotations map[string]string `json:"annotations,omitempty"`
}
```

- **FR-1.1** Field docs say clearly that `template.spec.infrastructureRef` names the **template** (003 FR-6).
- **FR-1.2** Every non-transition rule of `VirtualMachineSpec` applies to the template (003 FR-12).
- **FR-1.3 Per-instance and pool-owned fields are rejected** by CEL on the template (003 FR-13):
  - `network.hostName` must be empty;
  - every `network.interfaces[].addresses` must be empty;
  - `spec.powerState`, if set, must be `PoweredOn`, because the pool and the claim own power;
  - labels and annotations must not use the reserved prefix `vm-api.io/`.
- **FR-1.4 Transition rules are stripped.** `make generate` runs `hack/crdstrip` after controller-gen. It removes every `x-kubernetes-validations` entry whose rule references `oldSelf` from the subtree rooted at `properties.spec.properties.template` of the pool CRD, **including the `template.spec` node itself**, which carries the firmware rule (`virtualmachine_types.go:577`). It touches nothing outside that subtree. `make verify` covers it.
  - An envtest test proves that editing the template's `bootDisk.source` and `infrastructureRef` is accepted.
  - A second test proves that a `VirtualMachine` still rejects the same edits.

### FR-2 `VirtualMachineWarmPool` (short name `vmwp`; `vmpool` is KubeVirt's VirtualMachinePool)

```go
type VirtualMachineWarmPoolSpec struct {
    // +kubebuilder:validation:Minimum=0
    // +kubebuilder:default=1
    Replicas *int32 `json:"replicas,omitempty"`  // unclaimed members to keep
    // +required
    Template VirtualMachineTemplateSpec `json:"template"`
    // +kubebuilder:validation:Enum=Running;Suspended
    // +kubebuilder:default=Running
    WarmState WarmState `json:"warmState,omitempty"`
    // +kubebuilder:validation:Enum=OnReplenish;Recreate
    // +kubebuilder:default=OnReplenish
    UpdateStrategy PoolUpdateStrategy `json:"updateStrategy,omitempty"`
    // +kubebuilder:validation:Enum=Allowed;Disallowed
    // +kubebuilder:default=Allowed
    ColdStart ColdStartPolicy `json:"coldStart,omitempty"`
    // +kubebuilder:default="30m"
    // A member that is not Ready within this time is replaced. Size it above the
    // slowest image import (CDI clones can take many minutes).
    MemberReadyTimeout *metav1.Duration `json:"memberReadyTimeout,omitempty"`
    // +optional; CEL: at least 10m
    MaxMemberAge *metav1.Duration `json:"maxMemberAge,omitempty"`
}
type VirtualMachineWarmPoolStatus struct {
    Replicas, ReadyReplicas, SuspendedReplicas, UpToDateReplicas int32
    Selector string               // for /scale
    TemplateHash string
    ObservedGeneration int64
    Conditions []metav1.Condition // Ready, TemplateResolved, SuspendSupported, ReplicaFailure
}
```

- **FR-2.1** A `/scale` subresource: `.spec.replicas`, `.status.replicas`, `.status.selector`. The selector matches VMs, not Pods, so an HPA can drive it only with object or external metrics. The user guide says so.
- **FR-2.2** Printer columns: Desired, Ready, Suspended, Up-To-Date, WarmState, Age.
- **FR-2.3** `warmState`:
  - `Running`: members are kept `PoweredOn`. This gives the lowest claim latency.
  - `Suspended`: members are stamped `PoweredOn`, and once Ready they are set to `Suspended`.

  The doc comment states that on KubeVirt, `Suspended` keeps memory resident (R4.4).
- **FR-2.4** The pool name is at most 57 characters, enforced by CEL on `metadata.name`, so every `<pool>-<5>` name fits in 63 (003 FR-11).
- **FR-2.5** The template hash is a stable hash of the canonical JSON of `spec.template`, truncated to 10 base32 characters (003 FR-27). It is stored in the label `vm-api.io/warm-pool-template-hash` and in `status.templateHash`. The hash covers the stored, defaulted template. A CRD upgrade that adds a new default therefore changes the hash. Under `OnReplenish` (the default) that is harmless. Under `Recreate` it replaces the unclaimed members once. This is documented in the user guide.

### FR-3 `VirtualMachineClaim` (short name `vmclaim`)

```go
type VirtualMachineClaimSpec struct {
    // +required
    // +kubebuilder:validation:XValidation:rule="self == oldSelf",message="poolRef is immutable"
    PoolRef LocalObjectReference `json:"poolRef"`
    // +kubebuilder:validation:Enum=Running;Suspended
    // +kubebuilder:default=Running
    OperatingMode OperatingMode `json:"operatingMode,omitempty"`
    // +optional
    Idle *IdlePolicy `json:"idle,omitempty"`          // Timeout metav1.Duration, maxLength 32, CEL duration(self.timeout) >= duration('10s')
    // +kubebuilder:validation:Enum=PowerOff;None
    // +kubebuilder:default=PowerOff
    SuspendFallback SuspendFallback `json:"suspendFallback,omitempty"`
    // +optional
    Lifecycle *ClaimLifecycle `json:"lifecycle,omitempty"` // ShutdownTime *metav1.Time; ShutdownPolicy Delete|Retain (default Delete)
}
type VirtualMachineClaimStatus struct {
    VirtualMachineName string             // set once, at bind
    Phase ClaimPhase                      // Pending|Running|Suspending|Suspended|Resuming|Expired|Failed|Releasing
    Addresses []VirtualMachineAddress     // mirrored from the VM, refreshed on every resume
    LeaseName string
    LastSuspendTime, LastResumeTime *metav1.Time
    ObservedGeneration int64
    Conditions []metav1.Condition         // Bound, Ready, Suspended
}
```

- **FR-3.1** `status.virtualMachineName` is write-once. The rule sits on the **root** type. A transition rule is skipped when its own node is absent, so a rule on the field is bypassed by removing the field, and a rule on `status` by removing `status` (`{"status":null}`). The rule: `!has(oldSelf.status) || !has(oldSelf.status.virtualMachineName) || (has(self.status) && has(self.status.virtualMachineName) && self.status.virtualMachineName == oldSelf.status.virtualMachineName)`, message "status.virtualMachineName is set once, at bind".
- **FR-3.1a** A claim name is at most 63 characters (CEL on `metadata.name`), because it is used as the `vm-api.io/claim` label value (FR-L).
- **FR-3.2** Printer columns: Pool, Mode, Phase, VM, Ready, Age.
- **FR-3.3** Condition reasons, defined as constants in `common_types.go`:

| Condition | Reasons |
|---|---|
| `Bound` | `Warm`, `ColdStart`, `PoolExhausted`, `PoolNotFound` |
| `Ready` | `Running`, `Resuming`, `Suspended`, `VirtualMachineLost`, `Expired`, `Releasing` |
| `Suspended` | `Requested`, `IdleTimeout`, `FellBackToPowerOff`, `UnsupportedByProvider`, `NotSuspended` |

- **FR-3.4** The phase is derived from the conditions and the mode, using a table in its doc comment. It is never an independent source of truth.

### FR-L Labels, annotations, finalizers

All keys live under `vm-api.io/`. They resolve 003's open question 1 for the keys this spec needs. 003 uses the same scheme for its Set keys.

| Key | On | Meaning |
|---|---|---|
| `vm-api.io/warm-pool` (label) | unclaimed member VM | the pool that owns it |
| `vm-api.io/warm-pool-template-hash` (label) | unclaimed member VM | FR-2.5 |
| `vm-api.io/claim` (label) | claimed VM, the claim's Lease | the claim that owns it |
| `vm-api.io/stamped-from` (annotation) | stamped VM | `<group>/<kind>/<name>` of the provider template. Used for crash-safe re-stamping (FR-4.1). |
| `vm-api.io/cloned-from-group-kind`, `vm-api.io/cloned-from-name` (annotations) | stamped provider object | the template it was cloned from |
| `vm-api.io/cold-start-name` (annotation) | claim | the write-ahead name for a cold start (FR-4.4.5) |
| `vm-api.io/provider-template: "true"` (CRD label) | provider template CRD | marks the CRD as a template kind for the allow-list (D10) |
| `vm-api.io/v1alpha1` (CRD label, any value) | stamped kind CRD and template CRD | contract version and allow-list (D10) |
| `vm-api.io/stamped-kind` (CRD annotation) | provider template CRD | optional override of the stamped kind (003 C-2) |
| `vm-api.io/claim-protection` (finalizer) | claim | FR-4.10 |
| `vm-api.io/infrastructure-created` (annotation) | stamped VM | the adoption nudge (FR-4.1.5) |
| `vm-api.io/suspend-fallback` (annotation) | claimed VM | `PowerOff` or `None`. A durable record of a fallback taken (FR-4.7). It is written in the same patch as the actuation. |
| `vm-api.io/supports-suspend: "true"` (CRD label) | stamped kind CRD | suspend capability (D11) |
| `vm-api.io/suspended-by` (annotation) | claim | the claim generation in which the idle timeout set `Suspended` (FR-5.4). For reporting only; power decisions never read it. |

## 6. Behavior

### FR-4 Controllers

**FR-4.1 Stamping (`internal/stamp`, implementing 003 §6.3).**

`Stamp(ctx, owner, template, opts) (vmName, error)` stamps one member. `opts` carries the VM labels, optional provider-object labels (003 FR-17 copies its set label there, and the pool passes none), the power state, and an optional **fixed name** (FR-4.4.5).

1. **Resolve** the provider template.
   - The template ref's kind must resolve through the RESTMapper.
   - Its CRD must carry `vm-api.io/provider-template: "true"`.
   - The stamped kind is the template kind minus the `Template` suffix, unless the CRD annotation `vm-api.io/stamped-kind` overrides it. The stamped kind's CRD must carry the label key `vm-api.io/v1alpha1`.
   - The template object's shape must be `spec.template.spec` (an object).
   - On failure, `TemplateResolved=False` with reason `TemplateNotFound`, `TemplateKindNotAllowed` or `TemplateInvalid`. Nothing is created.
   - CRD labels are read from a metadata-only CRD informer.
2. **Name** the member `N = <pool>-<5 random [a-z0-9]>`, generated by the controller, so the backlink is known before either object exists (003 FR-15).
   - `AlreadyExists` on the VM: retry with a new suffix, and never adopt. **The one exception is a fixed name:** an existing VM controlled by `owner`'s UID counts as success. Stamping then resumes at step 4.
   - `AlreadyExists` on the provider object: if the existing object's backlink annotation names `N` and it is owned by VM `N`'s UID, that counts as success (a partial earlier stamp). Otherwise delete VM `N` with preconditions and retry under a new name. With a fixed name, rotate the name (FR-4.4.5).
3. **Create the VM first** (003 FR-16):
   - labels: the template labels plus the caller's labels;
   - annotations: the template annotations plus `vm-api.io/stamped-from`;
   - a controller owner reference to the caller (the pool, or the claim for a cold start);
   - `spec` is the template's spec, except that `infrastructureRef` becomes `{group, stamped kind, N}` and `powerState` is the caller's value.
4. **Create the provider object** (003 FR-17 and FR-18):
   - name `N` and the stamped kind;
   - `spec` is the template's `spec.template.spec`;
   - labels are the template's `spec.template.metadata.labels`, plus `opts` provider labels;
   - annotations are the template's annotations, plus the **annotation** `vm-api.io/virtual-machine: N` and the cloned-from annotations;
   - a **non-controller** owner reference to VM `N` (by UID).
5. **Nudge.** Patch the VM's annotation `vm-api.io/infrastructure-created` with a timestamp. The core watches `VirtualMachine` with no predicate (R3.3), so this triggers adoption immediately instead of after the 10 s poll.
6. **Re-stamp on crash.** `EnsureProviderObjects(owner)` checks only candidate VMs: owned, not deleting, carrying `stamped-from`, and with `InfrastructureReady` reason `NotAdopted`. That filter only selects candidates. The core writes `NotAdopted` for three causes (`virtualmachine_controller.go:284,290,295`), and the reason can be stale. For each candidate, the controller makes an **uncached GET** of the provider object.
   - **The object exists:** do nothing. The core is mid-adoption, or reports a link problem the user must see.
   - **The object is NotFound and the VM was never adopted** (`status.providerID` empty): re-stamp the provider object from `stamped-from` if that template still resolves. Otherwise delete the VM with UID and `resourceVersion` preconditions (003 FR-19).
   - **The object is NotFound and the VM had been adopted** (`providerID` set; the backend was removed out of band): never re-stamp, because a new backend would silently replace the guest state. An unclaimed member is deleted with preconditions and replaced. A claimed VM leaves its claim at `Ready=False/VirtualMachineLost` (FR-4.9).
7. **Never patch** an existing provider object's spec (003 FR-20).

**FR-4.2 Pool reconcile.**

1. Compute the template hash. Resolve the template (FR-4.1.1). On failure, set the condition and stop creating. Existing members are kept, and their power is left as it is: no resume, and `SuspendSupported` is not changed. A changed `supports-suspend` label, or a deleted CRD, re-enqueues every pool.
2. Run `EnsureProviderObjects`.
3. List the members from the cache: VMs labelled `vm-api.io/warm-pool=<pool>`, controller-owned by this pool, and not deleting.
4. **Expectations** (003 FR-23). The pool keeps per-pool in-memory sets of the **names** it has created and deleted but not yet observed, with a 5 min TTL. A name is cleared by its watch event, or when the cache shows it adopted by a claim, so an adoption that wins the race with the ADD event does not stall the pool. While any are outstanding, the reconcile counts them in, and no new batch is issued.
5. **Scale up** by `replicas − len(members)` in slow-start batches of 1, 2, 4, and so on (003 FR-24). Members are stamped `PoweredOn`.
6. **Scale down** by deleting the surplus, in this order: not Ready, then stale hash, then newest. Only VMs are deleted. The provider object goes with them through the core's finalizer.
   - **Every pool-side write to a member** sends a precondition. Deletes (scale-down, `Recreate`, member timeout, `EnsureProviderObjects`) send `Preconditions{UID, ResourceVersion}` from the cached object. Power patches send an **optimistic-lock merge patch** (`MergeFromWithOptimisticLock`, as the core already does at `virtualmachine_controller.go:350`). On a 409, the pool skips the VM and re-lists. As a result, the pool can never delete or re-power a VM that a claim adopted after the pool's cache read (US13).
   - A claim's adopt patch bumps `resourceVersion`. An adopt that lands between the pool's cache read and its DELETE therefore makes the delete fail with 409. The pool skips that VM and re-lists. A UID precondition alone does not catch this race. agent-sandbox closes the same race the same way (R1.11).
7. **`Recreate` strategy:** delete stale-hash members, through the same batches.
7a. **Member age (`maxMemberAge`, optional).** An unclaimed member older than `maxMemberAge`, counted from its creation, is replaced **make-before-break**:
   - The pool stamps a fresh member for each aged one first: aged members do not count toward `replicas`.
   - An aged member stays claimable until a fresh member is Ready for claim to take its place. Only then is it deleted, oldest first, with preconditions, and the event `MemberAged` emitted. Warm capacity never drops below `replicas` because of aging.
   - Claims rank an aged member like a stale one (FR-4.4.2).
   - Claimed machines are never touched.
   - Why: the template hash cannot see staleness behind a reference, such as a boot image source that now resolves to a newer, patched image. Without an age bound, a quiet pool keeps handing out members booted from the old image indefinitely.
   - The pool requeues itself for the earliest age-out. Members stamped together age out together, so a full replacement briefly doubles the pool; the slow-start batches pace the creates.
   - Unset means members never age out. The 10 m minimum keeps a too-short age from replacing members before they could ever be claimed.
8. **`warmState: Suspended`.** Suspend runs only when the stamped kind's CRD carries `vm-api.io/supports-suspend: "true"` (D11). Otherwise members stay `PoweredOn`, and `SuspendSupported=False/NotDeclared`. When the label is present:
   - For each member that is Ready, current, and observed `PoweredOn`, patch `spec.powerState: Suspended`.
   - **Re-warm members that lost their suspend.** A member whose desired state is `Suspended` but whose observed power is `PoweredOff` lost it, for example because its VMI died and KubeVirt then reports off (R4.9). The pool sets it `PoweredOn`, and the bullet above suspends it again once it is Ready.
   - If a member reports `UpToDate=False` with reason `PowerStateUnsupported`, set it to `PoweredOn`, set `SuspendSupported=False/PowerStateUnsupported`, and stop suspending this pool's members until the template hash changes.
9. Write status:
   - `replicas` is the number of members;
   - `readyReplicas` counts the members that are *Ready for claim* (FR-4.3);
   - `suspendedReplicas` counts the members whose observed power is exactly `Suspended`;
   - `upToDateReplicas` counts the members with the current hash;
   - `Ready=True` when `readyReplicas == replicas`.

**FR-4.3 Ready for claim.** A member is Ready for claim when all of these hold:

- it has no `deletionTimestamp`, and neither does its pool. The core's finalizer keeps a deleted member visible while it tears down, and adopting it would leave the claim `VirtualMachineLost` for good (003 FR-31);
- it has `Ready=True`;
- it has the current hash, or the strategy is `OnReplenish`;
- its observed power fits `warmState`:
  - `Running`: observed `PoweredOn`;
  - `Suspended`: observed `Suspended`, or observed `PoweredOn`, which covers a member not yet suspended (it is the fastest to claim) and one in a pool with `SuspendSupported=False`. A member that is `PoweredOff`, or that has an empty power state (still provisioning), is *not* ready for claim (R4.9).

A member that has *never* been Ready within `spec.memberReadyTimeout` (default 30 m) of its creation is deleted with preconditions and replaced, and the event `MemberProvisioningTimeout` is emitted. A member that **was** Ready and then lost readiness gets the same timeout, measured from the `Ready` condition's `lastTransitionTime`.

**FR-4.4 Claim bind.**

0. **Skip deleting pools.** If the pool has a `deletionTimestamp` or is missing, an *unbound* claim goes to `Bound=False/PoolNotFound`. A bound claim is unaffected.
   - **A set cold-start name comes first.** If the claim carries `vm-api.io/cold-start-name` and controls the VM of that name, bind it now, before this gate, even if the pool has since gone or turned `Disallowed`. Otherwise, once the pool is found, stamp under that name, even under `Disallowed` (step 5), and never adopt a warm member. A half-done cold stamp therefore never strands the claim or gives it a second VM.
1. **Recover.** If `status.virtualMachineName` is already set, skip to FR-4.5. Otherwise list VMs labelled `vm-api.io/claim=<claim>` **through the uncached `APIReader`**, **once per claim UID per process**, and again whenever the record below is invalidated. After that, trust an in-memory record of this process's own adopts and stamps, keyed by claim UID. D12's single host keeps that record complete, provided it is **invalidated** when a cold-start name is written and on any cold-start or adopt failure. The next bind then re-lists uncached. This bounds the uncached LISTs to one per claim plus one per failure, not one per member event. Then:
   - If one of them is controlled by this claim's UID, finish binding from it. This covers a crash, or a lost status write, between the adopt patch and the status write.
   - Otherwise continue to step 2.

   The read is uncached because the cache may not yet show an adoption this controller just made, and acting on a stale cache could bind a second member. Each such read costs one API call.
2. **Pick** a candidate among the pool's Ready-for-claim members in the cache, using a field index on `vm-api.io/warm-pool`.
   - Rank current-hash members before stale ones (an aged member, FR-4.2.7a, counts as stale), then `PoweredOn` members before suspended ones. A current template outranks speed: under `OnReplenish` a template change is usually an image or security update, and a stale running member must not win over a current suspended one to save a resume.
   - A **reservation set** keyed by VM UID is shared by the claim workers. A worker picks at random among the unreserved members of the best rank and reserves its pick. The reservation is released when the patch returns, or after 30 s.
   - Reservations only reduce conflicts. Correctness comes from step 3.
3. **Adopt** with one **optimistic-lock merge patch** on the VM, carrying `metadata.resourceVersion`. The patch:
   - sets the two pool labels to `null`;
   - adds `vm-api.io/claim`;
   - replaces `ownerReferences` wholesale with the claim's controller reference, keeping any non-controller references;
   - sets `spec.powerState` from FR-4.5.

   On a **409 Conflict**, take the next candidate. On **any other error**, such as a timeout or a 5xx, do **not** move to another candidate. The adopt may have been applied, so requeue, and step 1's uncached recovery runs again. Moving on could bind one claim to two VMs.

   If every candidate conflicted or was reserved, requeue after about 100 ms. Do **not** fall through to the cold path in the same pass: a member is available, and the claim's cache is only behind.
4. Set `status.virtualMachineName` and `Bound=True/Warm`, and create the Lease (FR-5.1).
5. **Cold path.** If no candidate appears within the grace period and the pool has `coldStart: Allowed`, `Stamp` the member. The grace period is skipped when the pool has no members at all, and none are in flight.
   - owner: the claim;
   - label: `vm-api.io/claim`;
   - template: the pool's current template;
   - **power: always `PoweredOn`**. If the mode is `Suspended`, the claim suspends the VM once it is Ready, as `warmState` does. KubeVirt never boots a VM stamped `Suspended` (R4.9);
   - **a write-ahead name.** First, generate `<pool>-<5 random lowercase [a-z0-9]>` and write it to the claim annotation `vm-api.io/cold-start-name` with an optimistic-lock patch. Then stamp under that fixed name. A retry after a crash or a lost status write reuses the annotation and finds its own VM (FR-4.1.2), so a second VM is never created. If the name collides with a VM the claim does not own, rewrite the annotation with a new name. Writing the name, and any cold-start failure, invalidates the recovery record (step 1).

   Then `Bound=True/ColdStart`. The claim also runs `EnsureProviderObjects` for its own VM.
   - With `Disallowed`, set `Bound=False/PoolExhausted`. Pool member events requeue the claim.
   - The pool does not count a cold-started VM, because the pool doesn't own it.

**FR-4.5 Power translation.**

| `operatingMode` | Desired VM `spec.powerState` |
|---|---|
| `Running` | `PoweredOn` |
| `Suspended` | `Suspended`. If the VM's `vm-api.io/suspend-fallback` annotation says `PowerOff`, it is `PoweredOff` instead; if it says `None`, `PoweredOn` (FR-4.7). |

The claim controller patches `spec.powerState` only when it differs, with a merge patch of that field alone. It is the only writer (D1). A divergent value, for example a manual edit, is restored, and the event `PowerStateOverridden` is emitted.

- **`Suspended` is never written over a desired `PoweredOff`.** VM Operator rejects that transition ([vsphere-fit.md](vsphere-fit.md) P1), and KubeVirt would not start a VM only to pause it (R4.9). The controller first writes `PoweredOn`. It writes `Suspended` once the VM is observed `PoweredOn` and `Ready`, or is already observed `Suspended`. This covers the restore of a manual `PoweredOff` edit, and leaving the `PowerOff` fallback.

**FR-4.6 Claim status.** The claim watches its VM, which it owns.

- `Ready=True/Running` requires all of these:
  - the mode is `Running`;
  - the VM's observed `status.powerState` is `PoweredOn`;
  - the VM has `Ready=True`;
  - the VM has at least one address.

  The claim does not wait for `Suspended` to read back (R3.1). VM `Ready=True` alone also means "converged to Suspended" (R4.2), so it is not enough on its own.
- `Suspended=True` requires the mode to be `Suspended` and one of the following:
  - the observed power is exactly `Suspended`. The reason is `Requested` or `IdleTimeout`;
  - the observed power is `PoweredOff` and the VM carries `vm-api.io/suspend-fallback: PowerOff`. The reason is `FellBackToPowerOff`.
- An empty observed power state, for example while provisioning, is never treated as suspended.
- **`SuspendLost`.** It applies when the mode is `Suspended`, the claim had already reported `Suspended=True/Requested` or `IdleTimeout`, and the VM is now observed `PoweredOff` with no fallback annotation. The suspend was lost (R4.9), and the guest's memory with it. The claim reports `Suspended=True/SuspendLost` and emits a `SuspendLost` event, and the next resume is a cold boot. This reads the claim's status for *reporting* only. Power decisions never do (plan §3.1.8).
- While the mode and the observed power differ, the claim's `Ready` and `Suspended` condition messages carry the VM's `UpToDate` message. Provider backoff therefore stays visible, for example KubeVirt's 30 s–15 min power-operation gate (R4.10).
- `Suspending` and `Resuming` are the phases in between.
- `LastSuspendTime` and `LastResumeTime` are stamped when the condition flips.

**FR-4.7 Suspend fallback (US6).** The fallback triggers when `Suspended` is desired and either of these holds:

- the stamped kind's CRD lacks `vm-api.io/supports-suspend: "true"`. This is decided before actuating, so no suspend is attempted;
- the VM shows `UpToDate=False` with reason **`PowerStateUnsupported`** (D11). `UnsupportedByProvider` alone never triggers it.

The actions:

- `PowerOff`: patch `spec.powerState: PoweredOff` **and** the annotation `vm-api.io/suspend-fallback: PowerOff`, in the same patch. Then `Suspended=True/FellBackToPowerOff`.
- `None`: patch `PoweredOn` and `vm-api.io/suspend-fallback: None`. Then `Suspended=False/UnsupportedByProvider`.

The annotation is the durable record, so a lost status write can't cause oscillation, and power decisions never read the claim status. The next `Running` patch removes the annotation.

A fallback writes only `PoweredOff` or `PoweredOn`, never `Suspended` (FR-4.5).

**FR-4.8 Lifecycle.** The controller requeues at `shutdownTime`.

- `Delete`: delete the claim.
- `Retain`: delete the VM, and keep the claim with phase `Expired`. `Expired` takes precedence over `VirtualMachineLost`. Once a claim has expired, its `operatingMode` and idle timer are ignored.

**FR-4.9 Member loss.** If a bound claim's VM is not found, the claim goes to `Ready=False/VirtualMachineLost` and phase `Failed`. It is never re-bound.

**FR-4.10 Deletion.**

- **A claim** has the finalizer `vm-api.io/claim-protection`. On deletion, the controller first reports phase `Releasing` with `Ready=False/Releasing` and clears `status.addresses`, so a consumer that issued credentials for the claim (for example an identity broker, spec 005) can revoke them before the machine is gone, whoever deleted the claim. Then the controller finds its VMs by the label `vm-api.io/claim` through the uncached reader, so it also catches a VM adopted mid-bind. It also follows `status.virtualMachineName` and the cold-start name, with uncached GETs, and keeps a VM only if this claim is its controller owner. A VM whose label was removed is still found. It deletes them, and removes the finalizer only after they are gone. The claim never disappears before its backend.
  - The finalizer is added by a metadata patch **in the same reconcile** that binds, before any machine is adopted or stamped. It cannot ride in the status write, because the status subresource ignores metadata. The core's pattern of adding the finalizer and then returning would add a hop to bind, so it is not used.
- **A pool** relies on garbage collection, like 003 FR-30. Its unclaimed members go, and claimed VMs are not owned by it (D5).
  - While the pool is deleting, nothing is stamped, and claims of it get `Bound=False/PoolNotFound` (US7).

### FR-5 Idle timeout

- **FR-5.1** At bind, the claim controller creates a `coordination.k8s.io/v1` Lease:
  - named `<claim>-activity`;
  - labelled `vm-api.io/claim: <claim>`;
  - **controlled by the claim's UID**;
  - with `renewTime` set to the bind time.

  It always exists, so consumers have one renewal call even when `idle` is unset. `status.leaseName` records it.
  - **Identity is the UID, not the name.** A Lease of that name not controlled by this claim's UID is left by a deleted claim of the same name (GC lag) or is foreign. The controller deletes it with a UID precondition, re-creates it, and emits `LeaseReplaced`.
  - `renewTime` is reset on a **first** bind. It is not reset on a recovered bind (FR-4.4.1), which keeps the consumer's last renewal.
  - The Lease's existence is re-checked at every idle deadline and on every resume, whatever `status.leaseName` says. A missing Lease is re-created.
  - The controller therefore needs `delete` on Leases (FR-6.5).
- **FR-5.2** The consumer renews `spec.renewTime`. Renewals never touch the claim.
  - **RBAC:** the consumer needs `update` on that one Lease. The user guide shows a Role with `resourceNames: [<claim>-activity]`. A namespace-wide grant on Leases is discouraged, because it would let a consumer forge other claims' heartbeats and touch leader-election Leases. The controller does not provision RBAC in v1.
  - **Clocks:** `renewTime` is written by the consumer and compared with the controller's clock, so the timeout assumes their clocks are roughly in sync. Skew larger than a small fraction of `idle.timeout` shifts when suspend happens.
- **FR-5.3** The idle deadline is `lease.renewTime + idle.timeout`.
  - **The timer restarts on resume.** On every transition to `Running`, the controller sets the Lease's `renewTime` to now, **before** the idle check and **before** it patches the VM. A missing Lease is re-created. The Lease is the durable record, and the deadline never depends on claim status.
  - **A resume is detected from the VM:** the mode is `Running` and the VM still carries `vm-api.io/suspend-fallback`, or its `spec.powerState` is not `PoweredOn`. A resume from fallback `None`, where the VM never left `PoweredOn`, therefore counts.
  - **Heartbeats don't wake the controller.** The Lease is not watched or cached. The controller schedules `RequeueAfter` at the computed deadline. When that fires, it makes one uncached `APIReader` GET of the Lease, then re-arms or suspends.
  - If the Lease is missing, it is recreated with `renewTime` set to now.
  - The work is one GET per timeout period per claim, independent of the heartbeat rate.
- **FR-5.4** When the deadline has passed, the mode is `Running`, and the **VM** is observed `PoweredOn` and `Ready=True`, the controller patches `spec.operatingMode: Suspended`. This reads the VM, not the claim's status. The deadline is kept in memory per claim UID. It is re-armed from the last Lease read on every reconcile, and rebuilt by one GET after a restart.
  - The patch is preconditioned on the claim's `resourceVersion`, and the reason `IdleTimeout` is recorded.
  - On a conflict, the controller re-reads and re-evaluates, so a consumer that just set `Running` wins.
- **FR-5.5** Renewing while suspended does not resume. Resume is explicit in v1.
- **FR-5.6** The user guide tells consumers that use `idle` to **leave `operatingMode` out of applied manifests**, the same advice as for HPA-managed `replicas`. Otherwise, re-applying would resume every VM suspended for idleness.

### FR-6 Provider contract (`docs/implementing-a-provider.md`, 003 §7)

- **FR-6.1 Shape.** `<Kind>Template` with `spec.template.metadata{labels,annotations}` and `spec.template.spec: <Kind>Spec`. It **should** make `spec` immutable (003 C-5).
- **FR-6.2 Marking.** The stamped kind's CRD carries `vm-api.io/v1alpha1`. The template CRD carries `vm-api.io/v1alpha1` and `vm-api.io/provider-template: "true"` (D10). A stamped kind that honors `Suspended` also carries `vm-api.io/supports-suspend: "true"` (D11).
- **FR-6.2a Power reason.** A provider that declares suspend support, but can't suspend a particular instance, reports `UpToDate=False` with the new contract reason `PowerStateUnsupported`. The constant goes in `common_types.go`. A provider **must not** use `UnsupportedByProvider` for an unsupported `Suspended`. It may keep using it for other power refusals, such as KubeVirt's Soft power-off (`controller.go:248`).
  - **Precedence.** The core mirrors one `UpToDate` reason (`contract.go:107-111`), so `PowerStateUnsupported` **must outrank every non-blocking reason**, including `UnsupportedByProvider`. Otherwise an unrelated unsupported field could hide it, and the claim would stall in `Suspending`.
  - **No removal.** When the condition no longer applies, providers set `UpToDate=True`. They don't remove it, because the core doesn't clear a removed condition (`virtualmachine_controller.go:420`). The stamped kind is the template kind minus `Template`, or the value of the CRD annotation `vm-api.io/stamped-kind`.
- **FR-6.3 Partial specs.** The stamped kind's schema must accept a spec that omits portable-derived fields (003 C-6). Template kinds **should** reject per-instance fields, such as a fixed MAC or IP, or a fixed platform VM name.
- **FR-6.4 Power latency.** Providers **should** act on a change to the generic VM's `spec.powerState` through a watch, not a poll, as the KubeVirt provider does (R4.5). They **should** also publish platform power changes through a watch. Each poll interval adds directly to suspend and resume latency.
- **FR-6.5 RBAC.** A binary that hosts the pool and claim controllers needs:
  - `create;delete` on `vm-api.io` `virtualmachines`, on top of the core's existing verbs. Stamping creates VMs, and today neither the core's nor the KubeVirt provider's role grants `create`;
  - `get;list;watch;create;delete` on stamped kinds;
  - `get;list;watch` on template kinds;
  - `get;list;watch` on `apiextensions.k8s.io` CRDs;
  - the `vm-api.io` pools and claims, with their status, scale, and finalizers;
  - `coordination.k8s.io` Leases, including `delete` (FR-5.1);
  - events.

  **Security note for the user guide.** A pool stamps VMs and provider objects as the controller, from a template the pool's author names. So `create` on pools, claims or provider templates is in effect `create` on VMs and on the stamped provider kind in that namespace. Grant it as such (K11).

  Providers ship a ClusterRole for their kinds (003 C-4).
- **FR-6.5a Hosting.** The pool and claim controllers run only where the core runs, and are registered by the same call as the core. Registration is synchronous, before the manager starts, because field indexes have to be registered before the cache starts. The host must run with leader election (D12). The KubeVirt provider turns it on only in `manager.yaml` (`cmd/manager/main.go:51`, default off), so the hosting docs make the flag a requirement.
- **FR-6.6 KubeVirt provider work** (provider repo, branch `features/warm-pool`):
  - add `KubeVirtMachineTemplate`, with an immutable spec;
  - label both CRDs;
  - extend RBAC;
  - register the pool and claim controllers next to the core;
  - add an e2e test of US1–US5 and US7.

  This is not spec 002's `virtualMachineTemplate` (R4.6).

### FR-7 Admission policy (optional, `config/policy`)

A `ValidatingAdmissionPolicy` rejects changes to `spec.powerState`, and to the labels `vm-api.io/warm-pool`, `vm-api.io/warm-pool-template-hash` and `vm-api.io/claim`, on VMs that carry those labels.

- It should also reject **creating** a VM that carries these labels, or a controller owner reference to a pool or claim. Otherwise anyone who can create VMs in the namespace can forge pool membership (K12).

- The controller identity is exempt. It is configured through a param.
- Without the policy, FR-4.5's restore-and-event path is the guard.

### FR-8 Observability

**Histograms**, served on the host's metrics endpoint. The core's standalone binary disables it by default (`--metrics-bind-address=0`), so the user guide says to enable it.

- `vmapi_claim_bind_seconds{pool,launch="warm|cold"}`
- `vmapi_claim_ready_seconds{pool,launch}`
- `vmapi_claim_suspend_seconds{pool}`, from the mode change to `Suspended=True`
- `vmapi_claim_resume_seconds{pool}`, from the mode change to `Ready=True`

The mode change is detected when the claim's generation changes with a new mode. The controller records the time it observed that change.

**Gauge:** `vmapi_pool_members{pool,state="ready|suspended|provisioning"}`.

**Events:**

- On the pool: `SuccessfulCreate`, `FailedCreate`, `SuccessfulDelete`, `FailedDelete`.
- On the claim: `Bound`, `ColdStarted`, `FailedColdStart`, `IdleTimeout`, `PowerStateOverridden`, `SuspendLost` (FR-4.6), `LeaseReplaced` (FR-5.1). Suspend, resume and machine loss are reported through conditions, not events.

## 7. Latency

### 7.1 The path

Resume follows these steps:

1. The consumer patches the claim.
2. The claim controller's watch fires, and it patches `VM.spec.powerState`.
3. The provider's watch fires, and it calls the platform.
4. The platform resumes the VM.
5. The provider publishes its status.
6. The core mirrors that status to the VM, through A5's provider watch.
7. The claim controller sets `Ready`.

The Kubernetes hops are watch-driven, and the platform work dominates.

### 7.2 What the platform costs

No numbers are promised until Phase 0 measures them.

| Provider | `Suspended` means | Frees | Resume cost |
|---|---|---|---|
| KubeVirt | VMI pause (R4.4) | CPU only. Memory and the node reservation are kept. | Small |
| vSphere | Suspend to the datastore | CPU and memory | Scales with RAM and storage throughput |
| GCE, EC2 | Suspend, hibernate (R3.1) | CPU and memory, with caveats | Scales with RAM; preconditions apply |

A sub-second resume that also frees memory needs demand-paged restore (R2.4), and no VM platform exposes that portably. That is the D2 trade-off.

### 7.3 Control-plane rules

- No polling on the hot path.
- Bind is one cache lookup plus one patch.
- Each transition makes exactly one actuating VM patch, and status is written after it.
- `--max-concurrent-reconciles`, set per controller, defaults to 10.

## 8. Edge cases

| Case | Behavior |
|---|---|
| A claim is created before its pool, or the pool is deleting | `Bound=False/PoolNotFound`. Pool events requeue it. |
| The provider template is deleted | `TemplateResolved=False/TemplateNotFound`. No new members. Existing members are kept, and their power is left as it is. `EnsureProviderObjects` deletes a VM whose provider object is missing and cannot be re-stamped. |
| The mode flips faster than the platform converges | Only the latest mode is applied. The provider reconciles toward the latest `powerState`. |
| A KubeVirt pause is lost because the VMI died (R4.4, R4.9) | The member is observed `PoweredOff` and is not ready for claim. The pool powers it on and suspends it again (FR-4.2.8). A claim reports `SuspendLost` (FR-4.6). |
| Scale-down races a bind | If the pool deletes first, the claim's optimistic-lock adopt patch (carrying `resourceVersion`) fails with 409, and the claim takes the next candidate. If the claim adopts first, the pool's DELETE fails its `resourceVersion` precondition (FR-4.2.6, US13). |
| A claim races a member deletion, or the pool's deletion | The member is excluded from candidates (FR-4.3). If the claim has already adopted it, the delete's `resourceVersion` precondition fails. |
| A cold-start name collides with a foreign VM | The claim rewrites `vm-api.io/cold-start-name` and stamps again (FR-4.4.5). |
| Quota is exhausted on a cold start or a fill | `ReplicaFailure=True` on the pool, or `Bound=False` with the message on the claim. The controller retries with backoff, and slow-start limits the API calls. |

## 9. Success criteria

- **SC-1 Scenarios.** US1–US12 pass in envtest with the stub provider and its stub template kind. US1–US5 and US7 also pass e2e on kind with KubeVirt (FR-6.6).
- **SC-2 Control-plane overhead.** This is measured in envtest with a stub provider loop that mirrors `spec.powerState` into the stub's status as soon as it sees it, so it excludes platform work. Over at least 200 operations:
  - warm bind (claim created → `Bound=True`) has **p95 ≤ 250 ms**;
  - suspend (mode change → `Suspended=True`) and resume (mode change → `Ready=True`) each have **p95 ≤ 500 ms**, including the core's provider-watch hop;
  - p99 is reported but not gated, because 200 envtest samples on shared CI make p99 noisy.
  - The real-platform numbers come from T064, against Phase 0's baseline (`bench-kubevirt.md`): about 125 ms p50 and 275 ms p99 per power change on KubeVirt.
- **SC-3 No double binds.** US8 shows zero double binds over 100 randomized runs.
- **SC-4 No schema drift.** The generated `virtualmachines` CRD is **byte-identical**. D11 changes the `PowerState` type godoc (`common_types.go:26-31`), but the CRD carries the `powerState` field's own doc, which takes precedence, so the type godoc never reaches it. A future doc change would be allowed: the check compares the CRD with every `description` removed. The stripping step touches only the pool CRD's template subtree. Its unit test asserts the **exact set of rules stripped**, so a future rule that mixes `oldSelf` with other logic fails `make verify` (FR-1.4).
- **SC-5 Phase 0 report.** It is checked in at `.sdd/specs/004-vm-warm-pool/bench-<provider>.md`. It records p50 and p99 for suspend and resume per provider, at at least two guest memory sizes, with each hop attributed.
- **SC-6 Checks and traceability.** `make generate verify build test lint-go-full`, `make -C controller test`, and `make test-smoke` all pass. Every FR maps to at least one test in the `tasks.md` traceability table.

## 10. Risks and open items

| ID | Risk / open item | Mitigation |
|---|---|---|
| K1 | The base branch `feature/kubevirt-provider` is not on main. | Rebase when it lands. Nothing in this spec changes A5 or A6. |
| K2 | Deferred R1: the core stamps mirrored conditions and `observedGeneration` with the VM's *current* generation (`virtualmachine_controller.go:390,409-426`), so a stale provider result looks fresh (R4.3). | FR-4.6 keys `Ready` on the observed power being `PoweredOn`, which a suspended VM does not report. That covers the common cases. **Residual risk:** a quick `Suspended` → `Running` → `Suspended` toggle may briefly see an outdated `Suspended=True`. It is accepted for v1. The real fix is R1 in the core: mirror only after the provider's own `observedGeneration` catches up. |
| K3 | KubeVirt pause frees no memory (R4.4). | Documented in FR-2.3 and the user guide. Quantified in Phase 0. |
| K4 | CRD post-processing (FR-1.4) is a custom generation step. | The step is small and deterministic, and `make verify` checks it. Tests cover both directions. **VERIFY:** controller-gen output keeps the rules at stable paths. |
| K5 | 003 is a draft, and its later changes may diverge from `internal/stamp`. | Whichever lands second adapts. This spec cites 003's FR numbers, so drift is visible. Tell the 003 owner when this spec is approved. |
| K6 | Watching CRDs for the allow-list needs cluster-scoped read access. | Metadata only. Documented in FR-6.5. |
| K7 | The core builds against controller-runtime v0.19, and the provider uses v0.24 (R4.7). | The new code uses only APIs common to both. Both modules are built in CI, and the provider build is part of Phase 6. |
| K8 | A cold start right after a 2 s grace period is a latency cliff. | Metrics label `launch=cold`. Admins size `replicas` from the histogram. |
| K9 | **Members share credentials.** D6 gives every member the same user-data and SSH keys, so whoever holds the template's key can reach every member, including VMs claimed by other consumers. For agent sandboxes this is an isolation gap. | **Resolved (accepted by the user, 2026-12-08):** a rule, not a mechanism. A pool template's bootstrap data carries **no credentials, keys or tokens**: a warm member exists before any claim does, so anything in it is shared by every member and every future consumer. Per-VM identity is generated in the guest at first boot, and per-claim identity is issued after bind by a consumer (spec 005, attested SPIFFE identity). The rule cannot be enforced in CEL, because user-data sits behind a Secret reference; the user guide states it, and spec 005's sandbox pools check it. banlieue reaches the same rule (its ADR-0081, ADR-0108). |
| K10 | **"Adopted" is inferred from `status.providerID`** (FR-4.1.6), which the contract leaves optional. A provider that sets it late, or never, makes an adopted VM whose provider object is deleted look never-adopted, so it is silently re-stamped with a new backend under a claimed VM. That is what B2 meant to prevent. | Documented in the provider contract: providers set `providerID` at adoption. **Follow-up:** a durable adoption marker, for example a core annotation written on first adoption, or "`InfrastructureReady` was ever `True`". |
| K11 | **Pool, claim and template RBAC equals `create` on VMs and provider objects.** The controllers stamp as themselves, from a template the pool author picks. | The user guide says so and tells admins to grant these verbs as they would `create` on VMs (FR-6.5). The template-kind allow-list (D10) limits what can be stamped. |
| K12 | **Membership can be forged in the namespace.** A user who can create VMs can create one with `vm-api.io/warm-pool=<pool>` and a controller owner reference to the pool (`blockOwnerDeletion: false` needs no extra RBAC). The pool counts it, and another consumer's claim may be handed a guest that user controls. | The namespace is the trust boundary, as for K9; the user guide says so. FR-7's policy should also cover create with these labels or owner references. The claim finalizer no longer trusts the label alone (FR-4.10). |

## 11. Testing strategy

- **Unit:**
  - power translation
  - phase derivation
  - candidate ranking
  - the hash (stable across field order)
  - idle-deadline arithmetic
  - the fallback state machine
  - expectations
  - name generation
- **envtest:**
  - a stub template CRD, `StubVirtualMachineTemplate`, labelled, next to the existing stub provider CRD (R3.7). The provider CRD gains the `vm-api.io/v1alpha1` and `supports-suspend` labels;
  - a second stamped kind and template, `StubNoSuspendMachine(Template)`, without `supports-suspend`, for US6;
  - **envtest runs no garbage collector.** Tests assert owner references only. GC-dependent behaviour moves to the smoke test or to e2e: a pool deletion removing its unclaimed members, Lease cleanup, and cleanup after a claim is deleted mid-bind;
  - an unlabelled `*Template` CRD for US12;
  - a test-side "stub provider" goroutine that mirrors `spec.powerState` into the stub's status, with an optional delay or `UnsupportedByProvider`;
  - US1–US12 and SC-2/SC-3.
- **Smoke (kind, CRDs only):**
  - create and read both kinds, and scale a pool through `/scale`;
  - negative cases: a template `hostName`, a template static address, a mutable `poolRef`, an over-long pool name.
- **e2e (provider repo, kind with KubeVirt):** US1–US5 and US7 (FR-6.6).
- **Benchmark (Phase 0):** `bench/` drives suspend and resume through `powerState` and then through claims, reading the FR-8 histograms.

## 12. Suggested phasing for `plan.md`

0. **Benchmark the raw `powerState` round trip** on the existing KubeVirt e2e cluster (SC-5). This informs D2.
1. **API (FR-1 to FR-3, FR-L).** The types, CEL rules, the strip step, codegen, samples, smoke tests.
2. **`internal/stamp` (FR-4.1).** The stub template CRD, then stamping tested on its own.
3. **Pool controller (FR-4.2, FR-4.3).**
4. **Claim controller (FR-4.4 to FR-4.10), then idle (FR-5).**
5. **Contract docs, policy, metrics, user guide (FR-6 to FR-8).** The SC-2 latency suite.
6. **KubeVirt provider (FR-6.6) and e2e.**

## 13. Review log

| Round | Findings | Changes |
|---|---|---|
| 1 (2026-12-05) | 3 blockers, 8 major, 10 minor | Pool deletes carry `resourceVersion` preconditions (US13). Suspend capability uses a CRD label plus a `PowerStateUnsupported` reason, not `UnsupportedByProvider` (D11). Claim names are capped at 63 characters. The fallback is recorded on a VM annotation. Bind recovery reads through the `APIReader`, and cold starts use a fixed name. Members that lost their suspend are re-warmed (US14). The single-host rule (D12). Re-stamping is limited to `NotAdopted` VMs. The status-level write-once rule. The Lease is neither cached nor watched; its RBAC and clock assumptions are documented. K2's residual risk. Minors: metrics enablement, the hash and defaults, the backoff message, the US8 assertion, synchronous registration, provider-object labels, FR-L keys, the strip root node, `/scale` limits, `memberReadyTimeout`, shared credentials (K9). |
| 2 (2026-12-05) | 3 blockers, 8 major, about 17 minor; **approve once the blockers are fixed** | B1: every pool write to a member is preconditioned, and the adopt is an optimistic-lock merge patch. B2: re-stamping acts only on an uncached NotFound for a never-adopted VM; an adopted VM that loses its backend is lost, never re-stamped. B3: members and pools with a `deletionTimestamp` are excluded. M1: `PowerStateUnsupported` precedence and no condition removal. M2: cold stamps are always `PoweredOn`, and `Suspended=True` needs observed `Suspended`. M3: the write-ahead cold name, and a partial stamp counts as success. M4: one uncached LIST per claim, and non-conflict errors requeue. M5: `create` on VMs. M6: SC-4 ignores descriptions. M7: GC-dependent tests move, a second stub kind, unique controller names. M8: `PoweredOn` members are claimable under either `warmState`. Minors: the stub name, VM-keyed idle state, `PoolNotFound` scope, `Retain` precedence, `suspendedReplicas`, `maxProperties`, FR-6.2a narrowed, the contract-version label, the backlink as an annotation, no grace with an empty pool, no finalizer hop, name-keyed expectations, SC-2 gated on p95, the not-ready timeout, flags. |
| 3 (implementation review, 2026-12-05) | 2 major, 3 minor, 4 nits (F1–F9), plus vsphere-fit P1 | F1: the Lease is bound to the claim UID; a mismatched Lease is replaced (`LeaseReplaced`), `renewTime` resets on a first bind, and its existence is re-checked at the deadline and on resume (FR-5.1). F2: the recovery record is invalidated on cold-start name writes and failures, and a set cold-start name is finished before the `PoolNotFound` and `Disallowed` gates (FR-4.4, D12). F3: a resume is detected from the VM, so fallback-`None` resumes restart the timer (FR-5.3). F4: an all-conflict pass requeues instead of cold-starting (FR-4.4.3). F5: the pool leaves members' power alone while its template does not resolve. F6: the scale-down order, the stray-member and the `PowerStateOverridden` tests assert what they claim. F7: the write-once rule moved to the root (FR-3.1). F8: the phase table covers fallback `None`. F9: FR-4.4.1, §8, FR-L, SC-2/T053 and SC-4 made consistent. P1: `Suspended` is never written over a desired `PoweredOff` (FR-4.5). Also: the finalizer follows `status.virtualMachineName` and the cold-start name (FR-4.10); new risks K10–K12. |
| 4 (comparison with banlieue, 2026-12-08) | 7 recommendations, argued one by one | **Adopted:** the pick order puts a current template before power state (FR-4.4.2); a `Releasing` phase during the finalizer (FR-4.10); `maxMemberAge` with make-before-break replacement (FR-4.2.7a); the no-credentials rule as K9's resolution (accepted by the user). **Declined:** a claim `subject` (it means something only to a broker, whose own resource owns the claim; spec 005 carries it); a pool `maxTotal` cap (an object-count ResourceQuota on `virtualmachines.vm-api.io` already bounds VMs, cold starts included); in-core scheduling, inline addressing, a required no-default `readiness`, and no cold start (a different layer, or already covered). **Deferred:** a TTL counted from bind (a broker can set an absolute time), and pool readiness gates for in-guest attestation (designed in spec 005, which needs a core change so third parties can publish VM conditions). banlieue already matches 004 on single use, the optimistic-lock adopt, release-by-destroy, no re-bind after loss, and same-namespace pools. |

