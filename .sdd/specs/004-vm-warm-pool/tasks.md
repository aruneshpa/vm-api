# Tasks: 004-vm-warm-pool

This file breaks [plan.md](plan.md) into tasks. The tasks implement [spec.md](spec.md).

> **Execution order (2026-12-05).** The work goes as a vertical slice to KubeVirt first, then hardening:
>
> 1. Phase 0.
> 2. Phase 1.
> 3. Phase 2.
> 4. T030–T032, fill and status only.
> 5. T041 and T042, warm bind, power, and status.
> 6. **T060–T063, a KubeVirt e2e of US1–US4.**
> 7. The rest of Phases 3 and 4: the remaining strategies, the cold path, the idle timeout, the fallback, and chaos tests.
> 8. Phase 5.
> 9. T064.
>
> Phase numbers keep their meaning. Only the order changes. After the first controller package compiles, run `go build ./...` in the provider repo against this worktree, to catch the K7 controller-runtime skew early.

**Format:** `- [ ] T### [P?] [Repo] Description (refs)`

- `[P]` marks a task that can run in parallel with the other `[P]` tasks in its group.
- `[C]` is this repo (`vm-api`); `[K]` is the KubeVirt provider repo.
- Test tasks come **before** the code that makes them pass.

**Rules for the implementing agent:**

- Tick a box only when the task's own check passes.
- If something you find contradicts the spec, update `research.md` and the affected spec rows **first**, then continue.
- Don't widen the scope. Add anything new under "Discovered".

---

## Phase 0: power-latency baseline

- [x] T001 [K] Health-check the `vmapi-kubevirt` cluster (`KIND_EXPERIMENTAL_PROVIDER=podman`): the nodes, KubeVirt, CDI, and the provider Deployment. Recreate it with `hack/e2e/up.sh` if it is unhealthy. (plan §5)
- [x] T002 [C] Write `controller/hack/bench/powerbench`. It patches `spec.powerState`, then timestamps the patch acknowledgement, the provider status, the generic VM status, and the VMI `Paused` condition. It reports p50/p99 per hop over N iterations. (SC-5)
- [x] T003 [K] Run `powerbench` at 2 GiB (the Fedora minimum) and one larger size the Podman machine can fit, 20 iterations each. Write `bench-kubevirt.md`, noting the provider's power-operation backoff gate (R4.10). (SC-5, D2)

## Phase 1: API

- [x] T010 [C] Add envtest CEL tests in `controller/controllers/warmpool/validation_test.go`:
  - FR-1.3: reject `hostName`, static addresses, `powerState: Suspended`, and `vm-api.io/` label keys in the template;
  - FR-2.4: reject a pool name longer than 57 characters;
  - FR-3.1: `status.virtualMachineName` is write-once, by a rule on the root type, so clear-then-set and removing `status` whole are rejected; `poolRef` is immutable;
  - FR-3.1a: reject a claim name longer than 63 characters;
  - `idle.timeout` must be at least 10s.

  They fail before T012. (FR-1.3, FR-2.4, FR-3)
- [x] T011 [C] Add envtest tests for FR-1.4:
  - editing a pool template's `bootDisk.source`, `infrastructureRef` and data-disk `source`, and shrinking a size, are all accepted;
  - the same edits on a `VirtualMachine` are still rejected. (FR-1.4, US9)
- [x] T012 [C] Add `api/v1alpha1/warmpool_types.go` and `claim_types.go`: types, markers, printer columns, `/scale`, short names, categories. Add the constants for FR-3.3, FR-L, and `VirtualMachineReasonPowerStateUnsupported` to `common_types.go`, and register the types in `init()`. (FR-1–FR-3, FR-L, FR-6.2a)
- [x] T013 [C] Write `controller/hack/crdstrip`, a program in the controller module with a unit test on a fixture, and wire it into `generate-manifests`. Run `make generate`. T010 and T011 now pass. (FR-1.4, K4)
- [x] T014 [C] Update the `PowerState` godoc (`common_types.go:26-31`) for D11: the `supports-suspend` label and `PowerStateUnsupported`. SC-4: compare the `virtualmachines` CRD with descriptions stripped, and expect no diff. Record the check in the PR description. (SC-4, D11, FR-6.2a)
- [ ] T015 [P] [C] Add `config/samples/warmpool.yaml` and `claim.yaml`. Extend `hack/smoke` to:
  - create and read both kinds;
  - scale a pool through `/scale`;
  - check the negative cases from §11. (SC-6)

