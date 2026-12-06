# Research: prior art and codebase facts for `004-vm-warm-pool`

Every external fact that [spec.md](spec.md) relies on is listed here with its source. Upstream sources were read on 2026-12-05:

- kubernetes-sigs/agent-sandbox at commit `e654e62` (2026-12-04)
- agent-substrate/substrate at HEAD

Paths are relative to each repository's root. **VERIFY** marks facts that were not independently confirmed.

## R1. agent-sandbox (kubernetes-sigs/agent-sandbox), `v1beta1`

| ID | Fact | Source |
|---|---|---|
| R1.1 | `Sandbox.spec.operatingMode` takes `Running` (the default) or `Suspended`. It replaced alpha's `spec.replicas: 0/1`. The KEP explicitly rejects `replicas: 0`, a `spec.suspend` bool, and suspension gates. | `api/v1beta1/sandbox_types.go`; `docs/keps/694-kep-for-suspend-and-resume-for-beta/README.md` |
| R1.2 | Suspend gracefully deletes the Pod and keeps its PVCs and Service. Resume creates a new Pod and reattaches the PVCs. | KEP-694 |
| R1.3 | **The client signals idleness.** The SDK's `suspend()` and `resume()` patch `operatingMode`. No controller, router, or timer detects idleness. Auto suspend/resume is listed as *Planned*. | `clients/python/.../k8s_agent_sandbox/sandbox.py:106-116`; `roadmap.md` |
| R1.4 | The only timers are expiry timers: `shutdownTime` and `ttlSecondsAfterFinished`. `shutdownPolicy` (`Retain` or `Delete`) decides whether the object is kept after the workload is deleted. | `sandbox_types.go`, `sandboxclaim_types.go` |
| R1.5 | `SandboxWarmPool.spec` has `replicas` (default 1, `/scale` subresource), `sandboxTemplateRef`, `updateStrategy.type` (`OnReplenish` or `Recreate`), and `readinessGracePeriodSeconds`. | `extensions/api/v1beta1/sandboxwarmpool_types.go` |
| R1.6 | Adoption (`completeAdoption`) is a single merge patch with an optimistic lock. It removes the pool and template-hash labels, sets `launch-type=warm`, sets `OwnerReferences = nil`, and then calls `SetControllerReference(claim)`. The pool refills, and it never touches a claimed member again. | `extensions/controllers/sandboxclaim_controller.go:1534-1631` |
| R1.7 | If no warm candidate has a Pod IP within `--sandbox-claim-warm-candidate-grace-period` (default 2 s), the claim cold-creates a sandbox instead. | `docs/configuration.md:14` |
| R1.8 | A claim that sets `env` or `volumeClaimTemplates` cannot use a warm member. It always cold-starts. | `sandboxclaim_types.go` |
| R1.9 | Warm adoption is about 300 claims/s with p90 ≤ 200 ms. The roadmap target is 200 → 100 → 50 ms. | `docs/performance-tuning.md:42`; `roadmap.md` |
| R1.11 | The pool deletes a member with `Preconditions{UID, ResourceVersion}`. Per the comment there, this is so that a member a claim adopted after the pool's cache read is not deleted. | `extensions/controllers/sandboxwarmpool_controller.go:1263-1270` |
| R1.10 | Memory snapshots (GKE Pod Snapshots, gVisor only) are an SDK extension and not part of the controller. Restore takes 3–5 s (**vendor claim, VERIFY**). | `clients/python/.../gke_extensions/snapshots/`; GKE agent-workloads docs |

## R2. Agent Substrate (agent-substrate/substrate)

| ID | Fact | Source |
|---|---|---|
| R2.1 | Many "Actors" are multiplexed onto a pool of pre-started "Workers". The control plane is gRPC (`ate-api-server` and Postgres) and runs outside kube-apiserver. | `api/ateapi/v1/ateapi.proto`; `docs/concepts/architecture.md` |
| R2.2 | **Suspend is explicit:** the client calls `SuspendActor` ("the user (or the higher-level system) is done with the actor, or it has been idle for a while"). Nothing detects idleness. | `docs/concepts/architecture.md:251`, `:558` |
| R2.3 | **Resume is either explicit (`ResumeActor`) or implicit.** In the implicit case the `atenet-router`, an Envoy ext_proc, sees a request for a suspended actor, resumes it, and parks the request for up to `--parked-request-budget` (default 5 s). | `docs/concepts/request-parking.md` |
| R2.4 | Snapshot fidelity is `VOLUMES` < `ROOTFS` < `MEMORY`. Restore uses demand paging (`userfaultfd`), and a local copy is kept on the node. | `docs/concepts/architecture.md` |
| R2.5 | Resume takes under 500 ms at more than 500 activations/s (**vendor claim, VERIFY**). | `README.md` |

