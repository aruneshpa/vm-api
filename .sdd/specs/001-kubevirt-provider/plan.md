# Implementation plan: 001-kubevirt-provider

Generated from [spec.md](spec.md). This file turns the spec into a build sequence; [tasks.md](tasks.md) breaks each phase into tasks. **The spec wins any disagreement.** If the plan or tasks contradict it, fix them to match.

## 1. Technical context

| | Part A (this repo) | Part B (provider repo) |
|---|---|---|
| Modules | `github.com/vm-api/vm-api` (`api/`), `github.com/vm-api/vm-api/controller` | New, proposed `github.com/vm-api/vm-api-provider-kubevirt` (D1) |
| Language | Go per `go.mod` (1.23 floor) | Go 1.26 (forced by `kubevirt.io/api` v1.10, R3.18) |
| Key deps | apimachinery v0.31, controller-runtime v0.19 | `kubevirt.io/api` v1.10.x, `kubevirt.io/containerized-data-importer-api` v1.66.x, `k8s.io/*` v0.36.x, matching controller-runtime |
| Codegen | `make generate` (controller-gen, pinned in `hack/tools`) | controller-gen for deepcopy, CRD and RBAC |
| Tests | Unit tests; envtest (`make -C controller test`); kind smoke test (`make test-smoke`) | Unit tests; envtest with KubeVirt, CDI and NAD CRDs; e2e on kind (`full` and `local-arm64` profiles, §8.3) |
| Lint | `make lint-go-full`, markdown, typos | golangci-lint, markdown, typos |

## 2. Design-rule gate

Every Part A change is checked against the rules in `api/v1alpha1/*_types.go` before it merges. The PR description answers each row.

| Rule | How it is checked |
|---|---|
| Reject at admission only what is never valid | Each new CEL rule names the platforms where the value is invalid. The answer must be "all of them". |
| Provider-dependent validity goes to conditions | No new rule reads provider state. |
| Immutability needs a reason, and can only be relaxed later | `firmware.type` is the only new immutable field, and the reason is written in its doc comment. |
| Portable means at least two platforms honor it | Uses the honor-or-report tables in spec §6.1 and §6.2. |
| Additive to `v1alpha1` | Nothing is renamed or removed. Ratcheting is noted in the release notes. |

## 3. Phases

Each phase ends green on its own checks and is merged before the next phase begins. Phases 0 and 1 are in this repo; phases 2 to 5 are in the provider repo.

### Phase 0: core fixes (this repo)

**Goal.** The core reflects provider changes after readiness (A5), deletes only what it owns or is linked to (A6), and its doc comments match the code (A4).

**Order.** A5 first, written test-first: the new envtest spec must fail on `main` before the fix. Then A6, which also changes an existing test. Then A4, which is docs only and includes the Ready redefinition for maintainer sign-off.

**Exit.**
- `make -C controller test` passes.
- The A5 test is shown failing before the fix and passing after it, with both runs recorded in the PR.
- `docs/implementing-a-provider.md` documents the provider-kind RBAC (`list`/`watch`) and the deletion guard.

**Risk.** A5 is built on controller-runtime v0.19, but FR-B1.3 may bump the core's dependencies. Phase 2's first task re-runs this test suite on the bumped versions.

### Phase 1: API additions (this repo)

**Goal.** Add A3 validation, A1 firmware, and A2 addressing, each in its own commit.

**Order.** A3 goes first. It is the smallest change, and it proves the CEL-cost path works through the envtest CRD install and the kind smoke test. A1 and A2 follow.

**Exit.**
- §6.8 holds in full: codegen, verify, build, tests, lint, and smoke all pass, including the new positive and negative smoke assertions.
- The samples are updated.
- The commit SHA that ends this phase is recorded in `tasks.md`. Phase 2 pins its pseudo-version.

### Phase 2: provider foundation (new repo)

**Goal.**
- A repo that builds, hosts the core, and declares `KubeVirtMachine`.
- Linkage works.
- Every portable field is read, and every unsupported field is reported.