## Phase 2: `internal/stamp`

- [x] T020 [C] Add `controller/config/crd/stub-template.yaml` (labelled) and `unlabelled-template.yaml` (`RogueTemplate`). Label `stub-provider.yaml` with `vm-api.io/v1alpha1: v1alpha1` and `vm-api.io/supports-suspend: "true"`. Add `StubNoSuspendMachine` and `StubNoSuspendMachineTemplate`, with the contract labels and without `supports-suspend`. Load all three in the envtest suite. (plan §3.2)
- [x] T021 [P] [C] Unit tests, then the code, for the following: (FR-2.5, FR-4.1.2, FR-4.2.4)
  - `stamp.Hash`: stable under map ordering, changes on any field change;
  - `stamp.Name`: `<pool>-<5>`, at most 63 characters;
  - `stamp.Expectations`: raise, observe, TTL.
- [ ] T022 [C] Envtest tests for `stamp.Resolver`: (FR-4.1.1, US12) *Partial: covered through pool specs (TemplateNotFound, TemplateKindNotAllowed); direct Resolver specs for TemplateInvalid, the RoleBinding ref and the override annotation are still to write.*
  - `TemplateNotFound`;
  - `TemplateKindNotAllowed`, for an unlabelled CRD and for a `RoleBinding` reference;
  - `TemplateInvalid`, when `spec.template.spec` is missing;
  - the stamped-kind override annotation;
  - the `supports-suspend` value is returned.
- [x] T023 [C] Implement `stamp.Resolver` with the metadata-only CRD informer. T022 passes. (FR-4.1.1, D10)
- [ ] T024 [C] Envtest tests for `stamp.Stamp`: (FR-4.1.2–FR-4.1.5, R5.3) *Partial: covered through the US1 pool spec (VM first, labels, annotations, provider object, backlink, owner upgrade); AlreadyExists paths still to write.*
  - the VM is created first, with the labels, the `stamped-from` annotation, the owner reference, the rewritten `infrastructureRef` and the power state;
  - the provider object has the cloned spec and metadata, the backlink, the cloned-from annotations, and a non-controller owner reference;
  - the core upgrades that reference to a controller reference;
  - `AlreadyExists` on the VM gets a new name;
  - with a fixed name, an existing VM owned by the caller counts as success and the provider object is still created;
  - `AlreadyExists` on the provider object deletes the VM and retries;
  - the nudge annotation leads to adoption in under 2 s.
- [x] T025 [C] Implement `stamp.Stamp`. T024 passes.
- [ ] T026 [C] Envtest tests, then the implementation, for `stamp.EnsureProviderObjects`: (FR-4.1.6) *Partial: the adopted-then-lost path is covered (pool spec); the re-stamp and template-gone paths and the APIReader probe are still to write.*
  - a missing provider object is recreated from `stamped-from`;
  - if the template is gone, the VM is deleted, with preconditions;
  - adopted VMs cause no uncached reads (an `APIReader` call-count probe).

## Phase 3: Pool controller

