# Feature spec: KubeVirt provider for VM API, plus the API changes it needs

| | |
|---|---|
| Spec ID | `001-kubevirt-provider` |
| Status | Draft, ready for `plan.md` |
| Date | 2026-11-19 |
| Branch (this repo) | `feature/kubevirt-provider` |
| Companion | [research.md](research.md): every upstream fact this spec relies on, with source |
| Prior art | AWS provider (`vmware-tanzu/vm-operator#1960`), Proxmox provider (`klarsmith/kubevm-provider-proxmox`) |

## 1. Summary

Build a VM API infrastructure provider that backs a portable `virtualmachines.vm-api.io` object with a KubeVirt `virtualmachines.kubevirt.io` object in the same cluster. It must drive a **complete** VM, not a toy:

- named or inline sizing
- an image-cloned boot disk on a chosen StorageClass, grown to size
- several data disks (blank, image, and snapshot)
- UEFI with Secure Boot and a persistent vTPM
- two NICs, one on the pod network and one bridged onto a Multus network with a static address, prefix, and gateway
- guest DNS settings
- host name
- SSH keys
- user-supplied cloud-init
- zone placement
- tags
- power control, including suspend

All of it is driven from the portable object alone.

The work has two parts:

- **Part A, in this repo:** additive changes to `vm-api.io/v1alpha1` and fixes to the core controller. They are justified across vSphere, EC2, GCE, Proxmox, and KubeVirt, not only KubeVirt.
- **Part B, a new repo:** the KubeVirt provider. It is a standalone Go module that depends on this repo's `api` and `controller` modules by pseudo-version.

## 2. Decisions