**Order.**
1. Scaffold the repo.
2. Run the dependency spike (FR-B1.3). This is a hard gate: if the core does not compile against k8s v0.36, open a Part A follow-up PR to bump `controller/`.
3. Resolve the VERIFY items (spec K2). Each result is recorded in `research.md`, and the spec rows that depend on it are adjusted.
4. Write the API types and CRD.
5. Build the manager, with the discovery Runnable (FR-B11.4).
6. Implement linkage (B3).
7. Implement `intent` and `unsupported` reporting, with one unit test per §7.5 UNSUP row.

**Exit.**
- Unit tests and envtest pass for linkage: the three missing-half cases, plus creating nothing before the link is mutual.
- The manager runs on kind with KubeVirt absent, reports not-ready, and does not crash.

### Phase 3: create path (new repo)

**Goal.** Build a running VM from the portable spec, without day-2 operations yet.

**Order.** Pure code first, then the code that writes to the cluster:

1. Naming (FR-B4.1) and its property tests.
2. Rendering: the network-config v2 renderer, the derived Secrets, and the KubeVirt VM. All are golden-tested.
3. Reference resolution.
4. DataVolumes.
5. Get, then Create or SSA (FR-B4.2).
6. Observation and the conditions file.
7. Status writing.

**Exit.**
- Golden files for the §9 sample and a minimal VM.
- envtest covers idempotency after a lost status write, `NameConflict`, and the FR-B6.2 table, with the test playing KubeVirt.
- The first e2e smoke run: a minimal VM reaches `Ready` on `local-arm64` and on `full`.

### Phase 4: lifecycle (new repo)

**Goal.**
- Power control.
- Day-2 changes.
- Deletion and disk retention.
- Backoff.
- Recovery.

**Order.**
1. Power: the hard stop before SSA, then pause and unpause.
2. Deletion and retention (FR-B8.*), including fingerprint re-adoption. These come before day-2 disk edits because they share the retention rules.
3. Day-2 changes: resize, VolumeAttributesClass, and adding and removing disks.
4. Failure classification and backoff (B9).
5. Out-of-band recovery (FR-B7.5, FR-B4.4). This depends on the R4.8 VERIFY result.

**Exit.**
- envtest covers every FR in B7, B8, and B9.
- The chaos test in SC-4 passes.

### Phase 5: end-to-end, hardening, and docs (new repo)

**Goal.**
- US1–US6 pass on `full`, and the applicable subset passes on `local-arm64`.
- RBAC is minimal.
- Documentation and the release workflow are complete.

**Exit.** SC-1 through SC-6 are met:
- The traceability table in `tasks.md` is complete, with no FR untested.
- The user guide's mapping table is checked by a test.
- `findings.md` is written.
- A release image is published.

## 4. Repository structure (provider)

The layout is in spec FR-B1.1. On top of it, the plan adds:

```
hack/e2e/versions.env          # pinned KubeVirt, CDI, Multus, CSI, guest-image versions
hack/e2e/up.sh down.sh         # PROFILE=full|local-arm64
test/e2e/profile.go            # skip helpers keyed on profile
controllers/kubevirtmachine/testdata/golden/   # render + cloud-init goldens
```

## 5. Cross-cutting conventions

- **Conditions.** Only `conditions.go` constructs conditions, and reasons are typed constants (FR-B6.7).
- **Pure functions.** `intent`, `render`, `cloudinit`, `naming`, and `observe` (the mapping half) make no API calls. They take inputs in and return outputs, and are table- or golden-tested.
- **Clock.** Backoff and retry timing go through an injected clock.
- **Tests and waits.** Use `Eventually` and never sleep. Every FR is listed against at least one test ID in `tasks.md`.
- **Logging.** Log keys are `machine`, `vm`, and `kubevirtVM`. Secret contents are never logged (FR-B9.4).

## 6. Decisions awaiting sign-off

These are not blockers for Phase 0 code, but they need a maintainer decision before the Phase 0 and Phase 1 PRs merge:

1. The Ready redefinition (A4).
2. Reversing the no-prefix rationale for static addresses (A2).
3. The first Kubernetes release with the CEL IP/CIDR library becomes the API-server floor for the new rules (K4).