- [x] T030 [C] Write the `stubprovider` test helper, with knobs for delay and for `UnsupportedByProvider`. (plan §3.2)
- [ ] T031 [C] Envtest tests: (FR-4.2, FR-4.3, US1, US6, US9, US11) *Partial: US1, scale-down order (not Ready, then newest; FR-4.2.6), Recreate, warmState Suspended, NotDeclared, PowerStateUnsupported, US12, missing template, lost member, non-members (stray, another pool's, claimed) ignored, power left alone while the template does not resolve (F5) pass; US13, B1, B2 (re-stamp and template gone) and B3 pass in `invariants_test.go`. /scale, pool-side US14 and member timeout still to write.*
  - US1 fill;
  - scale 3 → 5 → 1 → 0 through `/scale`;
  - scale-down order;
  - US9: `OnReplenish` and `Recreate`;
  - `warmState: Suspended`, so members reach Suspended and `suspendedReplicas` increases;
  - US6, the pool half: no `supports-suspend` label gives `NotDeclared`; `PowerStateUnsupported` gives `SuspendSupported=False`; an unrelated `UnsupportedByProvider` gives no change;
  - US13: adopt between list and delete (a hook in the test) leaves the VM alive;
  - US14: a lost suspend means the member is not ready for claim, is powered on, and is suspended again;
  - B1: a pool power patch on a member adopted after the cache read fails with a 409 and leaves the claim's power intact;
  - B2: `EnsureProviderObjects` leaves a VM whose provider object exists alone, re-stamps only never-adopted VMs, and marks an adopted-then-orphaned claimed VM `VirtualMachineLost`;
  - B3: a member with a `deletionTimestamp`, held by a test finalizer, is never adopted;
  - a pool deletion shows the expected owner references only, since there is no GC;
  - US11, the unclaimed half;
  - the member-ready timeout, with a small flag value;
  - a template that can't be resolved keeps the existing members.
- [x] T032 [C] Implement `controllers/warmpool`: the reconciler, watches, expectations, slow-start, deletes with preconditions, status, events, and `AddToManager`. Add `controllers.AddAll(mgr, Options)` and the flags `--leader-elect`, `--warm-claim-grace-period` and `--max-concurrent-reconciles` to `controller/main.go`. Add `create;delete` on `virtualmachines` to the RBAC markers. T031 passes. (FR-4.2, FR-4.3, D9, D12)
- [ ] T033 [C] Envtest chaos test, with `SkipNameValidation` on restarted managers: stop and start the manager at random points during a scale-up to 10. The member count never exceeds 10, and every member ends up with a provider object. (FR-4.2.4, FR-4.1.6)

## Phase 4: Claim controller and idle timeout

- [ ] T040 [P] [C] Unit tests, then the code, for the following: (FR-3.4, FR-4.4.2, FR-4.5, FR-4.7, FR-5.3)
  - power translation;
  - phase derivation;
  - candidate ranking;
  - `reservation.Set`;
  - the fallback state machine;
  - the idle-deadline function.
- [ ] T041 [C] Envtest tests: (FR-4.4–FR-4.10, US2–US4, US7, US10, US11) *Partial: US2-US4, cold start (incl. Suspended), PoolExhausted then bind, PoolNotFound, Retain, finalizer (also for an unlabelled VM), override restore with its `PowerStateOverridden` event, SuspendLost, VM lost pass; injected non-conflict adopt error (FR-4.4.3), cold-start reuse after a crash and rotation (FR-4.4.5), and the F1-F4 and P1 regressions pass in `invariants_test.go` and `claim_fixes_test.go`. Delete mid-bind still to write.*
  - US2 warm bind;
  - US3 suspend;
  - US4 resume, which needs observed `PoweredOn` plus addresses;
  - US7, cold start and `PoolExhausted`, then binding once a member appears;
  - US10, `Delete` and `Retain`;
  - US11, the claimed half;
  - the claim finalizer deletes the VM first;
  - a manual `powerState` edit is restored, with the `PowerStateOverridden` event;
  - crash recovery: kill the manager between the adopt and the status write; bind recovery uses the `APIReader`; no second VM is ever bound;
  - cold-start retry after a lost status write reuses the `cold-start-name` annotation, and no second VM is created; a foreign collision rotates the name; a cold start in mode `Suspended` boots first;
  - a non-conflict adopt error (injected) requeues and never binds a second VM;
  - a claim deleted mid-bind deletes the label-found VM;
  - US14 claimed half: `SuspendLost`;
  - while converging, the condition message carries the VM's `UpToDate` message.
- [x] T042 [C] Implement `controllers/claim`: bind, the conditional adopt, reservations, the cold path, power translation, status, the fallback, the lifecycle, the finalizer, and `AddToManager`. Register it in `main.go`. T041 passes. (FR-4.4–FR-4.10)
- [ ] T043 [C] Envtest tests for US8 / SC-3: 10 claims against 5 Ready members, 100 randomized iterations. Assert every claim is bound, no VM is bound to two claims, and no claim owns two VMs. (US8, SC-3) *Partial: 6 claims against 4 members once, and 10 claims against 5 members ×3 iterations (`invariants_test.go`); the 100-iteration version is still to write.*
- [ ] T044 [C] Envtest tests for US5: (FR-5, US5) *Partial: timeout, IdleTimeout reason, renewals hold it off, bump on resume pass; Lease replacement and re-creation (F1) and the fallback-None resume (F3) pass; reconcile-count probe and racing write still to write.*
  - the Lease is created, labelled and owned, and recreated if it is deleted;
  - frequent renewals don't trigger claim reconciles (a reconcile-count probe);
  - a resume bumps `renewTime` before the VM patch;
  - the timeout suspends, with `IdleTimeout`;
  - renewing doesn't resume;
  - resuming restarts the timer;
  - a racing consumer `Running` write wins.
- [x] T045 [C] Implement the idle timeout: the `APIReader` GET at the deadline, the bump on resume, `RequeueAfter`, and the conditional mode patch. T044 passes. (FR-5)
- [ ] T046 [C] Envtest test for US6, the claim half: `PowerOff` and `None`, both through the missing CRD label and through `PowerStateUnsupported`. Check that the annotation is written in the same patch, that there is no oscillation when status writes are dropped, and that an unrelated `UnsupportedByProvider` does not trigger the fallback. (FR-4.7, US6, D11) *Partial: PowerOff and None through the missing label, PowerOff through PowerStateUnsupported, unrelated UnsupportedByProvider, and no Suspended over a desired PoweredOff (P1) pass; dropped-status-write check still to write.*

## Phase 5: Contract, policy, observability, docs

- [ ] T050 [P] [C] Update `docs/implementing-a-provider.md` with FR-6.1–FR-6.5. (FR-6)
- [ ] T051 [P] [C] Add a `config/policy/` VAP and binding, with an envtest test showing that a non-controller identity is rejected and the controller identity is allowed. (FR-7)
- [ ] T052 [C] Add the FR-8 histograms, gauges and events, with an envtest test that the metric series exist after US2–US4. (FR-8)
- [ ] T053 [C] Add the SC-2 latency suite: 200 warm binds, 200 suspends and 200 resumes, with the stubprovider poll at 5 ms. Assert the p95 thresholds, and report p99 without gating on it. (SC-2)
- [ ] T054 [P] [C] Write the user guide `docs/warm-pools.md`, covering roles, the flow, each provider's suspend semantics (KubeVirt pause), the idle Lease and its per-claim RBAC, the FR-5.6 GitOps warning, enabling metrics, the `/scale`/HPA limits, the hash and defaults, and shared credentials (K9). Add it to `docs/SUMMARY.md`. (FR-5.6, K3)

## Phase 6: KubeVirt provider and e2e

- [x] T060 [K] Create the branch `features/warm-pool` in the provider repo. Point the `go.mod` replace directives at `../vm-api_features-warm-pool`, then build. (K7)
- [x] T061 [K] Add the `KubeVirtMachineTemplate` type and CRD: `spec.template.{metadata,spec: KubeVirtMachineSpec}`, an immutable spec, and the CRD label `vm-api.io/provider-template`. Label the `KubeVirtMachine` CRD with `vm-api.io/supports-suspend` (it already carries `vm-api.io/v1alpha1`), and the template CRD with `vm-api.io/v1alpha1` and `vm-api.io/provider-template`. Its template kind should reject per-instance fields: `interfaces[].macAddress`. (FR-6.1, FR-6.2, FR-6.3, FR-6.6)
- [x] T062 [K] Replace `vmcore.AddToManager` with `controllers.AddAll` in `controllers.go`, synchronously, outside the KubeVirt `waiter`, and behind `SkipCore`. Extend the RBAC as in FR-6.5, including `create;delete` on `vm-api.io` `virtualmachines`. Vendor the new vm-api CRDs. Document that `--leader-elect` is required. (FR-6.5, FR-6.6)
- [ ] T063 [K] Add e2e tests for US1–US5 and US7 with a real guest. For US3, assert that the VMI is paused; for US4, that SSH works after resume. (FR-6.6, SC-1) *Partial: US1-US5 and US7 pass on kind (e2e-kubevirt.md); SSH after resume not yet checked.*
- [ ] T064 [K] Re-run the benchmark through claims, and append the results to `bench-kubevirt.md`. (SC-5)

## Discovered

- [x] T065 Rename the pool short name `vmpool` to `vmwp`: `vmpool` is KubeVirt's `VirtualMachinePool`, found in the T063 run.
- [x] T066 Round 3 review (implementation review; spec §13). Fixed:
  - F1: the Lease is bound to the claim UID and replaced if foreign (`LeaseReplaced`); `renewTime` resets on a first bind; re-checked at the deadline and on resume. The controller has `delete` on Leases.
  - F2: the recovery record is invalidated on cold-start name writes and failures; a set cold-start name is finished before the `PoolNotFound` and `Disallowed` gates.
  - F3: a resume is detected from the VM, so a fallback-`None` resume restarts the timer.
  - F4: an all-conflict adopt pass requeues instead of cold-starting.
  - F5: the pool leaves members' power alone while its template does not resolve.
  - F6: the scale-down order, the non-member and the `PowerStateOverridden` tests assert what they claim.
  - F7: the write-once rule on `status.virtualMachineName` moved to the root type.
  - F8: the ClaimPhase table covers fallback `None`.
  - F9: spec wording (FR-4.4.1, §8, FR-L, SC-2/T053, SC-4).
  - P1: the claim never writes `Suspended` over a desired `PoweredOff`.
  - Also: the finalizer follows `status.virtualMachineName` and the cold-start name; the pool's CRD watch re-enqueues every pool when a `supports-suspend` label changes or a CRD is deleted; the provider role no longer grants `delete` on pools; risks K10-K12 recorded.

## Traceability

| Requirement | Tasks |
|---|---|
| FR-1.1–1.3 | T010, T012 |
| FR-1.4 | T011, T013 |
| FR-2 | T010, T012, T015, T031 |
| FR-3 | T010, T012, T040 |
| FR-L | T012, T024 |
| FR-4.1 | T021–T026 |
| FR-4.2, 4.3 | T031–T033 |
| FR-4.4–4.10 | T040–T043, T046 |
| FR-5 | T040, T044, T045 |
| FR-6 | T012, T050, T061, T062 |
| D11, D12 | T020, T031, T032, T046, T061, T062 |
| US13, US14 | T031, T041 |
| FR-7 | T051 |
| FR-8 | T052 |
| SC-1 | T031, T041, T044, T063 |
| SC-2 | T053 |
| SC-3 | T043 |
| SC-4 | T014 |
| SC-5 | T002, T003, T064 |
| SC-6 | T015 and all |
- [x] T067 Round 4 (banlieue comparison): the pick order puts a current template first; a `Releasing` phase during the claim finalizer; `maxMemberAge` with make-before-break replacement (planning unit tests, a CEL envtest, a `Releasing` envtest). K9's no-credentials rule is accepted by the user.
