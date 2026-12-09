# Implementation plan: 005-secure-agent-sandbox

This plan turns [spec.md](spec.md) (revision 3) into a build sequence. [tasks.md](tasks.md) breaks each phase into tasks. **The spec wins any disagreement.** If the plan or the tasks contradict it, fix them to match.

## 1. Technical context

| | Core (this repo) | KubeVirt provider (`../vm-api-provider-kubevirt`) | Sandbox (`vm-api-sandbox`, new) |
|---|---|---|---|
| Role | Part A: attestation material, condition ownership, readiness gates, ephemeral vTPM, status fences | Part A: render the ephemeral vTPM, read and publish the EK, template CEL | Part B: broker, gateway authorizer, `vmapi_tpm`, agent, forwarder, image, deploy |
| Modules | `github.com/vm-api/vm-api` and `…/controller` | `github.com/vm-api/vm-api-provider-kubevirt`, replace → `../vm-api_features-secure-agent-sandbox` | `github.com/vm-api/vm-api-sandbox`. Imports only the VM API **types** module, never the controller module, so it is free of the controller-runtime skew (004 K7). |
| Go and dependencies | Go 1.23, controller-runtime v0.19 | Go 1.26, controller-runtime v0.24 | Go 1.26, controller-runtime v0.24, `github.com/spiffe/go-spiffe/v2`, `github.com/spiffe/spire-plugin-sdk`, `github.com/google/go-containerregistry` (image extraction), `github.com/coreos/go-systemd/v22` (D-Bus), `github.com/google/nftables` only if the static rules (§3.1.8) prove insufficient |
| Pinned platform | — | KubeVirt as deployed on `vmapi-kubevirt` | SPIRE server and agent ≥ 1.10 (renewal by re-attestation, K3), SPIRE Controller Manager (ClusterStaticEntry), spire-tpm-plugin agent side (K2), Envoy (SDS + ext_authz), guest image with systemd ≥ 255 and kernel ≥ 6.1 (D12) |
| Tests | Unit, envtest, smoke | Unit, envtest, e2e on kind | Unit; envtest with the 004 controllers and the stub provider in-process; plugin tests with a TPM simulator; e2e on kind with KubeVirt, SPIRE and the gateway |
| Lint | `make lint-go-full` | `make lint` | golangci-lint, `systemd-analyze security` gate on the image, `kube-linter` on deploy manifests |

**e2e host.** The existing `vmapi-kubevirt` cluster is arm64 under TCG emulation, where the provider has already seen `tpm-crb` refused. Phase 0 (T001) decides whether vTPM e2e runs there with `tpm-tis` or needs an x86_64 host with KVM. Plan for the latter.

## 2. Design-rule gate

Each PR description answers every row.

| Rule | Check |
|---|---|
| VM API rules (004 plan §2) | Part A changes are additive to `v1alpha1`; provider-dependent validity goes to conditions; the core never imports provider types. |
| Layering (spec §3) | Nothing in Part A names SPIFFE, users or tokens. Nothing in Part B names a provider. |
| No credential at rest in any object or image | SC-4's scan runs in CI over manifests, CRs and the built image. |
| Fail closed | Every authorizer (ext_authz, broker API, plugin) denies on error, timeout or a stale cache. A test per component proves it. |
| Every privilege is fenced by admission | Each new write right (CSEs, status, NetworkPolicies, Leases) has a ValidatingAdmissionPolicy and a test that the policy refuses the wrong shape. |
| UIDs, not names | Every identity and record keys on a UID (spec D3). |

## 3. Architecture

