# 004 and VM Operator (vSphere): fit review and proposals

| | |
|---|---|
| Date | 2026-12-05 |
| Status | **Proposals for discussion.** Only P1 is applied (spec.md FR-4.5, and the claim controller); the rest are still proposals. |
| Sources | VM Operator upstream-equivalent checkout `vm-operator_bug-fix-wait-for-promote-on-snapshot` (**U**, files last changed by 992117622, 2026-11-25); the unmerged prototype `vm-operator_kubevm-bootstrap`, branch `vm-api-module-migration` (**K**). Paths are relative to those roots. Citations marked ✔ were re-read by hand; the rest come from a research pass. |

## 1. Two ways a vSphere provider can be shaped

| | (a) Wrapper CRD | (b) VMOP `VirtualMachine` is the provider object |
|---|---|---|
| Shape | A `vm-api-provider-vsphere` ships its own kind (say `VSphereMachine`) and `VSphereMachineTemplate`. Its controller creates a VMOP `VirtualMachine`, as the KubeVirt provider creates a KubeVirt VM. | The generic VM's `infrastructureRef` names a `vmoperator.vmware.com` `VirtualMachine`. VMOP hosts the core, links the two, and writes the contract status. |
| Exists today | No. | Prototyped in K, not merged, behind `FSS_WCP_VMSERVICE_KUBEVM_PROVIDER`. The go.mod says "DEMO ONLY" ✔. K adds the backlink `vm-api.io/virtual-machine` (`pkg/kubevm/link.go:22`) ✔, the `InfrastructureReady`/`UpToDate` conditions, contract status fields, a create-time mutator that requires the generic VM, and a `kubevmlink` controller that copies generic `spec.powerState`. |
| VMOP changes | **None.** | Some, listed in §3. |
| Identity used for VMOP admission | The provider's service account, which is not VMOP-privileged, so every VMOP webhook guard applies to stamped VMs. | The pool and claim controllers run inside the VMOP manager, under its privileged service account. VMOP skips several guards for privileged callers (§3.2). |

**Recommendation.** Both shapes work with 004, but in different ways:
- **(a) needs nothing from VMOP.** Choose it if VMOP must stay untouched.
- **(b) is the path already prototyped.** It works with 004 too, provided the template kind closes the privileged-identity gap (§3.2, P2). That fix is a CRD rule, not a VMOP change.

Either way, the changes below go into the vSphere template kind and into 004's provider contract (FR-6). The core warm-pool code needed only the one change in P1, which is now made.

## 2. Proposed changes to 004

| # | Change | Why | Priority |
|---|---|---|---|
| P1 | **Never write `Suspended` over a desired `PoweredOff`; go through `PoweredOn`.** It applies to the claim's power translation and its restore of a manual edit (FR-4.5), to the fallback leaving `PowerOff` (FR-4.7), and to the pool (FR-4.2.8, which already powers on lost-suspend members first). **Implemented:** FR-4.5 now states the rule. The claim's `applyPower` writes `PoweredOn` first, and writes `Suspended` only once the VM is observed `PoweredOn` and `Ready` (or already observed `Suspended`). Two back-to-back writes would pass admission but leave the platform order undefined. The pool's `warm()` needs no guard: it suspends only members observed `PoweredOn`, and powers lost-suspend members on first. | VMOP rejects a desired `PoweredOff`→`Suspended` transition for every caller (U `webhooks/virtualmachine/validation/virtualmachine_validator.go:2525-2546`) ✔. Under (b) `kubevmlink` copies the generic value, so the write would be denied. Under (a) the provider would have to work around it. The guard is harmless for KubeVirt, where it also avoids a claim stuck in `Suspending` (R4.9). | **Done** |
| P2 | **FR-6.3 (per-instance and reserved fields): the vSphere template kind rejects, in CEL:** `instanceUUID`, `biosUUID`, `bootstrap.cloudInit.instanceID`, `network.hostName`, `network.interfaces[].macAddr` and static addresses, `volumes[].persistentVolumeClaim`, `groupName`, `reserved.*`, and `vmoperator.vmware.com/` label and annotation keys. FR-6.3 should say that a provider lists its own reserved prefixes, as 004 reserves `vm-api.io/`. | A verbatim copy of these gives N members the same identity or the same PVC. VMOP defaults the UUIDs when they are empty (U `mutator.go:697-752`), and `biosUUID` is only format-checked, so duplicates are accepted (`validator.go:3894-3903`). Under (b) the CEL rule runs against the *template author*. That is what keeps the privileged stamping identity from laundering fields a user may not set directly (§3.2). | **Needed** |
| P3 | **Under (b): the template must not set the fields the generic VM delegates** (`className`, `image`/`imageName`, `storageClass`, `powerState`). These come from the generic template. | K's `kubevmlink` reports `UpToDate=False/UnsupportedByProvider` when they drift (`kubevmlink_controller.go:198-220`), so a member would never be up to date. | Needed for (b) |
| P4 | **Pace suspends.** FR-4.2.8 suspends every Ready member in one reconcile. Reuse the slow-start batches (1, 2, 4, …) for suspend patches, or add `maxConcurrentSuspends` to the pool. | A vSphere suspend writes guest memory to the datastore. VMOP runs the power operation synchronously inside a reconcile worker shared by all VMs (U `resources/vm.go:123-156`). A large pool would occupy every VMOP worker and storage path at once. | Needed for vSphere; harmless elsewhere |
| P5 | **Document vSphere's suspend semantics in the user guide (T054):** suspend frees CPU *and* memory, but resume time and datastore space grow with RAM. SC-2's 500 ms target does not apply, so the per-platform table (spec §7.2) should say so. Recommend `suspendMode: Hard` for pools: the default `TrySoft` tries guest standby first and can wait up to 5 minutes (U `power_state.go:32`, `:286-326`). | Sets expectations. Agentic latency targets are a KubeVirt (pause) property, not a vSphere one. | Needed (docs) |
| P6 | **A suspend the provider fails without saying `PowerStateUnsupported` must not stall the claim.** VMOP reports a failed power operation only as `PowerStateSynced=False` (U `vmprovider_vm.go:1755-1760`). Primary fix: the provider maps it. Under (b), `kubevmlink` reports `PowerStateUnsupported` when the class has vGPU or passthrough devices, or when a suspend fails as unsupported. Optional core addition: a `Suspending` timeout that applies `suspendFallback`. | Today such a claim sits in `Suspending` with the provider's message, which is visible but never resolves. | Provider-side needed; core timeout nice to have |
| P7 | **Name budget for Windows guests.** VMOP defaults the hostname to the VM name and caps it at 15 characters for Sysprep (U `pkg/util/vmopv1/network.go:63-84`). Members are `<pool>-xxxxx`, so a Windows pool name must be at most 9 characters. State this in FR-2.4's doc, or let the vSphere template set a hostname prefix. | Avoids silent truncation and duplicate hostnames. | Nice to have |
| P8 | **Template naming.** `VirtualMachineTemplate` is already a Go type in VMOP v1alpha6 (U `virtualmachinetempl_types.go:69`, not a CRD). A VMOP-side template kind therefore needs another name and the `vm-api.io/stamped-kind` CRD annotation, which 004 already supports (FR-L). | No change to 004. It confirms the override is needed. | Info |

