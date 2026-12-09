# Tasks: 005-secure-agent-sandbox

This file breaks [plan.md](plan.md) into tasks. The tasks implement [spec.md](spec.md) (revision 3).

> **Execution order.**
>
> 1. Phase 0, K1 first (T001). If K1 takes fallback 2 (x509pop), revise the spec before Phase 1.
> 2. Phase 1 (Part A). Core tasks (T010–T017) can start in parallel with Phase 0; provider tasks T018–T019 wait for T001.
> 3. Phase 2 as a vertical slice: T030–T036 → T040–T043 → T050–T055 → T060–T066 → T070–T074 → **T080, an e2e of US1, US2 and US4** → the rest of Phase 2.
> 4. Phase 2b, then Phases 3 and 4 after their own spec revisions.

**Format:** `- [ ] T### [P?] [Repo] Description (refs)`

- `[P]` marks a task that can run in parallel with the other `[P]` tasks in its group.
- `[C]` is this repo (`vm-api`), `[K]` the KubeVirt provider, `[S]` the new `vm-api-sandbox` repo.
- Test tasks come **before** the code that makes them pass.

**Rules for the implementing agent:**

- Tick a box only when the task's own check passes.
- If something contradicts the spec, update `research.md` and the affected spec rows **first**, then continue.
- Every new write right gets its admission policy and a refusal test in the same task (plan §2).
- Don't widen the scope. Add anything new under "Discovered".

---

## Phase 0: spikes

- [ ] T001 [K] **K1.** On `vmapi-kubevirt`, start a VM with `tpm: {persistent: false}` (`tpm-tis`). Find whether the EK public key can be read from outside the guest: from the virt-launcher pod's swtpm state, or with a node-level helper. Compare with `tpm2_readpublic` of the EK in the guest. If neither works, prototype fallback 2 (x509pop with a host-signed CSR). Record whether arm64 TCG suffices or e2e needs x86_64 with KVM. (spec K1, R4.1, R4.8)
- [ ] T002 [P] [S] **K2.** Build a minimal SPIRE server NodeAttestor on spire-tpm-plugin's common package, with a hash allow-list stub; attest the unmodified upstream agent plugin against it using swtpm or the go-tpm-tools simulator. Record the exact EK encoding the agent sends, to fix `ekHash` (spec D4).
- [ ] T003 [P] [S] **K3.** With SPIRE ≥ 1.10, confirm that agents renew by re-attestation through T002's plugin, and that a refusal ends the agent within `agent_ttl` 10 min. (spec K3, R4.7)
- [ ] T004 [P] [K] **K4.** On kind with the target CNI, apply D11's two NetworkPolicies to a sandbox namespace; show that a KubeVirt VM (masquerade) reaches only the gateway, has no DNS, and that the D11 probe detects a CNI that doesn't enforce. Confirm smart clone works across namespaces on the e2e storage class. (spec K4, R4.4, D11)
- [ ] T005 [P] [S] **K5.** Flatten three agent images (Python, Node.js, a coding-agent CLI) to root-owned read-only trees; run each under `RootDirectory=` with D12's directive set; confirm they start and reach a loopback proxy, and that `unshare -U` fails. Record the `systemd-analyze security` score. (spec K5, R4.6, D12)
- [ ] T006 [C] Write `research.md` §R5 with a decision per spike; update spec rows where a fallback is taken.

## Phase 1: VM layer (Part A)

