# 005 research notes

Sources were read on 2026-12-08 from shallow clones of firestoned/mediatore (`629182c`) and firestoned/banlieue (`cdd26f5`), both Apache-2.0. No code from them was run or copied. **M** = mediatore, **B** = banlieue. Paths are relative to each repo.

Confidence: ✔ read in source; ◐ stated in docs, not checked in code; ? not yet verified (Phase 0).

## R1. mediatore

| ID | Fact | Source | |
|---|---|---|---|
| R1.1 | One Rust binary with subcommands: broker (`serve`), guest agent, jail exec, egress proxy, gateway. | M README, docs/adr/0014 | ✔ |
| R1.2 | Flow: OIDC login → `AgentSandbox` (subject from the token) → banlieue claim → bind to a pre-attested member → SPIRE entry for the claim → guest fetches `/v1/me` → per-subject user and jail → `/v1/token` with the claim SVID → egress through the gateway → release cuts off, then deletes. | M docs/design/index.md | ✔ |
| R1.3 | Node attestation: SPIRE `tpm` attestor (spire-tpm-plugin), EK chained to per-hypervisor swtpm CAs; no PCRs or quotes. Without a vTPM: x509pop with a host-signed CSR over vsock. Join tokens rejected. | M ADR-0018, ADR-0049; threat model R-6 | ✔ |
| R1.4 | Claim identity: entry `.../claim/<claimUID>` under the node, selector `unix:user:sb-<12 hex>`, TTL ≤ 15 min. Duplicate EK refused (409). A claim whose node has not registered in 60 s is deleted. | M ADR-0004, ADR-0011, ADR-0027 | ✔ |
| R1.5 | SPIRE entries are `ClusterStaticEntry` objects bounded by an admission policy; the broker has no SPIRE admin identity. | M ADR-0006 | ✔ |
| R1.6 | Tokens: backends in order (delegated, secret, Entra OBO, self-issued STS with RFC 8693 `act`); one audience; ≤ 15 min. The user's token never enters the VM; the jail holds a phantom token that a proxy swaps. | M ADR-0003, ADR-0025, crates/mediatore-sts | ✔ |
| R1.7 | Egress: per-uid nftables plus a default-drop host table in the guest; Envoy gateway allow-list per SVID. Enforcement outside the guest is undecided; the gateway's own output chain is not yet default-deny. | M ADR-0010, threat model R-48 | ✔ |
| R1.8 | No sshd, no exec, no route from the sandbox segment to any Kubernetes API. | M ADR-0009, ADR-0010 | ✔ |
| R1.9 | Jail: nsjail, Landlock, seccomp, own PID namespace. | M ADR-0020/0024/0036/0051 | ◐ |
| R1.10 | Maturity: dev-mode loop tested end to end with a fake IdP; e2e tiers on kind (SPIRE, TPM via swtpm and vtpm_proxy, x509pop, gateway). No banlieue controller in kind; no automated VM-image boot; Entra untested against a real tenant. | M ROADMAPS.md, docs/guides/testing.md | ✔ |

## R2. banlieue (as it bears on 005)

| ID | Fact | Source | |
|---|---|---|---|
| R2.1 | Boundary rule: a feature meaningful for an unclaimed VM belongs in the VM API; anything needing a subject, token or agent belongs to the consumer. | B docs/adr/0097 D5 | ✔ |
| R2.2 | Guest configuration data carries no secrets; per-VM keys are generated at first boot. | B ADR-0081, ADR-0108 | ✔ |
| R2.3 | Pools hand out only `GuestReady` members, a signal only the installed OS can write. It means liveness, not integrity. | B ADR-0043, ADR-0046 D2 | ✔ |
| R2.4 | The claim publishes the EK certificates and public keys before or at bind, read host-side (vSphere) or through a read-only guest-agent file read (libvirt). | B ADR-0045; crates/banlieue-api/src/banlieue/virtualmachineclaim.rs | ✔ |
| R2.5 | No placement preference outranks a security rebuild when picking members. | B ADR-0135 | ✔ |

## R3. VM API today

| ID | Fact | Source | |
|---|---|---|---|
| R3.1 | `firmware.tpm` attaches a vTPM 2.0 whose state persists; `firmware.secureBoot` exists. | api/v1alpha1/virtualmachine_types.go:538-552 | ✔ |
| R3.2 | The KubeVirt provider renders the TPM. Its tests carry QEMU's "does not support TPM model tpm-crb", seen under arm64 emulation. | vm-api-provider-kubevirt controllers/kubevirtmachine/render.go:169, observe_test.go:130 | ✔ |
| R3.3 | The core rewrites VM conditions with a non-locking merge patch, so another controller's condition can be lost. | controller/controllers/virtualmachine/virtualmachine_controller.go:373,430 | ✔ |
| R3.4 | The KubeVirt provider already observes the VMI `AgentConnected` condition. | vm-api-provider-kubevirt controllers/kubevirtmachine/observe.go:280 | ✔ |

## R4. To verify in Phase 0

| ID | Question | Why it matters |
|---|---|---|
| R4.1 | Can the provider read an **ephemeral** swtpm's EK public key host-side, without the guest? (On KubeVirt main, a persistent vTPM's swtpm local CA lives on the VM's own state PVC, kubevirt pkg/virt-launcher/virtwrap/manager.go:1145-1150, per the round-1 reviewer; so a CA chain proves nothing on KubeVirt.) | FR-A1, K1 |
| R4.2 | ~~Which spire-tpm-plugin server mode can be driven from Kubernetes objects?~~ **Answered (round 1):** neither. The server admits an EK only from files in `ca_path` or `hash_path` on its filesystem (spiffe/spire-tpm-plugin pkg/server/server.go:44-45,100-112). Hence spec D4's own `vmapi_tpm` attestor. | D4 |
| R4.3 | ~~Re-attestation after the agent SVID expires?~~ **Answered (round 1):** the plugin returns `CanReattest: true` (server.go:308), which also lets a copied EK seed re-attest; hence D13's ephemeral vTPM. | D13, D16 |
| R4.4 | Is NetworkPolicy enforced on a KubeVirt VM's virt-launcher pod with masquerade binding on the target CNI? KubeVirt labels those pods `kubevirt.io=virt-launcher`; the provider adds only machine and VM-name labels to the VMI (vm-api-provider-kubevirt render.go:54-58,110). | D11, K4 |
| R4.5 | Do common downstreams (AWS STS web identity, GCP workload identity federation, Azure federated credentials) accept SPIRE JWT-SVIDs through the OIDC discovery provider without extra claims? | D5. |
| R4.6 | Can a jailed workload run an OCI image without setuid `newuidmap` or user namespaces (for example crun as the workload uid)? | D12, K5 |
| R4.7 | SPIRE ≥ 1.10 agents renew by re-attesting when the node attestor supports it (per the round-2 reviewer, SPIRE CHANGELOG). Confirm with the reused agent plugin. | D4, D15, K3 |
| R4.8 | KubeVirt `persistent: false` selects the `tpm-tis` model (KubeVirt user guide, persistent TPM and UEFI state). | D13, K1 |

## R5. Phase 0 decisions

To be written by T006, one row per spike (K1–K5).
