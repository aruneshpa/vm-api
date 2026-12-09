# 005: Secure agent sandbox

| | |
|---|---|
| Spec ID | `005-secure-agent-sandbox` |
| Status | **Draft for review, revision 2.** Round 1 addressed (§16). |
| Date | 2026-12-08 |
| Branch (this repo) | `features/secure-agent-sandbox`, on top of `features/warm-pool` (004) |
| Builds on | 004 (warm pools, claims), the core `VirtualMachine` API (`firmware.tpm`, `bootstrap.cloudInit`) |
| Implementation | **Part A** (VM-layer prerequisites) in this repo and the providers. **Part B** (the sandbox) in a new repo, `vm-api-sandbox`, in the VM API org (decided by the user). |
| Prior art | firestoned/mediatore (identity broker for banlieue sandboxes), firestoned/banlieue, kubernetes-sigs/agent-sandbox, SPIFFE/SPIRE, spiffe/spire-tpm-plugin. See research.md. |

## 1. Summary

Spec 004 hands out a warm VM in about half a second. It stops there: the VM carries no identity, the claim records no person, and anything in the pool template is shared by every member (004 K9). For an agent running **untrusted code**, for example a coding agent that may be prompt-injected, that is not enough.

This spec delivers the rest. A user creates an `AgentSandbox` and gets a single-use VM that:

- has **proved which VM it is**, by vTPM attestation checked against the live VM API object, before anything runs in it;
- runs the workload as an **unprivileged, per-sandbox user in a jail** that holds **no credential at all**: no SVID, no key, no token at rest;
- reaches the outside **only through a forwarder outside the jail**, which holds the sandbox's SPIFFE identity and speaks mTLS to a gateway;
- can call **allow-listed destinations only**, enforced by the platform as well as inside the guest;
- calls model and other APIs through **aliases whose credentials are injected at the gateway**, outside the VM;
- gets **short-lived workload tokens only for the audiences its class allows**;
- is **cut off within seconds** when it ends, then destroyed and never reused.

```
                         Kubernetes API (front door, RBAC, admission)
                                      │
 user ── AgentSandbox ──▶ sandbox-broker ── owns ──▶ VirtualMachineClaim (004) ──▶ attested warm member
                             │    ▲                                                   │
            ClusterStaticEntry    │ /v1/assignment (node SVID)                        │ guest:
                             ▼    │                                                   │  sandbox-agent (root)
                      SPIRE server ◀── vmapi_tpm node attestation (EK checked ────────┤  SPIRE agent
                      + vmapi_tpm      against the VM API object)                     │  forwarder (own uid, holds SVID)
                        plugin                                                        │  jail (workload uid, no credential)
                                                                                      │
 allow-listed hosts ◀── TLS ── sandbox-gateway ◀── mTLS (sandbox SVID) ── forwarder ◀─┘ loopback only
 model API (key injected) ◀──┘   (only route out; platform NetworkPolicy denies all else)
```

## 2. Goals and non-goals

**Goals**

- G1. A sandbox is ready for an untrusted workload the moment it is handed out: attested, identified, jailed, egress-restricted.
- G2. No credential in images, templates, bootstrap data, claims or sandbox objects, and none inside the jail. Identity is generated in the guest or issued after attestation; API keys never enter the VM.
- G3. Keep 004's speed: handing out an attested warm member adds no attestation round trip to the bind.
- G4. Portable across VM API providers. KubeVirt first, vSphere next. Part B names no provider; Part A has one item per provider.
- G5. Standards, not new crypto: SPIFFE IDs, SPIRE, X.509- and JWT-SVIDs, TLS, OIDC discovery.
- G6. Kubernetes-native control: the Kubernetes API is the front door (decided by the user); RBAC, audit and admission policy apply.

**Non-goals (v1)**

- N1. Measured boot or remote attestation of the host. A vTPM proves *which VM*, not *that the hypervisor is honest* (T7).
- N2. Interactive shells or any inbound path (D9). Logs and an exit status come back through the broker.
- N3. Tokens that say "this sandbox, acting for this user" (delegated tokens). They need proof of the user, which the Kubernetes front door cannot provide; Phase 4 adds them with an OIDC front door and On-Behalf-Of exchange (D5).
- N4. Confidential computing (SEV-SNP, TDX). The attestation contract stays open for it (Q7).
- N5. Cross-namespace pools (004 keeps pools namespaced).

## 3. Layering

The boundary rule, from banlieue's ADR-0097: **a feature that means something for a VM nobody has claimed belongs to the VM API; a feature that needs a subject, a token or an agent belongs to the consumer.**

