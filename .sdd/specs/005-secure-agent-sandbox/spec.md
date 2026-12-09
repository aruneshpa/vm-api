# 005: Secure agent sandbox

| | |
|---|---|
| Spec ID | `005-secure-agent-sandbox` |
| Status | **Draft for review** (revision 1, with the user's decisions on Q1, Q2 and Q4). |
| Date | 2026-12-08 |
| Branch (this repo) | `features/secure-agent-sandbox`, on top of `features/warm-pool` (004) |
| Builds on | 004 (warm pools, claims), the core `VirtualMachine` API (`firmware.tpm`, `bootstrap.cloudInit`) |
| Implementation | **Part A** (VM layer prerequisites) in this repo and the providers. **Part B** (the sandbox itself) in a new repo, `vm-api-sandbox`, in the VM API org. |
| Prior art | firestoned/mediatore (identity broker for banlieue sandboxes), firestoned/banlieue (VM API with pools and claims), kubernetes-sigs/agent-sandbox, SPIFFE/SPIRE. See research.md. |

## 1. Summary

Spec 004 hands out a warm VM in about half a second. It stops there: the VM carries no identity, the claim records no person, and anything in the pool template is shared by every member (004 K9). For an agent running **untrusted code**, for example a coding agent that may be prompt-injected, that is not enough.

This spec delivers the rest. A user asks for an `AgentSandbox`. They get a single-use VM that:

- has **proved which VM it is** (vTPM attestation to SPIRE) before anything runs in it;
- runs the workload as a **per-sandbox, unprivileged user** in a jail, with a SPIFFE identity scoped to one sandbox, one VM and that user;
- gets **short-lived, audience-scoped tokens** on request: its own workload identity, or a token that says "this sandbox, acting for this user". The user's own credential never enters the VM;
- can reach **only allow-listed destinations**, enforced outside the guest as well as inside it;
- is **cut off within seconds** when it expires, is deleted or goes idle, and is then destroyed, never reused.

```
 user ──kubectl/API──▶ AgentSandbox ──owns──▶ VirtualMachineClaim (004) ──adopts──▶ attested warm member
                          │                                                         │ vTPM, sandbox-agent,
                          │ sandbox-broker                                          │ SPIRE agent, jail
                          ├── declares SPIRE entries (ClusterStaticEntry) ◀── node attests (TPM EK) ─┘
                          ├── issues delegated tokens (RFC 8693, act = sandbox SVID) ◀── workload (mTLS SVID)
                          └── authorizes egress ◀── sandbox-gateway ◀── workload traffic (allow-list only)
```

## 2. Goals and non-goals

**Goals**

- G1. A sandbox is ready to run an untrusted workload the moment it is handed out: attested, identified, jailed, egress-restricted.
- G2. No credential in images, templates, bootstrap data or the claim. Identity is generated in the guest or issued after attestation.
- G3. Keep 004's speed. Handing out an attested, warm (even suspended) member adds no attestation round trip to the bind.
- G4. Portable across VM API providers. KubeVirt first, vSphere next. Nothing in Part B names a provider.
- G5. Standards, not new crypto: SPIFFE IDs, SPIRE, X.509-SVIDs and JWT-SVIDs, OAuth 2.0 Token Exchange (RFC 8693), OIDC discovery.
- G6. Kubernetes-native control: the Kubernetes API is the front door; RBAC, audit and admission policy apply.

**Non-goals (v1)**

- N1. Measured boot or remote attestation of the host. A vTPM proves *which VM*, not *that the hypervisor is honest*. The hypervisor stays in the trusted computing base (§9, T7).
- N2. Interactive shells. There is no sshd and no exec path into a sandbox (D9). Logs and an exit status come back through the broker.
- N3. A hosted login front door for users outside Kubernetes, and On-Behalf-Of exchange with an upstream IdP. Both are Phase 3 (D6).
- N4. Confidential computing (SEV-SNP, TDX). The design should not preclude it (§12, Q7).
- N5. Multi-cluster or cross-namespace pools (004 keeps pools namespaced).

## 3. Layering

The boundary rule, taken from banlieue's ADR-0097 because it is right: **a feature that means something for a VM nobody has claimed belongs to the VM API; a feature that needs a subject, a token or an agent belongs to the consumer.**

| Concern | Layer | Why |
|---|---|---|
| A vTPM per VM, and publishing its endorsement key before any claim | VM API core + providers (Part A) | It is a property of the VM. Only the provider can read it host-side. |
| Letting another controller mark a member "attested", and pools handing out only such members | VM API core + 004 (Part A) | Pools already decide "ready for claim"; this generalizes it (Pod readiness gates). |
| `Releasing` phase, `maxMemberAge`, single use | 004 (done) | Useful without any broker. |
| Who the sandbox is for, tokens, SPIFFE entries, the jail, egress policy | `vm-api-sandbox` (Part B) | Only a broker knows a subject. |

So the VM API learns nothing about SPIFFE, users or tokens. It learns three generic things (A1–A3) that any attestation consumer could use.

## 4. Decisions

Each decision says where it agrees with or departs from mediatore (M) and banlieue (B), and why.

| ID | Decision | Rationale |
|---|---|---|
| D1 | **A sandbox is a 004 claim plus a broker, not a new VM kind.** `AgentSandbox` owns exactly one `VirtualMachineClaim`. | Reuses 004's bind, power, idle and release machinery. M does the same with banlieue claims. |
| D2 | **Attest before hand-out, not after bind.** A sandbox pool hands out only members that have already attested (readiness gate `Attested`, A2–A3). | Keeps G3: the bind is still one patch. M and B do the same (B ADR-0043). Cold start (004 D7) still works: a cold-started VM is bound first but gets **no** identity until it attests (D3), and is released if it does not attest within `attestTimeout`. Speed degrades, security does not. |
| D3 | **Identity is two-level SPIFFE.** The VM's SPIRE agent attests as the node (`.../agent/tpm/<ek-hash>`). At bind, the broker declares one workload entry: `spiffe://<td>/ns/<ns>/sandbox/<name>`, parent = that node, selector = the sandbox's Linux uid, X.509-SVID TTL ≤ 15 min. | One sandbox, one VM, one user: an SVID can't be used from another VM (wrong parent) or by another process on the same VM (wrong uid). Same as M ADR-0004/0011. |
| D4 | **The broker writes SPIRE entries as Kubernetes objects** (`ClusterStaticEntry`, SPIRE Controller Manager), fenced by an admission policy to the sandbox ID prefix and to agent-ID parents. It holds no SPIRE admin credential. | Least privilege, Kubernetes audit. Same as M ADR-0006. |
| D5 | **Two kinds of token.** (a) *Workload tokens*: JWT-SVIDs from the SPIRE Workload API, verifiable through SPIRE's OIDC discovery provider. They say "this sandbox". (b) *Delegated tokens*: issued by the broker's STS per RFC 8693, `sub` = the user, `act.sub` = the sandbox SPIFFE ID, one audience, TTL ≤ 15 min and never beyond the sandbox's expiry. | **Departs from M**, which mints everything through its own STS. Workload identity needs no new issuer: clouds and many services already federate with SPIRE's OIDC endpoint. An STS is needed only to say "for this user". Less code with signing keys, smaller attack surface. |
| D6 | **The Kubernetes API is the front door.** A user (or a service) creates an `AgentSandbox` with their own Kubernetes credentials. An admission policy pins `spec.subject` to the API server's authenticated user, unless the caller is an allow-listed front door. | **Departs from M**, whose front door is an HTTP API taking an Entra token. The API server already authenticates (OIDC, certs, service accounts), authorizes (RBAC) and audits; reusing it removes a public endpoint from v1. Cost: no upstream user token is available, so On-Behalf-Of exchange is not possible in v1. Phase 3 adds an optional front door that receives the user's token, for downstreams that require OBO. |
| D7 | **Admins define `SandboxClass`; users create `AgentSandbox`.** A class names the pool, the egress allow-list, the audiences a sandbox may ask for, the maximum TTL and the token backends. A sandbox picks a class and narrows it, never widens it. | Mirrors 004's pool/claim split and StorageClass. Policy lives with the admin; the user's object stays small. M uses signed policy bundles (notaio); a Kubernetes object under RBAC is enough for v1, and signing can be layered on later (Q5). |
| D8 | **Egress is deny-by-default in two places.** (1) Outside the guest, by the platform: the VM can reach only the sandbox gateway and the broker relay. KubeVirt: a `NetworkPolicy` on the VM's virt-launcher pod. vSphere: a distributed-firewall or VPC rule, through the provider. (2) Inside the guest: the jail's cgroup-BPF filter lets the workload reach only the gateway. The gateway allows only the class's destinations, per sandbox SVID. | **Improves on M**, whose outside-the-guest enforcement is still undecided (its ADR-0010, threat R-48). In-guest rules alone fall to a guest-root escape. KubeVirt VMs on the pod network get NetworkPolicy for free. |
| D9 | **No inbound path.** No sshd, no exec, no guest-agent file or exec channel from the sandbox side; the image disables them. SSH key propagation is rejected for sandbox pools (A4). | Same as M ADR-0009. An agent sandbox is driven by its workload spec, not by logins. |
| D10 | **The jail is a systemd transient unit** under the per-sandbox user: `NoNewPrivileges`, `ProtectSystem=strict`, `PrivateTmp`, `PrivateDevices`, `ProtectKernel*`, `RestrictAddressFamilies`, `SystemCallFilter`, `IPAddressDeny=any` plus `IPAddressAllow=<gateway>`. nsjail or Landlock is optional hardening. | **Departs from M** (nsjail first). systemd is in every supported image, its properties are declarative and auditable, and its cgroup-BPF IP filter can't be undone by an unprivileged process. The VM is the real isolation boundary: it is single-use (004 D5), so a jail escape is confined to this sandbox's VM, still behind the platform egress rule (D8). |
| D11 | **Suspend is supported.** A suspended sandbox keeps its SPIRE entries; the broker refuses tokens and the gateway denies traffic while it is suspended. On resume the agent re-fetches SVIDs before the workload's next token request succeeds. | **Departs from M**, which never suspends. Suspend is 004's latency advantage. The risks M implies (SVIDs expire during suspend; a member suspended before it attests) are handled: SVIDs are re-fetched, and 004 suspends a member only after it is ready for claim, which in a sandbox pool includes `Attested` (A3). |
| D12 | **Activity comes from the broker.** Each token issued and each request the gateway allows renews the claim's idle Lease (004 FR-5). | The guest has no route to the Kubernetes API (D8), so it can't renew the Lease itself. Token use and egress are the best evidence of activity anyway. |
| D13 | **Release cuts off first, then destroys.** On expiry, deletion or the claim's `Releasing` phase: stop issuing, mark the gateway deny, delete the SPIRE entries, then delete the claim (004 FR-4.10 destroys the VM). | Same order as M. The gateway and broker deny immediately; only already-issued tokens live on, for at most their ≤ 15 min TTL (T3). |
| D14 | **The subject lives on `AgentSandbox`, not on the claim.** | Decided in 004's round 4. A subject means something only to the broker, which owns the claim. |
| D17 | **Credential injection at the gateway is in the MVP** (decided by the user, 2026-12-08). A class declares *upstream aliases*: the workload calls `https://<alias>.sandbox.internal` (for example a model API base URL) with no credential; the gateway, outside the VM, terminates TLS for the alias, checks the sandbox SVID, adds the real credential from a Secret, and forwards to the upstream over TLS. | Agent workloads almost always need a model API key. Injecting it outside the VM keeps it out of the guest entirely, which closes most of T1. **Departs from M**, whose in-guest proxy swaps a phantom token for the real credential, so the credential enters the VM (its R-16). |
| D15 | **Workloads are OCI images by digest**, run rootless under the per-sandbox user. | Reproducible and auditable. Tags are rejected. Same as B (images by digest). |
| D16 | **Attestation is pluggable, with one v1 method per provider.** The VM layer publishes *attestation material* (A1); the broker turns it into a SPIRE node registration. v1 uses TPM endorsement-key attestation where the provider can read the EK host-side. | The EK path differs per platform, and for KubeVirt it is not yet confirmed (R1, Phase 0). The contract does not hard-code one method. |

## 5. Architecture

**Components (Part B, repo `vm-api-sandbox`, Go, controller-runtime):**

| Component | Runs | Does |
|---|---|---|
| `sandbox-broker` | Control-plane Deployment, leader-elected | Reconciles `AgentSandbox` and `SandboxClass`; marks members `Attested`; declares SPIRE entries; serves the sandbox-facing API over SPIFFE mTLS (`/v1/assignment`, `/v1/token`, `/v1/report`); runs the STS; renews idle Leases. |
| `sandbox-gateway` | Deployment on the sandbox network segment | Envoy, ext_authz to the broker: allows a request only if the client SVID's sandbox is `Running` and the destination is in its class allow-list. Also relays the guest to the broker and the SPIRE server, its only control-plane route. |
| `sandbox-agent` | In the image, root, systemd | Reports readiness after the SPIRE agent attests; fetches its assignment; creates the per-sandbox user; starts the workload in the jail; reports exit and logs. Never holds a user token. |
| SPIRE | Existing install (server, agent in the image, Controller Manager, OIDC discovery provider) | Node attestation, SVID issuance, JWKS for workload tokens. |

**Trust boundaries:**

- The broker, gateway, SPIRE server and the VM API controllers are trusted.
- The guest's root (`sandbox-agent`, SPIRE agent) is trusted only until the workload starts. After that, assume a determined workload may reach guest root (T4). Everything it could then steal is scoped to this one VM and sandbox.
- The workload is hostile.

## 6. API (Part B, group `sandbox.vm-api.io/v1alpha1`)

```go
// SandboxClass: admin-owned, namespaced, like a pool.
type SandboxClassSpec struct {
    PoolRef            LocalObjectReference   // a 004 pool with readinessGates [Attested]
    TrustDomain        string                 // SPIFFE trust domain
    MaxTTL             metav1.Duration        // sandbox lifetime cap
    AttestTimeout      metav1.Duration        // default 2m; cold starts that don't attest are released
    Egress             []EgressRule           // host or CIDR, ports; deny by default
    Audiences          []AudienceRule         // audiences a sandbox may request, and the backend for each
    AllowedImages      []string               // digest-pinned registry prefixes
    IdleTimeout        *metav1.Duration       // passed to the claim (004 FR-5)
    Upstreams          []UpstreamAlias        // D17: alias, upstream URL, credential Secret ref, header
}

// AgentSandbox: user-owned. Spec is immutable except operatingMode.
type AgentSandboxSpec struct {
    ClassRef      LocalObjectReference
    Subject       Subject                 // {issuer, id}; pinned by admission (FR-B2)
    TTL           metav1.Duration         // <= class MaxTTL, counted from bind
    Workload      Workload                // image@sha256, args, env (no secrets), restartPolicy
    Audiences     []string                // subset of the class's
    OperatingMode OperatingMode           // Running | Suspended, copied to the claim
}
type AgentSandboxStatus struct {
    Phase          SandboxPhase          // Pending | Attesting | Running | Suspended | Releasing | Failed | Completed
    ClaimName      string                // write-once
    VirtualMachine string                // write-once
    SPIFFEID       string
    BoundAt, ExpiresAt *metav1.Time
    Conditions     []metav1.Condition    // Bound, Attested, IdentityIssued, WorkloadStarted, Ready
    ExitCode       *int32
}
```

**Sandbox-facing API** (broker, SPIFFE mTLS only, reachable only through the gateway relay):

| Endpoint | Caller (SVID) | Returns |
|---|---|---|
| `POST /v1/assignment` | node | The sandbox assigned to this VM (name, uid, workload, audiences), once bound. 404 while unclaimed. |
| `POST /v1/token` | sandbox | A delegated token for one allowed audience (D5b). 409 while suspended, 410 once releasing. |
| `POST /v1/report` | node | Workload started, exit code, a bounded log tail. |

Workload tokens (D5a) come from the SPIRE Workload API inside the guest, not from the broker.

## 7. Functional requirements

### Part A: VM layer (this repo, the providers)

- **FR-A1 Attestation material.** The provider contract gains an optional `status.attestation` on the provider object, mirrored by the core onto `VirtualMachine.status.attestation`:
  - `tpm.ekPublicKey` (PEM), `tpm.ekCertificate` (PEM, optional), `tpm.ekHash` (SHA-256 of the public key);
  - published before the VM is claimed, as soon as the vTPM exists;
  - read host-side by the provider, never from guest-writable data. Where a platform offers only a guest-reported EK, the provider must mark it `source: GuestReported` so a consumer can refuse it.
  - It requires `firmware.tpm: true`. KubeVirt: Phase 0 confirms how (R1). vSphere: the VM's vTPM EK certificate, issued by vCenter.
- **FR-A2 Foreign conditions survive.** The core stops overwriting VM conditions it does not own. Today it rewrites the whole list with a merge patch (`virtualmachine_controller.go:373,430`). It must preserve condition types it does not set, under an optimistic lock (or server-side apply with `listType=map`, key `type`). Without this, another controller cannot publish `Attested`.
- **FR-A3 Pool readiness gates.** `VirtualMachineWarmPool.spec.readinessGates: [{conditionType}]`. A member is ready for claim (004 FR-4.3) only when every gate condition is `True`, and `warmState: Suspended` suspends only members that are ready for claim, so a member is never suspended before it attests. A gate nothing has published for `memberReadyTimeout` replaces the member (004 FR-4.3), and the pool reports `Ready=False/ReadinessGateAbsent` so the cause is visible.
- **FR-A4 Sandbox template hygiene.** A pool with any readiness gate rejects, in the provider template's CEL and the generic template's CEL, SSH keys and SSH propagation, and the KubeVirt provider rejects `QemuGuestAgent` propagation. 004 K9's rule (no credentials in bootstrap data) is stated in the user guide and checked by the broker on the referenced Secret's keys as a heuristic.
- **FR-A5 Already in 004:** `Releasing` phase, `maxMemberAge`, single use, the claim finalizer.

### Part B: the sandbox (`vm-api-sandbox`)

- **FR-B1 Bind.** The broker creates the claim (`poolRef` from the class, `operatingMode`, idle timeout, `lifecycle.shutdownTime` = bind time + TTL). Phase `Pending` → `Attesting` → `Running`. A member bound warm is already `Attested`, so `Attesting` is skipped. A cold start that is not `Attested` within `attestTimeout` is released, with `Failed/AttestationTimeout`.
- **FR-B2 Subject pinning.** A ValidatingAdmissionPolicy on `AgentSandbox` create: `spec.subject.id` must equal `request.userInfo.username` minus the configured per-issuer prefix, and `spec.subject.issuer` must be the issuer configured for that prefix; the caller may differ only if it is a listed front-door service account. The spec is immutable except `operatingMode`.
- **FR-B3 Attested readiness.** For each unclaimed member of a class's pool with `status.attestation.tpm`, the broker declares the SPIRE node registration from the EK (FR-A1) and, once the SPIRE agent on that VM has attested and the agent calls `/v1/assignment` with a node SVID whose EK hash matches the VM's, sets the VM condition `Attested=True`. A duplicate EK across VMs is refused, and both VMs are marked `Attested=False/DuplicateEK`.
- **FR-B4 Identity.** At bind, the broker declares the sandbox entry (D3). It deletes it first on release (D13).
- **FR-B5 Assignment and jail.** The agent fetches the assignment, creates user `sb-<12 hex of sha256(issuer|id|sandbox UID)>`, pulls the image by digest through the gateway, and starts the jail (D10). Nothing from the assignment is a secret.
- **FR-B6 Tokens.** Workload tokens via the SPIRE Workload API (D5a). Delegated tokens via `/v1/token` (D5b): one audience from the sandbox's list, `exp` ≤ 15 min and ≤ `expiresAt`, `act.sub` = the SVID's SPIFFE ID, signed by the broker STS whose JWKS is published at a stable issuer URL. Every issue is audited (subject, sandbox, audience, jti).
- **FR-B7 Egress.** The gateway authorizes per request (D8). The platform rule is created by the broker per class (KubeVirt: a NetworkPolicy selecting the pool's virt-launcher pods; vSphere: through the provider, Q3). A DNS name in the allow-list is resolved at the gateway, never in the guest.
- **FR-B8 Activity.** Token issues and allowed gateway requests renew the claim's Lease, at most once per 10 s per sandbox (D12).
- **FR-B9 Suspend and resume.** `operatingMode` is copied to the claim. While `Suspended`, `/v1/token` returns 409 and the gateway denies. On resume, the agent re-fetches SVIDs; the sandbox is `Running` again once it has.
- **FR-B10 Release.** D13's order, each step idempotent, driven by a finalizer on `AgentSandbox`. Triggers: TTL, deletion, the claim's `Releasing` or `Failed`, workload exit with `restartPolicy: Never` (phase `Completed`).
- **FR-B12 Credential injection (D17).** For each class upstream alias, the gateway serves `<alias>.sandbox.internal` with a certificate from a sandbox-local CA that the image trusts, authorizes the client SVID, strips any credential header the workload sent, injects the credential from the referenced Secret (read only by the gateway), and forwards over TLS to the upstream. The Secret is never readable by the broker's sandbox-facing API or by any guest. Each injected request counts as activity (FR-B8) and is audited without the credential.
- **FR-B11 Observability.** Events and metrics: time to `Running`, attestation failures, tokens issued per audience, gateway denies, cut-off latency.

## 8. Flows

**Hand-out (warm, attested member).**
1. The pool stamps a member from the sandbox image. It boots. The provider publishes the EK (FR-A1).
2. The broker declares the node registration (FR-B3). The SPIRE agent in the guest attests with the vTPM.
3. `sandbox-agent` calls `/v1/assignment` with its node SVID. The broker checks the EK hash and sets `Attested=True`. The pool now counts the member ready for claim, and may suspend it.
4. A user creates an `AgentSandbox`. Admission pins the subject. The broker creates the claim; 004 binds and resumes the member (about 0.6 s on KubeVirt today, §10 SC-2).
5. The broker declares the sandbox entry. The agent's next `/v1/assignment` returns the assignment; it creates the user, starts the jail, and the SPIRE agent issues the sandbox SVID to that uid.
6. The workload calls `/v1/token` or the Workload API as needed. Its traffic goes only to the gateway.

**Release.** Expiry or delete → phase `Releasing` → broker stops issuing and marks the gateway deny → deletes the sandbox entry → deletes the claim → 004 reports `Releasing` and destroys the VM → the broker removes its finalizer.

## 9. Threats

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| T1 | The workload exfiltrates a token or API key. | Tokens are single-audience and live ≤ 15 min; the gateway allows only listed destinations; the user's credential never enters the VM; long-lived API keys are injected at the gateway and never enter the VM (D17). | A token sent to an allowed destination is usable there until it expires. An injected key can be *used* by the workload through its alias for the sandbox's lifetime, within the class's egress rules, but not stolen. |
| T2 | A prompt-injected agent misuses what it is allowed to do. | Narrow audiences and egress per class; audit of every token. | Inherent: the sandbox can do what its class allows, for its TTL. |
| T3 | Revocation is not instant. | Broker and gateway deny on release immediately. | Issued JWTs and SVIDs stay valid until their ≤ 15 min expiry at downstreams that don't call back. |
| T4 | The workload escapes the jail to guest root. | Single-use VM; the platform egress rule (D8) still holds; the node SVID is bound to this VM. | Guest root can read this sandbox's SVIDs and act as it until release. |
| T5 | A forged or cloned VM claims an identity. | EK read host-side; duplicate EKs refused; the broker checks the EK hash at `/v1/assignment`. | Guest-reported EKs (FR-A1) are trust-on-first-use; a class may refuse them. |
| T6 | A user creates a sandbox for someone else. | Subject pinning by admission (FR-B2). | Front-door service accounts are trusted to pin correctly. |
| T7 | The hypervisor or provider is compromised. | Out of scope (N1). | Full compromise of every sandbox on it. |
| T8 | Anyone who can create VMs in the namespace forges a pool member (004 K12). | Sandbox pools live in admin namespaces where users have no VM create right; the broker marks `Attested` only VMs it can tie to an EK and a node SVID. | Same as 004 K12 for misconfigured namespaces. |
| T9 | Credentials in the image or pool template. | K9 rule; FR-A4 rejects SSH keys; image build guide. | Not enforceable for opaque user-data (heuristic only). |

## 10. User stories and success criteria

- **US1** An admin creates a sandbox pool, a `SandboxClass`, and SPIRE. Members boot, attest, and show `Attested=True`; the pool reports them ready.
- **US2** A user creates an `AgentSandbox`. It reaches `Running` with a SPIFFE ID; the workload starts as `sb-…`.
- **US3** The workload gets a workload token (JWT-SVID) and a delegated token for an allowed audience; a disallowed audience is refused.
- **US4** The workload reaches an allowed host; a disallowed host is denied by the gateway *and* by the platform rule when the gateway is bypassed.
- **US5** A user cannot create a sandbox with another user's subject.
- **US6** On TTL expiry the broker denies within 5 s, the entry is deleted, and the VM is destroyed.
- **US7** Suspend and resume: tokens are refused while suspended; after resume the workload gets tokens again.
- **US8** A cold-started sandbox that never attests is released with `AttestationTimeout`.
- **US9** Two VMs reporting the same EK are both refused.
- **US11** The workload calls a model API through its upstream alias without holding the key; the key is absent from the VM's memory-visible files, environment and traffic.
- **US10** Idle: a sandbox making no token requests and no traffic suspends after the class idle timeout.

| ID | Criterion |
|---|---|
| SC-1 | US1–US10 pass e2e on kind with KubeVirt, SPIRE and the gateway. |
| SC-2 | Hand-out of a warm attested member to `Running` (workload started): p95 ≤ 2 s on KubeVirt, of which the bind is 004's. |
| SC-3 | Cut-off at broker and gateway: p99 ≤ 5 s after the trigger. |
| SC-4 | No credential in any image, template, bootstrap Secret, claim or `AgentSandbox` object; checked by a test that scans them. |
| SC-5 | The threat table is reviewed at each phase exit. |

## 11. Risks

| ID | Risk | Mitigation |
|---|---|---|
| R1 | **KubeVirt EK access is unconfirmed.** KubeVirt's persistent vTPM is backed by swtpm; whether an EK certificate is created and whether the provider can read the EK public key host-side, without the guest, is unknown. The provider's tests already show `tpm-crb` unsupported under arm64 emulation. | Phase 0 spike. Fallbacks, in order: read the swtpm state from the virt-launcher pod; a host-side helper; a guest-reported EK marked `GuestReported` (TOFU at first boot, before any workload exists). |
| R2 | **SPIRE TPM node attestation is a community plugin** (spire-tpm-plugin), and its server side expects a CA bundle or an EK-hash allow-list on the server's filesystem. | Phase 0: confirm a mode the broker can drive through Kubernetes objects (for example a CA per provider, or a sidecar that syncs EK hashes from VM status). Otherwise x509pop with a provider-signed CSR. |
| R3 | **Re-attestation after a long suspend.** If the agent's own SVID expires while suspended, the agent must re-attest; whether the TPM plugin supports re-attestation is unconfirmed. | Phase 0; else agent SVID TTL above the class's maximum suspend, or release on resume failure. |
| R4 | **Platform egress is per provider.** NetworkPolicy covers KubeVirt on the pod network (CNI must enforce it); vSphere needs a provider-specific rule. | Provider contract item, Q3. Until a provider supports it, the class reports `EgressEnforcement=GuestOnly`. |
| R5 | **Scope.** This is a large feature set. | Phases (§12). Phase 1's MVP is identity, jail and egress allow-list only. |
| R6 | **Naming.** `AgentSandbox` is also mediatore's kind, and `Sandbox` is kubernetes-sigs/agent-sandbox's. | Different API group; revisit before beta (Q6). |

## 12. Phases

| Phase | Scope | Exit |
|---|---|---|
| 0 | Spikes: KubeVirt EK (R1), SPIRE TPM attestation mode (R2), re-attestation (R3), NetworkPolicy on virt-launcher (R4). | A research note with a decision per risk. |
| 1 (VM layer) | FR-A1–A4 in the core, 004, and the KubeVirt provider. | envtest plus a KubeVirt e2e showing `status.attestation` and a gated pool. |
| 2 (MVP) | `vm-api-sandbox`: broker, agent, gateway, `SandboxClass`, `AgentSandbox`, FR-B1–B12 with workload tokens, the STS and credential injection. | SC-1–SC-5. |
| 3 | An optional HTTP front door with OBO exchange, signed class policy, vSphere. | Its own spec revision. |

## 13. Open questions for the user

- ~~Q1~~ Decided (user, 2026-12-08): a new `vm-api-sandbox` repo in the VM API org.
- ~~Q2~~ Decided (user, 2026-12-08): the Kubernetes API is the v1 front door; OBO deferred to Phase 3.
- Q3. vSphere egress: provider-created distributed-firewall rules, or leave it to the platform admin?
- ~~Q4~~ Decided (user, 2026-12-08): credential injection is in the MVP (D17).
- Q5. Do class policies need signing (as mediatore's notaio) in v1, or is RBAC on `SandboxClass` enough?
- Q6. The kind name.
- Q7. Confidential VMs later: keep the attestation contract (FR-A1) open for SEV-SNP/TDX reports?

## 14. Review log

| Round | Findings | Changes |
|---|---|---|
| — | — | — |
