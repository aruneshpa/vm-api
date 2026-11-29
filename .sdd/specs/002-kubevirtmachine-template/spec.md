# Feature spec: KubeVirt VM template on `KubeVirtMachine`, and the portable-precedence contract

| | |
|---|---|
| Spec ID | `002-kubevirtmachine-template` |
| Status | Draft, for review. No code yet. |
| Date | 2026-11-28 |
| Builds on | [`001-kubevirt-provider`](../001-kubevirt-provider/spec.md) and the provider at commit `dbc4043`. Its architecture doc summarizes this spec in §16. |
| Branch (this repo) | `feature/kubevirt-provider` |

## 1. Summary

Today `KubeVirtMachine.spec` exposes 13 hand-picked fields, so most of KubeVirt is unreachable through VM API. Examples include GPUs and host devices, virtiofs, CPU model and pinning, NUMA, hugepages, Hyper-V enlightenments, containerDisk and configMap volumes, and probes. Each new KubeVirt feature would need a new field, which doesn't scale.

This spec gives `KubeVirtMachine` a `spec.virtualMachineTemplate` that carries **KubeVirt's own `VirtualMachineSpec`**, in the same shape Cluster API's KubeVirt provider (CAPK) uses. Its fields fall into three groups:

- **Owned by the portable VM.** These are the leaf paths the portable `vm-api.io` VM maps to, such as CPU topology, guest memory, firmware bootloader, disks, NICs, power and host name. A template value on one of them is **refused**, never silently overridden and never dropped.
- **Owned by the template.** Everything else under `VirtualMachineSpec`.
- **Shared.** Maps and lists that both sides contribute to, for example labels and volumes. Collisions between them are refused.

The rule is not specific to KubeVirt. VM Operator has a VM class alongside per-VM settings, so the same question arises there (its exact fields were not checked for this spec). KubeVirt's own `instancetype` and `domain.cpu` overlap in the same way. KubeVirt refuses those with `"VM field(s) %s conflicts with selected instance type"` (`pkg/instancetype/conflict/conflicts.go:29`). So the rule goes into the **VM API provider contract** (Part A), and each provider declares only its own ownership table (Part B).

There are two parts:

- **Part A, this repo:** a contract rule ("portable fields win their leaves; refuse, don't override or drop"), a new `InvalidConfiguration` reason constant, and a recommendation that power keeps working while other changes are refused.
- **Part B, provider repo:** the template field, its ownership table, render-by-overlay, three validation layers, and a separate apply for power. It also removes the curated passthrough fields that the template replaces.

## 2. Decisions