```
vm-api (this repo)
  api/v1alpha1/virtualmachine_types.go    FirmwareSpec.TPMPersistence; VirtualMachineStatus.Attestation (FR-A1, FR-A5)
  api/v1alpha1/warmpool_types.go          spec.readinessGates; Ready reason ReadinessGateAbsent (FR-A3)
  controller/internal/contract            read status.attestation from the provider object (FR-A1)
  controller/controllers/virtualmachine   mirror attestation; preserve foreign conditions (FR-A1, FR-A2)
  controller/controllers/warmpool         gates in ReadyForClaim, warm(), notReadyFor, deletePriority, planAging (FR-A3)
  config/policy/                          status-writer fences (FR-A7)

vm-api-provider-kubevirt
  render.go                               tpm persistent:false for Ephemeral (FR-A5)
  ek.go (new)                             read the EK host-side (Phase 0 decides how) and publish status.attestation (FR-A1)
  kubevirtmachinetemplate CEL             reject access credentials and hotplug when gated (FR-A4)

vm-api-sandbox (new repo)
  api/v1alpha1/                           SandboxClass, AgentSandbox
  cmd/broker/                             controllers + sandbox-facing mTLS API
  cmd/gateway-authz/                      Envoy ext_authz server, alias credential lookup, Lease renewal
  cmd/agent/                              guest agent (root)
  cmd/forwarder/                          guest forwarder (sandbox-fwd)
  plugins/vmapi_tpm/                      SPIRE server NodeAttestor
  internal/identity/                      SPIFFE ID formats and parsing (one place, D3)
  internal/cse/                           ClusterStaticEntry rendering (unstructured)
  internal/assignment/                    wire types shared by broker and agent
  deploy/                                 kustomize: broker, gateway (Envoy config), SPIRE overlays, VAPs, RBAC, NetworkPolicies
  image/                                  guest image build: systemd units, nftables, SPIRE agent config, binaries
  test/e2e/                               kind + KubeVirt + SPIRE e2e
```

### 3.1 Key implementation choices

1. **`vmapi_tpm` (D4).** A SPIRE server NodeAttestor built with `spire-plugin-sdk`, loaded as an external plugin.
   - The attestation exchange reuses spire-tpm-plugin's common package (Apache-2.0) so the upstream **agent** plugin works unmodified (K2): it sends the EK (certificate or public key) and an AK; the server issues a credential-activation challenge and verifies the response.
   - Instead of `ca_path`/`hash_path`, it computes `ekHash` and looks it up in an informer on `VirtualMachine`s, restricted to namespaces with a `SandboxClass` (label `sandbox.vm-api.io/enabled=true` on the namespace).
   - Refusals (D4): no match, more than one match, VM deleting, TPM `UnsupportedByProvider`, `tpmPersistence` not `Ephemeral`.
   - Agent ID: `spiffe://<td>/spire/agent/vmapi_tpm/<ns>/<vm-uid>/<ek-hash>`; selectors `vmapi_tpm:ns:<ns>`, `vmapi_tpm:vm-uid:<uid>`, `vmapi_tpm:pool:<pool>`; `CanReattest: true`.
   - The plugin's informer staleness bound is checked on every call; beyond it, the plugin refuses (fail closed, §9).
