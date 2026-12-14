# Tasks: 001-kubevirt-provider

> **Status (2026-11-20):** implemented.
>
> - **Phases 0–1:** in this repo, commits `6135a9e`, `bcfbc60` and `8b23074`.
> - **Phases 2–5:** in the sibling repo [vm-api/vm-api-provider-kubevirt](https://github.com/vm-api/vm-api-provider-kubevirt).
> - **Results:** the real-guest e2e passes on kind and Podman, arm64 under emulation.
> - **Findings:** discoveries made during implementation are recorded in that repo's `docs/findings.md` (F1–F18).
> - **Not yet run:** the x86-only paths (`full` profile: Secure Boot and the vTPM), the CSI-dependent paths (expansion, VolumeAttributesClass, snapshot sources), and the SC-4 chaos test (T069).

This file breaks [plan.md](plan.md) into tasks, which implement [spec.md](spec.md).

**Format.** `- [ ] T### [P?] [Repo] Description (refs)`

- `[P]`: the task can run in parallel with the other `[P]` tasks in the same group. They touch different files and have no ordering dependency.
- `[A]`: this repo (`vm-api`).
- `[B]`: the provider repo.
- Test tasks come **before** the code that makes them pass.

**Rules for the implementing agent.**

- Tick a box only when the task's own check passes.
- If a VERIFY result contradicts the spec, update `research.md` and the affected spec rows **first**, then continue.
- Do not widen scope. If you find something new, add a task under "Discovered".

---

## Phase 0: core fixes (this repo)

- [ ] T001 [A] Add an envtest spec "reflects provider status changes after readiness without a VM edit" to `controller/controllers/virtualmachine/virtualmachine_controller_test.go`. Run it on the unmodified code and record the **failure** in the PR description. (A5, SC-5)
- [ ] T002 [A] Implement A5 in `virtualmachine_controller.go`:
  - `Build` the controller and keep the handle.
  - Add `ensureProviderWatch(gvk)` with a `PartialObjectMetadata` source and `EnqueueRequestForOwner`. Guard it with a mutex, and record the GVK only after `Watch` succeeds.
  - Keep the 10 s pre-adoption poll.
  - T001 now passes. (A5)
- [ ] T003 [A] Add an RBAC note and documentation for provider-kind `get;list;watch` in `docs/implementing-a-provider.md`. (A4, A5)
- [ ] T004 [A] Add envtest specs:
  - (a) an unlinked `infrastructureRef` is not deleted;
  - (b) a mutually linked provider object deleted before it has an owner reference **is** deleted.

  Change the existing "deletes the provider object…" test to wait for the owner reference. (A6)
- [ ] T005 [A] Implement A6:
  - In `reconcileDelete`, delete only if the provider object is owned by the VM's UID, or is linked and has no owner.
  - Add an EventRecorder and emit the `ProviderNotOwned` event.
  - Add an `events` RBAC marker.
  - Change `conflictingOwner` to compare by UID. (A6)
- [ ] T006 [P] [A] Fix doc comments:
  - `ObjectReference`: version resolution.
  - `NameServers` and `SearchDomains` wording.
  - The Ready and InfrastructureReady redefinition, flagged for maintainer sign-off.

  Run `make generate verify`. (A4)
- [ ] T007 [A] Gate: `make -C controller test lint` and `make verify` pass. Open the Phase 0 PR.

## Phase 1: API additions (this repo)

### A3 validation

- [ ] T010 [A] Extend `hack/smoke/` with negative assertions, each checking that the API server rejects the object and returns the rule's message:
  - both `instanceType.name` and `.resources`;
  - `name: ""`;
  - `resources` with only `cpus`;
  - two disk sources;
  - a blank data disk with no size;
  - a blank boot disk with no size. (A3, §6.8)
- [ ] T011 [A] Add the A3 CEL rules and `MinLength=1` on `InstanceTypeSpec.Name`. Then:
  - Run `make generate`.
  - Confirm the envtest CRD install succeeds, which is the cost-budget check.
  - T010 passes. (A3)

### A1 firmware

- [ ] T012 [A] Add envtest/smoke cases:
  - `type` can be set on create;
  - `type` cannot be changed;
  - `type` cannot be removed and then re-set to a different value;
  - `type: BIOS` with `secureBoot: true` is rejected;
  - `secureBoot: true` with no `type` is accepted. (A1)
- [ ] T013 [A] Add `FirmwareType`, `FirmwareSpec`, and `spec.firmware`, with the struct-level rule and the spec-level immutability rule from §6.1. Run codegen. T012 passes. (A1)

### A2 addressing

- [ ] T014 [A] Add smoke cases:
  - a CIDR address is accepted;
  - a bare IP is accepted;
  - a garbage address is rejected;
  - `gateway4` given an IPv6 value is rejected;
  - more than 16 addresses are rejected. (A2)
- [ ] T015 [A] Add the `IPOrCIDR` item type (`MaxLength=49`, item rule `isIP || isCIDR`), `MaxItems=16`, and `Gateway4`/`Gateway6` (`MaxLength=39`, family rules). Rewrite the `Addresses` doc comment to match the §6.2 semantics. T014 passes. (A2)
- [ ] T016 [A] Find the first Kubernetes release that ships the CEL `isIP`/`isCIDR` library, record it in `research.md`, and state it in the README as the API-server floor. (K4)

### Phase 1 wrap-up

- [ ] T017 [P] [A] Update `config/samples/virtualmachine.yaml` and `hack/smoke/virtualmachine.yaml` with `firmware`, a CIDR address with `gateway4`, and a blank data disk with a size. Add positive persistence assertions. (§6.8)
- [ ] T018 [A] Gate: §6.8 passes in full. Record the ending commit SHA here: `PHASE1_SHA=________`.

## Phase 2: provider foundation (provider repo)

### Scaffold and dependency spike

- [ ] T020 [B] Scaffold the repo:
  - `go.mod` at the proposed module path;
  - Makefile targets `build`, `test`, `lint`, `generate`, `verify`, `image-build`, `e2e-up`, `e2e-down`, and `e2e`;
  - license and boilerplate;
  - CI with build, vet, lint, unit tests, envtest, and verify. (FR-B1.1, FR-B1.4)
- [ ] T021 [B] Dependency spike. Require `vm-api` and `vm-api/controller` at the pseudo-version for `PHASE1_SHA`, along with `kubevirt.io/api` v1.10.x and the CDI API v1.66.x. Then:
  - Build a manager that registers the core controller.
  - Copy the core's envtest suite and run it against the resolved versions.
  - If it fails, stop and open a Part A follow-up that bumps `controller/` dependencies. Re-run T001 and T004 on the bump. (FR-B1.2, FR-B1.3, K1)

### VERIFY tasks

Each VERIFY task is a short spike on a throwaway kind cluster. Write the answer to `research.md` and patch the spec rows that depend on it.

- [ ] T022 [P] [B] VERIFY R4.8: does CDI recreate a deleted PVC while its DataVolume is live? Choose the FR-B4.4 design: keep the DataVolume, or switch to the orphan-DataVolume design. If orphan is chosen, keep `delete` on PVCs in RBAC; otherwise drop it.
- [ ] T023 [P] [B] VERIFY R4.9 (DataVolume as the PVC's controller), R4.11 (label propagation), and R4.12 (bind-immediate annotation).
- [ ] T024 [P] [B] VERIFY R4.10: filesystem overhead and how the PVC request relates to `sizeGiB`. Fix the resize comparison in §7.5 if needed.
- [ ] T025 [P] [B] VERIFY R4.7: a clone created from `sourceRef` with no size. If it is unsupported, make a missing `sizeGiB` on an image-backed disk a blocking `InvalidConfiguration`, and update §7.5.
- [ ] T026 [P] [B] VERIFY R3.20: the KubeVirt feature gates and CR configuration needed for persistent EFI and TPM, `ExpandDisks`, declarative hotplug, and `LiveUpdate`. Write `hack/e2e/kubevirt-cr.yaml`.
- [ ] T027 [P] [B] VERIFY R3.26 on a Mac with Podman. Check:
  - no `/dev/kvm` is present;
  - emulation works;
  - an arm64 UEFI guest boots;
  - a TPM works on arm64;
  - Secure Boot is rejected.

  Write down the minimum Podman machine size that works.

### API, manager, linkage, intent

- [ ] T028 [B] `api/v1alpha1`: write the `KubeVirtMachine` spec and status per FR-B2.3 and FR-B2.4. Include the CEL rules for `sshKeyPropagation`, the CRD label, the short name `kvm`, and the printer columns. Generate the CRD. Add CRD-level envtest for the CEL. (FR-B2.*)
- [ ] T029 [B] `cmd/manager` and `controllers/controllers.go`:
  - set up the scheme (FR-B11.1);
  - define the flags (FR-B11.2);
  - disable the Secret cache (FR-B10.2);
  - add a discovery Runnable that adds the provider controller once the KubeVirt and CDI APIs are served, with a readiness probe (FR-B11.4).
- [ ] T030 [B] Write the envtest for FR-B11.4: start the manager without the KubeVirt CRDs and check that it is not-ready and does not exit; install the CRDs and check that the controller starts.
- [ ] T031 [B] Write envtest for linkage. Cover `NotLinked`, `ParentMissing`, and `NotMutual`, and assert that zero child objects are created. Add the finalizer test. (FR-B3.1, FR-B3.3)
- [ ] T032 [B] Implement `link.go`. T031 passes.
- [ ] T033 [B] Write `intent_test.go` and `unsupported_test.go`, with one table case per §7.5 row. UNSUP rows assert the exact message. The cases include:
  - the conditional `Soft` row;
  - `firmware.type` set after creation;
  - user `networkData` superseding rendered fields;
  - the FQDN with user-data case. (FR-B5.*, FR-B6.6)
- [ ] T034 [B] Implement `intent.go` and `unsupported.go`. T033 passes.
- [ ] T035 [B] Gate: Phase 2 exit criteria in `plan.md`.

## Phase 3: create path (provider repo)

### Pure functions

- [ ] T040 [P] [B] Write `naming_test.go`. Include the property test (DNS-1123, stable output) and the edge cases from FR-B4.1: a 63-character VM name, a disk named `boot`, names that sanitize to the same string, and unicode.
- [ ] T041 [P] [B] Write `cloudinit_test.go` golden tests. Cover:
  - single pod network;
  - pod network plus a static bridge interface;
  - dual-stack;
  - `dhcp4: false`;
  - nameservers only;
  - multiple gateways with route metrics;
  - user `networkData` (renderer not invoked);
  - the `userdata` key always present;
  - FQDN cloud-config with `manage_etc_hosts`. (FR-B5.1, FR-B5.2)
- [ ] T042 [P] [B] Write `render_test.go` golden tests. Cover:
  - the §9 sample;
  - a minimal VM;
  - BIOS without a TPM;
  - inline resources;
  - an instancetype resolved from DataSource labels;
  - a nil `secureBoot` under UEFI rendered as `false`, with SMM on when `secureBoot` is true;
  - deterministic MACs;
  - the `accessCredentials` propagation method matching the volume type. (FR-B7.3)
- [ ] T043 [B] Implement `naming.go`, `cloudinit.go`, and `render.go`. T040, T041, and T042 pass.

### Writing to the cluster

- [ ] T044 [B] Implement `resolve.go`:
  - `DataSource`, plus its default instancetype and preference labels, plus the namespace allowlist with one hop (FR-B10.4);
  - VolumeSnapshot;
  - instancetype and preference;
  - NAD;
  - uncached Secrets;
  - StorageClass.

  Include unit tests with a fake client, covering the confused-deputy rejection.
- [ ] T045 [B] Write envtest for create idempotency:
  - Get then Create, then Apply;
  - an `AlreadyExists` reply;
  - a foreign `kubevirt.io` VM with the same name leads to `NameConflict`, with no write;
  - a lost status write at each step leads to no duplicates. (FR-B4.2, FR-B7.4)
- [ ] T046 [B] Implement `disks.go` (create only) and `apply.go`:
  - owner references and the UID annotation per FR-B4.3, including retain-eligible disks with no owner reference;
  - the source-fingerprint annotation.

  T045 passes.
- [ ] T047 [B] Write `observe_test.go`, with one case per row of the FR-B6.2 table in order. Include `firstBootTime`, the three Paused reasons, the migration-in-progress definition, `Soft` while running, and the `RerunOnFailure` `GuestShutdown` case. Add the address cases from FR-B6.3 and the metadata keys from FR-B6.4.
- [ ] T048 [B] Write `conditions_test.go` for the reason precedence in FR-B6.5. Add an AST test asserting that no file other than `conditions.go` constructs a `metav1.Condition` (FR-B6.7).
- [ ] T049 [B] Implement `observe.go`, `conditions.go`, and the status writer with conflict retry (FR-B6.8). T047 and T048 pass.

### Watches and first e2e

- [ ] T050 [B] Implement the watches (FR-B7.2):
  - `For` with a predicate;
  - `Owns` on the `kubevirt.io` VM;
  - DataVolumes and PVCs mapped by label;
  - VMIs mapped to their VM, and the VM to the machine;
  - the vm-api VM mapped by `infrastructureRef`, with a generation predicate.

  Write an envtest case in which a retain-eligible boot disk reaches `Succeeded` and the machine moves on without waiting for a resync.
- [ ] T051 [B] Write the e2e harness in `hack/e2e/up.sh` and `down.sh`, with `PROFILE=full|local-arm64` and pinned versions in `versions.env`. It installs:
  - KubeVirt, using the CR from T026;
  - CDI;
  - csi-driver-host-path with the snapshotter, a VolumeSnapshotClass, and a StorageClass with expansion enabled and Immediate binding;
  - Multus and a bridge NAD;
  - a zone label on the node;
  - a DataSource with its default-instancetype labels, using an amd64 or arm64 image per profile;
  - the provider image.

  It also dumps artifacts on failure. (§8.3, FR-T1)
- [ ] T052 [B] Write the e2e case "minimal VM reaches Ready". Run it on `local-arm64` and `full`.
- [ ] T053 [B] Gate: Phase 3 exit criteria.

## Phase 4: lifecycle (provider repo)

### Power

- [ ] T060 [B] Write power envtest using a fake `internal/kubevirt.Client` that records calls:
  - Hard: `stop` with `gracePeriod: 0` happens **before** the SSA, guarded on the VMI;
  - pause and unpause, with only `PausedByUser` unpaused;
  - Suspended requested while the VM is off gives `InvalidPowerTransition`;
  - Soft requested while the VM is running causes no power-off;
  - lost status writes never repeat a call. (§7.5 power rows, FR-B7.1, FR-B7.4)
- [ ] T061 [B] Implement `power.go` and `internal/kubevirt` (the REST client for `subresources.kubevirt.io`). Add FR-B7.1 steps 10 and 12. T060 passes.

### Deletion and retention

- [ ] T062 [B] Write deletion and retention envtest:
  - deletion with a mix of retained and deleted disks;
  - a disk removed from the spec is retained regardless of `deleteOnTermination`, then survives machine deletion;
  - re-adding a disk with a matching fingerprint re-adopts it, and with a different fingerprint gives `NameConflict`;
  - a foreground cascade does not delete retain-eligible disks;
  - deletion works when linkage is broken. (FR-B8.*, FR-B4.2, FR-B4.3)
- [ ] T063 [B] Implement `delete.go` and the retention logic in `disks.go`. T062 passes.

### Day-2 changes

- [ ] T064 [B] Write day-2 envtest:
  - growing a disk patches the PVC and reports `Resizing` until capacity catches up;
  - a StorageClass without expansion gives UNSUP;
  - VolumeAttributesClass: the patch, the read-back, UNSUP when the field is pruned, and `Modifying`;
  - adding a disk: `DiskProvisioning`, then attach, then `RequiresPowerOff` via `RestartRequired`;
  - removing a disk detaches it. (US3, §7.5 disk rows)
- [ ] T065 [B] Implement the day-2 paths in `disks.go` and `apply.go`. T064 passes.

### Failures and recovery

- [ ] T066 [B] Write failure envtest:
  - classification by status code, including the webhook 403 versus RBAC 403 message rule;
  - backoff gated in status with an injected clock (FR-B9.2);
  - `rejectedInputsHash` suppresses a re-send, with a re-send after 15 minutes (FR-B9.3);
  - redaction (FR-B9.4). Use a stub validating webhook.
- [ ] T067 [B] Implement the B9 logic. T066 passes.
- [ ] T068 [B] Write recovery envtest:
  - the child VM deleted out of band is recreated with a `ChildRecreated` event (FR-B7.5);
  - a PVC deleted after `pvcUID` was recorded gives `DiskLost` and nothing is recreated, using the FR-B4.4 design chosen in T022.

  Implement the code so that both pass.
- [ ] T069 [B] Chaos test (SC-4): kill and restart the manager at each FR-B7.1 step during create, and assert exactly one VM and one DataVolume per disk.
- [ ] T070 [B] Gate: Phase 4 exit criteria.

## Phase 5: end-to-end, hardening, and docs (provider repo)

### End-to-end scenarios

- [ ] T080 [B] Write e2e US1 with the complete §9 sample. Assert the expected `UpToDate` FQDN message, and run the guest checks over `virtctl ssh`. Add the variant without user-data, which expects `Applied` and checks `hostname -f`. On `local-arm64`, use the firmware override and skip the Secure Boot checks. (SC-1)
- [ ] T081 [P] [B] Write e2e US2, power, and check the 30 s reflection with no VM edit. (SC-3)
- [ ] T082 [P] [B] Write e2e US3, day-2 changes: resize, adding and removing a disk, and an instance-type change.
- [ ] T083 [P] [B] Write e2e US4, honest refusal: spot, public IP, a second pod-network interface, and VolumeAttributesClass where the CSI driver doesn't support it.
- [ ] T084 [P] [B] Write e2e US5, linkage and deletion, including the A6 guard for an unlinked `infrastructureRef`.
- [ ] T085 [P] [B] Write e2e US6, recovery: out-of-band child deletion, `DiskLost`, and a manager kill mid-create.

### Hardening, docs, and release

- [ ] T086 [B] RBAC minimization. Bind the test manager to exactly the role in FR-B10.1, both in envtest and in e2e, and remove any grant the tests do not need.
- [ ] T087 [B] Write `docs/user-guide.md`. Include the §7.5 table, the provider-only fields, the Mac-local and Linux setup, the RBAC and Secret warnings (FR-B10.3, FR-B10.4, including the `pods`-grant warning), the pause caveat (D3), and reattaching a retained disk. Add a test that parses the doc table and compares it with the UNSUP messages. (SC-6)
- [ ] T088 [P] [B] Write `docs/findings.md`, recording every contract finding made during implementation, and `docs/development.md`.
- [ ] T089 [B] Release workflow: a multi-arch image (amd64 and arm64), a kustomize bundle, and a nightly `full` e2e run.
- [ ] T090 [B] Gate: SC-1 through SC-6 are met, and the traceability table below has no gaps.

## Traceability (requirement → tasks)

| Requirement | Test task(s) | Implementation task(s) |
|---|---|---|
| A1 | T012 | T013 |
| A2 | T014, T016 | T015 |
| A3 | T010 | T011 |
| A4 | T007 | T003, T006 |
| A5 | T001 | T002 |
| A6 | T004 | T005 |
| §6.8 | T017, T018 | T017 |
| FR-B1.* | T021 | T020, T021 |
| FR-B2.* | T028 | T028 |
| FR-B3.* | T031 | T032 |
| FR-B4.1 | T040 | T043 |
| FR-B4.2–4.3 | T045, T062 | T046, T063 |
| FR-B4.4 | T068 | T022, T068 |
| FR-B5.*, §7.5 | T033, T041, T042, T060, T064 | T034, T043, T061, T065 |
| FR-B6.1–6.5 | T047, T048 | T049 |
| FR-B6.6 | T033 | T034 |
| FR-B6.7 | T048 | T049 |
| FR-B6.8 | T045 | T049 |
| FR-B7.1, 7.4 | T045, T060 | T046, T061 |
| FR-B7.2 | T050 | T050 |
| FR-B7.3 | T042 | T043 |
| FR-B7.5 | T068 | T068 |
| FR-B8.* | T062 | T063 |
| FR-B9.* | T066 | T067 |
| FR-B10.1 | T086 | T086 |
| FR-B10.2 | T029 | T029 |
| FR-B10.4 | T044 | T044 |
| FR-B11.* | T030 | T029, T061 |
| FR-B12.* | T045, T062, T068 | T046, T063, T068 |
| FR-T1 | T027, T052 | T051 |
| US1–US6 / SC-1–SC-6 | T080–T085, T069, T087 | — |

## Discovered

Add tasks here that the implementing agent finds during the work. Each one needs a spec reference, or an explicit note saying it is out of scope.