| ID | Decision | Rationale |
|---|---|---|
| D1 | Field `spec.virtualMachineTemplate: {metadata: {labels, annotations}, spec: <KubeVirt VirtualMachineSpec>}`. | Same shape as CAPK's `virtualMachineTemplate`, which KubeVirt reviewers already know. It embeds the whole `VirtualMachineSpec`, not only the VMI template, so that `preference`, `updateVolumesStrategy` and future VM-level fields are reachable. |
| D2 | **`virtualMachineTemplate.spec` uses an open schema** (`x-kubernetes-preserve-unknown-fields: true`). `metadata` is typed. | **Size.** KubeVirt's `VirtualMachineSpec` schema is about 161 KB per served version (`template.spec` alone is 133 KB), and its whole VM CRD is 374 KB. Our CRD's schema is about 12 KB today. A typed copy fits once, but a second served version pushes our CRD past the 256 KiB `last-applied-configuration` limit of client-side `kubectl apply`, which is why KubeVirt's own CRD needs server-side apply. **Version skew.** A typed schema puts the KubeVirt API version into the CRD, so a newer KubeVirt field would be pruned at admission. The controller keeps the template unstructured (FR-B1.2), so the version that matters is the cluster's KubeVirt, which validates the applied VM. **Required fields.** A typed schema would carry KubeVirt's `required: [template]`, forcing an empty `template:` on every object. |
| D3 | **Validation by server-side apply.** The provider applies the rendered VM with SSA, and KubeVirt's schema and virt-api webhooks validate it. Rejections are reported asynchronously (FR-B6). | Measured: SSA on `kubevirt.io` VMs rejects an unknown field (`field not declared in schema`) whether `fieldValidation` is `Strict`, `Warn` or `Ignore`. So an open schema on our side cannot let a typo through silently. |
| D4 | **Ownership is enforced at admission by a ValidatingAdmissionPolicy, not by CRD CEL rules or a webhook.** | Measured: CRD CEL rules cannot read fields under an open schema (the rule fails to compile with `undefined field`). A ValidatingAdmissionPolicy can, and it correctly refused or allowed every probe in §9. It needs no webhook server and no certificates. Kubernetes 1.30 is already required for `config/policy`. |
| D5 | **Ownership is per leaf, not per struct.** | Owning all of `domain.cpu` would block `model`, `dedicatedCpuPlacement`, `numa` and `isolateEmulatorThread`, which are exactly what the template is for. |
| D6 | **Ownership that is conditional today becomes unconditional**, wherever that keeps the check static. Examples: `accessCredentials`, `features.smm`, `domain.cpu` topology, `firmware.bootloader`. | A static rule can be checked from the `KubeVirtMachine` alone, so it fails at admission. A conditional rule depends on the portable VM, so it could only be reported later. Little is lost: each of these has a portable field to use instead. |
| D7 | **Power gets its own SSA field manager** (FR-B5). A refused spec change no longer freezes power. | Today any blocking issue skips the whole apply, so a portable `InvalidConfiguration` (for example a bad static prefix) also stops `powerState` from working. A larger template makes refusals more likely, so this needs fixing now. |
| D8 | **Remove the curated passthrough fields** that the template replaces. Keep the fields that have provider semantics. | `v1alpha1` is unpublished, and two ways to set one KubeVirt field is itself an overlap. See FR-B7. |
| D9 | **Disk and NIC tuning stays curated**, through `spec.disks[]` (new) and `spec.interfaces[]` (existing), keyed by portable name. | KubeVirt's `volumes`, `disks`, `interfaces` and `networks` lists are atomic under SSA. Merging template items into portable-owned items by name, with a leaf allowlist, would be a second schema to maintain. A curated per-item override is explicit and statically checkable. |
| D10 | **No synchronous dry-run webhook in this spec.** | A webhook on `KubeVirtMachine` writes could dry-run the rendered VM only when the portable VM already exists, and only against the portable VM as it is at that moment. The two objects change independently, so a webhook cannot make cross-object errors synchronous. This stays a possible later optimization (§11, K5). |

## 3. Scope

### In scope

- Part A: one reason constant, contract text in `docs/implementing-a-provider.md`, and a `SHOULD` on power.
- Part B: the API field, the ownership table, the renderer change, the policy, the power manager, status reporting, field removals, and every doc and test those changes touch.

### Out of scope

- A synchronous dry-run webhook (D10).
- NIC kinds beyond Masquerade and Bridge (SR-IOV, passt, and so on). They become a one-line enum addition to `interfaces[].binding` once tested. The template can't add them, because `networks` and `interfaces` are owned.
- `dataVolumeTemplates`. Disks stay portable and are created as standalone DataVolumes (001, D9).
- Typed validation of the template in our own CRD (D2).

## 4. User scenarios and acceptance

- **US1 – a KubeVirt-only feature.** A user sets `virtualMachineTemplate.spec.template.spec.domain.cpu.model: host-model`, `domain.cpu.dedicatedCpuPlacement: true`, and a `configMap` volume with a matching disk. The VM converges with those set and everything portable unchanged. `UpToDate=True/Applied`.
- **US2 – a static conflict.** A user sets `template.spec.domain.cpu.cores: 4`, or a volume named `disk-x`, or `runStrategy`. The `KubeVirtMachine` write is **refused at admission**. The message names the owned path and the portable field to use instead.
- **US3 – a cross-object conflict.** A template label `owner: x` collides with portable `tags.owner: team-a`. The write is accepted, and the portable VM shows `UpToDate=False/InvalidConfiguration` naming both fields. The KubeVirt VM's spec is not changed, but power changes still apply.
- **US4 – KubeVirt refuses the merged VM.** For example, a template disk references a volume that doesn't exist, or the template contains a typo. `UpToDate=False/InvalidConfiguration` carries virt-api's own message. Power keeps working.
- **US5 – day 2.** A template change to a field that KubeVirt applies only at restart shows `UpToDate=False/RequiresPowerOff`. It is applied after a power cycle, through the same path as today's day-2 disk add.
- **US6 – no policy installed.** If `config/policy` was not applied, US2's inputs are still refused, later: the controller runs the same checks and reports `InvalidConfiguration` (FR-B4.2).

---

## Part A – VM API contract (this repo)

### FR-A1 Reason constant