2. **Entries (D3, D19).** The broker renders `ClusterStaticEntry` objects as `unstructured` (no dependency on the Controller Manager's Go module). One agent entry per member, created when `status.attestation.tpm.ekHash` appears and re-created when it changes; one sandbox entry per bind. Names: `sbx-agent-<vm-uid>`, `sbx-<sandbox-uid>`. Owner: the VM, and the `AgentSandbox` respectively, so garbage collection is a backstop to the broker's deletes.
3. **Broker identity and API.** The broker and `gateway-authz` get SVIDs from SPIRE agents on the cluster nodes (k8s_psat), as `spiffe://<td>/system/broker` and `…/system/gateway`. The sandbox-facing API uses `go-spiffe/v2` `spiffetls` with an authorizer that accepts only `sandbox-agent/<ns>/<vm-uid>` IDs and checks them against the live VM (FR-B3). Leader election as in 004 D12.
4. **Attested readiness (FR-B3).** The broker is the only writer of the `Attested` condition (FR-A7). It writes it with a status patch under an optimistic lock, using FR-A2's preserved-condition semantics, and re-reads the VM's `ekHash` before writing.
5. **Gateway (D10, D11, D14).**
   - Envoy gets its SVID and the trust bundle through SDS from the node's SPIRE agent.
   - Listeners: a CONNECT listener (allow-listed hosts; SNI check, T15); an inject listener (one virtual host per alias); the relay listeners (broker, TLS passthrough to the SPIRE server, NTP).
   - `gateway-authz` answers ext_authz from an in-memory view of `AgentSandbox` and `SandboxClass` (informers). The view carries a freshness bound; beyond it, deny.
   - Credential injection: for an alias, `gateway-authz` reads the Secret in the gateway's namespace and returns the header in the ext_authz OK response (`headers_to_set`), after stripping the workload's credential headers. Envoy originates TLS to the upstream. Secrets never leave the gateway namespace.
   - Activity: `gateway-authz` renews the claim's Lease at most once per 10 s per sandbox.
6. **Forwarder (D5, D8, D10).** Go, `go-spiffe/v2` workload client.
   - `127.0.0.1:3128`: HTTP CONNECT proxy; the jail sets `HTTPS_PROXY`/`HTTP_PROXY`. Each tunnel is carried as HTTP/2 CONNECT over mTLS to the gateway's CONNECT listener.
   - `127.0.0.2:80`: alias endpoints; `/etc/hosts` in the jail maps `<alias>.sandbox.internal` to it; requests are carried over mTLS to the inject listener.
   - `127.0.0.1:3129/token?aud=`: JWT-SVIDs for audiences in the assignment only; refuses in a sandbox's last 5 min and while suspended.
7. **Agent (FR-B3–B5).** Go, root, systemd unit. Pre-pulls the class's images through the gateway (as the agent SVID), flattens each with go-containerregistry into `/var/lib/sandbox/images/<digest>` (root-owned, read-only), runs the egress probe (D11), registers. On assignment, writes a drop-in for `sandbox-workload.service` (the D12 directive set, `RootDirectory=` the image, `ExecStart` from the assignment) and starts it over D-Bus after the self-check.
8. **In-guest firewall (D11).** Static nftables rules baked into the image: output from uid `sandbox` only to `127.0.0.1:3128,3129` and `127.0.0.2:80`; from `sandbox-fwd` and root only to the gateway's address (from the assignment's relay config, set at boot from the class via a non-secret config drive value); everything else dropped, IPv4 and IPv6.
9. **Admission policies.** ValidatingAdmissionPolicies, each with a test (§2):
   - CSE shapes (D19);
   - `AgentSandbox` subject on create, caller on update/delete, immutable spec (FR-B2);
   - status writers (FR-A7, core repo);
   - NetworkPolicy shape in sandbox namespaces (D11);
   - gateway Lease writes (D14);
   - no users' `create` on VMs, claims, pools, templates in sandbox namespaces, and 004 FR-7 (D9), via RBAC plus 004's policy.
10. **NetworkPolicies (D11).** The broker owns two per sandbox namespace: `sandbox-default-deny` and `sandbox-to-gateway`. It reconciles them back to shape and sets the class condition `EgressPolicyReady`; binds wait while it is False.
11. **Image (D12, D18).** Built with `virt-customize` on a Fedora or Ubuntu LTS cloud image into a DataSource in an image namespace; the sandbox pool's template clones it with a smart clone. Contents: SPIRE agent with the tpm agent plugin and the bootstrap bundle, `sandbox-agent`, `sandbox-forwarder`, users `sandbox` and `sandbox-fwd`, the nftables rules, the unit files, no sshd, no getty on the serial console, no qemu-guest-agent exec. A CI step runs `systemd-analyze security sandbox-workload.service` and fails above a threshold.

### 3.2 Test harness