- [ ] T010 [C] Envtest CEL tests: `firmware.tpmPersistence` requires `tpm: true`, is immutable, defaults to `Persistent`; the existing `firmware.tpm` behaviour is unchanged. (FR-A5)
- [ ] T011 [C] Add `FirmwareSpec.TPMPersistence` (`Persistent | Ephemeral`) and rewrite the `TPM` contract text (`virtualmachine_types.go:545-551`). Regenerate. T010 passes. (FR-A5)
- [ ] T012 [C] Add `VirtualMachineStatus.Attestation` (`tpm.ekPublicKey`, `tpm.ekCertificate`, `tpm.ekHash`) and the contract path on the provider object; extend `internal/contract` to read it and the core to mirror it, with a unit test and an envtest using a stub-provider knob. (FR-A1)
- [ ] T013 [C] Envtest: a foreign condition (`Attested`) written by another client survives the core's status writes, including concurrent writes; the core still owns `Ready`, `InfrastructureReady`, `UpToDate`. (FR-A2)
- [ ] T014 [C] Make the core preserve condition types it does not own, under an optimistic lock (or server-side apply with `listType=map`). T013 passes. (FR-A2)
- [ ] T015 [C] Envtest for readiness gates: a gated pool counts a member ready for claim only when every gate is `True`; `warmState: Suspended` never suspends an ungated-ready member; `memberReadyTimeout` replaces a member whose gate never turns `True`; an aged member in a gated pool is retired at once; the pool reports `Ready=False/ReadinessGateAbsent` when no member has the gate condition; claims never adopt an ungated member. (FR-A3)
- [ ] T016 [C] Implement `spec.readinessGates` in `ReadyForClaim`, `warm()`, `notReadyFor`, `deletePriority` and `planAging`. T015 passes. (FR-A3)
- [ ] T017 [C] Status-writer fences: a ValidatingAdmissionPolicy in `config/policy/` lets only named service accounts change `status.attestation` and the `Attested` condition on `virtualmachines/status`; envtest refuses another identity. (FR-A7)
- [ ] T018 [K] Render `tpm.persistent: false` for `Ephemeral`; report `UnsupportedByProvider` where the platform can't. Unit tests. (FR-A5)
- [ ] T019 [K] Read the EK host-side by T001's method and publish `status.attestation` on the `KubeVirtMachine` before any claim; add the provider service account to T017's fence; KubeVirt e2e shows it on an unclaimed member. (FR-A1)
- [ ] T020 [K] Template CEL for gated pools: reject SSH keys, every access-credential propagation and volume hotplug; envtest. (FR-A4)
- [ ] T021 [C] Phase 1 e2e: a gated pool on KubeVirt holds members until a fake attestor sets `Attested=True`, then hands them out. (Phase 1 exit)

## Phase 2: sandbox MVP (Part B)

### Repo and API

- [ ] T030 [S] Create `vm-api-sandbox` (layout from plan §3): go.mod importing only the VM API types module, Makefile, CI (build, unit, envtest, lint, SC-4 scan), license, DCO.
- [ ] T031 [S] Envtest CEL tests for `SandboxClass` and `AgentSandbox`: image digests only; TTL ≤ class `MaxTTL`; audiences and upstreams a subset of the class; spec immutable except `operatingMode`; write-once status fields. (spec §6)
- [ ] T032 [S] Add the API types and CRDs. T031 passes. (spec §6)
- [ ] T033 [S] Admission tests: subject pinned on create (OIDC prefix mapping via `paramKind`, service accounts, x509 users), only subject or admin group on update/delete, impersonation seen as the impersonated user. (FR-B2)
- [ ] T034 [S] Add the `AgentSandbox` ValidatingAdmissionPolicies and RBAC (users: create, get, delete; no list/watch). T033 passes. (FR-B2, D6)
- [ ] T035 [S] Admission tests for the CSE fence: exactly the two shapes, TTLs, selectors, parent namespace; every forbidden field refused. (D19)
- [ ] T036 [S] Add the CSE ValidatingAdmissionPolicy. T035 passes. (D19)

### `vmapi_tpm`