Add `VirtualMachineReasonInvalidConfiguration = "InvalidConfiguration"` to `api/v1alpha1/common_types.go`, in the reasons block. It means the requested configuration contradicts itself or the platform, so it cannot be applied as written. The user must change it, and retrying won't help.

The doc comments in `virtualmachine_types.go` (around line 384) already tell providers to use this reason, but only the KubeVirt provider defines it.

### FR-A2 Portable precedence

Add this text to `docs/implementing-a-provider.md`, under "Resolve desired configuration", next to the existing sentence about not overwriting provider-specific settings:

> **When the portable VM and your provider resource can both express a setting**, the portable field is authoritative for the platform settings it maps to. Document, per portable field, which provider-resource paths it owns. Own leaves, not whole structs, so that provider-only settings next to them stay reachable.
>
> A provider-resource value on an owned path is **refused**, never silently overridden and never silently dropped:
>
> - If the conflict can be detected from the provider resource alone, reject it at admission.
> - Otherwise, report `UpToDate=False` with reason `InvalidConfiguration`, naming both fields.
>
> The same applies to maps and lists that both sides contribute to: a key or name collision is refused, not resolved.
>
> This rule is about values a user sets. A provider that persists resolved configuration into its own resource (see above) must keep what it writes apart from what users write, for example in status or in separate controller-managed fields, so that its own writes are never mistaken for a conflicting user value.

### FR-A3 Power keeps working during refusals

Add this to the same document:

> A provider **should** keep honoring `spec.powerState` while it refuses other changes. There is one exception: a provider may refuse to power **on** when doing so could harm data, for example when a disk has been replaced out of band. It should always honor power **off**.

### Part A acceptance

`make generate verify build test lint-go-full` pass, and the constant is used in at least one doc comment instead of the bare string.

---

## Part B – KubeVirt provider (provider repo)

### FR-B1 API

```go
// KubeVirtMachineSpec (additions)
// +optional
VirtualMachineTemplate *VirtualMachineTemplate `json:"virtualMachineTemplate,omitempty"`
// +optional
// +listType=map
// +listMapKey=name
// +kubebuilder:validation:MaxItems=61   // boot + the portable limit of 60 data disks
Disks []DiskOverride `json:"disks,omitempty"`

type VirtualMachineTemplate struct {
    // +optional
    Metadata TemplateMetadata `json:"metadata,omitempty"`   // labels, annotations
    // +optional
    // +kubebuilder:pruning:PreserveUnknownFields
    // +kubebuilder:validation:Schemaless
    // +kubebuilder:validation:Type=object
    // A KubeVirt VirtualMachineSpec. Paths owned by the vm-api.io VirtualMachine
    // are refused; see the ownership table in docs/architecture.md.
    Spec *runtime.RawExtension `json:"spec,omitempty"`
}

type DiskOverride struct {
    // Name is "boot" or a portable disk name.
    Name string `json:"name"`
    // +optional  // virtio | sata | scsi | usb
    Bus string `json:"bus,omitempty"`
    // +optional  // none | writethrough | writeback
    Cache string `json:"cache,omitempty"`
    // +optional  // native | threads | default
    IO string `json:"io,omitempty"`
    // +optional
    Serial string `json:"serial,omitempty"`
    // +optional
    DedicatedIOThread *bool `json:"dedicatedIOThread,omitempty"`
}
```

- **FR-B1.1** The field is mutable. Changes follow the day-2 rules (FR-B6.3).
- **FR-B1.2** The template stays **unstructured** end to end. It is never decoded into the `kubevirt.io/api` Go types for rendering, because a field newer than the provider's build would then be refused or lost on re-serialization, which brings back the version skew D2 avoids. The ownership checks (FR-B4.2) read it as unstructured data too. KubeVirt's schema validates the result at apply time (D3).
- **FR-B1.3** The disk enum values are taken from KubeVirt v1.10's `DiskTarget` and `DriverCache`/`DriverIO` constants. Verify them against `kubevirt.io/api` during implementation.

### FR-B2 Ownership table

Paths are relative to `virtualMachineTemplate.spec`, which is a KubeVirt `VirtualMachineSpec`, so the VMI spec is at `template.spec`. The classes are:

- **S (static):** refused at admission, and re-checked by the controller.
- **X (cross-object):** reported as `InvalidConfiguration`.
- **T (template):** owned by the template.