- **Part A, core:** extend 004's envtest suite (`controller/test/warmpool`): a stub provider knob that publishes `status.attestation`; a fake attestor that writes the `Attested` condition; gated-pool specs (FR-A3); condition-preservation specs under concurrent writes (FR-A2).
- **Part B, envtest:** run the VM API controllers (`controllers.AddAll`) and 004's stub provider in-process, plus the `ClusterStaticEntry` CRD without a SPIRE server. The broker is tested against CSE objects, and a fake agent drives `/v1/register` and `/v1/assignment` with test SVIDs from an in-memory SPIFFE CA.
- **Plugin:** unit tests with a TPM simulator (`go-tpm-tools` simulator) for the credential-activation exchange; refusal table tests against a fake informer.
- **Gateway:** ext_authz decision table tests; an Envoy-in-docker test for injection and SNI checks.
- **e2e:** kind with KubeVirt, CDI with a smart-clone-capable storage class, SPIRE (server with `vmapi_tpm`, Controller Manager, node agents), the gateway and the broker; the guest image; scenarios US1–US9.

## 4. Phases

### Phase 0: spikes

**Goal.** Decide K1–K5 before building.

| Spike | Question | Done when |
|---|---|---|
| K1 | Can the provider read an ephemeral swtpm's EK public key host-side (virt-launcher, or a node helper)? Does vTPM run under arm64 TCG with `tpm-tis`? | An EK read from outside the guest, matching what the guest sees; or fallback 2 (x509pop) chosen. |
| K2 | Does the upstream tpm agent plugin complete credential activation against a server plugin built on spire-tpm-plugin's common package? | A test with the simulator passes end to end. |
| K3 | Does SPIRE ≥ 1.10 renew agent SVIDs by re-attestation with this plugin, and does refusal end the agent within `agent_ttl`? | Observed on a local SPIRE. |
| K4 | Is NetworkPolicy enforced on virt-launcher pods (masquerade) on the target CNI? Does the D11 probe catch a non-enforcing CNI? | Both shown on kind. |
| K5 | Do common agent images (a Python agent, Node.js, a coding agent CLI) run under `RootDirectory=` with the D12 directives? | Each starts and reaches the forwarder. |

**Exit.** `research.md` §R5 records a decision per spike; the spec is updated where a fallback is taken.

### Phase 1: VM layer (Part A)

**Goal.** FR-A1–A5 and FR-A7 in the core, 004 and the KubeVirt provider, with no SPIFFE knowledge.

**Exit.** Core envtest passes with gated pools and preserved conditions; a KubeVirt e2e shows `status.attestation` on an unclaimed member with an ephemeral vTPM, and a gated pool holding members until a fake attestor marks them.

### Phase 2: sandbox MVP (Part B)

**Goal.** FR-B1–B9 and FR-B11–B13: identity, jail, egress, injection; pools `warmState: Running`.

**Order.** Vertical slice first: repo, API, admission → plugin → broker register/assign → agent and forwarder → gateway CONNECT → e2e US1–US2–US4 → then tokens (US3), injection (US9), release (US6), cold start (US7), duplicates (US8), subject pinning (US5), then SC-2/SC-3 measurements and the SC-4 scan.

**Exit.** SC-1 (US1–US9), SC-2–SC-5.

### Phase 2b: suspend

FR-B10, D16; US10–US11. Depends on 004's suspend and on K3.

### Phase 3: vSphere

EK from vCenter, Q9's ephemeral-vTPM equivalent, platform egress through the provider (Q3). Its own spec revision first.

### Phase 4: delegated tokens

OIDC front door, On-Behalf-Of exchange, delegated tokens (N3), signed class policy (Q5). Its own spec revision first.

## 5. Risks carried from the spec

K1 is the critical path: Phase 1's provider work (T018–T019) waits on T001's answer, and if fallback 2 is taken, the plugin (Phase 2) changes from TPM to x509pop with the same identity shape (D3). K2 and K3 gate the plugin; K4 gates D11's platform layer; K5 gates the jail. Each spike's "done when" in §4 is its exit.