| Concern | Layer |
|---|---|
| A vTPM per VM, ephemeral where asked; publishing its endorsement key before any claim | VM API core + providers (Part A) |
| Letting another controller publish a VM condition, and pools handing out only gated members | VM API core + 004 (Part A) |
| `Releasing` phase, `maxMemberAge`, single use | 004 (done) |
| Who a sandbox is for, SPIFFE entries, node attestation, the jail, forwarder, gateway, egress policy, injected credentials | `vm-api-sandbox` (Part B) |

The VM API learns nothing about SPIFFE, users or tokens.

## 4. Decisions

M = mediatore, B = banlieue. Each decision says where it departs and why.

| ID | Decision | Rationale |
|---|---|---|
| D1 | **A sandbox is a 004 claim plus a broker,** not a new VM kind. `AgentSandbox` owns exactly one `VirtualMachineClaim`. | Reuses 004's bind, power, idle and release. M does the same. |
| D2 | **Attest before hand-out.** A sandbox pool hands out only members whose `Attested` readiness gate is `True` (FR-A3). A cold-started VM is bound first but gets no identity until it attests, and is released if it does not attest within `attestTimeout`. Classes should set `coldStart: Disallowed` unless that latency is acceptable. | Keeps the bind one patch (G3). Same as M and B. |
| D3 | **Two-level SPIFFE identity, keyed by UIDs.** The node is `spiffe://<td>/spire/agent/vmapi_tpm/<ns>/<vm-uid>` (D4). At bind the broker declares one workload entry `spiffe://<td>/sandbox/<ns>/<sandbox-uid>`, parent = that node, selector = the **forwarder's** uid, X.509-SVID TTL 5 min. | UIDs, not names: a re-created sandbox or VM with the same name never inherits an identity. The workload's uid gets no entry: the jail holds no SVID (D8). |
| D4 | **A VM API–aware SPIRE server node attestor,** `vmapi_tpm`. It speaks spire-tpm-plugin's agent protocol (TPM credential activation against the EK) and then, instead of reading files, checks the EK against the Kubernetes API: a `VirtualMachine` in a namespace some `SandboxClass` serves, not deleting, whose `status.attestation.tpm.ekHash` matches and was reported by the provider. Re-attestation succeeds only while that VM still exists with the same EK. Its selectors are the namespace, the VM UID and the pool. | spire-tpm-plugin admits an EK only from files in `ca_path` or `hash_path` on the server's filesystem. On KubeVirt the swtpm CA is per VM and self-made, so only a hash allow-list could work, and whatever writes it can admit any TPM and forgets deleted VMs. The plugin replaces a privileged file writer with a read of the live object. **Departs from M** (CA path). |
| D5 | **v1 tokens: workload JWT-SVIDs, audience-limited by the forwarder.** The workload asks the forwarder's loopback token endpoint for one audience; the forwarder fetches a JWT-SVID from the Workload API only if the audience is in the sandbox's list, with TTL ≤ 5 min and ≤ the sandbox's remaining life. Federations must trust the full SPIFFE ID (including the sandbox UID), never the trust domain alone. **No delegated user tokens in v1** (N3). | The SPIRE Workload API mints JWT-SVIDs for any audience the caller names, so the workload must not reach it. A broker-run STS asserting `sub` with no proof of the user would be an impersonation authority for every cluster user; it waits for an OBO front door (Phase 4). **Departs from M** (own STS for everything). |
| D6 | **The Kubernetes API is the front door** (decided by the user). Users create, read and delete their own `AgentSandbox` with their Kubernetes credentials; admission pins the subject on create and the caller on update and delete (FR-B2). Users get no `list` or `watch`. | Reuses API-server authn, RBAC and audit, and removes a public endpoint from v1. **Departs from M** (HTTP front door with Entra tokens). |
| D7 | **Admins define `SandboxClass`; users create `AgentSandbox`.** A class names the pool, egress allow-list, audiences, upstream aliases, allowed images and limits. A sandbox narrows a class, never widens it. | Mirrors 004's pool and claim split. RBAC on the class is enough for v1; signed policy can be layered on (Q5). M uses signed bundles. |
| D8 | **The jail holds nothing and reaches only the forwarder.** The forwarder runs outside the jail as its own per-sandbox uid, holds the sandbox SVID, and offers three loopback listeners to the jail: an HTTP CONNECT proxy for allow-listed hosts, plain-HTTP alias endpoints (D10), and the token endpoint (D5). It forwards everything over mTLS to the gateway. | Ordinary clients (`pip`, model SDKs) can't present an SVID; a forwarder can. Keeping the SVID in another uid means a jail escape to the workload uid gains nothing. Same shape as M ADR-0028; **departs** by putting the forwarder in its own uid (M runs it as the workload's uid, its R-16). |
| D9 | **No inbound path.** No sshd, no serial getty, no guest-agent exec or file channel. In sandbox namespaces users and the broker get no `pods/exec`, `pods/attach`, `pods/portforward`, and no KubeVirt `console`, `vnc`, `portforward`, `usbredir`, `addvolume` or `removevolume` subresources. The template rejects SSH keys, SSH propagation and volume hotplug (FR-A4). | Between attestation and hand-out the member must be untouchable, or a tamperer could plant code in an attested VM. Same goal as M ADR-0009, covering the KubeVirt paths too. |
| D10 | **Credentials are injected at the gateway, never in the VM** (decided by the user: in the MVP). A class declares *upstream aliases*. The workload calls `http://<alias>.sandbox.internal` on loopback with no credential; the forwarder carries the request over mTLS to the gateway's inject listener; the gateway authorizes the sandbox, strips credential headers, adds the key from a Secret only the gateway can read, and originates TLS to the upstream. | Agents almost always need a model API key; this keeps it out of the guest entirely. No sandbox CA and no TLS interception: plain HTTP stays on the guest's loopback. Same shape as M ADR-0040, which also mints no CA. |
| D11 | **Egress is deny-by-default in three places.** (1) Platform: the sandbox namespace runs only sandbox VMs and has a default-deny `NetworkPolicy` (`podSelector: {}`, ingress and egress); one rule lets pods labelled `kubevirt.io: virt-launcher` reach only the gateway (in its own namespace) and SPIRE through it. (2) Guest: per-uid nftables lets the workload uid reach only the forwarder's loopback ports, and the forwarder uid only the gateway. (3) Gateway: only the class's destinations, per sandbox. Before reporting ready, the agent **probes** a denied canary address as root; if it connects, the platform rule is not enforced and the member is not marked `Attested` unless the class allows `egressEnforcement: GuestOnly`. | In-guest rules fall to a guest-root escape; the platform rule does not. KubeVirt labels every VM pod `kubevirt.io=virt-launcher` itself, so no provider change is needed. Enforcement is measured, not declared. **Improves on M**, whose outside-the-guest enforcement is undecided (its ADR-0010). |
| D12 | **The jail is a systemd system unit with `User=`** the workload uid: `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`, `PrivateDevices`, `ProtectKernelTunables/Modules/Logs`, `ProtectProc=invisible`, `ProcSubset=pid`, `RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX`, `SystemCallFilter` denying io_uring, `InaccessiblePaths` for the SPIRE and agent sockets, plus `IPAddressDeny=any`/`IPAddressAllow=127.0.0.0/8` as a second layer to nftables. The agent checks that a denied connect fails before starting the workload. | systemd is in every supported image and its properties are declarative. IP filters alone are not port-precise and are a no-op without cgroup eBPF, hence nftables first and the self-check. AF_VSOCK and AF_NETLINK are denied, so the workload can't reach the host channel. **Departs from M** (nsjail), with its `/proc` isolation and socket-family limits kept. |
| D13 | **The vTPM is ephemeral in sandbox pools.** Part A adds `firmware.tpmPersistence: Persistent \| Ephemeral` (default `Persistent`, today's behaviour). Sandbox classes require `Ephemeral`. | A persistent vTPM keeps its EK seed on a PVC that anyone with PVC or snapshot rights could copy and replay, re-attesting as the agent (the plugin allows re-attestation). An ephemeral TPM's state lives only with the running VM, and a single-use sandbox never needs it across a cold reboot. |
| D14 | **Activity is reported by the gateway.** Each allowed request through the gateway renews the claim's idle Lease, at most once per 10 s per sandbox (004 FR-5). | The guest has no route to the Kubernetes API. The gateway, not the broker, renews, so a broker outage does not idle-suspend every sandbox. |
| D15 | **Release cuts off first, then destroys.** On TTL, deletion, workload exit or the claim's `Releasing`/`Failed`: the gateway and broker deny the sandbox at once; the broker deletes the workload entry; then deletes the claim, and 004 destroys the VM; the `vmapi_tpm` plugin refuses that node from then on. | The gateway is the authoritative cut-off and acts in seconds. SPIRE-side removal is best effort, bounded by the 5 min SVID TTL; nothing an SVID unlocks still accepts it once the gateway denies, except outside federations, bounded by D5's TTL. |
| D16 | **Suspend is supported, in Phase 2b.** A suspended sandbox keeps its entries; the forwarder's token endpoint and the gateway refuse it while suspended. On resume the agent re-syncs the clock through the gateway, the SPIRE agent re-attests if its SVID lapsed (allowed while the VM exists), and the sandbox is `Running` once the forwarder has a fresh SVID. MVP sandbox pools use `warmState: Running`. | Suspend is 004's latency advantage, but it adds clock, re-attestation and readiness-gate interactions. Phasing it keeps the MVP small. **Departs from M**, which never suspends. |
| D17 | **The subject lives on `AgentSandbox`, not on the claim.** | Decided in 004 round 4. |
| D18 | **Workloads are OCI images by digest,** from the class's allowed prefixes, pre-pulled into the member at boot before it is marked `Attested`. | Reproducible and auditable; pre-pulling keeps the image pull out of hand-out latency (SC-2). |
| D19 | **The SPIRE footprint is fenced.** The broker writes only `ClusterStaticEntry` objects; a ValidatingAdmissionPolicy limits them to the `sandbox/` path, `vmapi_tpm` agent parents, the sandbox SPIRE class, and forbids `admin`, `downstream`, `dnsNames`, `federatesWith` and `storeSVID`. Node eviction is done by a separate evictor with a SPIRE authorization policy that allows only agent eviction (Phase 0, K3). | Least privilege; the broker can't mint arbitrary identities. Same idea as M ADR-0006. |

## 5. Architecture

**Components (Part B, repo `vm-api-sandbox`, Go, controller-runtime):**

| Component | Runs as | Does |
|---|---|---|
| `sandbox-broker` | Deployment, leader-elected | Reconciles `SandboxClass` and `AgentSandbox`; creates claims; marks members `Attested`; declares workload entries; serves `/v1/assignment` and `/v1/report` over SPIFFE mTLS; drives release. Reads no Secrets. |
| `sandbox-gateway` | Deployment in its own namespace | Envoy with ext_authz to a local authorizer fed by the broker's view of sandbox states (cached; it keeps denying when stale). CONNECT for allow-listed hosts, inject listener for aliases, relay to the broker and SPIRE server, time source. Holds the upstream Secrets. Renews idle Leases (D14). |
| `vmapi_tpm` | SPIRE server plugin | Node attestation against live VM API objects (D4). |
| `sandbox-evictor` | Deployment | Evicts SPIRE agents of VMs that are gone (D19). |
| `sandbox-agent` | Guest, root, systemd | Pre-pulls images; probes egress; registers with the broker; on assignment creates the workload and forwarder users, starts the forwarder and the jail; reports exit and logs. Never holds a user credential. |
| `sandbox-forwarder` | Guest, forwarder uid | Holds the sandbox SVID; loopback CONNECT proxy, alias endpoints, token endpoint (D5, D8, D10). |

**Trust:** the broker, gateway, SPIRE server and plugin, evictor, the VM API controllers and providers, and anyone who can write `VirtualMachine` status (or the provider object's status) are trusted. Guest root is trusted until the workload starts; after that a determined workload may reach it (T4), and everything it could then steal is scoped to this VM and sandbox. The workload is hostile.

## 6. API (Part B, `sandbox.vm-api.io/v1alpha1`)

```go
// SandboxClass: admin-owned, in the sandbox namespace (with the pool).
type SandboxClassSpec struct {
    PoolRef           LocalObjectReference  // 004 pool with readinessGates [Attested], tpmPersistence Ephemeral, warmState Running (MVP)
    TrustDomain       string
    MaxTTL            metav1.Duration
    AttestTimeout     metav1.Duration       // default 2m
    Egress            []EgressRule          // exact host or CIDR, ports; no wildcards for alias upstreams
    Audiences         []string              // JWT-SVID audiences a sandbox may request
    Upstreams         []UpstreamAlias       // alias, upstream URL, Secret ref (gateway namespace), header, method/path allow-list, request budget
    AllowedImages     []string              // registry prefixes; images must be by digest
    IdleTimeout       *metav1.Duration      // passed to the claim (004 FR-5)
    EgressEnforcement EgressEnforcement     // Platform (default) | GuestOnly
}

// AgentSandbox: user-owned. Spec immutable except operatingMode (Phase 2b).
type AgentSandboxSpec struct {
    ClassRef      LocalObjectReference
    Subject       Subject               // {issuer, id}; pinned by admission (FR-B2)
    TTL           metav1.Duration       // <= class MaxTTL, counted from bind
    Workload      Workload              // image@sha256, args, env (no secrets), restartPolicy Never|OnFailure
    Audiences     []string              // subset of the class's
    Upstreams     []string              // subset of the class's aliases
    OperatingMode OperatingMode         // Running | Suspended (Phase 2b)
}
type AgentSandboxStatus struct {
    Phase           SandboxPhase        // Pending | Attesting | Running | Suspended | Releasing | Completed | Failed
    ClaimName       string              // write-once
    VirtualMachine  string              // write-once
    SPIFFEID        string
    BoundAt, ExpiresAt *metav1.Time
    SuspendedBy     string              // User | IdleTimeout (from the claim)
    Conditions      []metav1.Condition  // Bound, Attested, IdentityIssued, WorkloadStarted, Ready
    ExitCode        *int32
}
```

**Sandbox-facing API** (broker; mTLS with node SVIDs; reachable only through the gateway relay):

| Endpoint | Returns |
|---|---|
| `POST /v1/register` | Marks the member `Attested` after the checks in FR-B3. |
| `POST /v1/assignment` | The sandbox assigned to this VM (UID, users, workload, audiences, aliases), once bound; 404 while unclaimed; 410 if the VM is gone or releasing. |
| `POST /v1/report` | Workload started, exit code, a bounded and escaped log tail. |

## 7. Functional requirements

### Part A: VM layer (this repo and the providers)

- **FR-A1 Attestation material.** The provider contract gains an optional `status.attestation` on the provider object, mirrored by the core to `VirtualMachine.status.attestation`: `tpm.ekPublicKey` (PEM), `tpm.ekCertificate` (optional), `tpm.ekHash` (SHA-256 of the public key). It is published before any claim, as soon as the vTPM exists, and read host-side by the provider, never from guest-writable data. KubeVirt: Phase 0 confirms how (K1). vSphere: the vTPM's EK certificate.
- **FR-A2 Foreign conditions survive.** The core stops overwriting VM conditions it does not own. Today it rewrites the whole list with a merge patch (`virtualmachine_controller.go:373,430`). It must preserve condition types it does not set, under an optimistic lock or server-side apply with `listType=map`.
- **FR-A3 Pool readiness gates.** `spec.readinessGates: [{conditionType}]` on the pool. The 004 changes:
  - `ReadyForClaim` requires every gate `True`;
  - `warm()` suspends only members that are ready for claim, not merely `Ready` (`warmpool_controller.go:442`), so a member is never suspended before it attests;
  - `notReadyFor` and `deletePriority` (`:607`, `:621`) count a member whose gates are not `True` as not ready, so `memberReadyTimeout` replaces a member that never attests;
  - in a gated pool an aged member (`maxMemberAge`) is not ready for claim, so attested state never outlives the age bound;
  - a gate nothing publishes shows as `Ready=False/ReadinessGateAbsent`.
- **FR-A4 Sandbox template hygiene.** A pool with readiness gates rejects SSH keys, SSH key propagation (KubeVirt `QemuGuestAgent`), and volume hotplug, in the generic template's CEL and the provider template's CEL. 004 K9's rule (no credentials in bootstrap data) is stated in the user guide.
- **FR-A5 Ephemeral vTPM.** `firmware.tpmPersistence: Persistent | Ephemeral` (D13). KubeVirt renders `persistent: false` for `Ephemeral` (today it hard-codes `true`, `render.go:170`). A provider that can't honour it reports `UnsupportedByProvider`.
- **FR-A6 Already in 004:** `Releasing`, `maxMemberAge`, single use, the claim finalizer.

### Part B: the sandbox (`vm-api-sandbox`)

- **FR-B1 Bind.** The broker creates the claim (`poolRef` from the class, idle timeout). On bind it sets `boundAt`, `expiresAt = boundAt + TTL`, and patches the claim's `lifecycle.shutdownTime` to `expiresAt + 1 min`, so the broker's cut-off always precedes the claim's own expiry. Phases: `Pending` → `Attesting` (cold starts only) → `Running`. A cold start not `Attested` within `attestTimeout` is released with `Failed/AttestationTimeout`.
- **FR-B2 Admission.** ValidatingAdmissionPolicies on `AgentSandbox`:
  - create: `spec.subject` equals the authenticated user, mapped through a per-issuer username prefix (a `paramKind` object). Service accounts map to issuer `kubernetes:<cluster>` and the full SA username; x509 users to `x509:<cluster>`. Impersonation is evaluated as the impersonated user, so impersonation rights count as admin;
  - update and delete: only the subject or an admin group;
  - the spec is immutable except `operatingMode`.
- **FR-B3 Attested readiness.** A member registers through `/v1/register` with its node SVID. The broker marks the VM `Attested=True` (message: the EK hash) only if the SVID's VM UID and EK hash match the VM's current `status.attestation`, the egress probe passed (D11), and the images are pre-pulled (D18). It clears `Attested` if the VM's EK changes. A duplicate EK across live VMs marks both `Attested=False/DuplicateEK`.
- **FR-B4 Identity.** At bind, the broker declares the workload entry (D3) and waits for SPIRE Controller Manager to sync it before the assignment is served. It deletes it first on release (D15).
- **FR-B5 Assignment and jail.** The agent creates the workload user `sb-<12 hex>` and forwarder user `sbf-<12 hex>` (from sha256 of the sandbox UID), starts the forwarder, self-checks the jail's egress (D12), and starts the jail. Nothing in the assignment is a secret.
- **FR-B6 Tokens.** Per D5. The forwarder caches nothing beyond a token's life and refuses audiences outside the sandbox's list; every issue is reported to the broker for audit (subject, sandbox, audience, jti).
- **FR-B7 Egress.** Per D11. The broker creates the namespace's default-deny and gateway-only policies when a class is created and reports `EgressEnforcement` from member probes. DNS names in the allow-list are resolved at the gateway, never in the guest.
- **FR-B8 Credential injection.** Per D10. Per alias: exact upstream host (no wildcards or IPs), method and path allow-list, a per-sandbox request budget, no redirect following, credential headers from the workload stripped. Upstream Secrets live in the gateway's namespace; the broker can't read them. Requests are audited without credentials.
- **FR-B9 Activity.** Per D14.
- **FR-B10 Mode (Phase 2b).** The broker copies `operatingMode` to the claim **only when the sandbox's generation changes**, so 004's idle timer (which writes the claim's mode) is not overridden; the sandbox shows `SuspendedBy`. While suspended, the forwarder's token endpoint and the gateway refuse.
- **FR-B11 Release.** D15's order, idempotent, under a finalizer on `AgentSandbox`. Triggers: TTL, deletion, the claim's `Releasing` or `Failed`, workload exit with `restartPolicy: Never` (`Completed`).
- **FR-B12 Failure behaviour.** See §9.
- **FR-B13 Observability.** Events and metrics: time to `Running`, attestation failures, egress probe results, tokens per audience, gateway denies, injected requests per alias, cut-off latency.

## 8. Flows

**Hand-out (warm, attested member).**
1. The pool stamps a member from the sandbox image with an ephemeral vTPM. It boots; the provider publishes the EK (FR-A1).
2. The SPIRE agent attests through `vmapi_tpm`, which checks the EK against this VM's object (D4).
3. The agent pre-pulls the class's images through the gateway, probes egress, and calls `/v1/register`. The broker sets `Attested=True`. The pool now counts the member ready for claim.
4. A user creates an `AgentSandbox`. Admission pins the subject. The broker creates the claim; 004 binds the member.
5. The broker declares the workload entry and waits for it to sync. The agent's `/v1/assignment` returns the assignment; it creates the users, starts the forwarder (which gets the sandbox SVID) and the jail.
6. The workload's traffic goes to the forwarder on loopback, then over mTLS to the gateway.

**Release.** Trigger → `Releasing` → gateway and broker deny → workload entry deleted → claim deleted → 004 `Releasing`, VM destroyed → evictor evicts the agent → finalizer removed.

## 9. Failure behaviour

| Down | Effect | Design response |
|---|---|---|
| Broker | No new attestations, binds or releases; running sandboxes keep working through the gateway's cached view. | The gateway fails closed for unknown sandboxes and keeps denying released ones; idle Leases are renewed by the gateway (D14); cold starts may churn on `attestTimeout`, hence `coldStart: Disallowed` is recommended. |
| Gateway | No egress, no alias calls, no relay. | Fail closed. Multiple replicas; ext_authz denies on error. |
| SPIRE server | No attestation; SVIDs lapse within 5 min. | Running sandboxes lose egress until it returns (fail closed). |
| SPIRE Controller Manager | Entries are not created or deleted. | Binds wait (FR-B4); release still cuts off at the gateway (D15). |
| Evictor | Agents of destroyed VMs are not evicted. | Their node SVIDs open nothing: the broker and gateway reject VMs that are gone. |
| Release half done | A step fails mid-release. | Each step is idempotent; the finalizer retries; the gateway keeps denying. |

## 10. Threats

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| T1 | The workload exfiltrates a credential. | The jail holds none (D8); API keys stay at the gateway (D10); JWT-SVIDs are audience-limited and ≤ 5 min (D5). | A JWT-SVID sent to an allowed destination is usable there until it expires. |
| T2 | A prompt-injected agent misuses what it may do. | Narrow audiences, aliases, method and path lists, budgets, egress per class; audit. | Inherent within the class's grant and TTL. |
| T3 | Revocation is not instant. | The gateway denies at once (D15). | Outstanding JWT-SVIDs at outside federations, ≤ 5 min. |
| T4 | Jail escape to guest root. | Single-use VM; platform egress (D11); the forwarder's SVID is in another uid, but root can read it. | Root can act as this sandbox until release; nothing beyond it. |
| T5 | A cloned or forged VM claims an identity. | EK checked against the live object (D4); ephemeral vTPM (D13); no PVC, snapshot or exec rights in sandbox namespaces (D9); duplicate EKs refused. | Anyone who can write VM status is trusted. |
| T6 | A user acts on someone else's sandbox. | Admission pins subject and caller (FR-B2); no `list`/`watch`. | Admins and impersonators are trusted. |
| T7 | The hypervisor or provider is compromised. | Out of scope (N1). | Full compromise of its sandboxes. |
| T8 | A forged pool member (004 K12). | Sandbox namespaces grant users no VM create; `Attested` needs a provider-reported EK that the plugin and broker both match. | Misconfigured namespaces. |
| T9 | Credentials in the image or template. | K9 rule; FR-A4; image build guide; SC-4 scan. | Opaque user-data is not inspectable. |
| T10 | Tampering with an attested, unclaimed member. | No inbound path (D9). | Admins with exec rights. |
| T11 | Broker compromise. | It reads no Secrets and can write only fenced entries (D19). | It can bind sandboxes and issue workload identities within the fence. |
| T12 | Gateway compromise. | Own namespace, minimal RBAC, egress only to allow-listed upstreams. | It holds every upstream key of its classes. |
| T13 | The jail reaches SPIRE or the broker through the relay. | nftables lets only the forwarder uid reach the gateway; the relay accepts only node and sandbox SVIDs. | — |
| T14 | Log injection through `/v1/report`. | Bounded, escaped, never interpreted. | — |
| T15 | Domain fronting through CONNECT. | The gateway checks SNI and Host against the allow-list. | Upstreams that host many tenants behind one name. |
| T16 | Pool exhaustion by one user. | ResourceQuota on `agentsandboxes` per namespace; per-subject limits in the class (Q8). | — |
| T17 | The gateway as an open relay. | Its own egress is restricted to the union of class destinations. | — |

## 11. User stories and success criteria

- **US1** An admin creates a sandbox namespace, pool, `SandboxClass` and SPIRE. Members boot, attest, pass the egress probe and show `Attested=True`.
- **US2** A user creates an `AgentSandbox`; it reaches `Running` with a SPIFFE ID; the workload runs as `sb-…` and holds no credential.
- **US3** The workload gets a JWT-SVID for an allowed audience; a disallowed audience is refused.
- **US4** The workload reaches an allowed host; a disallowed host is refused by the gateway, and by the platform rule when the forwarder is bypassed.
- **US5** A user can't create, update or delete a sandbox for another subject.
- **US6** On TTL expiry the gateway denies within 5 s, the entry is deleted, the VM destroyed, the agent evicted.
- **US7** A cold start that never attests is released with `AttestationTimeout`.
- **US8** Two VMs with the same EK are both refused; a VM whose EK was copied to another VM can't be re-attested from the copy once the original is gone.
- **US9** The workload calls a model API through its alias without the key ever being in the VM.
- **US10** Idle: a sandbox with no gateway traffic is suspended (Phase 2b) or released per the class.
- **US11** Suspend and resume (Phase 2b): refused while suspended; tokens and egress work after resume.

| ID | Criterion |
|---|---|
| SC-1 | US1–US9 pass e2e on kind with KubeVirt, SPIRE and the gateway (US10–US11 in Phase 2b). |
| SC-2 | Hand-out of a warm attested member to `WorkloadStarted`, with the image pre-pulled: p95 ≤ 2 s on KubeVirt. |
| SC-3 | Cut-off at the gateway: p99 ≤ 5 s after the trigger. |
| SC-4 | No credential in any image, template, bootstrap Secret, claim, sandbox object, or the jail's filesystem and environment; checked by a scan. |
| SC-5 | The threat table is reviewed at each phase exit. |

## 12. Risks

| ID | Risk | Mitigation |
|---|---|---|
| K1 | **KubeVirt EK access is unconfirmed.** Whether the provider can read an ephemeral swtpm's EK public key host-side is unknown. The provider's tests show `tpm-crb` unsupported under arm64 emulation. | Phase 0 spike; fallback is a host-side helper on the node. No guest-reported EK in v1. |
| K2 | **`vmapi_tpm` must match spire-tpm-plugin's agent protocol.** | Phase 0: prove credential activation end to end with the upstream agent plugin unmodified; else ship a matching agent plugin. |
| K3 | **SPIRE's authorization policy for a narrow evictor** may not cover agent eviction alone. | Phase 0; fallback: short agent SVID TTL and refusal of re-attestation by the plugin. |
| K4 | **NetworkPolicy on virt-launcher pods** depends on the CNI and the masquerade binding. | Phase 0 on the target CNI; the probe (D11) catches a non-enforcing cluster. |
| K5 | **A runtime for OCI images under the jail.** Rootless runtimes need `newuidmap` (setuid, blocked by `NoNewPrivileges`) and user namespaces. | Phase 0: crun as the workload uid without user namespaces, or extract the image to a root-owned, read-only tree. |
| K6 | **Scope.** | Phases (§13); delegated tokens and suspend are out of the MVP. |
| K7 | **Naming.** `AgentSandbox` is also mediatore's kind. | Different group; revisit before beta (Q6). |

## 13. Phases

| Phase | Scope | Exit |
|---|---|---|
| 0 | Spikes K1–K5. | A research note with a decision per risk. |
| 1 | Part A: FR-A1–A5 in the core, 004 and the KubeVirt provider. | envtest, plus a KubeVirt e2e showing `status.attestation`, an ephemeral vTPM and a gated pool. |
| 2 (MVP) | `vm-api-sandbox`: broker, gateway (CONNECT, aliases with injection), `vmapi_tpm`, evictor, agent, forwarder, `SandboxClass`, `AgentSandbox`, FR-B1–B9, B11–B13. Pools `warmState: Running`. | SC-1 (US1–US9), SC-2–SC-5. |
| 2b | Suspend (D16, FR-B10), idle suspend (US10–US11). | US10–US11. |
| 3 | vSphere: EK from vCenter, platform egress through the provider (Q3). | US1–US9 on vSphere. |
| 4 | An OIDC front door with On-Behalf-Of exchange and delegated tokens (N3); signed class policy (Q5). | Its own revision. |

## 14. Open questions

- ~~Q1~~ Decided: new `vm-api-sandbox` repo.
- ~~Q2~~ Decided: the Kubernetes API is the v1 front door.
- Q3. vSphere platform egress: provider-created distributed-firewall rules, or the platform admin's?
- ~~Q4~~ Decided: credential injection is in the MVP.
- Q5. Signed class policy (as mediatore's notaio) later, or is RBAC on `SandboxClass` enough for good?
- Q6. The kind name.
- Q7. Keep FR-A1 open for SEV-SNP or TDX reports?
- Q8. Per-subject sandbox limits: in the class, or ResourceQuota alone?

## 15. Glossary

EK: TPM endorsement key. SVID: SPIFFE Verifiable Identity Document (X.509 or JWT). CSE: SPIRE Controller Manager `ClusterStaticEntry`. OBO: OAuth On-Behalf-Of exchange.

## 16. Review log

| Round | Findings | Changes |
|---|---|---|
| 1 (2026-12-08) | 3 blockers, 11 major, 9 minor | **B1** the jail could not present an SVID: a forwarder outside the jail, in its own uid, holds it (D8); aliases are plain HTTP on loopback, injected at the gateway, no sandbox CA (D10). **B2** NetworkPolicy had nothing to select: a dedicated namespace with a default-deny policy plus KubeVirt's own `kubevirt.io=virt-launcher` label, and an egress probe per member (D11); the reviewer's provider-label item was not needed. **B3** the attestation mechanism was misstated and the vTPM cloneable: a VM API–aware server attestor (D4) instead of a privileged hash writer, an ephemeral vTPM (D13, FR-A5), no PVC, snapshot or exec rights (D9). **Majors:** UID-keyed SPIFFE IDs (D3); JWT-SVIDs limited by the forwarder (D5); the STS and delegated tokens moved to Phase 4 (N3); one writer of the claim's mode (FR-B10); agent eviction and node refusal (D15, D19); KubeVirt inbound subresources denied (D9); jail hardening and self-check (D12); update and delete pinned, no list (FR-B2); a failure table (§9); pre-pulled images for SC-2 (D18); the 004 changes FR-A3 implies listed. **Minors:** cold starts and expiry ordering (FR-B1); `Attested` cleared on EK change (FR-B3); guest-reported EKs dropped; the broker reads no Secrets (FR-B8); CSE and admission fences (D19, FR-B2); alias controls (FR-B8); eight threat rows (T10–T17); clock sync through the gateway (D16); numbering. Suspend moved to Phase 2b. |