| Path | Owner | Class | Use instead |
|---|---|---|---|
| `runStrategy`, `running` | power | S | `vm-api.io` `spec.powerState`, and `KubeVirtMachine` `spec.runStrategy` for the "on" strategy |
| `instancetype` | portable | S | `spec.instanceType.name` with `spec.instancetypeKind` |
| `dataVolumeTemplates` | portable | S | `spec.bootDisk`, `spec.disks` |
| `preference`, all other VM-level fields | template | T | — |
| `template.metadata.labels`, `.annotations` with key prefix `vm-api.io/` or `infrastructure.kubevirt.vm-api.io/` | provider | S | — |
| `template.metadata.labels`, `.annotations`, all other keys | template | T | (replaces `spec.templateAnnotations`) |
| `template.spec.hostname` | portable | S | `spec.network.hostName` |
| `template.spec.startStrategy` | power | S | `spec.powerState` |
| `template.spec.accessCredentials` | portable | S (D6) | `spec.sshPublicKeys`, `spec.sshKeyPropagation` |
| `template.spec.networks`, `domain.devices.interfaces`, `domain.devices.autoattachPodInterface` | portable | S | `spec.network.interfaces`; per-NIC tuning in `KubeVirtMachine` `spec.interfaces[]` |
| `template.spec.nodeSelector[<failureDomainTopologyKey>]` | portable | S (the key comes from the `KubeVirtMachine` itself) | `spec.failureDomain` |
| `template.spec.nodeSelector`, other keys | template | T | — |
| `template.spec.domain.cpu.sockets`, `.cores`, `.threads` | portable | S (D6) | `spec.instanceType` |
| `template.spec.domain.cpu.*`, all other leaves (`model`, `dedicatedCpuPlacement`, `numa`, `features`, `isolateEmulatorThread`, `realtime`, …) | template | T, with a caveat (FR-B2.3) | — |
| `template.spec.domain.memory.guest`; `domain.resources.requests.memory`, `.limits.memory` | portable | S (D6) | `spec.instanceType` |
| `template.spec.domain.memory.*`, all other leaves (`hugepages`, `maxGuest`); `domain.resources`, other keys | template | T, with a caveat (FR-B2.3) | — |
| `template.spec.domain.firmware.bootloader` | portable | S (D6) | `spec.firmware` |
| `template.spec.domain.firmware.*`, all other leaves (`serial`, `uuid`, `kernelBoot`, …) | template | T | — |
| `template.spec.domain.features.smm` | portable | S (D6) | `spec.firmware.secureBoot` |
| `template.spec.domain.features.*`, all other leaves | template | T | — |
| `template.spec.domain.devices.tpm` | portable | S | `spec.firmware.tpm` |
| `template.spec.volumes[]` named `boot` or `cloudinit`, or starting `disk-` | portable | S | `spec.bootDisk`, `spec.disks`, `spec.bootstrap` |
| `template.spec.volumes[]` with source `dataVolume`, `persistentVolumeClaim`, `cloudInitNoCloud` or `cloudInitConfigDrive` | portable | S | same |
| `template.spec.volumes[]`, other names and sources (`containerDisk`, `configMap`, `secret`, `serviceAccount`, `downwardAPI`, `emptyDisk`, …) | template | T | — |
| `template.spec.domain.devices.disks[]` named `boot` or `cloudinit`, or starting `disk-`; any `bootOrder` | portable | S | `KubeVirtMachine` `spec.disks[]` for tuning |
| `template.spec.domain.devices.disks[]`, others | template | T | — |
| `metadata.labels` (VM) with a key equal to a portable `tags` key | portable | X | `spec.tags` |
| `metadata.labels` (VM) with key prefix `vm-api.io/` or `infrastructure.kubevirt.vm-api.io/` | provider | S | — |
| `template.spec.terminationGracePeriodSeconds` | template | T (default 180 when unset) | (replaces `spec.terminationGracePeriodSeconds`) |
| `template.spec.tolerations`, `affinity`, `priorityClassName`, `evictionStrategy`, `domain.devices.gpus`, `hostDevices`, `filesystems`, probes, … | template | T | (some replace removed passthroughs, FR-B7) |
| `KubeVirtMachine` `spec.disks[].name` not `boot` and not a portable disk name | — | X | — |
| `template.spec.subdomain` | portable | S | `spec.network.hostName` (FQDN) |
| `template.spec.dnsPolicy`, `dnsConfig` | portable | S (conservative: one DNS source; may be relaxed once tested) | `spec.network.nameservers`, `searchDomains` |
| `template.spec.affinity`, `topologySpreadConstraints` | template | T (additive to the failure-domain `nodeSelector`; a contradiction leaves the VMI unschedulable, reported as `WaitingForCapacity`) | — |
| `template.spec.serviceAccountName` | template | T (see K6: the pod identity, same trust model as a Pod) | — |
| `template.spec.domain.cpu.maxSockets`, `domain.memory.maxGuest`, `domain.resources.requests.cpu`, `.limits.cpu` | portable | S | `spec.instanceType` |
| `template.spec.domain.firmware.kernelBoot` | portable | S | `spec.bootDisk` |
| `template.spec.utilityVolumes` (PVC-backed) | portable | S | `spec.disks` |
| `updateVolumesStrategy` | portable | S (it migrates provider-owned volumes) | — |
| `template.spec.domain.launchSecurity`, `architecture`, `domain.reservedOverhead` | template | T (KubeVirt validates combinations with the owned firmware leaves) | — |
| owned leaves the provider leaves unset (for example `subdomain`) | — | — | A template `preference` may fill them: KubeVirt applies preferences only where the VM leaves a field unset. That is KubeVirt's own semantics, and it is documented, not refused. |