- [ ] T040 [S] Refusal table tests against a fake informer: no match, two matches, deleting, `UnsupportedByProvider`, not `Ephemeral`, stale informer; agent ID and selectors format; re-attestation allowed only while the VM matches. (D4)
- [ ] T041 [S] Implement the plugin on T002's exchange with the informer lookup. T040 passes. (D4)
- [ ] T042 [S] Simulator test end to end: the upstream agent plugin attests, then fails after the VM is deleted. (D4, K2, K3)
- [ ] T043 [S] Deploy overlay: the SPIRE server with the plugin, its RBAC (read `VirtualMachine`s in labelled namespaces), `agent_ttl` 10 min, agents' `sync_interval` 1 s. (D4, FR-B4)

### Broker

- [ ] T050 [S] Envtest: for each member with `status.attestation`, the broker declares the agent entry under the EK-carrying parent and re-declares it when the EK changes; deletes it when the VM goes. (D3, FR-B3)
- [ ] T051 [S] Envtest: `/v1/register` with a test agent SVID sets `Attested=True` only when the VM UID and current `ekHash` match, the probe passed and images are pre-pulled; duplicate EKs mark both `DuplicateEK`; a changed EK clears `Attested`. (FR-B3)
- [ ] T052 [S] Envtest: bind creates the claim, sets `boundAt`, `expiresAt` and the claim's `shutdownTime` (`expiresAt + 1 min`), declares the sandbox entry and serves `/v1/assignment`; a cold start not attested within `attestTimeout` is released with `Failed/AttestationTimeout`. (FR-B1, FR-B4)
- [ ] T053 [S] Envtest: release order (deny → sandbox entry → claim → agent entry → finalizer) for each trigger (TTL, deletion, claim `Releasing`/`Failed`, `Completed`); each step idempotent under injected failures. (FR-B11, D15)
- [ ] T054 [S] Implement the broker controllers and its mTLS API. T050–T053 pass. (FR-B1, B3, B4, B11)
- [ ] T055 [S] NetworkPolicy reconciliation and its admission fence; class condition `EgressPolicyReady`; binds wait while it is False. Envtest. (D11, FR-B7)

### Guest

- [ ] T060 [S] Forwarder unit tests: CONNECT carried over mTLS with the sandbox SVID; alias requests carried to the inject listener; token endpoint refuses audiences outside the assignment, in the last 5 min, and while suspended. (D5, D8, D10)
- [ ] T061 [S] Implement the forwarder. T060 passes. (D5, D8, D10)
- [ ] T062 [S] Agent unit tests: pre-pull and flatten by digest; the egress probe with its positive control and every denied target (D11); register; assignment → drop-in → self-check as `sandbox` in the jail's cgroup → start; `/v1/ready` after the forwarder holds the SVID; report exit and an escaped log tail. (FR-B3, B5, D12)
- [ ] T063 [S] Implement the agent. T062 passes. (FR-B3, B5)
- [ ] T064 [S] Static nftables rules and the `sandbox-workload.service` unit with D12's directives. (D11, D12)
- [ ] T065 [S] Image build: SPIRE agent with the tpm agent plugin and bootstrap bundle, the binaries, users `sandbox` and `sandbox-fwd`, no sshd, no serial getty, no guest-agent exec; CI gate on `systemd-analyze security` and pinned kernel and systemd versions; publish as a DataSource in an image namespace. (D9, D12, D18)
- [ ] T066 [S] The sandbox pool template and `SandboxClass` sample: gates `[Attested]`, `tpmPersistence: Ephemeral`, `warmState: Running`, `coldStart: Disallowed`, smart clone from the image namespace. (D2, D13, D18)

### Gateway

