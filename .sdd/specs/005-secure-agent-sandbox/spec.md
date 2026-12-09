# 005: Secure agent sandbox

| | |
|---|---|
| Spec ID | `005-secure-agent-sandbox` |
| Status | **Draft, revision 3.** Review rounds 1 and 2 addressed (§16). |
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
            ClusterStaticEntry    │ /v1/assignment (agent SVID)                       │ guest:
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
| D2 | **Attest before hand-out.** A sandbox pool hands out only members whose `Attested` readiness gate is `True` (FR-A3). A cold-started VM is bound first but gets no identity until it attests, and is released if it does not attest within `attestTimeout`. Sandbox pools should set the pool's `coldStart: Disallowed` unless that latency is acceptable. | Keeps the bind one patch (G3). Same as M and B. |
| D3 | **Three SPIFFE identities, keyed by UIDs and the EK.** (1) The node: `spiffe://<td>/spire/agent/vmapi_tpm/<ns>/<vm-uid>/<ek-hash>` (D4). (2) The member's agent, declared for every member **before any claim**: `spiffe://<td>/sandbox-agent/<ns>/<vm-uid>`, parent = that node, selectors `unix:uid:0` and `unix:path:/usr/bin/sandbox-agent`. (3) At bind, the sandbox: `spiffe://<td>/sandbox/<ns>/<class>/<sandbox-uid>`, parent = that node, selector `unix:user:sandbox-fwd` (the forwarder). X.509-SVID TTL 5 min. The workload user `sandbox` gets no entry. | The EK hash in the node ID means a VM whose vTPM changed (a VMI restart) gets a new node ID, so no entry declared for the old EK applies to it: holding the agent SVID *is* proof of attestation with the EK the broker checked, without SPIRE admin access. UIDs, not names: a re-created VM or sandbox never inherits an identity. The class in the path lets federations pin a class prefix (D5). User names are fixed because each VM is single-use. Same separation as M ADR-0006 decision 3. |
| D4 | **A VM API–aware SPIRE server node attestor,** `vmapi_tpm`. It speaks spire-tpm-plugin's agent protocol (TPM credential activation against the EK) and then, instead of reading files, checks the EK against the Kubernetes API: a `VirtualMachine` in a namespace some `SandboxClass` serves, not deleting, whose `status.attestation.tpm.ekHash` matches and was reported by the provider. Re-attestation, which SPIRE agents since 1.10 use to renew, succeeds only while that VM still exists with the same EK. It **refuses** when more than one live VM matches the EK, when the provider reports the TPM `UnsupportedByProvider`, and when the VM is deleting. `ekHash` is SHA-256 over the DER `SubjectPublicKeyInfo` of the EK the upstream agent plugin sends (RSA 2048 by default; Phase 0 confirms, K2). Agent SVID TTL is short (`agent_ttl` 10 min), so refusal is the cut-off. Its selectors are the namespace, the VM UID and the pool. | spire-tpm-plugin admits an EK only from files in `ca_path` or `hash_path` on the server's filesystem. On KubeVirt the swtpm CA is per VM and self-made, so only a hash allow-list could work, and whatever writes it can admit any TPM and forgets deleted VMs. The plugin replaces a privileged file writer with a read of the live object. **Departs from M** (CA path). |
| D5 | **v1 tokens: workload JWT-SVIDs, audience-limited by the forwarder.** The workload asks the forwarder's loopback token endpoint for one audience; the forwarder fetches a JWT-SVID from the Workload API only if the audience is in the sandbox's list, with TTL ≤ 5 min and ≤ the sandbox's remaining life. Federations pin a **class prefix**, `spiffe://<td>/sandbox/<ns>/<class>/`, never the trust domain. `jwtSVIDTTL` is fixed at 5 min by the entry (D19); the forwarder refuses tokens in a sandbox's last 5 min instead of choosing a TTL. Audience limiting holds against the workload, not against guest root (T4). **No delegated user tokens in v1** (N3). | The SPIRE Workload API mints JWT-SVIDs for any audience the caller names, so the workload must not reach it. A broker-run STS asserting `sub` with no proof of the user would be an impersonation authority for every cluster user; it waits for an OBO front door (Phase 4). **Departs from M** (own STS for everything). |
| D6 | **The Kubernetes API is the front door** (decided by the user). Users create, read and delete their own `AgentSandbox` with their Kubernetes credentials; admission pins the subject on create and the caller on update and delete (FR-B2). Users get no `list` or `watch`. | Reuses API-server authn, RBAC and audit, and removes a public endpoint from v1. **Departs from M** (HTTP front door with Entra tokens). |
| D7 | **Admins define `SandboxClass`; users create `AgentSandbox`.** A class names the pool, egress allow-list, audiences, upstream aliases, allowed images and limits. A sandbox narrows a class, never widens it. | Mirrors 004's pool and claim split. RBAC on the class is enough for v1; signed policy can be layered on (Q5). M uses signed bundles. |
| D8 | **The jail holds nothing and reaches only the forwarder.** The forwarder runs outside the jail as its own per-sandbox uid, holds the sandbox SVID, and offers three loopback listeners to the jail: an HTTP CONNECT proxy for allow-listed hosts, plain-HTTP alias endpoints (D10), and the token endpoint (D5). It forwards everything over mTLS to the gateway. | Ordinary clients (`pip`, model SDKs) can't present an SVID; a forwarder can. Keeping the SVID in another uid means a jail escape to the workload uid gains nothing. Same shape as M ADR-0028; **departs** by putting the forwarder in its own uid (M runs it as the workload's uid, its R-16). |
| D9 | **No inbound path.** No sshd, no serial getty, no guest-agent exec or file channel. In sandbox namespaces users and the broker get no `pods/exec`, `pods/attach`, `pods/portforward`, `pods/ephemeralcontainers`, and no KubeVirt `console`, `vnc`, `portforward`, `usbredir`, `addvolume`, `removevolume` or `memorydump` subresources, nor `VirtualMachineExport`, `VirtualMachineClone` or `VirtualMachineSnapshot` create. Users get no `create` on VMs, claims, pools or provider templates there, and 004 FR-7's policy is required, not optional. The template rejects SSH keys, every access-credential propagation and volume hotplug (FR-A4). | Between attestation and hand-out the member must be untouchable, or a tamperer could plant code in an attested VM. `memorydump` and exports would copy the forwarder's key or the live vTPM state. Same goal as M ADR-0009, covering the KubeVirt paths too. |
| D10 | **Credentials are injected at the gateway, never in the VM** (decided by the user: in the MVP). A class declares *upstream aliases*. The workload calls `http://<alias>.sandbox.internal` on loopback with no credential; the forwarder carries the request over mTLS to the gateway's inject listener; the gateway authorizes the sandbox, strips credential headers, adds the key from a Secret only the gateway can read, and originates TLS to the upstream. | Agents almost always need a model API key; this keeps it out of the guest entirely. No sandbox CA and no TLS interception: plain HTTP stays on the guest's loopback. Same shape as M ADR-0040, which also mints no CA. |
| D11 | **Egress is deny-by-default in three places.** (1) Platform: the sandbox namespace runs only sandbox VMs and has a default-deny `NetworkPolicy` (`podSelector: {}`, ingress and egress). One rule lets pods labelled `kubevirt.io: virt-launcher` reach only the gateway's pods, with `namespaceSelector` and `podSelector` in **one** peer, by IP: **no DNS egress** (a DNS rule would open tunnelling through cluster DNS). Member disks come from a smart (CSI) clone of a source in another namespace, so no CDI importer or clone pods need network in the sandbox namespace; a cluster without smart clone gets one extra rule for CDI-labelled pods only. A ValidatingAdmissionPolicy fences these policies: only the broker may change them, only to the expected shape, and the broker refuses binds while they differ. (2) Guest: per-uid nftables lets the workload uid reach only the forwarder's loopback ports, and the forwarder uid only the gateway. (3) Gateway: only the class's destinations, per sandbox. Before reporting ready, the agent **probes** as root: a positive control (a listener in the gateway namespace that must accept), then denied targets over IPv4 and IPv6, TCP and UDP: an outside address, kube-dns port 53, the node IP and kubelet port, and the cloud metadata IP. If any denied target connects, or the positive control fails, the member is not marked `Attested` unless the class allows `egressEnforcement: GuestOnly`. | In-guest rules fall to a guest-root escape; the platform rule does not. KubeVirt labels every VM pod `kubevirt.io=virt-launcher` itself, so no provider change is needed. Enforcement is measured, not declared. **Improves on M**, whose outside-the-guest enforcement is undecided (its ADR-0010). |
| D12 | **The jail is a systemd system unit with `User=sandbox`, running the image's extracted, root-owned, read-only root filesystem through `RootDirectory=`** (no OCI runtime, no setuid helper, no user namespace in the jail). Directives: `NoNewPrivileges`, `CapabilityBoundingSet=`, `RestrictNamespaces=yes`, `RestrictSUIDSGID`, `LockPersonality`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`, `PrivateDevices`, `PrivateIPC`, `ProtectProc=invisible`, `ProcSubset=pid`, `ProtectKernelTunables/Modules/Logs`, `ProtectClock`, `ProtectHostname`, `ProtectControlGroups`, `RestrictRealtime`, `KeyringMode=private`, `SystemCallArchitectures=native`, `SystemCallFilter` denying io_uring, `RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX`, `InaccessiblePaths` for `/run/spire`, the agent socket and `/run/dbus`, `TasksMax`/`MemoryMax`, and `IPAddressDeny=any`/`IPAddressAllow=127.0.0.0/8 ::1` behind nftables. Guest daemons use no abstract Unix sockets. The image is gated on `systemd-analyze security` and pins minimum kernel and systemd versions. Before starting the workload, the agent runs a self-check **as `sandbox` in the jail's cgroup**: IPv4 and IPv6, TCP and UDP to a denied target must fail, and one connect to the forwarder must succeed. | systemd is in every supported image and its properties are declarative. `RestrictNamespaces` closes the main kernel attack surface (`unshare(CLONE_NEWUSER)`), which `NoNewPrivileges` does not. `RootDirectory=` lets PID 1 build the namespace, so no setuid binary is needed (K5). Kernel-dependent directives can silently do nothing, hence the version pins and the self-check. **Departs from M** (nsjail), keeping its `/proc` isolation and socket-family limits. |
| D13 | **The vTPM is ephemeral in sandbox pools.** Part A adds `firmware.tpmPersistence: Persistent \| Ephemeral` (default `Persistent`, today's behaviour). Sandbox classes require `Ephemeral`. | A persistent vTPM keeps its EK seed on a PVC that anyone with PVC or snapshot rights could copy and replay, re-attesting as the agent (the plugin allows re-attestation). An ephemeral TPM's state lives only with the running VM, and a single-use sandbox never needs it across a cold reboot. What remains is a copy from the live virt-launcher pod, closed by D9's exec and debug denials; node access is trusted. On KubeVirt, `persistent: false` selects the `tpm-tis` model; UEFI variables stay on their own state volume, which holds no TPM secret. vSphere has no ephemeral vTPM that we know of: Phase 3 must find an equivalent or vSphere cannot serve sandbox classes (Q9). |
| D14 | **Activity is reported by the gateway.** Each allowed request through the gateway renews the claim's idle Lease, at most once per 10 s per sandbox (004 FR-5). | The guest has no route to the Kubernetes API. The gateway, not the broker, renews, so a broker outage does not idle-suspend every sandbox. Its Lease `update` right is namespace-wide; a ValidatingAdmissionPolicy limits it to Leases labelled `vm-api.io/claim` and to `spec.renewTime` (T12). |
| D15 | **Release cuts off first, then destroys.** On TTL, deletion, workload exit or the claim's `Releasing`/`Failed`: the gateway and broker deny the sandbox at once; the broker deletes the workload entry; then deletes the claim, and 004 destroys the VM; the `vmapi_tpm` plugin refuses that node's re-attestation from then on, so its agent identity ends within `agent_ttl`. | The gateway is the authoritative cut-off and acts in seconds. SPIRE-side removal is best effort, bounded by the 5 min SVID TTL; nothing an SVID unlocks still accepts it once the gateway denies, except outside federations, bounded by D5's TTL. |
| D16 | **Suspend is supported, in Phase 2b.** A suspended sandbox keeps its entries; the forwarder's token endpoint and the gateway refuse it while suspended. On resume the agent re-syncs the clock through the gateway, the SPIRE agent re-attests if its SVID lapsed (allowed while the VM exists), and the sandbox is `Running` once the forwarder has a fresh SVID. MVP sandbox pools use `warmState: Running`. | Suspend is 004's latency advantage, but it adds clock, re-attestation and readiness-gate interactions. Phasing it keeps the MVP small. **Departs from M**, which never suspends. |
| D17 | **The subject lives on `AgentSandbox`, not on the claim.** | Decided in 004 round 4. |
| D18 | **Workloads are OCI images by digest,** from the class's allowed prefixes, pre-pulled into the member at boot before it is marked `Attested`. | Reproducible and auditable; pre-pulling keeps the image pull out of hand-out latency (SC-2). |
| D19 | **The SPIRE footprint is fenced.** The broker writes only `ClusterStaticEntry` objects. A ValidatingAdmissionPolicy admits exactly two shapes: the agent entry (`sandbox-agent/<ns>/<vm-uid>`, selectors exactly `unix:uid:0` and `unix:path:/usr/bin/sandbox-agent`) and the sandbox entry (`sandbox/<ns>/<class>/<uid>`, selector exactly `unix:user:sandbox-fwd`). For both: a parent under `spire/agent/vmapi_tpm/<same ns>/`, the sandbox SPIRE class, `x509SVIDTTL` and `jwtSVIDTTL` of 5 min, and no `admin`, `downstream`, `dnsNames`, `federatesWith` or `storeSVID`. Agent eviction is not needed in the MVP: re-attestation refusal plus `agent_ttl` ends a node (D4); an evictor is optional later. | Least privilege; the broker can't mint arbitrary identities. Same idea as M ADR-0006. |

## 5. Architecture

**Components (Part B, repo `vm-api-sandbox`, Go, controller-runtime):**

| Component | Runs as | Does |
|---|---|---|
| `sandbox-broker` | Deployment, leader-elected | Reconciles `SandboxClass` and `AgentSandbox`; creates claims; declares agent entries for members and sandbox entries at bind; marks members `Attested`; serves `/v1/assignment` and `/v1/report` over SPIFFE mTLS; drives release. Reads no Secrets. |
| `sandbox-gateway` | Deployment in its own namespace | Envoy with ext_authz to a local authorizer fed by the broker's view of sandbox states (cached; it keeps denying when stale). CONNECT for allow-listed hosts, inject listener for aliases, relay to the broker and SPIRE server, time source. Holds the upstream Secrets. Renews idle Leases (D14). |
| `vmapi_tpm` | SPIRE server plugin | Node attestation against live VM API objects (D4), through an informer on `VirtualMachine`s in sandbox namespaces. |
| SPIRE OIDC discovery provider | Existing SPIRE component, exposed publicly | Publishes the JWKS that JWT-SVID federations verify (D5). A public endpoint, so it is in the threat table (T18). |
| `sandbox-agent` | Guest, root, systemd | Holds the agent SVID. Pre-pulls and extracts images; probes egress; registers with the broker; on assignment starts the forwarder and the jail; reports readiness, exit and logs. Never holds a user credential. |
| `sandbox-forwarder` | Guest, user `sandbox-fwd` | Holds the sandbox SVID; loopback CONNECT proxy, alias endpoints, token endpoint (D5, D8, D10). |

**Trust:** the broker, gateway, SPIRE server and plugin, the VM API controllers and providers are trusted. Status is fenced by name (FR-A7): only the core's service account may change `VirtualMachine.status.attestation`, only the provider's service account the provider object's `status.attestation`, and only the broker's the `Attested` condition. Anything else that can write those status subresources (cluster admins, a host-side EK helper if K1 needs one) is trusted too. Guest root is trusted until the workload starts; after that a determined workload may reach it (T4), and everything it could then steal is scoped to this VM and sandbox. The workload is hostile.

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

**Sandbox-facing API** (broker; mTLS with the member's agent SVID; reachable only through the gateway relay):

| Endpoint | Returns |
|---|---|
| `POST /v1/register` | Marks the member `Attested` after the checks in FR-B3. |
| `POST /v1/ready` | The forwarder holds the sandbox SVID and the jail has started; the sandbox becomes `Ready`. |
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
  - in a gated pool an aged member is retired at once, not kept as claimable cover (`planAging`, `warmpool_controller.go:333-351`);
  - ranking and adoption both go through `ReadyForClaim` (`claim_controller.go:352,397`), so the gate covers both;
  - a gate nothing publishes shows as the **pool** condition `Ready=False/ReadinessGateAbsent` (the core owns the VM's `Ready`).
- **FR-A4 Sandbox template hygiene.** A pool with readiness gates rejects SSH keys, every access-credential propagation (KubeVirt `QemuGuestAgent`, `ConfigDrive`, `NoCloud`), and volume hotplug, in the generic template's CEL and the provider template's CEL. 004 K9's rule (no credentials in bootstrap data) is stated in the user guide.
- **FR-A5 Ephemeral vTPM.** `firmware.tpmPersistence: Persistent | Ephemeral`, default `Persistent` (D13). The `firmware.tpm` contract text (`virtualmachine_types.go:545-551`) is rewritten: persistence is the default and the contract for `Persistent`; `Ephemeral` is an explicit request for a TPM whose state ends with the running VM. CEL: `tpmPersistence` requires `tpm: true`; it is immutable. KubeVirt renders `persistent: false` for `Ephemeral` (today it hard-codes `true`, `render.go:170`). A provider that can't honour it reports `UnsupportedByProvider`, and such a member never passes a sandbox gate.
- **FR-A7 Status writers.** A ValidatingAdmissionPolicy on the `virtualmachines/status` and provider `…/status` subresources lets only the named service accounts change `status.attestation` and the `Attested` condition (§5 Trust). RBAC cannot narrow a status grant to fields, hence admission.
- **FR-A6 Already in 004:** `Releasing`, `maxMemberAge`, single use, the claim finalizer.

### Part B: the sandbox (`vm-api-sandbox`)

- **FR-B1 Bind.** The broker creates the claim (`poolRef` from the class, idle timeout). On bind it sets `boundAt`, `expiresAt = boundAt + TTL`, and patches the claim's `lifecycle.shutdownTime` to `expiresAt + 1 min`, so the broker's cut-off always precedes the claim's own expiry. Phases: `Pending` → `Attesting` (cold starts only) → `Running`. A cold start not `Attested` within `attestTimeout` is released with `Failed/AttestationTimeout`.
- **FR-B2 Admission.** ValidatingAdmissionPolicies on `AgentSandbox`:
  - create: `spec.subject` equals the authenticated user, mapped through a per-issuer username prefix (a `paramKind` object). Service accounts map to issuer `kubernetes:<cluster>` and the full SA username; x509 users to `x509:<cluster>`. Impersonation is evaluated as the impersonated user, so impersonation rights count as admin;
  - update and delete: only the subject or an admin group;
  - the spec is immutable except `operatingMode`.
- **FR-B3 Attested readiness.** For each member with `status.attestation.tpm`, the broker declares the agent entry under the parent that carries that EK hash (D3). The member registers through `/v1/register` with the agent SVID. Because that SVID can only be issued under the node ID with the checked EK, holding it proves the attestation; the broker additionally checks that the SVID's VM UID is the VM's, that the VM's current `ekHash` still matches the entry's parent, that the egress probe passed (D11) and that images are pre-pulled (D18). Then it sets `Attested=True` (message: the EK hash). If the VM's EK changes, it clears `Attested` and re-declares the agent entry under the new parent. A duplicate EK across live VMs: the plugin refuses both, and the broker marks both `Attested=False/DuplicateEK`.
- **FR-B4 Identity.** At bind, the broker declares the sandbox entry (D3) and serves the assignment at once. The forwarder blocks on the Workload API until the sandbox SVID arrives (it streams); then the agent calls `/v1/ready`. No CSE sync has to be observed. SPIRE agents run with `sync_interval` 1 s, sized in the plan for the server's load. The broker deletes the sandbox entry first on release (D15).
- **FR-B5 Assignment and jail.** The users `sandbox` and `sandbox-fwd` exist in the image (each VM is single-use). The agent starts the forwarder, runs the jail self-check (D12), and starts the jail on the pre-extracted image. Nothing in the assignment is a secret.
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
2. The SPIRE agent attests through `vmapi_tpm`, which checks the EK against this VM's object (D4). The broker has declared the member's agent entry under the node ID with that EK hash (D3), so `sandbox-agent` receives the agent SVID.
3. The agent pre-pulls the class's images through the gateway, probes egress, and calls `/v1/register`. The broker sets `Attested=True`. The pool now counts the member ready for claim.
4. A user creates an `AgentSandbox`. Admission pins the subject. The broker creates the claim; 004 binds the member.
5. The broker declares the sandbox entry and serves the assignment at once. The agent starts the forwarder, which receives the sandbox SVID within a SPIRE sync interval, runs the jail self-check, starts the jail and calls `/v1/ready`.
6. The workload's traffic goes to the forwarder on loopback, then over mTLS to the gateway.

**Release.** Trigger → `Releasing` → gateway and broker deny → sandbox entry deleted → claim deleted → 004 `Releasing`, VM destroyed → the broker deletes the agent entry, and the plugin refuses the node's re-attestation, ending it within `agent_ttl` → finalizer removed.

## 9. Failure behaviour

| Down | Effect | Design response |
|---|---|---|
| Broker | No new attestations, binds or releases; running sandboxes keep working through the gateway's cached view. | The gateway fails closed for unknown sandboxes and keeps denying released ones; idle Leases are renewed by the gateway (D14); cold starts may churn on `attestTimeout`, hence `coldStart: Disallowed` is recommended. |
| Gateway | No egress, no alias calls, no relay. | Fail closed. Multiple replicas; ext_authz denies on error. |
| SPIRE server | No attestation; SVIDs lapse within 5 min. | Running sandboxes lose egress until it returns (fail closed). |
| SPIRE Controller Manager | Entries are not created or deleted. | Binds wait (FR-B4); release still cuts off at the gateway (D15). |
| Kubernetes API | The plugin's informer goes stale; nothing binds or releases. | The plugin refuses re-attestation of VMs it can't confirm, so agents lapse within `agent_ttl`; running sandboxes then lose egress (fail closed). |
| `vmapi_tpm` plugin | No attestation or renewal. | Same as the SPIRE server being down. |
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
| T11 | Broker compromise. | It reads no Secrets, writes only fenced entries (D19) and the `Attested` condition, and cannot change `status.attestation` (FR-A7). | It can bind sandboxes and issue identities within the fence, and mark unattested members `Attested` (but they still hold no agent SVID, so they can't fetch an assignment). |
| T12 | Gateway compromise. | Own namespace, minimal RBAC, Lease writes fenced to `renewTime` on claim Leases (D14). | It holds every upstream key of its classes, and can keep sandboxes from idling. |
| T13 | The jail reaches SPIRE or the broker through the relay. | nftables lets only root and `sandbox-fwd` reach the gateway; the jail reaches only loopback. The SPIRE leg of the relay is an L4 passthrough (attestation has no client SVID), authenticated end to end by SPIRE; the SPIRE agent's bootstrap bundle is baked into the image. | A guest-root escape can talk to SPIRE as this node. |
| T14 | Log injection through `/v1/report`. | Bounded, escaped, never interpreted. | — |
| T15 | Domain fronting through CONNECT. | The gateway checks the CONNECT target and the inner TLS SNI against the allow-list. | The encrypted Host header can't be checked; upstreams with many tenants behind one name. |
| T16 | Pool exhaustion by one user. | ResourceQuota on `agentsandboxes` per namespace; per-subject limits in the class (Q8). | — |
| T17 | The gateway as an open relay. | Its own egress is restricted by IP to the union of class destinations; FQDN rules need a CNI that supports them (Cilium, Calico). | With plain NetworkPolicy, upstreams behind shared IPs. |
| T18 | The public OIDC discovery endpoint. | Read-only JWKS; federations pin a class prefix (D5). | Availability. |

## 11. User stories and success criteria

- **US1** An admin creates a sandbox namespace, pool, `SandboxClass` and SPIRE. Members boot, attest, pass the egress probe and show `Attested=True`.
- **US2** A user creates an `AgentSandbox`; it reaches `Running` with a SPIFFE ID; the workload runs as `sandbox` and holds no credential.
- **US3** The workload gets a JWT-SVID for an allowed audience; a disallowed audience is refused.
- **US4** The workload reaches an allowed host; a disallowed host is refused by the gateway, and by the platform rule when the forwarder is bypassed.
- **US5** A user can't create, update or delete a sandbox for another subject.
- **US6** On TTL expiry the gateway denies within 5 s, the sandbox entry is deleted, the VM destroyed, and the node's re-attestation is refused.
- **US7** A cold start that never attests is released with `AttestationTimeout`.
- **US8** Two VMs with the same EK are both refused; a VM whose EK was copied to another VM can't be re-attested from the copy once the original is gone.
- **US9** The workload calls a model API through its alias without the key ever being in the VM.
- **US10** Idle: a sandbox with no gateway traffic is suspended (Phase 2b) or released per the class.
- **US11** Suspend and resume (Phase 2b): refused while suspended; tokens and egress work after resume.

| ID | Criterion |
|---|---|
| SC-1 | US1–US9 pass e2e on kind with KubeVirt, SPIRE and the gateway (US10–US11 in Phase 2b). |
| SC-2 | Hand-out of a warm attested member to `Ready` (forwarder holds the SVID, jail started), image pre-pulled, SPIRE `sync_interval` 1 s: p95 ≤ 3 s on KubeVirt. |
| SC-3 | Cut-off at the gateway: p99 ≤ 5 s after the trigger. |
| SC-4 | No credential in any image, template, bootstrap Secret, claim, sandbox object, or the jail's filesystem and environment; checked by a scan. |
| SC-5 | The threat table is reviewed at each phase exit. |

## 12. Risks

| ID | Risk | Mitigation |
|---|---|---|
| K1 | **KubeVirt EK access is unconfirmed — the critical path.** Whether the provider can read an ephemeral swtpm's EK public key host-side is unknown; `persistent: false` uses `tpm-tis`, and the provider's tests show `tpm-crb` unsupported under arm64 emulation. | Phase 0 spike first. Fallback 1: a host-side helper on the node (then a trusted status writer, FR-A7). Fallback 2, if no EK can be read host-side: x509pop node attestation with a CSR signed host-side (as mediatore ADR-0049), keeping D3's shape. No guest-reported EK in v1. |
| K2 | **`vmapi_tpm` must match spire-tpm-plugin's agent protocol.** | Phase 0: prove credential activation end to end with the upstream agent plugin unmodified; else ship a matching agent plugin. |
| K3 | **Renewal by re-attestation.** The cut-off of a node rests on SPIRE agents renewing through the node attestor (SPIRE ≥ 1.10). | Phase 0 confirms with the reused agent plugin; else an evictor with a narrow SPIRE authorization policy. |
| K4 | **NetworkPolicy on virt-launcher pods** depends on the CNI and the masquerade binding. | Phase 0 on the target CNI; the probe (D11) catches a non-enforcing cluster. |
| K5 | **Running OCI images in the jail.** Rootless runtimes need `newuidmap` (setuid) and user namespaces; an unprivileged process can't build a mount namespace without one. | D12's `RootDirectory=` on a root-owned, read-only extract; Phase 0 confirms common agent images run this way. |
| K6 | **Scope.** | Phases (§13); delegated tokens and suspend are out of the MVP. |
| K7 | **Naming.** `AgentSandbox` is also mediatore's kind. | Different group; revisit before beta (Q6). |

## 13. Phases

| Phase | Scope | Exit |
|---|---|---|
| 0 | Spikes K1–K5, K1 first, with its fallbacks. | A research note with a decision per risk. |
| 1 | Part A: FR-A1–A5 and FR-A7 in the core, 004 and the KubeVirt provider. | envtest, plus a KubeVirt e2e showing `status.attestation`, an ephemeral vTPM and a gated pool. |
| 2 (MVP) | `vm-api-sandbox`: broker, gateway (CONNECT, aliases with injection, relay, time), `vmapi_tpm`, agent, forwarder, `SandboxClass`, `AgentSandbox`, the admission policies, FR-B1–B9, B11–B13. Pools `warmState: Running`. | SC-1 (US1–US9), SC-2–SC-5. |
| 2b | Suspend (D16, FR-B10), idle suspend (US10–US11). | US10–US11. |
| 3 | vSphere: EK from vCenter, an equivalent of D13 (Q9), platform egress through the provider (Q3). | US1–US9 on vSphere. |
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
- Q9. vSphere: is there an ephemeral vTPM, or an equivalent (state KMS-encrypted at rest, TPM secrets replaced on clone)? If not, vSphere can't serve sandbox classes.

## 15. Glossary

EK: TPM endorsement key. SVID: SPIFFE Verifiable Identity Document (X.509 or JWT). CSE: SPIRE Controller Manager `ClusterStaticEntry`. OBO: OAuth On-Behalf-Of exchange.

## 16. Review log

| Round | Findings | Changes |
|---|---|---|
| 1 (2026-12-08) | 3 blockers, 11 major, 9 minor | **B1** the jail could not present an SVID: a forwarder outside the jail, in its own uid, holds it (D8); aliases are plain HTTP on loopback, injected at the gateway, no sandbox CA (D10). **B2** NetworkPolicy had nothing to select: a dedicated namespace with a default-deny policy plus KubeVirt's own `kubevirt.io=virt-launcher` label, and an egress probe per member (D11); the reviewer's provider-label item was not needed. **B3** the attestation mechanism was misstated and the vTPM cloneable: a VM API–aware server attestor (D4) instead of a privileged hash writer, an ephemeral vTPM (D13, FR-A5), no PVC, snapshot or exec rights (D9). **Majors:** UID-keyed SPIFFE IDs (D3); JWT-SVIDs limited by the forwarder (D5); the STS and delegated tokens moved to Phase 4 (N3); one writer of the claim's mode (FR-B10); agent eviction and node refusal (D15, D19); KubeVirt inbound subresources denied (D9); jail hardening and self-check (D12); update and delete pinned, no list (FR-B2); a failure table (§9); pre-pulled images for SC-2 (D18); the 004 changes FR-A3 implies listed. **Minors:** cold starts and expiry ordering (FR-B1); `Attested` cleared on EK change (FR-B3); guest-reported EKs dropped; the broker reads no Secrets (FR-B8); CSE and admission fences (D19, FR-B2); alias controls (FR-B8); eight threat rows (T10–T17); clock sync through the gateway (D16); numbering. Suspend moved to Phase 2b. |
| 2 (2026-12-08) | 1 blocker, 7 major, 10 minor | **B1** the in-guest agent had no SVID: a per-member agent entry declared before any claim, and the EK hash in the node ID so holding the agent SVID proves the attestation without SPIRE admin access (D3, FR-B3). **M1** status writers fenced by name with admission (FR-A7, §5). **M2** the plugin refuses duplicate EKs, unsupported TPMs and deleting VMs; the `ekHash` encoding defined; `ephemeralcontainers`, `memorydump`, export, clone and snapshot denied; every access-credential propagation rejected (D4, D9, FR-A4). **M3** no CSE sync to observe: the forwarder's SVID arrival is the readiness signal, `sync_interval` 1 s, SC-2 relaxed to p95 ≤ 3 s to `Ready` (FR-B4). **M4** the class in the SPIFFE path for prefix pinning; JWT TTL fixed by the entry (D3, D5). **M5** one-peer selectors, no DNS egress, smart clone for disks, a probe with a positive control and more targets, policies fenced by admission, gateway egress IP-based unless the CNI does FQDN (D11, T17). **M6** the `firmware.tpm` contract text rewritten, CEL and immutability, vSphere open as Q9 (FR-A5, D13). **M7** jail directives completed, `RootDirectory=` instead of an OCI runtime, self-check as the workload in its cgroup, version pins (D12, K5). **Minors:** the relay's SPIRE leg is L4 passthrough and the bootstrap bundle baked in (T13); T15 narrowed to SNI; the CSE fence pins TTLs, selectors and parent namespace (D19); `coldStart` is a pool field (D2); FR-A3's pool condition, aged retirement and ranking; failure rows for the API server and the plugin, `agent_ttl` as the real cut-off (§9, D4); the gateway's Lease writes fenced (D14); the OIDC endpoint added (§5, T18); users get no create on VMs, claims, pools or templates, and 004 FR-7 required (D9). The evictor left the MVP (D19). The reviewer's `accessCredentials.userPassword` item does not apply: the provider renders only SSH keys (render.go:246-261); FR-A4 rejects all propagation anyway. |