## R3. This repository (branch `features/warm-pool`, rebased onto `feature/kubevirt-provider` at `fa60200`)

| ID | Fact | Source |
|---|---|---|
| R3.1 | `spec.powerState` takes `PoweredOn`, `PoweredOff`, or `Suspended`. `Suspended` is capability-gated. A provider that can't do it reports `UpToDate=False/UnsupportedByProvider`. Suspended "is not reliably reflected back through the status contract": on EC2, an instance in hibernation reports as stopped. | `api/v1alpha1/common_types.go:7-49` |
| R3.2 | The core creates neither provider objects nor their spec. "The user or a higher-level controller creates both." | `docs/architecture.md`; `docs/implementing-a-provider.md:25` |
| R3.3 | On `main` (`4d17e64`), the core watches only `VirtualMachine` with no predicate. It polls every 10 s until the VM is ready and has addresses, and **then stops polling**, so later provider power changes are not mirrored. On this branch's base, A5 adds a metadata-only watch on each adopted provider GVK (`ensureProviderWatch`), so provider status changes after readiness reach the VM. The 10 s poll still applies before adoption. | main `virtualmachine_controller.go:50,70,329-333`; base `virtualmachine_controller.go:72,107-140,302` |
| R3.4 | `ensureOwnerReference` adds a **controller** owner reference to the provider object, keyed by VM UID. `conflictingOwner` rejects only a different `VirtualMachine` as controller. A provider object that already has a different controller owner would end up with two controller owners, and the API server rejects that. | `virtualmachine_controller.go:145-160,208-240` |
| R3.5 | `VirtualMachineSpec` carries transition rules (`self == oldSelf`, `self >= oldSelf`) on `bootDisk`, `disks[]`, `storageClassName`, `hostName`, and `infrastructureRef`. | `virtualmachine_types.go:83,95,107,187,195,201,282,468` |
| R3.6 | `ObjectReference` is `{apiGroup, kind, name}` in the same namespace. The version is resolved by discovery. | `common_types.go:213` |
| R3.7 | The envtest suite installs a stub provider CRD from `controller/config/crd`. | `virtualmachine_controller_suite_test.go:46-54` |

## R4. Sibling work (branch `feature/kubevirt-provider`, not on main)