- **FR-B2.1** `bootOrder` is owned on every disk and interface. The provider keeps setting it as today: 1 on the boot disk, or, when the boot disk is blank, 2 on the boot disk and 1 on the first NIC (`render.go:renderDisks`, `intent.go`). Template disks and interfaces may not set it, so a template device cannot take over booting.
- **FR-B2.3** KubeVirt's instancetype rule still applies on top of this table, and the provider does not change it. When the KubeVirt VM has an instancetype, from `instanceType.name` or from the DataSource's `default-instancetype` label (`render.go:renderSizing`), KubeVirt refuses:
  - any `domain.memory` field, and memory in `domain.resources`;
  - CPU requests and limits in `domain.resources`;
  - `cpu.model`, `dedicatedCPUPlacement`, `isolateEmulatorThread`, `numa` and `realtime`, if the instancetype also sets them.

  Source: `pkg/instancetype/apply/cpu.go` and `memory.go`, at KubeVirt `f9f998835d`. These refusals arrive as virt-api errors and are reported through FR-B4.3. The provider does not duplicate them in the policy, because which fields conflict depends on the instancetype's contents. The user guide states the rule: with a named instancetype, set these through the instancetype or preference.
- **FR-B2.2** The table becomes the first section of a new `docs/ownership.md`, and the architecture doc's §5.1 links to it. A unit test parses that table and checks each S row against the policy file and against the controller's check list. This follows the pattern of 001's SC-6.

### FR-B3 Render by overlay

- **FR-B3.1** `renderVM` renders the owned leaves as today, converts them to unstructured data, and **overlays** them onto a deep copy of the unstructured template, leaf by leaf, with lists merged per FR-B3.2. It no longer builds the VM from scratch. For example, `renderFirmware` sets `features.smm`, and must not replace `d.Features` as it does today (`render.go`), which would drop the template's `hyperv` and `acpi`. The same applies to `Firmware`, `CPU` and `Memory`: set only the owned leaves.
- **FR-B3.2** Lists. In the provider-owned atomic lists (`volumes`, `domain.devices.disks`), the portable items come first, in today's order: boot, data disks in portable order, then cloudinit. The template items follow in template order. `networks` and `interfaces` are provider-only.
- **FR-B3.3** Maps (`labels`, `annotations`, `nodeSelector`): the union of template and owned keys. A collision on an owned key can't reach this step, because FR-B4 refuses it first.
- **FR-B3.4** `spec.disks[]` and `spec.interfaces[]` overrides are applied to the portable items after the overlay.
- **FR-B3.5** The render stays pure and golden-tested. Add golden cases for: an empty template, which must render byte-identical to today's output without the removed fields; a full US1 template; and `features.hyperv` next to Secure Boot.

### FR-B4 Validation layers