- [ ] T070 [S] `gateway-authz` decision-table tests: allow only `Running` sandboxes to class destinations; deny unknown, released, suspended and stale-view sandboxes; alias header stripping and injection; method and path allow-lists; budgets; no redirects. (D10, D11, FR-B8)
- [ ] T071 [S] Implement `gateway-authz` with informers and Lease renewal (≤ 1 per 10 s per sandbox) and the Lease admission fence. T070 passes. (D14, FR-B9)
- [ ] T072 [S] Envoy config: SDS from SPIRE, CONNECT listener with SNI check, inject listener per alias, relays (broker, SPIRE TLS passthrough, NTP), ext_authz failing closed. Envoy-in-docker test of injection and SNI. (D10, T13, T15)
- [ ] T073 [S] Gateway namespace, RBAC (read sandbox CRs, Secrets in its own namespace only, Lease update fenced), egress NetworkPolicy by IP. (T12, T17)
- [ ] T074 [S] Deploy: SPIRE OIDC discovery provider exposed for federations; document class-prefix pinning. (D5, T18)

### End to end

- [ ] T080 [S] e2e (vertical slice): US1, US2, US4 on kind with KubeVirt, SPIRE, the gateway and the broker. (SC-1)
- [ ] T081 [S] e2e: US3 (JWT-SVID audiences), US9 (injected model API key never in the VM), US5 (subject pinning). (SC-1)
- [ ] T082 [S] e2e: US6 (release within 5 s, node refused), US7 (attestation timeout), US8 (duplicate and copied EK). (SC-1)
- [ ] T083 [S] Measure SC-2 (hand-out to `Ready`, p95 ≤ 3 s) and SC-3 (cut-off p99 ≤ 5 s) with a watch-based client; record in `bench-sandbox.md`. (SC-2, SC-3)
- [ ] T084 [S] SC-4 scan over manifests, CRs, Secrets referenced by templates, and the image and jail filesystem and environment. (SC-4)
- [ ] T085 [P] [S] Metrics and events (FR-B13); docs: admin guide (namespace setup, RBAC, SPIRE, federation pinning), user guide, threat model. (FR-B13, SC-5)
- [ ] T086 [S] Threat-table review at the Phase 2 exit; record in the spec's review log. (SC-5)

## Phase 2b: suspend

- [ ] T090 [S] Envtest: `operatingMode` copied to the claim only on a sandbox generation change; idle suspension shown as `SuspendedBy: IdleTimeout`; token endpoint and gateway refuse while suspended. (FR-B10)
- [ ] T091 [S] Implement FR-B10; agent clock re-sync through the gateway on resume; `Ready` again once the forwarder has a fresh SVID. (FR-B10, D16)
- [ ] T092 [S] e2e: US10, US11 with `warmState: Suspended` pools. (SC-1)

## Phase 3: vSphere (after its spec revision)

- [ ] T100 [C] Spec revision for vSphere: Q3, Q9. (Phase 3)

## Phase 4: delegated tokens (after its spec revision)

- [ ] T110 [C] Spec revision: OIDC front door, On-Behalf-Of exchange, delegated tokens, signed class policy. (N3, Q5)

## Discovered

(none yet)

## Traceability

| Spec item | Tasks |
|---|---|
| FR-A1 | T012, T019 |
| FR-A2 | T013, T014 |
| FR-A3 | T015, T016, T021 |
| FR-A4 | T020 |
| FR-A5 | T010, T011, T018 |
| FR-A7 | T017, T019 |
| FR-B1 | T052, T054 |
| FR-B2 | T033, T034 |
| FR-B3 | T050, T051, T054, T062, T063 |
| FR-B4 | T043, T052, T054 |
| FR-B5 | T062, T063 |
| FR-B6 | T060, T061, T081 |
| FR-B7 | T055, T004 |
| FR-B8 | T070, T071, T072, T081 |
| FR-B9 | T071 |
| FR-B10 | T090, T091 |
| FR-B11 | T053, T054, T082 |
| FR-B13 | T085 |
| D4 | T002, T040–T043 |
| D11 | T004, T055, T062, T064 |
| D12 | T005, T062, T064, T065 |
| D19 | T035, T036 |
| SC-1 | T080, T081, T082, T092 |
| SC-2, SC-3 | T083 |
| SC-4 | T084 |
| SC-5 | T086 |
| K1–K5 | T001–T005 |