| ID | Fact | Source |
|---|---|---|
| R4.1 | **A5** has the core register a metadata-only watch on each adopted provider GVK, so status changes after readiness reach the VM. It is implemented in `6135a9e` on `feature/kubevirt-provider`, which this branch is rebased onto. It is **not on main.** | `.sdd/specs/001-kubevirt-provider/spec.md` §6.5 |
| R4.2 | A4 redefines `Ready` as "converged to its desired power state and healthy in that state", with the state in the reason (`Running`, `Stopped`, `Suspended`). So `Ready=True` does **not** mean the VM is running. | 001 §6.4 |
| R4.3 | **Deferred R1**: `UpToDate` and `Ready` can mirror a stale provider result under a new generation. | Provider repo `docs/architecture.md` §13.1 |
| R4.4 | The KubeVirt provider maps `Suspended` to **VMI pause**. vCPUs are frozen, but the pod, the guest memory, and the node reservation are kept. Pause is lost if the VMI dies. | 001 D3, K7; provider `controllers/kubevirtmachine/controller.go:641-642` |
| R4.5 | The KubeVirt provider watches the generic `VirtualMachine` with `GenerationChangedPredicate`, so a `powerState` patch is acted on without polling. Its convergence poll is 30 s. | provider `controller.go:62,145-146` |
| R4.6 | Spec 002 adds `KubeVirtMachine.spec.virtualMachineTemplate`, a template for the child KubeVirt VM. It is **not** a template CRD from which `KubeVirtMachine` objects are stamped out, so it does not satisfy FR-6. | `.sdd/specs/002-kubevirtmachine-template/spec.md` D1 |
| R4.7 | The KubeVirt provider hosts the core in-process through `vmcore.AddToManager(mgr)`, and builds against `controller-runtime v0.24.1`, `k8s.io/api v0.36.4` and Go 1.26. Its `go.mod` replaces `github.com/vm-api/vm-api` (and `/controller`) with `../vm-api_feature-kubevirt-provider`. The core module itself is on `controller-runtime v0.19.0`, `k8s.io/api v0.31.0` and Go 1.23. | provider `controllers/controllers.go:60-66`, `go.mod`; core `controller/go.mod` |
| R4.9 | A desired `Suspended` with no active VMI is treated as desired-off (`desiredOff`). The provider reports the observed power as `PoweredOff`, with `Ready=True/Stopped`, and keeps the machine halted (`SuspendBlocked`, reported as `InvalidPowerTransition`). A pause that is lost (the VMI dies) therefore shows up as a stopped machine. The provider **never** reports `UnsupportedByProvider` for `Suspended`. It uses that reason for many non-power fields (`intent.go:344-517`, `controller.go:418`, `disks.go:342,377`) and for refusing a Soft power-off (`controller.go:248`). | provider `observe.go:103-106`, `intent.go:531-553` |
| R4.10 | After a failed imperative power operation, the provider holds all power operations for a growing backoff (`NextAttempt`, `ConsecutiveFailures`). | provider `controller.go:581-601,636` |
| R4.11 | The provider runs with leader election. Its `SkipCore` option omits the in-process core. | provider `cmd/manager/main.go:91`, `controllers/controllers.go:43-66` |
| R4.12 | The `KubeVirtMachine` CRD already carries the contract-version label `vm-api.io/v1alpha1: v1alpha1`. | provider `config/crd/bases/infrastructure.kubevirt.vm-api.io_kubevirtmachines.yaml:7-8` |
| R4.13 | The provider's role, and its `virtualmachines` RBAC marker, do not grant `create` on `vm-api.io` `virtualmachines`. Leader election defaults to off in code and is turned on in `config/manager/manager.yaml`. | provider `config/rbac/role.yaml`, `controller.go:66`, `cmd/manager/main.go:51` |
| R4.8 | When paused, the KubeVirt provider reports the observed `status.powerState` as `Suspended`. | provider `controllers/kubevirtmachine/observe.go:103-112` |

## R5. Sibling spec `003-virtualmachineset` (branch `features/replicaset`, draft, no code)

| ID | Fact | Source |
|---|---|---|
| R5.1 | **Inline portable template.** `spec.template{metadata, spec: VirtualMachineSpec}`, where `template.spec.infrastructureRef` names a provider `<Kind>Template`. The template is freely mutable. The `oldSelf` rules must not apply, and how to achieve that is left to the plan. A separate `VirtualMachineTemplate` kind is out of scope. | 003 §1, FR-4, FR-5, FR-6, §3 |
| R5.2 | **Template validation.** The template is rejected at admission if it sets per-instance values: `network.hostName`, or static `interfaces[].addresses`. | 003 FR-13 |
| R5.3 | **Stamping order.** Names are generated by the controller (`<set>-<5>`), because the backlink must be known before either object exists. The VM is created first, because VM Operator's webhook needs the generic VM to exist. The provider object gets a **non-controller** owner reference to the VM, which the core upgrades on adoption. `stamped-from` and cloned-from annotations are set. Re-stamping after a crash is required. The controller never patches the provider spec. | 003 FR-15 to FR-20 |
| R5.4 | **Expectations against informer lag, and slow-start batches.** | 003 FR-23, FR-24 |
| R5.5 | **Template kinds are allow-listed by CRD labels** (`TemplateKindNotAllowed`), to prevent privilege escalation. Provider RBAC comes from aggregated ClusterRoles. Which mechanism decides the allow-list, CRD labels or RBAC, is an open question; labels are the recommended answer. | 003 FR-32, FR-33, §13 |
| R5.6 | **Provider template contract.** C-1: shape `spec.template.{metadata,spec}`. C-2: the stamped kind is the template kind minus `Template`, with a CRD-level override. C-5: the template SHOULD be immutable. C-6: partial specs are accepted. | 003 §7 |
| R5.7 | The template hash covers `spec.template`, including the provider template reference, and is stable across controller versions. | 003 FR-27 |
| R5.8 | The Set name is at most 57 characters. | 003 FR-11 |