- **FR-B4.1 Admission (S rows).** Add a ValidatingAdmissionPolicy `vm-api-provider-kubevirt-template-ownership` to `config/policy/`.
  - **Scope:** `CREATE` and `UPDATE` on `kubevirtmachines`, with `failurePolicy: Fail`.
  - **Ratcheting:** on UPDATE, the rules run only when `spec.virtualMachineTemplate` changed (`oldObject.spec.virtualMachineTemplate != object.spec.virtualMachineTemplate`), and the provider's and the core's service accounts are exempt. Otherwise an object admitted before the policy existed (FR-B4.2) could not get its finalizer removed or its owner reference added, both of which are main-resource UPDATEs, and so could be neither adopted nor deleted.
  - **Variables:** a `vmi` variable guarding every `has()` step, as in the §9 probe.
  - **Messages:** each S row in its own validation, with a message of the form `"<path> is owned by the vm-api.io VirtualMachine; use <field> instead"`.
  - **Malformed types:** a malformed value, for example `volumes` given as a string, makes the expression error, and `failurePolicy: Fail` turns that into a denial. That was measured, so the policy needs no type checks of its own.
- **FR-B4.2 Controller re-check (S and X rows).** The reconciler runs the same S checks in Go, plus the X checks. Any failure is a blocking `InvalidConfiguration`: the spec apply is skipped, and power still applies (FR-B5). This covers clusters without `config/policy` (US6), objects admitted before the policy existed, and X rows, which no admission check can see.
- **FR-B4.3 KubeVirt (everything else).** The provider classifies errors from the spec apply as follows:
  - **`InvalidConfiguration`, with virt-api's message verbatim:** HTTP 422 Invalid, or an admission denial from KubeVirt's webhooks.
  - **`ProviderError`:** any other error, as today.

  This covers typos (D3), references to missing volumes, and KubeVirt's own instancetype conflicts.

### FR-B5 Separate power apply

- **FR-B5.0** No power apply or power subresource call is ever made on a VM the machine does not control (`metav1.IsControlledBy`). A `NameConflict` on the VM itself therefore still freezes power. Only blocking issues elsewhere stop freezing it.
- **FR-B5.1** There are two SSA field managers, both running as the provider's service account and both applying with `ForceOwnership`:
  - `vm-api-provider-kubevirt` (spec) applies everything **except** `spec.runStrategy`;
  - `vm-api-provider-kubevirt-power` applies **only** `spec.runStrategy`.

  `ForceOwnership` stays because virt-api and virt-controller co-own `runStrategy` after a stop (findings F22). The `config/policy/provider-owned-vm.yaml` exemption is by user name, so it covers both managers.
- **FR-B5.2** The order within a reconcile:
  1. If the VM doesn't exist and nothing is blocking, the spec manager creates it **with** `runStrategy`.
  2. Otherwise, the power manager applies `runStrategy` first.
  3. The spec manager then applies without `runStrategy`, but only after the VM's `managedFields` show the power manager owning `f:runStrategy`. Until then the spec manager keeps including it.

  This handles VMs created by today's single manager. Once a field has another owner, removing it from one manager's apply leaves it in place; when the removing manager is the sole owner, the field is deleted. **This hand-off must be verified in envtest before it is relied on** (§11, K1).
- **FR-B5.3** What power does while something is blocking. Power off always applies. Power on (a start, or an unpause, FR-B5.4) is refused while a `DiskLost` issue exists, because the replaced PVC would boot. In that case `powerState` stays as it is, and `UpToDate` shows `DiskLost`.
- **FR-B5.4** The stop, pause and unpause subresource calls (`powerBeforeApply`, `powerAfterApply`) move outside the blocked path with the power apply. Today they sit inside the same `if !blocked` block as the spec apply (`controller.go`). The `DiskLost` rule of FR-B5.3 also covers unpause. That is a conservative choice: whether resuming a guest whose PVC was replaced out of band is safe has not been tested. Add an envtest: a VM blocked by `InvalidConfiguration` still hard-stops (`PoweredOff` with `powerOffMode: Hard`) and still pauses (`Suspended`).
- **FR-B5.5** This is a behavior change for today's blocking reasons (`Unauthorized`, `InvalidConfiguration`, `ReferenceNotFound`, and `NameConflict` on disks or Secrets): on an existing VM the machine controls, they no longer freeze power. A `NameConflict` on the VM itself still does (FR-B5.0). Record it in `docs/findings.md` under the next free finding number (F23 is taken), and add an envtest: a bad portable static prefix makes `UpToDate=False/InvalidConfiguration`, and `PoweredOff` still yields `Halted`.

### FR-B6 Status