Already compatible, with no change:
- VMOP rejects `Suspended` on create (U `validator.go:2463`) ✔. 004 always stamps `PoweredOn`, both in the template rule and on the cold path.
- K's mutator denies a provider create when the generic VM is missing, but 004 creates the generic VM first. A failed provider create is now finished by `EnsureProviderObject`, which the B2 test covers.
- VMOP restricts no ownerReferences, and the claim's adopt patch touches only the generic VM.

## 3. Changes VM Operator would need (only for shape b)

### 3.1 Additive and opt-in: safe for standalone VMOP

- CRD labels `vm-api.io/v1alpha1` and `vm-api.io/supports-suspend: "true"` on the `virtualmachines.vmoperator.vmware.com` CRD. Without them 004 will not stamp the kind (D10). Nothing reads these labels unless vm-api is installed.
- A template CRD (P8) carrying `vm-api.io/v1alpha1`, `vm-api.io/provider-template: "true"` and `vm-api.io/stamped-kind: VirtualMachine`, with the P2/P3 CEL rules. Standalone VMOP never sees it unless it is installed.
- `kubevmlink` reports `PowerStateUnsupported` (P6), behind the existing feature switch.
- RBAC for generic VMs, pools, claims, CRD reads and Leases, again behind the switch.

### 3.2 Behaviour changes: need discussion with VMOP owners

1. **The privileged stamping identity (confused deputy).**
   - Under (b) the pool and claim controllers create VMOP VMs as the VMOP service account.
   - VMOP skips its label, annotation and `instanceUUID` guards for privileged callers (U `pkg/builder/auth.go:55-58`, `validator.go:2846,2950`, `mutator.go:703`).
   - So a user who can write a template could reach fields that VMOP forbids them to set on a VM directly.
   - Options:
     - P2's template CEL, which runs against the user. This is the recommended option and needs no VMOP change.
     - A separate service account or impersonation for stamping.
     - Asking VMOP to treat the vm-api controllers as non-privileged.
2. **The `vm` → `vspherevm` short-name rename** in K (`types.go:1633`). It breaks standalone users' `kubectl get vm` habits and scripts. 004 does not need it: K renames only to avoid a clash with the generic `VirtualMachine`'s `vm`. A better fix is to give the *generic* kind a less contested short name. KubeVirt also uses `vm`, and the e2e run hit that ambiguity.
3. **Running the core in-process** widens what the VMOP service account does on users' behalf. This is the same point as item 1, seen from the deployment side.

## 4. Open questions the code can't settle

- vSphere suspend and resume latency against RAM, and the datastore space each suspended member uses. This needs a powerbench run on vSphere (SC-5 for vSphere).
- Whether `StandbyGuest` (the TrySoft path) ever reaches a vSphere `suspended` state, or leaves the VM powered on in guest standby. The latter would never read back as `Suspended`.
- Whether guest DHCP leases outlive a long suspend. MACs and NetworkInterface CRs persist, but whether addresses are stable after resume is outside VMOP.
- Whether deleting a suspended VM whose template has `powerOffMode: Soft` fails, because there is no running guest to shut down (U `virtualmachine/delete.go:30-39`, inference). If it does, P5 should also recommend `powerOffMode: TrySoft`.
- Which device classes vSphere refuses to suspend (vGPU, DirectPath I/O, instance storage), which feeds P6.
- Whether the vSphere template embeds VMOP's full `VirtualMachineSpec` or a narrowed spec.