| ID | Decision | Rationale |
|---|---|---|
| D1 | The provider lives in a **separate repository**. Module path `github.com/vm-api/vm-api-provider-kubevirt`, hosted at [vm-api/vm-api-provider-kubevirt](https://github.com/vm-api/vm-api-provider-kubevirt) (moved into the org in #23). | User decision. Matches the repo statement that "provider implementations are separate from this repository", and matches Proxmox. |
| D2 | **Same-cluster topology.** The `kubevirt.io` VM, DataVolumes, and Secrets are created in the namespace of the `KubeVirtMachine` and owned by it. Remote infra clusters are out of scope. The platform client sits behind an interface (FR-B11.3), so that remote support can be added later without a rewrite. | User decision. Simple RBAC, native watches, and credential-free e2e. |
| D3 | **`Suspended` maps to KubeVirt pause.** Pause freezes the vCPUs but keeps the pod, memory, and node reservation. That is documented, not hidden. | User decision. |
| D4 | Spec layout is spec-kit style under `.sdd/specs/001-kubevirt-provider/`. `plan.md`, `tasks.md`, and `data-model.md` are generated from this file later. | User decision. |
| D5 | API group `infrastructure.kubevirt.vm-api.io`, kind `KubeVirtMachine`, short name `kvm`, version `v1alpha1`. | Follows this repo's sample group `infrastructure.vsphere.vm-api.io`. Avoids CAPK's `infrastructure.cluster.x-k8s.io/KubevirtMachine` (R6.1). |
| D6 | `KubeVirtMachine.spec` holds **provider-only** fields only, all optional, which the controller never writes. The resolved desired state is the child `kubevirt.io` VM, which the provider owns and which is fully inspectable. | AWS and Proxmox mirror resolved fields into the provider spec because their platform objects live outside Kubernetes. Here the platform object *is* a Kubernetes object, so mirroring would duplicate it and invite drift. |
| D7 | The core watch gap (R1.1) is fixed **in the core** (A5), not with Proxmox's nudge annotation. | We own the core. A provider-side workaround would be copied by every future provider. |
| D8 | The child `kubevirt.io` VM is written with **server-side apply** under field manager `vm-api-provider-kubevirt`, with `force: true` on the fields the provider declares. Fields the provider does not declare are left alone: KubeVirt's own defaults, `revisionName`s, and so on. | KubeVirt and its webhooks mutate the VM, and a full update would fight them. SSA gives precise field ownership. |
| D9 | **Disks are standalone DataVolumes owned by the `KubeVirtMachine`**, not `dataVolumeTemplates`. They are attached as `dataVolume` volumes. | `dataVolumeTemplates` are deleted with the `kubevirt.io` VM, which cannot honor `deleteOnTermination: false`. They also make an out-of-band deletion of the child VM destroy the data. |
| D10 | **`powerOffMode: Soft` is reported, not approximated.** KubeVirt always force-stops after the grace period, so "fail if the guest refuses" cannot be expressed. The provider leaves the VM running and reports `UpToDate=False/UnsupportedByProvider`. | A hard kill the user explicitly forbade is worse than not powering off. (AWS approximated `Soft` as `TrySoft`. This spec deliberately does not.) |

## 3. Scope

### In scope

- Part A: the API additions A1–A3, doc fixes A4, and core fixes A5–A6, with codegen, CRDs, the smoke fixture, and envtest coverage.
- Part B: the `KubeVirtMachine` CRD and its controller, in-process hosting of the core, RBAC, the Deployment, and docs: user guide, mapping, and findings.
- Credential-free end-to-end tests on kind with KubeVirt in software emulation, CDI, and Multus.

### Out of scope / non-goals

- Remote KubeVirt clusters (D2), live migration policy beyond pass-through, VM snapshots and restore as API features, and the `VirtualMachineService`/`Template`/`Set`/`Deployment` resources on the roadmap.
- A portable image or network catalog (roadmap item 1). This spec uses provider-owned reference kinds, as the API permits.
- Windows Sysprep, Ignition, accelerators/GPUs, CPU pinning, NUMA, and hugepages. See §6.7.
- Running more than one provider per cluster. Each provider hosts its own core (R2.10).

## 4. User scenarios and acceptance

Each scenario becomes an e2e test (§8.3).

**US1, a complete VM (P1).** A user applies the sample in §9: a `virtualmachines.vm-api.io`, its `KubeVirtMachine` backlink, a cloud-init Secret, a `DataSource`, and a NAD.

- Within the e2e timeout, `kubectl get virtualmachines.vm-api.io web-01 -o wide` shows `PoweredOn`, `Ready=True`, a `kubevirt://` provider ID, and an `InternalIP` per interface.
- `UpToDate` is `True` (reason `Applied`). The only exception is a field §6/§7 list as unsupported, in which case `UpToDate` is `False/UnsupportedByProvider` and the message names that field.
- Inside the guest:
  - the host name and FQDN are set
  - the SSH key authorizes login
  - the static address, prefix, gateway, nameservers, and search domains are configured on the Multus NIC
  - user-data side effects are present
  - data disks are attached at their requested sizes
  - `mokutil --sb-state` reports Secure Boot enabled
  - `/dev/tpm0` exists

**US2, power (P1).** The user changes `spec.powerState` as follows. Each transition is reflected on the `vm-api.io` VM's `status.powerState` within 30 s of the KubeVirt state change, with no edit to the VM (A5).

| Change | Expected result |
|---|---|
| `PoweredOn → PoweredOff` (`TrySoft`) | The guest shuts down via ACPI. Status shows `PoweredOff`, `Ready=True/Stopped`. |
| `PoweredOff → PoweredOn` | The VM boots, and the addresses return. |
| `PoweredOn → Suspended` | The VMI is paused. Status shows `Suspended`, `Ready=True/Suspended`. |
| `Suspended → PoweredOn` | The VMI is unpaused. |
| `PoweredOn → PoweredOff` (`Hard`) | The VMI stops within 10 s with no ACPI grace. |
| `powerOffMode: Soft`, then `PoweredOff` | The VM keeps running. `UpToDate=False/UnsupportedByProvider` names `powerOffMode`. |

**US3, day-2 changes (P2).**

- Growing `bootDisk.sizeGiB` or a data disk's `sizeGiB` grows the PVC. `UpToDate` is `False/Resizing` until the PVC's capacity reaches the request, then `True`.
- Changing `instanceType` or `firmware.secureBoot` on a running VM yields `UpToDate=False/RequiresPowerOff` until the next power cycle, then `True`. If KubeVirt can live-update the change, `UpToDate` goes straight to `True`.
- Adding a data disk attaches it: hot-plugged if KubeVirt supports it, otherwise after `RequiresPowerOff`.
- Removing a data disk from the spec detaches it and **retains** its PVC (FR-B8.4).

**US4, honest refusal (P1).** For each unsupported field, the VM is still created and the field is named in `UpToDate=False/UnsupportedByProvider`. The unsupported fields are `scheduling.spot: true`, `publicIP: true`, a second interface with no network reference, and `volumeAttributesClassName` on a cluster without VAC support.

A field that makes creation impossible creates nothing and sets `InfrastructureReady=False` with an exact reason. Such fields include an image reference of an unsupported kind, a missing `DataSource`, a missing instancetype, or a missing NAD.

**US5, safe linkage and deletion (P1).**

- A `KubeVirtMachine` without the backlink, or one whose VM does not name it back, creates nothing.
- Deleting the `vm-api.io` VM deletes the `kubevirt.io` VM, the Secrets, and every disk whose `deleteOnTermination` is not `false`.
- Disks with `deleteOnTermination: false` remain as PVCs, labelled with their origin.
- Deleting a `vm-api.io` VM whose `infrastructureRef` names an unlinked object does **not** delete that object (A6).

**US6, recovery (P2).**

- If the child `kubevirt.io` VM is deleted out of band, it is recreated against the existing disks, so no data is lost.
- If a provisioned PVC is deleted out of band, nothing is recreated from the image. The machine reports `InfrastructureReady=False/DiskLost`.
- Killing the manager mid-create yields exactly one `kubevirt.io` VM and one DataVolume per disk.

## 5. Field-mapping overview

§7.5 specifies the KubeVirt mapping for every leaf of `VirtualMachineSpec`, and §6 specifies the new fields. This section only shows where the two parts meet:

```
vm-api.io VirtualMachine ──(infrastructureRef)──▶ KubeVirtMachine ──owns──▶ kubevirt.io VirtualMachine ──▶ VMI ──▶ virt-launcher Pod
        ▲   ◀──(annotation vm-api.io/virtual-machine)──┘          ├─owns──▶ DataVolume ×N ──▶ PVC ×N
        │                                                          └─owns──▶ Secret: <name>-cloudinit, <name>-ssh
        └── core controller mirrors KubeVirtMachine.status (contract paths) ◀── provider controller observes VM/VMI/PVC
```

---

## 6. Part A: VM API changes (this repo)

Every change in this part must satisfy the design rules stated in `api/v1alpha1/*_types.go`:

- Reject at admission only what can **never** be valid.
- Report provider-dependent validity through conditions.
- Mark fields immutable only for a stated reason. Immutability can be relaxed later compatibly, but it cannot be added compatibly.
- Promote nothing that only one platform can honor.

All changes are additive to `v1alpha1`. No field is renamed or removed, and no storage migration is needed.

### 6.1 A1: `spec.firmware` (boot firmware, Secure Boot, vTPM)

**Why it is portable.** Every reference platform exposes firmware type, Secure Boot, and a virtual TPM, and four of the five set them per instance:

| Platform | Firmware type | Secure Boot | vTPM |
|---|---|---|---|
| vSphere (VM Operator) | `bootOptions.firmware` BIOS/EFI | `efiSecureBootEnabled` | vTPM device |
| GCE | from image `guestOsFeatures` (UEFI_COMPATIBLE) | `shieldedInstanceConfig.enableSecureBoot` | `shieldedInstanceConfig.enableVtpm` |
| EC2 | `RunInstances.BootMode` (legacy-bios / uefi) | AMI UEFI data (**image-bound**) | AMI `TpmSupport` (**image-bound**) |
| Proxmox | `bios: seabios\|ovmf` | `efidisk0` pre-enrolled keys | `tpmstate0` |
| KubeVirt | `firmware.bootloader.bios\|efi` | `efi.secureBoot` (+ SMM) | `devices.tpm` |

On EC2, Secure Boot and the TPM are image properties. The provider honors a request that the AMI satisfies, and otherwise reports `UnsupportedByProvider`. That is the existing capability-gated pattern.

**Go types** (`virtualmachine_types.go`):

```go
// +kubebuilder:validation:Enum=BIOS;UEFI
type FirmwareType string

const (
	FirmwareTypeBIOS FirmwareType = "BIOS"
	FirmwareTypeUEFI FirmwareType = "UEFI"
)

// FirmwareSpec describes the virtual platform firmware and its security
// devices. Every field is optional; omitted means the provider's or image's
// default, which on several platforms is decided by the boot image.
//
// +kubebuilder:validation:XValidation:rule="!(has(self.type) && self.type == 'BIOS' && has(self.secureBoot) && self.secureBoot)",message="secureBoot cannot be enabled with BIOS firmware"
type FirmwareSpec struct {
	// +optional

	// Type selects BIOS or UEFI firmware. When omitted, the image or the
	// provider decides; on GCE and EC2 the image does. Immutable once set (the
	// rule lives on VirtualMachineSpec, see below): a guest installed under
	// one firmware does not boot under the other, and EC2 fixes boot mode at
	// launch.
	Type FirmwareType `json:"type,omitempty"`

	// +optional

	// SecureBoot enables UEFI Secure Boot. Cannot be combined with an explicit
	// Type BIOS; with Type omitted it asks for UEFI with Secure Boot where the
	// image allows it. Mutable; on
	// most platforms a change is applied at the next power cycle and is
	// reported through UpToDate with reason RequiresPowerOff.
	SecureBoot *bool `json:"secureBoot,omitempty"`

	// +optional

	// TPM attaches a virtual TPM 2.0 whose state persists across power
	// cycles. Persistence is part of the contract, because a vTPM that
	// forgets its state on reboot breaks measured boot and disk encryption,
	// which are the reasons to ask for one. A provider that can only offer
	// an ephemeral TPM reports UnsupportedByProvider.
	TPM *bool `json:"tpm,omitempty"`
}
```

`VirtualMachineSpec` gains:

```go
	// +optional

	// Firmware selects boot firmware, Secure Boot and a virtual TPM.
	Firmware *FirmwareSpec `json:"firmware,omitempty"`
```

**Admission rules.**

- `secureBoot: true` with an **explicit** `type: BIOS` can never be valid, so it is rejected at admission. `secureBoot: true` with `type` omitted is accepted, because on GCE and EC2 the image supplies UEFI.
- Immutability of `type` is enforced at the `VirtualMachineSpec` level. A field-level `self == oldSelf` is skipped when the old value is absent, so it would let a user unset `type`, or drop `firmware` entirely, and then set a different value. The rule is:

  ```go
  // +kubebuilder:validation:XValidation:rule="!has(oldSelf.firmware) || !has(oldSelf.firmware.type) || (has(self.firmware) && has(self.firmware.type) && self.firmware.type == oldSelf.firmware.type)",message="firmware.type is immutable once set"
  ```

- Setting `type` from unset to a value on an existing VM is accepted at admission. It changes nothing on a machine that already exists: the provider compares it with the machine's actual firmware. If they differ, it reports `UpToDate=False/UnsupportedByProvider`, "firmware.type cannot change on an existing machine".
- Everything else is reported through conditions.

**Tests.** envtest checks that:

- `type` can be set on create;
- `type` cannot be changed;
- `type` cannot be removed and then re-set to a different value;
- BIOS combined with `secureBoot: true` is rejected.

### 6.2 A2: Prefix and gateway for static addresses

**The rationale being reversed.** `NetworkInterfaceSpec.Addresses` says a prefix is deliberately absent, because on EC2 and GCE it "is a property of the attached network", which makes a caller-supplied prefix "either redundant or contradictory". That holds where the platform configures the guest from a subnet. It does not hold where the provider configures the guest directly:

- **Proxmox** had to add provider-only `staticIPPrefixLength` and `gateway` fields (R2.11). They hold a single value for all interfaces, so they cannot express two static NICs on different subnets.
- **vSphere** guest customization takes an IP, a subnet mask, and gateways per adapter. VM Operator's own API accepts CIDR addresses plus `gateway4`/`gateway6`.
- **KubeVirt** bridged onto a Multus L2 network gets its guest configuration from cloud-init network-config v2, which requires `addresses: [ip/prefix]` and a route.

Three of five platforms therefore need the prefix and gateway, and on the other two the provider can check them for consistency. Keeping them provider-only forces each on-prem provider to reinvent a worse version.

**Change.**

1. `Addresses` items accept either a bare address or CIDR notation, as in `"10.0.1.5"` or `"10.0.1.5/24"`. A bare address keeps today's meaning: the prefix comes from the network.
   - Introduce an item type, `type IPOrCIDR string`, with `MaxLength=49` and an **item-level** rule `isIP(self) || isCIDR(self)`.
   - Put `MaxItems=16` on the list.
   - The bounds keep the cost estimator within budget across `interfaces` (max 10). `isIP` and `isCIDR` are available on the tested baselines: envtest 1.34.1 and kind 1.34.11 (resolved in review).
   - Existing providers (EC2, GCE, vSphere) may now receive CIDR strings. Their docs must say whether they accept them. A provider that does not accept them reports `InvalidConfiguration`.
2. Add per-interface `Gateway4 *string` and `Gateway6 *string`, each with `MaxLength=39` and validated with CEL `isIP(self) && ip(self).family() == 4` (and `6` respectively).
   - Several interfaces may each set a gateway. This is valid: multi-homed guests use route metrics.
   - Providers that render guest configuration install one default route per gateway, with metric `100 + <interface index>`, so the first interface wins.
   - Providers that support a single default route only report the extra gateways as `UnsupportedByProvider`.
3. Doc semantics:
   - The prefix is authoritative where the provider configures the guest.
   - On platforms where the network defines the prefix, a supplied prefix that disagrees with the network is reported as `UpToDate=False` with reason `InvalidConfiguration`. It is not rejected at admission, because only the provider can see the subnet.
   - A gateway that the platform cannot honor, such as one that is not the subnet router on a cloud, is reported as `UnsupportedByProvider`.
   - A provider that configures the guest directly and receives a bare address with no network-supplied prefix reports `InvalidConfiguration` naming the interface.

```go
	// +kubebuilder:validation:XValidation:rule="isIP(self) && ip(self).family() == 4",message="gateway4 must be an IPv4 address"
	// +optional

	// Gateway4 is the IPv4 default gateway for this interface's static
	// addresses. Ignored when the interface obtains IPv4 configuration by
	// DHCP. Where the platform derives the gateway from the network, a value
	// that disagrees is reported, not silently replaced.
	Gateway4 *string `json:"gateway4,omitempty"`

	// (Gateway6 analogous, family() == 6)
```

**Alternative considered.** Carry the prefix and gateway on the referenced network object, for example as IPAM data on a NAD or a future portable Network catalog. That is right for managed IPAM, but an L2 network with operator-assigned addresses has no IPAM object to carry them. It also depends on the unbuilt catalog work. It is not excluded by this change: a provider may still fill a bare address's prefix from the network.

### 6.3 A3: Validation hardening

Each of these values is **never** valid on any platform, so rejecting them at admission follows the stated rule. Each rule is a small per-item CEL expression, and the `disks` list stays bounded at 60.

`make generate` does **not** check CEL cost: the API server checks it at CRD install. The verification is the envtest CRD install, plus `make test-smoke`, which applies the CRD to a real API server. Either fails if the cost budget is exceeded.

| Rule | Where | CEL |
|---|---|---|
| Exactly one of `name` and `resources` when `instanceType` is present | `InstanceTypeSpec` (and add `MinLength=1` to `Name`, so that `name: ""` cannot satisfy `has()`) | `has(self.name) != has(self.resources)` |
| `resources` sets both `cpus` and `memory` | `ResourceSpec` | `has(self.cpus) && has(self.memory)` |
| Exactly one source | `DiskSource` | `[has(self.image), has(self.snapshot), has(self.blank) && self.blank].filter(x, x).size() == 1` |
| A blank disk has a size | `DiskSpec` **and** `BootDiskSpec` | `!(has(self.source.blank) && self.source.blank) \|\| has(self.sizeGiB)` |

`bootDisk.source.blank` itself (with a size) is **not** rejected. A blank boot disk plus network boot is a legitimate install path on vSphere, Proxmox, and KubeVirt. Providers that cannot boot one report it.

**Compatibility.** Ratcheting (R5.2) keeps already stored objects updatable as long as the offending field is unchanged. Release notes must call out the tightening.

### 6.4 A4: Doc-comment fixes

- `ObjectReference`: replace "resolved … from the contract version the provider's CRD advertises via a well-known label" with the real behavior, "resolved through API discovery to the group's preferred served version" (R1.3).
- `NetworkSpec.Nameservers` and `SearchDomains`: drop "that does not specify its own", because no per-interface field exists (R1.7).
- **Ready semantics.** `VirtualMachineConditionReady` is documented as "running and usable". The core actually copies `InfrastructureReady` into `Ready`, and prior providers report `InfrastructureReady=True` for a machine that is stopped as requested. Redefine both doc comments to match: "the machine has converged to its desired power state and is healthy in that state". The reason carries the state (`Running`, `Stopped`, `Suspended`). This is a doc change only, but it is a **semantic decision**. Call it out in the PR for maintainer sign-off. The alternative is to report `InfrastructureReady=False` for every non-running machine, which makes `Ready` useless for a fleet that is deliberately powered off.
- `docs/implementing-a-provider.md`: document the A5 watch, the A6 deletion guard, and the RBAC that A5 requires (`list`/`watch` on provider kinds).

### 6.5 A5: The core watches adopted provider objects

**Problem.** R1.1. After readiness, provider status changes never reach the `vm-api.io` VM until a resync.

**Change.** In `controller/controllers/virtualmachine`:

1. `AddToManager` uses `Build` instead of `Complete` and keeps the `controller.Controller` handle on the `Reconciler`.
2. After successful adoption, in `reconcileNormal` after `ensureOwnerReference`, the reconciler calls `ensureProviderWatch(gvk)`. It registers a **metadata-only** watch (`source.Kind` on `metav1.PartialObjectMetadata` with that GVK) exactly once per GVK.
   - A mutex guards a `map[schema.GroupVersionKind]struct{}`.
   - The GVK is recorded **only after `Watch` returns nil**, so that a failed registration is retried on the next reconcile.
   - controller-runtime v0.19 supports this: `Watch` after `Started` starts the source directly (`pkg/internal/controller/controller.go` ~L120–134).
   - A5 must be tested against both the current controller-runtime and the version that FR-B1.3 lands on. Alternatively, land A5 after that dependency bump.
3. Its event handler, `handler.EnqueueRequestForOwner`, maps an event to the controlling owner of kind `VirtualMachine`, `vm-api.io/v1alpha1`. The core already sets that owner reference.
4. Keep the existing 10 s poll for the pre-adoption states, because the GVK is not watchable before adoption.
5. RBAC: the core needs `get;list;watch` on the provider resources. Document that the deployment must grant it, as it already must for `get`.

**Tests (envtest, `virtualmachine_controller_test.go`).** Add "reflects provider status changes after readiness without a VM edit":

1. Adopt the stub provider.
2. Set it `InfrastructureReady=True` with an address.
3. Wait until the VM shows `Ready`.
4. Patch the provider's `status.powerState` to `PoweredOff`.
5. Expect the VM's `status.powerState` to be `PoweredOff` within 5 s.

This test **must fail on `main` and pass after the change**. Record both runs in the PR.

### 6.6 A6: The core deletes only a provider object it controls

**Problem.** R1.2. A mistyped `infrastructureRef` that reads as `NotAdopted` becomes destructive when the VM is deleted.

**Change.** In `reconcileDelete`, delete the provider object only if one of these holds:

- it carries a controller owner reference with this VM's **UID**, or
- it is mutually linked (backlink annotation names this VM) **and** has no controller owner reference at all.

The second case covers the window between `AddFinalizer` and `ensureOwnerReference`, which run in separate reconciles. A provider may already have provisioned infrastructure in that window (FR-B3.1), and must not be leaked.

Otherwise, remove the finalizer without deleting, and emit the event `ProviderNotOwned`.

Supporting changes:

- Add an `EventRecorder` to the core (`mgr.GetEventRecorderFor("vm-api-virtualmachine")`) and a `+kubebuilder:rbac` marker for `events` `create;patch`.
- Fix `conflictingOwner` to compare by **UID**, not name, so that a recreated VM of the same name is not mistaken for the owner.

**Tests.**

- Create a VM whose `infrastructureRef` names an existing stub object with no backlink, then delete the VM. The VM is gone, and the stub object still exists.
- Mutually linked, deleted before the owner reference lands: the stub object is deleted.
- Make the existing test "deletes the provider object…" (`virtualmachine_controller_test.go` ~L215) wait for the **owner reference**, not only the finalizer, so that it is not flaky under A6.

### 6.7 Considered and deferred (not in this spec)

| Candidate | Why deferred |
|---|---|
| `macAddress` per interface | Honored by vSphere, Proxmox, and KubeVirt, but not settable on EC2 or GCE. Useful, but not needed for a complete VM. The KubeVirt provider exposes it provider-side (`spec.interfaces[].macAddress`). Revisit with a capability-discovery design. |
| Cross-namespace image references | The open `ObjectReference` gap. KubeVirt doesn't need it: a same-namespace `DataSource` may point at a PVC in a shared golden-image namespace (R4.3), guarded by FR-B10.4. |
| Guest OS type | Derivable from the image on every platform (KubeVirt `inferFromVolume`, vSphere image guestID, AMI platform). It would duplicate image metadata. |
| Restart and host-maintenance policy | The roadmap leaves HA and live migration to providers. KubeVirt exposes `runStrategy` and `evictionStrategy` provider-side. |
| Accelerators, Sysprep/Ignition | Already deferred by the API and roadmap. |
| Separate SSH-key Secret reference | The inline public keys are not secret. No change. |

### 6.8 Part A acceptance

- `make generate`, `make verify`, `make build`, `make test`, `make lint-go-full`, `make -C controller test`, and `make test-smoke` pass.
- `hack/smoke/virtualmachine.yaml` is extended to set `firmware` (UEFI, secureBoot, tpm), a CIDR address with `gateway4`, and a blank data disk with a size. The smoke script asserts that they persist.
- Add negative smoke assertions, each rejected with its message: `type: BIOS` with `secureBoot: true`, both `instanceType.name` and `.resources`, two disk sources, and a blank disk with no size.
- `config/samples/virtualmachine.yaml` shows the new fields.
- Each Part A change is a separate commit, so Part B can pin any commit after them.

---

## 7. Part B: The KubeVirt provider (new repo)

Each requirement has an ID (`FR-B<section>.<n>`). Each must be traceable to at least one test.

### 7.1 B1: Repository and module

- **FR-B1.1** A new repository with a single Go module, laid out like Proxmox and AWS:

  ```
  api/v1alpha1/                    # KubeVirtMachine types, groupversion, deepcopy
  cmd/manager/main.go              # manager: provider controller + in-process core
  controllers/controllers.go       # AddToManager(mgr, Options) wiring both controllers
  controllers/kubevirtmachine/     # reconciler, split by concern:
      controller.go                #   Reconcile entry, watches, predicates
      link.go                      #   two-sided linkage
      intent.go  unsupported.go    #   read portable intent; list unsupported fields
      resolve.go                   #   resolve DataSource / instancetype / NAD / Secrets
      render.go                    #   PURE: intent+provider spec+resolved → desired objects
      cloudinit.go                 #   derived Secrets; network-config v2 renderer (pure)
      disks.go                     #   DataVolumes, PVC resize, VAC patch
      apply.go                     #   SSA of the kubevirt.io VM
      power.go                     #   stop(grace=0) / pause / unpause subresources
      observe.go                   #   VM/VMI/PVC → status contract
      conditions.go                #   ALL condition construction (R2.3)
      delete.go                    #   finalizer, retain/delete disks
  internal/kubevirt/               # narrow client interface over subresources (FR-B11.3)
  config/{crd,rbac,manager,samples}/
  docs/{user-guide.md,findings.md,development.md}
  test/e2e/                        # kind + KubeVirt + CDI + Multus suite
  hack/e2e/                        # cluster bring-up scripts, pinned versions
  ```

- **FR-B1.2** `go.mod` requires `github.com/vm-api/vm-api` and `github.com/vm-api/vm-api/controller` at pseudo-versions of a commit that contains all of Part A. It also requires `kubevirt.io/api` (v1.10.x), `kubevirt.io/containerized-data-importer-api` (v1.66.x), and the matching `k8s.io/*` and `controller-runtime`. There are no `replace` directives in released versions.
- **FR-B1.3** Dependency spike, as the first task: confirm that the vm-api core controller compiles and passes its tests against the newer `k8s.io` and `controller-runtime` that `kubevirt.io/api` forces (R3.18, risk K1). If it does not, land a dependency bump in this repo's `controller/` module as a Part A follow-up, keeping the `api/` module's low floor.
- **FR-B1.4** CI runs `build`, `vet`, `golangci-lint`, unit tests, envtest, and codegen verify on every PR. The e2e suite runs on PRs that touch `controllers/` or `test/`, and nightly.

### 7.2 B2: `KubeVirtMachine` API

- **FR-B2.1** The CRD is namespaced, has the status subresource, short name `kvm`, and category `vm-api`. It carries the label `vm-api.io/v1alpha1: v1alpha1` as a forward-compatible contract marker. Nothing reads it today (A4).
- **FR-B2.2** Printer columns: `VM`, from the `vm-api.io/virtual-machine` annotation; `Power`; `Ready` (`InfrastructureReady`); `Reason`; `Node`, priority 1, from `status.providerMetadata["kubevirt.io/node"]`; and `Age`.
- **FR-B2.3** Spec fields. All are provider-only and optional, and the controller never writes them (D6). The defaults below are applied by the controller, not by CRD defaulting, so that an empty spec stays empty on read.

| Field | Type / default | Meaning |
|---|---|---|
| `instancetypeKind` | enum `VirtualMachineClusterInstancetype` (default) \| `VirtualMachineInstancetype` | Which kind `instanceType.name` resolves to |
| `preference` | `{kind, name}`. Default: the provider reads the boot DataSource labels `instancetype.kubevirt.io/default-preference` and `…/default-preference-kind`, and writes `spec.preference {kind, name}`. With no label, no preference is set. `inferFromVolume` is not used (see §7.5) | KubeVirt preference: OS-specific device defaults |
| `runStrategy` | enum `Always` (default) \| `RerunOnFailure` | Run strategy used when the desired state is `PoweredOn` |
| `terminationGracePeriodSeconds` | int64, default 180 | Grace period for the `TrySoft` ACPI shutdown before KubeVirt forces a stop |
| `evictionStrategy` | KubeVirt enum, default unset (cluster default) | Pass-through |
| `failureDomainTopologyKey` | string, default `topology.kubernetes.io/zone` | Node label key that `failureDomain` selects on |
| `nodeSelector`, `tolerations`, `priorityClassName` | pass-through, default unset | Extra placement. Merged with `failureDomain`. A conflict on the topology key → `InvalidConfiguration` |
| `interfaces[]` | `{name, binding: Masquerade\|Bridge, model, macAddress}`, listMap on `name` | Per-interface overrides keyed by the portable interface name. Default binding is `Masquerade` on the pod network and `Bridge` on Multus |
| `sshKeyPropagation` | `{method: NoCloud \| ConfigDrive \| QemuGuestAgent, users[]}`. The default method follows `cloudInitDataSource`. CEL requires `users` for `QemuGuestAgent`, and rejects `NoCloud` with `cloudInitDataSource: ConfigDrive` (and the reverse), which KubeVirt rejects (`vmi-create-admitter.go` ~L1710–1735) | How `sshPublicKeys` reach the guest |
| `cloudInitDataSource` | enum `NoCloud` (default) \| `ConfigDrive` | The cloud-init datasource |
| `templateAnnotations` | map | Added to the VMI template, for KubeVirt features driven by VMI annotations (for example hook sidecars). Added during implementation (provider findings F18) |

- **FR-B2.4** Status:
  - Contract paths: `addresses[]`, `powerState`, `providerID`, `providerMetadata`, and `conditions[]` with `InfrastructureReady` and `UpToDate`.
  - Provider-internal fields:
    - `observedGeneration`
    - `vmName`: the child `kubevirt.io` VM
    - `disks[] {name, dataVolume, pvc, pvcUID, phase, requestedGiB, capacityGiB, retained}`
    - `interfaces[] {name, kubevirtName, mac}`
    - `firstBootTime`, `effectiveFirmware` (recorded from the last running VMI)
    - `consecutiveFailures`, `lastFailure`, `nextAttempt`
    - `rejectedInputsHash`, `rejectedAt`
- **FR-B2.5** There are no admission webhooks. Validation is CRD schema and CEL only, matching AWS.

### 7.3 B3: Linkage and ownership

- **FR-B3.1** The provider acts on a `KubeVirtMachine` only when two conditions both hold:
  - its annotation `vm-api.io/virtual-machine` names a `virtualmachines.vm-api.io` object in the same namespace
  - that VM's `spec.infrastructureRef` is `{apiGroup: infrastructure.kubevirt.vm-api.io, kind: KubeVirtMachine, name: <this>}`

  Before that, it creates nothing, and it reports `InfrastructureReady=False` with reason `NotLinked`, `ParentMissing`, or `NotMutual`, naming the missing half.
- **FR-B3.2** The provider never deletes or mutates any object it does not control. "Controls" is defined in FR-B4.3. PVCs are controlled by their DataVolume, not by the machine (VERIFY R4.9), so a PVC counts as controlled when its DataVolume is.
- **FR-B3.3** The provider adds the finalizer `infrastructure.kubevirt.vm-api.io/kubevirtmachine` before creating any child object.

### 7.4 B4: Child objects, naming, and idempotency

- **FR-B4.1** Child names are deterministic, DNS-1123 compliant, and computed from the `KubeVirtMachine` name and UID only:
  - `kubevirt.io` VM: `<machine-name>`, which must be a DNS-1123 label of at most 63 characters. Otherwise it is truncated to 57 characters, followed by `-` and a 5-character hash of the UID.
  - DataVolume/PVC for the boot disk: `<p>-boot`. For a data disk: `<p>-disk-<s>`, where:
    - `p` is `vmName` truncated so that the whole name fits in 63 characters. When `p` is truncated, it ends in `-<hash5(UID)>`.
    - `s = sanitize(disk.name)`. `sanitize` lowercases, replaces anything outside `[a-z0-9-]` with `-`, and appends `-<hash5(disk.name)>` whenever sanitizing changed the name.
    - When `s` must be truncated to fit, it is truncated to leave room for `-<hash5(disk.name)>`, and that hash is always appended.
    - The `disk-` infix means a data disk named `boot` cannot collide with the boot disk.
    - A unit test enumerates the edge cases: a 63-character VM name, a disk named `boot`, two disk names that sanitize to the same string, and unicode.
  - Secrets: `<vmName>-cloudinit` (keys `userdata`, `networkdata`) and `<vmName>-ssh` (one key per public key, `key-0`…`key-N`).
  - KubeVirt interface and network names: `sanitize(iface.name)`. Mappings are recorded in `status.interfaces`.
- **FR-B4.2** Create is idempotent and never takes over a foreign object. Before **every** write to a child, including SSA (which never returns `AlreadyExists`), the provider does a `Get` with a live read for the `kubevirt.io` VM.
  - **Absent:** the first write is a `Create`. An `AlreadyExists` reply leads to another `Get`.
  - **Present, and owned:** if the object is controlled by the machine's UID (or is a retained disk tracked under FR-B4.3), the provider writes with Apply.
  - **Present, and foreign:** the result is `InfrastructureReady=False/NameConflict`, and nothing is written or deleted.
  - **Re-adding a disk name:** every disk DataVolume and PVC carries the annotation `infrastructure.kubevirt.vm-api.io/source-fingerprint`, a hash of the portable `source` and `storageClassName`. The machine UID is deliberately excluded, so that a new machine of the same name can reattach a retained disk.
    - The disk is re-adopted only when the name is re-added to the spec while the retained disk (FR-B8.4) still exists **and** the fingerprint matches. Re-adoption removes the `retained-from` label and sets the owner reference according to FR-B4.3 (none if `deleteOnTermination: false`).
    - If the fingerprint differs, the result is `NameConflict`: "disk X was previously retained with a different source; delete or rename it". Old contents are never silently attached under a new source.
- **FR-B4.3** Every child carries the label `infrastructure.kubevirt.vm-api.io/machine: <name>`, the label `vm-api.io/virtual-machine: <vm>`, and the annotation `infrastructure.kubevirt.vm-api.io/machine-uid: <uid>`.
  - Every child except a retained-eligible disk also has an owner reference to the `KubeVirtMachine` with `controller: true` and `blockOwnerDeletion: true`.
  - **A disk whose effective `deleteOnTermination` is `false` carries no owner reference**, so that a foreground cascade (`kubectl delete --cascade=foreground`) cannot garbage-collect it. The disk is tracked by its label and UID annotation instead.
  - When the flag changes, the provider adds or removes the owner reference.
  - FR-B3.2's "controls" check accepts either a controller owner reference with the machine UID, or the UID annotation on a DataVolume or PVC.
- **FR-B4.4** Once `status.disks[i].pvcUID` is recorded, a PVC that is missing or has a different UID is **never** reprovisioned from the source. The result is `InfrastructureReady=False/DiskLost` (US6).
  - This depends on CDI behavior that is still unverified (R4.8). If CDI itself recreates a deleted PVC from a live DataVolume, the provider must stop that. Once the DataVolume reaches `Succeeded`, the provider deletes it with `propagationPolicy: Orphan`, keeps the PVC, and from then on tracks the PVC directly.
  - Under the orphan design, the VM volume switches from `dataVolume` to `persistentVolumeClaim`. The FR-B6.2 `Provisioning` row then checks "boot PVC not `Bound`, or not yet populated" instead of "boot DataVolume not `Succeeded`".
  - The VERIFY task decides which design applies before disk code is written.

### 7.5 B5: Field mapping (exhaustive)

**Every leaf of `VirtualMachineSpec`**, including the Part A additions, has exactly one row. "UNSUP" means the field is listed in `UpToDate=False/UnsupportedByProvider`, using the message shown. **Blocking** means `InfrastructureReady=False` and no create when the machine does not exist yet. After creation, a blocking field holds back further updates, but the running VM is left alone.

KubeVirt paths below are relative to the child VM: `spec.template.spec` is abbreviated `T.`, and `T.domain` is abbreviated `D.`

#### Compute and power

| Portable field | KubeVirt | Notes / failure |
|---|---|---|
| `powerState: PoweredOn` | `spec.runStrategy` = `KubeVirtMachine.spec.runStrategy` (default `Always`). If the VMI has `Paused=True` with reason **`PausedByUser`**: `unpause` | The provider never unpauses `PausedIOError` or `PausedByMigrationMonitor` (R3.19). Those pauses belong to KubeVirt |
| `powerState: PoweredOff` | `spec.runStrategy: Halted`. If the VMI is `PausedByUser`, `unpause` first, so that `TrySoft` can reach the guest | |
| `powerState: Suspended` | VMI `pause` subresource, called only when the VMI is `Running` and not `Paused`, while `runStrategy` stays at its on value | From an observed `PoweredOff`, the provider does not start the VM in order to pause it: `UpToDate=False/InvalidPowerTransition`, "Suspended requires a running machine". Docs state that pause holds node resources and does not survive VMI loss (D3) |
| `powerOffMode: TrySoft` (default) | `T.terminationGracePeriodSeconds` = provider `terminationGracePeriodSeconds` (180) | |
| `powerOffMode: Hard` | On a transition to `PoweredOff`, **before** the SSA in FR-B7.1: the `stop` subresource with `gracePeriod: 0`. The guard: the VMI exists, its phase is not final, and its `terminationGracePeriodSeconds != 0`. Then the SSA writes `runStrategy: Halted` | Calling the stop after the SSA would let KubeVirt start a 180 s soft stop first, and the guard would then skip the hard stop (`pkg/virt-api/rest/lifecycle.go` `StopVMRequestHandler`) |
| `powerOffMode: Soft` | none | UNSUP only while the desired state is `PoweredOff` and the VMI is running: "spec.powerOffMode Soft is not available: KubeVirt always forces a stop after the grace period; the machine was left running". **No power-off is performed** (D10). With desired `PoweredOn` or `Suspended`, `Soft` is not consulted and is not reported. Suspend never involves the guest |
| `instanceType.name` | `spec.instancetype {kind: provider instancetypeKind, name}`. The template sets no CPU or memory | Blocking `ReferenceNotFound` if the instancetype doesn't exist |
| `instanceType.resources.cpus` | `D.cpu {sockets: cpus, cores: 1, threads: 1}` | Sockets allow CPU hotplug under `LiveUpdate` |
| `instanceType.resources.memory` | `D.memory.guest` | |
| `instanceType` unset | The **provider** resolves the boot image's `DataSource` labels `instancetype.kubevirt.io/default-instancetype` and `…/default-instancetype-kind`, then writes `spec.instancetype {kind, name}` | `inferFromVolume` is **not** used. KubeVirt clears it after applying it (`types.go` ~L4255), so SSA would reassert it on every pass. A missing label (or a snapshot or blank boot source) is blocking `InvalidConfiguration`: "no sizing given and the image names no default instancetype" |
| `firmware.type: BIOS` | `D.firmware.bootloader.bios: {}` | |
| `firmware.type: UEFI` | `D.firmware.bootloader.efi {secureBoot: <bool, explicit>, persistent: true}` | `secureBoot` is always written explicitly, because KubeVirt defaults it to true (R3.8). A nil portable `secureBoot` is written as **`false`** |
| `firmware.type` unset, `secureBoot: true` | treated as UEFI with Secure Boot | |
| `firmware.type` set after creation (from unset) | Compared with the **effective** firmware, read from the VMI's `spec.domain.firmware.bootloader` after the preference is applied, or from the last-run VMI recorded in status when the machine is off. With no bootloader, the effective firmware is BIOS. If they are equal, the provider writes the value into the template, a no-op | If they differ: UNSUP "firmware.type cannot change on an existing machine", and the template is **not** changed |
| `firmware.secureBoot: true` | `efi.secureBoot: true`, `D.features.smm.enabled: true` | |
| `firmware.tpm: true` | `D.devices.tpm {persistent: true}` | Needs KubeVirt `vmStateStorageClass` (R3.20). If KubeVirt rejects the VM, the result is blocking `InvalidConfiguration` with KubeVirt's message |
| `firmware` unset | no bootloader or TPM written. The preference or image decides | |

#### Disks

| Portable field | KubeVirt | Notes / failure |
|---|---|---|
| `bootDisk.source.image` `{cdi.kubevirt.io, DataSource, name}` | DataVolume `<vm>-boot`: `spec.sourceRef {kind: DataSource, name}` (same namespace) + `spec.storage` | Any other kind is blocking `InvalidConfiguration`: "image kind X is not supported; use cdi.kubevirt.io/DataSource". A missing DataSource is blocking `ReferenceNotFound`. FR-B10.4 applies |
| `bootDisk.source.snapshot` `{snapshot.storage.k8s.io, VolumeSnapshot, name}` | DataVolume `spec.source.snapshot {namespace: <ns>, name}` | Other kinds, including `snapshot.kubevirt.io/VirtualMachineSnapshot`, are blocking `InvalidConfiguration` |
| `bootDisk.source.blank` | DataVolume `spec.source.blank`. Disk `bootOrder: 2`, and the first interface gets `bootOrder: 1` for network boot | `sizeGiB` is guaranteed by A3 |
| `bootDisk.sizeGiB` | DataVolume `spec.storage.resources.requests.storage`. Day 2: patch the PVC request when larger | Unset → size inferred from the source (R4.7, VERIFY). While PVC capacity < request: `UpToDate=False/Resizing`. If the StorageClass has `allowVolumeExpansion: false`: UNSUP "storage class X does not allow expansion" |
| `bootDisk.storageClassName` | DataVolume `spec.storage.storageClassName` | Immutable on both sides |
| `bootDisk.volumeAttributesClassName` | Patch the PVC's `spec.volumeAttributesClassName` once the PVC exists, then read it back | If not persisted (R5.1): UNSUP "the cluster does not support VolumeAttributesClass". While PVC `status.currentVolumeAttributesClassName` ≠ desired: `UpToDate=False/Modifying` |
| `bootDisk.deleteOnTermination` | Delete-time behavior, FR-B8.3. Default `true` | |
| `disks[].name` | Volume, disk, and DataVolume name via `sanitize` (FR-B4.1) | |
| `disks[].source.image/snapshot/blank` | As for the boot disk, DataVolume `<p>-disk-<s>` (FR-B4.1) | |
| `disks[].sizeGiB`, `storageClassName`, `volumeAttributesClassName`, `deleteOnTermination` | As for the boot disk | |
| `disks[]` added on day 2 | New DataVolume. Once it is ready, add the volume. KubeVirt hot-plugs it or sets `RestartRequired` | `RestartRequired` → `UpToDate=False/RequiresPowerOff` |
| `disks[]` removed on day 2 | Remove the volume from the VM and **retain** the DataVolume and PVC: drop any owner reference, keep the UID annotation, and add the label `infrastructure.kubevirt.vm-api.io/retained-from: <machine>` | FR-B8.4 |
| Disk bus/model | Not portable. From the preference, or default `virtio` | |

#### Network

| Portable field | KubeVirt | Notes / failure |
|---|---|---|
| `network` unset or `interfaces` empty | One interface `default`: `T.networks [{name: default, pod: {}}]`, masquerade | |
| `interfaces[i]` with no `network` ref, and it is the first such | `pod: {}` network, binding from the provider override or `Masquerade` | |
| `interfaces[i]` with no `network` ref, and it is not the first such | not attached | UNSUP "interfaces[name] is not attached: KubeVirt allows one pod network; give it a NetworkAttachmentDefinition reference" |
| `interfaces[i].network` `{k8s.cni.cncf.io, NetworkAttachmentDefinition, name}` | `multus {networkName: <ns>/<name>}`, binding from the override or `Bridge` | Any other kind is blocking `InvalidConfiguration`. A missing NAD is blocking `ReferenceNotFound` |
| `interfaces[i].addresses` on a Multus/bridge interface | Rendered into network-config v2 `addresses` (CIDR required, A2) | A bare IP is blocking `InvalidConfiguration`: "interface X: KubeVirt bridge networks need a prefix; write 10.0.0.5/24" |
| `interfaces[i].addresses` on a pod/masquerade interface | none | UNSUP "addresses on the pod network are assigned by KubeVirt masquerade" |
| `interfaces[i].gateway4` / `gateway6` | Network-config v2 `routes: [{to: default, via: gw, metric: 100 + <interface index>}]` (A2) | Pod network: UNSUP |
| `interfaces[i].dhcp4` | Network-config `dhcp4: <bool>`. Defaults to true when there is no static v4 address | |
| `interfaces[i].dhcp6: true` | Network-config `dhcp6: true` on bridge interfaces | Pod network: UNSUP "DHCPv6 on the KubeVirt pod network is not supported by this provider" |
| `interfaces[i].publicIP: true` | none | UNSUP "KubeVirt has no external address; expose the VM with a Service". `false` or nil is a no-op |
| `network.hostName` | `T.hostname` = the first DNS label of `hostName` (R3.4). If `hostName` has more labels and the provider generates user-data (no user `userData`), it also writes cloud-config `fqdn: <hostName>` and `prefer_fqdn_over_hostname: true` | With user `userData` and an FQDN: UNSUP "the domain part of hostName is not applied because bootstrap user-data is supplied; set fqdn there". Unset → `T.hostname` = sanitized VM name |
| `network.nameservers`, `searchDomains` | Network-config v2 `nameservers {addresses, search}` on every rendered interface | Pod-network-only VMs get them too, through rendered network-config |
| Interface MAC | `D.devices.interfaces[].macAddress` = provider override, or a deterministic locally administered unicast `02:xx:xx:xx:xx:xx` from `sha256(machineUID + "/" + iface.name)` | Deterministic MACs let network-config v2 `match: {macaddress}` target NICs reliably. With kubemacpool installed, a duplicate is rejected by its webhook → blocking `InvalidConfiguration` |

**Network-config rendering rule (FR-B5.1).** The provider renders network-config v2 into `<vm>-cloudinit` key `networkdata` whenever any of these is set:

- an interface address or gateway
- `dhcp4: false`
- `dhcp6`
- `nameservers` or `searchDomains`
- more than one interface

Every interface is matched by MAC. `set-name` is never used. The renderer is a pure function covered by golden-file tests.

#### Guest bootstrap and the rest

| Portable field | KubeVirt | Notes / failure |
|---|---|---|
| `bootstrap.cloudInit.userData` `{name, key}` | Copy `Secret[name].data[key]` into `<vm>-cloudinit` key `userdata`. Volume `cloudInitNoCloud.secretRef` (or `cloudInitConfigDrive` per provider setting) | The copy is needed because KubeVirt reads only fixed key names (R3.6). A missing Secret or key is blocking `ReferenceNotFound`. Content changes after first boot are written to the derived Secret. KubeVirt's `RestartRequired`, if raised, → `RequiresPowerOff`. Docs note that cloud-init normally runs once per instance-id |
| `bootstrap.cloudInit.networkData` | Copied to `networkdata` key, **verbatim** | The user's network data supersedes rendering. Every portable field that would have needed rendering is listed as UNSUP: "superseded by bootstrap.cloudInit.networkData" |
| no `userData` | The derived Secret **always** has a `userdata` key. Its content is the minimal provider cloud-config when one is needed (the FQDN, with `manage_etc_hosts: true`), and `#cloud-config\n{}` otherwise | KubeVirt rejects a cloud-init volume that has neither user-data nor network-data (`vmi-create-admitter.go` ~L1985). The cloud-init volume is always attached, because the host name and keys travel in meta-data |
| cloud-init volume wiring (FR-B5.2) | `cloudInitNoCloud` (or `cloudInitConfigDrive`) `{secretRef: <vm>-cloudinit}`. **Also** `networkDataSecretRef: <vm>-cloudinit` whenever the Secret has a `networkdata` key | KubeVirt reads network data only when `networkDataSecretRef` is set (`pkg/cloud-init` `resolveNoCloudSecrets`) |
| `sshPublicKeys` | Secret `<vm>-ssh`, `T.accessCredentials [{sshPublicKey: {source.secret: <vm>-ssh, propagationMethod: noCloud \| configDrive \| qemuGuestAgent{users}}}]` | Works alongside user-data (R3.5, R3.7). The propagation method must match the cloud-init volume type |
| `failureDomain` | `T.nodeSelector[<failureDomainTopologyKey>] = value` | No node matches → VMI unschedulable → `InfrastructureReady=False/WaitingForCapacity` |
| `scheduling.spot: true` | none | UNSUP "KubeVirt has no spot capacity". `false`/nil is a no-op |
| `tags` | Labels on the child `kubevirt.io` VM, DataVolumes, and PVCs (**not** the template, to avoid restarts) | Keys or values that are invalid as Kubernetes labels, or that use the reserved prefixes `kubevirt.io/`, `vm-api.io/`, `*.kubevirt.vm-api.io/`: UNSUP, listing the offending keys. Valid tags are still applied |
| `infrastructureRef` | Linkage (B3) | |

### 7.6 B6: Status contract mapping

- **FR-B6.1 `providerID`** is `kubevirt://<namespace>/<vmName>`. It is stable across power cycles. It is set once the child VM exists.
- **FR-B6.2 Observed power and readiness.** These are decided from the **VMI's conditions and phase**, with the VM's `printableStatus` used only as a reason source (R2.8). Rows are evaluated top-down, first match wins:

| Observation | `status.powerState` | `InfrastructureReady` (status/reason) |
|---|---|---|
| Child VM `metadata.deletionTimestamp` set | last observed | False / `Deleting` |
| `status.firstBootTime` unset, **and** (child VM absent, or the **boot** DataVolume not `Succeeded`, or `WaitingForVolumeBinding`) | unset | False / `Provisioning`, with DataVolume progress in the message |
| No running VMI, and `printableStatus` ∈ {`ErrorPvcNotFound`, `DataVolumeError`} | `PoweredOff` | False / `StorageNotReady` |
| VMI `deletionTimestamp` set and not final (being torn down) | `PoweredOn` | False / `Stopping` |
| VMI `Running`, `Paused=True` with reason `PausedIOError` | `Suspended` | False / `PausedIOError` |
| VMI `Running`, `Paused=True` with reason `PausedByMigrationMonitor`, or a migration in progress (`migrationState != nil && !migrationState.completed`) | `PoweredOn` | True / `Migrating` |
| VMI `Running`, `Paused=True` with reason `PausedByUser` | `Suspended` | desired `Suspended` → True / `Suspended`. Otherwise False / `Resuming` |
| VMI `Running`, desired `PoweredOff`, effective `powerOffMode` is `Soft` | `PoweredOn` | True / `Running` (the refusal is reported on `UpToDate`, D10) |
| VMI `Running`, desired `PoweredOff` | `PoweredOn` | False / `Stopping` |
| VMI `Running`, `Ready=True` | `PoweredOn` | True / `Running` |
| VMI `Running`, `Ready≠True` | `PoweredOn` | False / `NotReady` |
| No VMI or VMI final (`Succeeded`/`Failed`), desired `PoweredOff` | `PoweredOff` | True / `Stopped` |
| No VMI, `printableStatus=CrashLoopBackOff` | `PoweredOff` | False / `ProviderError`, with the `startFailure` count and retry time |
| VMI `Succeeded`, runStrategy `RerunOnFailure`, desired `PoweredOn` | `PoweredOff` | False / `GuestShutdown`: "the guest shut itself down; with runStrategy RerunOnFailure KubeVirt does not restart it. Set powerState PoweredOff then PoweredOn, or use runStrategy Always". The provider does **not** call `start` |
| VMI phase in {`Pending`, `Scheduling`} with `PodScheduled=False/Unschedulable`, or `printableStatus=ErrorUnschedulable` | `PoweredOff` | False / `WaitingForCapacity` |
| No VMI, or VMI in {`Pending`, `Scheduling`, `Scheduled`} or final, and desired ≠ `PoweredOff` | `PoweredOff` | False / `Starting` |
| Anything else (`Unknown`) | unset | Unknown / `Unknown` |

  Only the three enum values are ever written to `powerState` (R1.4). The first time a VMI reaches `Running`, the provider sets `status.firstBootTime`. A data disk that is still provisioning on day 2 does not affect `InfrastructureReady`. It is reported on `UpToDate` with reason `DiskProvisioning`.

- **FR-B6.3 Addresses.** For each VMI `status.interfaces[]` entry, emit one `{interface: <portable name via status.interfaces map>, type: InternalIP, address}` per entry in `ipAddresses`, falling back to `ipAddress`. Exclude IPv6 link-local addresses (`fe80::/10`). Deduplicate. Order by the portable interface order. Clear the addresses when no VMI is running.
- **FR-B6.4 `providerMetadata`** keys, all strings, omitted when unknown:
  - `kubevirt.io/node`
  - `kubevirt.io/printable-status`
  - `kubevirt.io/guest-os` (from `guestOSInfo.prettyName`, when the agent is connected)
  - `kubevirt.io/agent-connected` (`"true"`/`"false"`)
  - `kubevirt.io/instancetype-revision`
  - `kubevirt.io/migration-target-node` (during a migration)
- **FR-B6.5 `UpToDate`** is True / `Applied` only when all of the following hold:
  - the unsupported list is empty
  - the child VM's `status.desiredGeneration == metadata.generation`, meaning virt-controller has synced the latest change. Not `observedGeneration`: in KubeVirt that is the generation the running VMI was started from, and it stays behind until a restart whenever a change needs one (provider findings F20)
  - the child VM has no `RestartRequired=True` condition
  - every PVC's capacity is at least its request, and its VAC is current
  - no blocking error is pending

  Otherwise it is False, using the first matching reason in this precedence: `Unauthorized` > `InvalidConfiguration` > `ReferenceNotFound` > `NameConflict` > `UnsupportedByProvider` > `InvalidPowerTransition` > `RequiresPowerOff` (from `RestartRequired`) > `DiskProvisioning` > `Resizing` > `Modifying` > `Pending` (generation not yet observed). The message lists every issue, most important first, separated by `; ` and capped at 2000 characters. This deliberately differs from AWS's "first item (and N more)": the real e2e run showed a gap hidden behind the count. Before first observation, the status is Unknown / `NotObserved`.
- **FR-B6.6** Each unsupported entry is phrased as "<field path> is not applied: <why>[; <what to do>]", as in AWS `unsupported.go`. A test asserts that every UNSUP row in §7.5 produces its message.
- **FR-B6.7** All condition construction lives in `conditions.go`. Reasons are typed constants. A test asserts that no other file builds a `metav1.Condition`.
- **FR-B6.8** Status is written at most once per reconcile, only when it has changed, with a conflict retry against the current `resourceVersion` (Proxmox `statusWriter`).

### 7.7 B7: Reconcile algorithm and watches

- **FR-B7.1 Order of operations** within one reconcile:
  1. Get the machine, and handle deletion (B8).
  2. Ensure the finalizer.
  3. Linkage (B3).
  4. Read the intent fresh, and build the unsupported list (B5).
  5. Resolve references: DataSource (and its default-instancetype and default-preference labels), VolumeSnapshot, instancetype, preference, NADs, Secrets (uncached), StorageClasses.
  6. Backoff gate (B9).
  7. Ensure the derived Secrets.
  8. Ensure the DataVolumes, then the PVC resize and VAC.
  9. Render the desired `kubevirt.io` VM (a **pure** function).
  10. Pre-apply power operations: the hard `stop{gracePeriod: 0}` (§7.5 `Hard` row), and an `unpause` before a power-off.
  11. Get-then-Create-or-SSA it (FR-B4.2).
  12. Post-apply power operations: `pause` (Suspended) and `unpause` (PoweredOn).
  13. Observe the VM, VMI, and PVCs.
  14. Write status (FR-B6.8).
- **FR-B7.2 Watches:**
  - `For(KubeVirtMachine)`, with a generation-changed **or** annotation-changed predicate
  - `Owns(kubevirt.io VirtualMachine)`.
  - DataVolumes are mapped by the `infrastructure.kubevirt.vm-api.io/machine` **label**, not by `Owns`. Retain-eligible disks carry no owner reference (FR-B4.3), and `Owns` would never fire for them.
    - envtest case: a retain-eligible boot disk reaches `Succeeded`, and the machine moves to `Starting` without waiting for a resync.
  - Derived Secrets are deliberately **not** watched. They are read uncached and reconciled on every pass (FR-B10.2).
  - VMIs mapped by name to the owning VM, then to the machine
  - PVCs mapped via the machine label
  - `virtualmachines.vm-api.io` mapped through `spec.infrastructureRef` when its group and kind match, with a `GenerationChangedPredicate` (R2.7)
  - Resync period: `--sync-period`, default 10 min
- **FR-B7.3** Rendering is deterministic. Identical inputs yield byte-identical SSA payloads. Golden tests cover the §9 sample and one minimal VM.
- **FR-B7.4 Lost status writes.** Every platform-facing step is idempotent from the observed state alone, never from the provider's own status:
  - SSA is naturally idempotent.
  - `pause` is called only when the VMI is not `Paused`, and `unpause` only when it is.
  - The hard `stop` is called only when a VMI exists, its phase is not final, and its `terminationGracePeriodSeconds != 0`. This is the same guard as the §7.5 `Hard` row.
  - DataVolume create is idempotent by name (FR-B4.2).

  An envtest drops the status write with an interceptor after each step and asserts that there is no duplicate child and no duplicate subresource call (Proxmox `TestLostStatusWriteDoesNotRepeatPowerOp`).
- **FR-B7.5** If the child VM is deleted out of band while the machine is not being deleted, the next reconcile recreates it against the existing DataVolumes, and emits the event `ChildRecreated` (US6).

### 7.8 B8: Deletion

- **FR-B8.1** When the `KubeVirtMachine` is deleted, the provider proceeds as follows:
  1. Delete the child VM with `propagationPolicy: Foreground`, and wait until it and its VMI are gone.
  2. Process the disks (FR-B8.3).
  3. Delete the derived Secrets.
  4. Remove the finalizer.
- **FR-B8.2** Deletion works when linkage is broken or the parent is gone. In that case the provider cleans up only the objects it controls (FR-B3.2).
- **FR-B8.3** A disk whose `deleteOnTermination` is `false` is retained. It already has no owner reference (FR-B4.3). The provider labels both the DataVolume and the PVC with `infrastructure.kubevirt.vm-api.io/retained-from: <machine>`, removes the UID annotation, and emits the event `DiskRetained`.
  - A disk that **already carries `retained-from`**, because it was removed from the spec under FR-B8.4, is excluded from deletion before the delete step runs, whatever its `deleteOnTermination` says. Only its UID annotation is removed.
  - Every other controlled disk is deleted.
  - envtest case: remove a disk with `deleteOnTermination: true` from the spec, then delete the machine. The disk survives.
  - Retained disks keep the `…/machine` label. A new machine with the same name therefore hits `NameConflict` on that disk's name, or re-adopts it on a fingerprint match (FR-B4.2), which is the supported way to reattach a retained disk. Document this in the user guide.
- **FR-B8.4** A disk removed from the spec while the machine lives is **always retained**, regardless of `deleteOnTermination`.
  - The provider removes the owner reference but keeps the UID annotation, so that re-adding the same disk name re-adopts it (FR-B4.2).
  - It adds the `retained-from` label to the DataVolume and the PVC.
  - The disk is listed with `retained: true` in `status.disks` until an operator deletes it, or until it is re-added.
  - At machine deletion, a disk that is still retained is left alone and its UID annotation is removed.
  - A list edit must never destroy data.

### 7.9 B9: Failure handling

- **FR-B9.1** Platform rejections are classified by **HTTP status code**, not by message text:
  - 400/422 (`Invalid`, `BadRequest`) → `InvalidConfiguration` (FR-B9.3).
  - 403 is ambiguous: a webhook denial and an RBAC refusal both carry `StatusReasonForbidden`, and no structured field separates them. The one sanctioned exception to "not by message text" applies here. A 403 whose message begins `admission webhook "` is a webhook denial → `InvalidConfiguration`. Any other 403 → `Unauthorized`. A unit test pins both message shapes.
  - 404 → `ReferenceNotFound` (retried with backoff).
  - 409, timeouts, 429, and 5xx → transient (controller-runtime's error backoff). This includes webhook call failures, such as `failed calling webhook` with a 500 status.
  - `Unauthorized` names the missing verb and resource.
- **FR-B9.2** Backoff for repeated subresource failures is gated in status:
  - `consecutiveFailures`, `lastFailure`, and `nextAttempt` are recorded.
  - The wait starts at 30 s, doubles, and is capped at 15 min.
  - No subresource call is made before `nextAttempt`, but observation continues.
  - The first success resets the streak.
  - Changing `spec.powerState` on the parent clears the streak.
- **FR-B9.3** An `InvalidConfiguration` rejection records `rejectedInputsHash` (the hash of the rendered payloads) and `rejectedAt`. The same payload is not re-sent until either the hash changes or 15 minutes have passed since `rejectedAt`. That prevents a retry storm (R2.9), while still recovering from rejections that depend on cluster state rather than on the payload: a feature gate turned on, `vmStateStorageClass` configured, or a kubemacpool duplicate released.
- **FR-B9.4** Every error message written to a condition or event is passed through redaction. It never includes Secret contents. Rendered cloud-init is never logged above V(4), and never with user-data contents.

### 7.10 B10: Security and RBAC

- **FR-B10.1** ClusterRole verbs are the minimum needed. The e2e suite runs with exactly this role:

| Resource | Verbs |
|---|---|
| `kubevirtmachines`, `/status`, `/finalizers` (own group) | get, list, watch, update, patch, delete (the in-process core deletes the provider object, R1.2) |
| `leases.coordination.k8s.io` | get, create, update (leader election) |
| `virtualmachines/start` (`subresources.kubevirt.io`) | not granted. The provider never calls `start` (FR-B6.2, RerunOnFailure row) |
| `volumesnapshots.snapshot.storage.k8s.io` | get, list, watch (resolve snapshot sources) |
| `virtualmachines.vm-api.io`, `/status`, `/finalizers` | get, list, watch, update, patch, delete (the core in-process) |
| `virtualmachines.kubevirt.io` | get, list, watch, create, patch, delete |
| `virtualmachineinstances.kubevirt.io` | get, list, watch |
| `subresources.kubevirt.io` `virtualmachines/stop`, `virtualmachineinstances/pause`, `virtualmachineinstances/unpause` | update |
| `datavolumes.cdi.kubevirt.io` | get, list, watch, create, patch, delete |
| `datasources.cdi.kubevirt.io` | get, list, watch |
| `persistentvolumeclaims` | get, list, watch, patch, delete. `delete` is needed only if R4.8 selects the orphan-DataVolume design (FR-B4.4), in which case the provider deletes PVCs itself. Drop it otherwise |
| `secrets` | get, create, patch, delete. **No** list/watch (uncached reads, R2.5) |
| `virtualmachineclusterinstancetypes`, `virtualmachineinstancetypes`, `…preferences` | get, list, watch |
| `network-attachment-definitions.k8s.cni.cncf.io` | get, list, watch |
| `storageclasses`, `volumeattributesclasses` | get, list, watch |
| `events` | create, patch |

- **FR-B10.2** The manager's client disables the cache for `Secret` (`client.CacheOptions.DisableFor`).
- **FR-B10.3** The documentation states plainly that the provider can create and read Secrets in any namespace where it manages machines. It recommends a namespace-scoped installation (`--watch-namespaces`) for multi-tenant clusters.
- **FR-B10.4 Confused-deputy guard for images.** CDI authorizes clones as the provider's identity (R4.6, VERIFY). So a user who can create a `DataSource` in their own namespace pointing at any PVC could otherwise clone data from any namespace the provider can read. Two guards apply:
  1. The flag `--image-source-namespaces` (default: empty, meaning same-namespace only). The provider resolves the `DataSource` through its `status.source`. CDI limits reference chains to depth 1 (`cdi_types.go` ~L164), so the provider follows at most one `dataSource` hop. If the final PVC or snapshot is outside the machine's namespace and outside the allowlist, the result is blocking `InvalidConfiguration`: "image source namespace X is not allowed".
  2. The install docs grant CDI `datavolumes/source` `create` only in the allowlisted namespaces. Confirmed from source (R4.6): CDI authorizes a cross-namespace clone if the creator can `create datavolumes/source` **or** `create pods` in the source namespace. The docs must therefore warn that **any `pods` grant to the provider in another namespace also authorizes clones from it**. The provider's ClusterRole has no `pods` permission.

### 7.11 B11: Manager and deployment

- **FR-B11.1** One manager registers the `KubeVirtMachine` controller and the core, `github.com/vm-api/vm-api/controller/controllers/virtualmachine.AddToManager`, with a scheme containing client-go, vm-api, the provider types, `kubevirt.io/api` core and instancetype, and the CDI API.
- **FR-B11.2** Flags:
  - `--metrics-bind-address`
  - `--health-probe-bind-address`
  - `--leader-elect` (default true in the Deployment)
  - `--sync-period`
  - `--max-concurrent-reconciles` (default 4)
  - `--watch-namespaces`
  - `--image-source-namespaces`
- **FR-B11.3** All subresource calls (`stop`, `pause`, `unpause`) go through a small `internal/kubevirt.Client` interface built on a REST client for `subresources.kubevirt.io/v1`. Tests inject a fake that records calls. Ordinary object CRUD uses the controller-runtime client.
- **FR-B11.4** Startup checks. Registering `Owns(kubevirt.io VirtualMachine)` against a missing CRD fails cache sync and stops the manager. To avoid that:
  - The manager starts with only the core controller and a `manager.Runnable` that polls discovery every 10 s for `virtualmachines.kubevirt.io`, `virtualmachineinstances.kubevirt.io`, and `datavolumes.cdi.kubevirt.io`.
  - Until all three are served, the readiness probe fails with a clear message, logged once per minute.
  - Once they are served, the Runnable builds and adds the `KubeVirtMachine` controller to the running manager. controller-runtime supports adding controllers after start, because `Watch` after `Started` starts the source directly.
  - A missing optional API is tolerated. Without the snapshot or NAD APIs, the features that depend on them report `ReferenceNotFound`.
- **FR-B11.5** `config/` is a kustomize base with the Deployment, ServiceAccount, RBAC, both CRDs (vm-api and `KubeVirtMachine`), and the samples. An image is built by `make image-build` and published by a release workflow.

### 7.12 B12: Observability

- **FR-B12.1** Events: `Linked`, `ChildCreated`, `ChildRecreated`, `DiskRetained`, `PowerOperation` (with the verb), `InvalidConfiguration`, `ProviderNotOwned` (core, A6).
- **FR-B12.2** Every log line in a reconcile carries `machine`, `vm`, and `kubevirtVM` keys. Controller-runtime metrics are exposed. There are no custom metrics in v1alpha1.

---

## 8. Testing strategy

### 8.1 Unit (no API server)

- `intent`/`unsupported`: one table case per §7.5 row, asserting the exact message for UNSUP rows.
- `render`: golden files for the §9 sample, a minimal VM, BIOS without TPM, inline resources, and a Hard power-off transition.
- `cloudinit`: golden network-config v2 for single pod-net, pod plus static bridge, dual-stack, `dhcp4: false`, nameservers only, and user networkData override (renderer not invoked).
- `naming`: sanitize, truncation, and hash stability. Property test: output is always DNS-1123 and stable for the same input.
- `observe`: one case per row of the FR-B6.2 table, plus FR-B6.3 address filtering.
- `conditions`: reason precedence (FR-B6.5) and the single-file rule (FR-B6.7).

### 8.2 envtest (API server only; KubeVirt, CDI, and NAD CRDs installed, no KubeVirt controllers)

The test plays the part of KubeVirt by writing the child VM, VMI, DataVolume, and PVC status. Cases:

- linkage: each of the three missing-half cases
- idempotent create after a lost status write (FR-B7.4)
- name conflict (FR-B4.2)
- out-of-band child deletion (FR-B7.5)
- `DiskLost` (FR-B4.4)
- deletion with retain and delete disks (FR-B8.*)
- removed disk retained (FR-B8.4)
- backoff gate (FR-B9.2, with an injected clock)
- terminal rejection with no re-send (FR-B9.3, using a validating webhook stub that rejects)
- the core in-process mirrors status after readiness with no VM edit (exercises A5 end to end)
- the RBAC role from FR-B10.1 is the only one bound to the test manager's identity

### 8.3 End-to-end (kind, real KubeVirt, no credentials)

- `hack/e2e/up.sh` creates a kind cluster and installs, at pinned versions recorded in `hack/e2e/versions.env`:
  - KubeVirt `v1.10.x` with `useEmulation: true`, and `vmStateStorageClass` set for persistent EFI/TPM
  - the feature gates from R3.20
  - CDI `v1.66.x`
  - **csi-driver-host-path**, not local-path, because local-path supports neither expansion nor snapshots. Install it with the external-snapshotter CRDs and controller, a `VolumeSnapshotClass`, and a StorageClass with `allowVolumeExpansion: true` and `volumeBindingMode: Immediate`. The binding mode matters: with `WaitForFirstConsumer`, a day-2 disk-add deadlocks, because the provider waits for the DataVolume before attaching it.
  - A VolumeAttributesClass if the CSI driver supports one. If it does not, the US4 VAC case asserts `UnsupportedByProvider`.
  - The kind node labelled `topology.kubernetes.io/zone=zone-a`, so that `failureDomain` schedules.
  - Multus, plus a bridge NAD on a kind-node Linux bridge
  - a `DataSource` backed by a small cloud image with cloud-init and the guest agent (e.g. Fedora/CentOS Stream cloud, UEFI-capable)
  - the provider image
- The tests are US1–US6. Guest assertions run over `virtctl ssh` (or `kubectl exec` into virt-launcher plus the serial console when SSH is unavailable), using the key from the sample.
- Timeouts are generous for emulation (create to Ready ≤ 15 min). All waits are `Eventually`, never sleeps.
- On failure, the suite dumps the KubeVirt VM/VMI/DataVolume/PVC YAML, events, and virt-launcher logs to `_artifacts/`. Cleanup runs on success, failure, and interrupt.
- CI runs on a Linux runner with `/dev/kvm` when available, and otherwise falls back to emulation.

**Two e2e profiles (FR-T1).** `hack/e2e/up.sh` takes a profile; the suite skips the cases a profile cannot run and logs each skip.

| Profile | Where | Virtualization | What runs |
|---|---|---|---|
| `full` | Linux amd64 with `/dev/kvm` (CI) | hardware KVM | everything, US1–US6 |
| `local-arm64` | macOS on Apple Silicon: kind on a rootful Podman machine, ≥ 6 CPUs, 12 GiB RAM, 100 GiB disk | `useEmulation: true` (TCG), because the Podman machine exposes no `/dev/kvm` (R3.26) | everything except the `firmware.secureBoot` assertions. The guest image is an **arm64** UEFI cloud image. The `firmware` sample is overridden to `{type: UEFI, tpm: true}` |

- `make e2e-up PROFILE=local-arm64` prints the Podman machine settings it requires and refuses to start if the machine is rootless or too small.
- Kind with Podman needs `KIND_EXPERIMENTAL_PROVIDER=podman`, as this repo's smoke test already supports.
- KubeVirt cannot emulate a different CPU architecture, so a Mac can never run the amd64 guest.

## 9. Reference "complete VM" sample

This is the target artifact of the whole effort. It goes in the provider repo as `config/samples/virtualmachine-complete.yaml`, and a reduced copy goes in this repo's `config/samples/`.

```yaml
apiVersion: v1
kind: Secret
metadata: {name: web-01-userdata, namespace: team-a}
stringData:
  user-data: |
    #cloud-config
    packages: [nginx]
    runcmd: [[systemctl, enable, --now, nginx]]
---
apiVersion: vm-api.io/v1alpha1
kind: VirtualMachine
metadata: {name: web-01, namespace: team-a}
spec:
  infrastructureRef:
    apiGroup: infrastructure.kubevirt.vm-api.io
    kind: KubeVirtMachine
    name: web-01
  powerState: PoweredOn
  powerOffMode: TrySoft
  instanceType:
    resources: {cpus: 2, memory: 4Gi}
  firmware: {type: UEFI, secureBoot: true, tpm: true}
  bootDisk:
    source:
      image: {apiGroup: cdi.kubevirt.io, kind: DataSource, name: fedora}
    sizeGiB: 30
    storageClassName: standard
    deleteOnTermination: true
  disks:
    - name: data
      source: {blank: true}
      sizeGiB: 20
      storageClassName: standard
      deleteOnTermination: false
    - name: tools
      source:
        image: {apiGroup: cdi.kubevirt.io, kind: DataSource, name: tools-disk}
      sizeGiB: 5          # explicit until R4.7 (sizeless clone) is verified
  network:
    hostName: web-01.team-a.example.com
    nameservers: [10.96.0.10, 1.1.1.1]
    searchDomains: [team-a.example.com]
    interfaces:
      - name: primary          # pod network, masquerade
        dhcp4: true
      - name: storage          # Multus bridge, static
        network: {apiGroup: k8s.cni.cncf.io, kind: NetworkAttachmentDefinition, name: storage-br}
        addresses: [192.168.50.10/24]
        gateway4: 192.168.50.1
        dhcp4: false
  bootstrap:
    cloudInit:
      userData: {name: web-01-userdata, key: user-data}
  sshPublicKeys: ["ssh-ed25519 AAAA... admin@example.com"]
  failureDomain: zone-a
  tags: {owner: team-a, environment: staging}
---
apiVersion: infrastructure.kubevirt.vm-api.io/v1alpha1
kind: KubeVirtMachine
metadata:
  name: web-01
  namespace: team-a
  annotations: {vm-api.io/virtual-machine: web-01}
spec: {}        # every provider-only field defaulted
```

Expected `UpToDate` for this sample: `False/UnsupportedByProvider` with exactly one entry, the FQDN note. That is because user-data is supplied, so the domain part of `hostName` is not applied. The e2e test asserts that exact message. A variant without `userData` asserts `True/Applied` and checks `hostname -f` in the guest.

## 10. Success criteria

- **SC-1** The §9 sample reaches `Ready=True` on kind with emulation, and every US1 guest assertion passes.
- **SC-2** Every §7.5 row has at least one unit test, and every FR has at least one test (unit, envtest, or e2e). This is tracked in a traceability table in `tasks.md`.
- **SC-3** After readiness, a power change is visible on the `vm-api.io` VM within 30 s with no manual edit (A5).
- **SC-4** Restarting the manager mid-create, chaos-tested at each FR-B7.1 step in envtest, never yields duplicate children or leaked DataVolumes.
- **SC-5** All Part A checks pass (§6.8). The A5 test is shown failing before and passing after.
- **SC-6** `docs/user-guide.md` in the provider repo contains the §7.5 table verbatim, kept in sync by a test that parses the doc table and compares it to the UNSUP messages. `docs/findings.md` records every contract finding made during implementation.

## 11. Risks and open items

| ID | Risk / open item | Mitigation |
|---|---|---|
| K1 | `kubevirt.io/api` v1.10 needs `k8s.io` v0.36, while the vm-api core is built against v0.31 and controller-runtime v0.19. MVS will force a newer controller-runtime onto the core. | FR-B1.3 spike first. If needed, bump `controller/` deps in this repo, leaving `api/` as is. |
| K2 | Behaviors still marked VERIFY: feature gates and config (R3.20), a sizeless clone (R4.7), and the CDI PVC behaviors in R4.8–R4.12. R3.19 and R4.6 were resolved in review. | Resolve each in a dedicated early task, before the code that depends on it. Update research.md and adjust only the affected rows. |
| K3 | Emulated nested VMs are slow and flaky in CI. | Generous timeouts, a small cloud image, `/dev/kvm` when available, nightly e2e plus a reduced PR subset (US1 minimal, US2). |
| K4 | `isIP`/`isCIDR` are available on the tested baselines (Kubernetes 1.34), but the repo declares no API server floor. | Document the first Kubernetes release that ships the IP/CIDR CEL library (believed to be 1.31; **VERIFY**) as the floor for the new rules. If maintainers want an older floor, fall back to regex patterns. |
| K5 | Deterministic MACs may collide on a shared L2. | 40 random-equivalent bits per machine UID. The provider-only `macAddress` override and kubemacpool rejection make a collision visible, not silent. |
| K6 | One provider per cluster, because each hosts its own core (R2.10). | Documented. A shared core deployment is a roadmap topic. |
| K7 | Suspend via pause holds node resources and is lost if the VMI dies. | Documented in the user guide and in the `Suspended` condition message (D3). |

## 12. Suggested phasing for `plan.md`

1. **Phase 0, this repo:**
   1. A5, the watch, test-first.
   2. A6, the deletion guard.
   3. A4, the doc fixes.
2. **Phase 1, this repo:** A3 validation, then A1 firmware, then A2 addressing. Each comes with codegen, smoke-fixture updates, and samples.
3. **Phase 2, new repo:**
   - scaffold
   - dependency spike (FR-B1.3)
   - the VERIFY tasks (K2)
   - `KubeVirtMachine` API and CRD
   - linkage
   - intent and unsupported reporting (all rows, unit-tested)
4. **Phase 3:** render and cloud-init (pure, golden-tested), naming, DataVolumes, and SSA. Then observe and conditions. Then envtest.
5. **Phase 4:** power operations, day-2 changes (resize, VAC, disks added and removed), deletion and retention, backoff, and recovery.
6. **Phase 5:** e2e harness and US1–US6, RBAC minimization, docs (user guide, findings, install), and the release workflow.

Each phase ends green on its own checks. Part B pins the Part A commit that ends Phase 1.