- **FR-B6.1** Every refusal names the template path, and the portable field to use if there is one. Example: `virtualMachineTemplate.spec.template.spec.domain.cpu.cores is owned by spec.instanceType on the vm-api.io VirtualMachine`.
- **FR-B6.2** `InvalidConfiguration` keeps its current place in `upToDatePrecedence`.
- **FR-B6.3** Day 2 is unchanged in mechanism. A template change raises the VM's generation, which KubeVirt syncs (`desiredGeneration`, F20). A change KubeVirt can't apply live raises `RestartRequired`, which is reported as `RequiresPowerOff`.

### FR-B7 Removals and migration

| Removed field | Template equivalent |
|---|---|
| `preference` | `virtualMachineTemplate.spec.preference`. The DataSource default-preference labels still apply when it's unset. |
| `terminationGracePeriodSeconds` | `…template.spec.terminationGracePeriodSeconds`, still defaulting to 180 |
| `evictionStrategy` | `…template.spec.evictionStrategy` |
| `nodeSelector` | `…template.spec.nodeSelector`, except the failure-domain key |
| `tolerations` | `…template.spec.tolerations` |
| `priorityClassName` | `…template.spec.priorityClassName` |
| `templateAnnotations` | `…template.metadata.annotations` |

The fields that stay, because they have provider semantics rather than being passthroughs, are `instancetypeKind`, `failureDomainTopologyKey`, `runStrategy`, `interfaces[]`, `sshKeyPropagation` and `cloudInitDataSource`. `disks[]` is added.

The removal and the new field touch these files, and every one must change in the same PR:

- `api/v1alpha1/kubevirtmachine_types.go`, the CRD, and deepcopy
- `controllers/kubevirtmachine/intent.go` and `render.go`
- `testdata/golden/*`
- `hack/demo.sh`: the TCG hook sidecar moves to `virtualMachineTemplate.spec.template.metadata.annotations`. Re-record the demo.
- the e2e and testing fixtures that use `templateAnnotations`
- `README.md`
- `docs/user-guide.md`
- `docs/testing.md`
- `docs/architecture.md`: §1.1, §5.1, §9, §12.1 (most "not reachable" rows become reachable) and §14
- the `provider-owned-vm.yaml` message, which should point to `KubeVirtMachine.spec.virtualMachineTemplate` for KubeVirt-only changes

### FR-B8 Tests

- **Unit:** the ownership checks, one case per S and X row; the overlay (FR-B3.1); error classification (FR-B4.3); and the doc-table parser (FR-B2.2).
- **envtest:**
  - US3 and US6: the policy is not installed, because envtest doesn't load `config/policy`.
  - The two-manager hand-off from a VM created by the single-manager code (K1).
  - FR-B5.3, FR-B5.4 and FR-B5.5.
- **e2e:**
  - US1, asserting `cpu.model` and the configMap disk inside the guest;
  - US2 against the real policy, one case per class of S row;
  - US4 with a dangling disk reference;
  - US5 with a restart-only template field.

---

## 9. Evidence

The probes ran on the e2e kind cluster (Kubernetes v1.34.11, KubeVirt v1.10) on 2026-11-28, against throwaway objects that were deleted afterwards.

| Claim | Status | How |
|---|---|---|
| CRD CEL rules can't read fields under an open schema | **Measured** | A probe CRD with a rule on `self.domain.cpu` was rejected at CRD creation with `undefined field 'domain'`. |
| A ValidatingAdmissionPolicy can, with leaf precision | **Measured** | Real nesting (`spec.virtualMachineTemplate.spec.template.spec…`), dry-run creates. Allowed: `{}`, `cpu.model` + `dedicatedCpuPlacement`, and a `configMap` volume named `cfg`. Refused: `cpu.cores`, a volume named `disk-a`, a PVC volume, and `runStrategy`. |
| A malformed type is refused | **Measured** | `volumes: "notalist"` made the expression error, and the request was denied under `failurePolicy: Fail`. |
| SSA on a `kubevirt.io` VM rejects unknown fields in every `fieldValidation` mode | **Measured** | `kubectl apply --server-side --dry-run=server --validate={strict,warn,ignore}` with `autoattachSerialConsle`: all three failed with `field not declared in schema`. |
| Sizes: `VirtualMachineSpec` ≈161 KB and `template.spec` ≈133 KB per version (v1 and v1alpha3); KubeVirt VM CRD 374 KB; our CRD schema ≈12 KB (27.5 KB as a stored object, including its last-applied annotation) | **Measured** | Compact JSON of the live CRDs, from `kubectl get crd -o json`. |
| A typed embed fits once, but two served versions exceed 256 KiB | **Derived** | From the sizes. 256 KiB is the annotation size limit that client-side `kubectl apply` writes. |
| KubeVirt refuses instancetype/VM-spec conflicts, synchronously when it can and asynchronously otherwise | **Source** | `pkg/instancetype/webhooks/vm/admitter.go` (`ApplyToVM` returns conflicts as status causes, and admits when the instancetype can't be found) and `pkg/instancetype/controller/vm/controller.go:256`, at KubeVirt `f9f998835d`. |
| The two-manager `runStrategy` hand-off keeps the field | **Unverified** | K1 |
| The policy's runtime cost on large `dyn` lists stays within the CEL budget | **Unverified** | K2 |
| A typed schema silently prunes newer fields under `fieldValidation: Warn` | **Unverified** | Moot under D2. Listed because a reviewer may propose a typed schema. |

## 10. Alternatives considered

| Alternative | Why not |
|---|---|
| Keep curated fields only | Always incomplete, always behind KubeVirt. This is the status quo being fixed. |
| A JSON or strategic-merge patch overlay on the rendered VM | It can modify owned paths unless every patch is evaluated against the rendered result, and it is hard to review. SSA's atomic KubeVirt lists also make list patches all-or-nothing. |
| A typed embedded schema | Size, skew, and `required: [template]` (D2). Its benefit, `kubectl explain` and schema errors at admission, is partly recovered by FR-B4.3, though asynchronously. |
| Portable values silently override template values | Breaks the "never silently drop" rule that VM API already applies to `UnsupportedByProvider`. A user who wrote `cores: 4` would get something else without being told. |
| A webhook for ownership checks | A ValidatingAdmissionPolicy does the same with no server or certificates (D4). |
| Merge template disks and NICs into portable items by name | A second, leaf-level allowlist schema inside atomic lists (D9). `spec.disks[]` and `spec.interfaces[]` cover the tuning knobs explicitly. |

## 11. Risks and open items

| ID | Risk / open item | Mitigation |
|---|---|---|
| K1 | The `runStrategy` hand-off between field managers (FR-B5.2) may not behave as described. If the spec manager stops applying a field while the power manager does not yet co-own it, SSA deletes the field. | An envtest, written first: create the VM with the single-manager code, then run the new code. Assert that `runStrategy` is never absent between reconciles, and that `managedFields` end with only the power manager (plus virt-api and virt-controller) owning it. If it fails, fall back to one manager, with power applied by a second apply that carries the last accepted spec. |
| K2 | The CEL cost estimator may reject the policy, or a runtime request may exceed the budget, because the open schema gives no `maxItems` on `dyn` lists. | Check the policy's `status.typeChecking` and test a request with 256 volumes. If it is too costly, move the list rules to the controller re-check (FR-B4.2): they become async, but stay reported. |
| K3 | A KubeVirt release adds a VM field that overlaps a portable field (for example new sizing knobs). Until the table is updated, the template could set it. | The table is checked against KubeVirt's schema in CI: a test lists every leaf under `domain.cpu`, `domain.memory`, `domain.firmware`, `devices.disks` and `devices.interfaces` from the vendored `kubevirt.io/api`, and fails on any leaf that is not classified. Bumping `kubevirt.io/api` then forces a decision. |
| K4 | Users lose `kubectl explain` for the template. | The documentation links KubeVirt's API reference for the version that was tested. `kubectl explain virtualmachines.kubevirt.io.spec` works on the same cluster. |
| K5 | Errors arrive asynchronously, so GitOps tools show a successful sync followed by a False condition. | That's normal Kubernetes behavior, and it already applies to every `UnsupportedByProvider` row. A dry-run webhook could be added later (D10). |
| K6 | Template Secrets and ConfigMaps (`secret` and `configMap` volumes), and `serviceAccountName`, are used by virt-launcher, not by the provider. A user could mount a Secret in the namespace that they cannot read themselves. | The same trust model as creating a Pod or a KubeVirt VM directly, both of which can mount any Secret in their namespace. The provider never reads these Secrets. Document it in architecture §10. The provider adds no extra Secret access. |
| K7 | Errors are reported in `UpToDate`, but the contract does not say which generic generation a provider's condition refers to, so the core can mirror a stale result under a new generation (architecture §13.1, R1). That affects every refusal this spec adds. | Out of scope here. It needs its own contract change in Part A of a follow-up spec: providers report the generic generation they acted on, and the core reports `Unknown` until it catches up. |
