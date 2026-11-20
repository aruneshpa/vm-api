# Research: KubeVirt provider for VM API

Companion to [spec.md](spec.md). Each entry is a fact the spec relies on, where
it was read, and what the spec does with it. Facts marked **VERIFY** were not
confirmed from source while writing the spec. The implementing agent must
confirm them before building on them and record the result here.

Read on 2026-11-19 at the following upstream versions:

| Project | Version | Where |
|---|---|---|
| KubeVirt | `v1.10.0` (latest release) | `kubevirt/kubevirt` |
| CDI | `v1.66.1` (latest release) | `kubevirt/containerized-data-importer` |
| CAPK | `v0.11.2` | `kubernetes-sigs/cluster-api-provider-kubevirt` |
| AWS provider (prior art) | PR head `4aa3e5aa` | `vmware-tanzu/vm-operator#1960`, `external/kubevm-provider-aws` |
| Proxmox provider (prior art) | `main` (shallow clone) | `klarsmith/kubevm-provider-proxmox` |
| VM API (this repo) | `dde113a` | `api/v1alpha1`, `controller/` |

## R1. VM API core behavior (this repo)

| # | Fact | Source | Consequence |
|---|---|---|---|
| R1.1 | The core watches only `VirtualMachine`. It requeues every 10 s only while the provider is `!ready && len(addresses)==0`. After readiness, provider-side changes (power flips, address changes) do not reach `VirtualMachine.status` until a full resync. | `controller/controllers/virtualmachine/virtualmachine_controller.go` `AddToManager`, `reconcileStatus` | Spec A5: the core gets a dynamic watch on adopted provider kinds. Proxmox hit the same gap and used a "nudge" annotation (`nudge.go`). Its upstream fix was proposed as vm-operator#2008. |
| R1.2 | `reconcileDelete` deletes whatever `infrastructureRef` names, even when the object was never mutually linked or owned. | same file, `reconcileDelete` | Spec A6. The AWS provider recorded this as finding F1. |
| R1.3 | The provider GVK resolves through the RESTMapper's preferred version. The `ObjectReference` doc comment instead says it resolves from "a well-known label" on the CRD. | `providerGVK` vs `common_types.go` `ObjectReference` doc | Spec A4: fix the comment to match the code. |
| R1.4 | `status.powerState` on the generic VM is enum-validated (`PoweredOn;PoweredOff;Suspended`). A provider that reports any other string makes the core's status patch fail. | `common_types.go` `PowerState` | Spec B6: providers report only enum values, or leave the field unset. |
| R1.5 | The API module pins `k8s.io/apimachinery v0.31.0` and `controller-runtime v0.19.0`. The controller module uses `replace github.com/vm-api/vm-api => ../` with a zero pseudo-version. | `go.mod`, `controller/go.mod` | Spec B1 / risk K1. A downstream module requires both at real pseudo-versions, and MVS picks those. Proxmox did this with no `replace`. |
| R1.6 | `InstanceTypeSpec`'s "exactly one of" and `DiskSource`'s "exactly one of" are documented but not enforced. A blank data disk with no size is accepted. | `virtualmachine_types.go` | Spec A3. |
| R1.7 | `NetworkSpec.Nameservers` says it "applies to every interface that does not specify its own", but no per-interface nameserver field exists. | `virtualmachine_types.go` | Spec A4: fix the comment. |

## R2. Prior-art providers

| # | Lesson | Source | Spec requirement |
|---|---|---|---|
| R2.1 | Two-sided link. The provider object carries `<group>/virtual-machine: <vm>`, and the provider acts only when the VM's `infrastructureRef` names it back. | AWS README; Proxmox `internal/link/link.go` | FR-B3.* |
| R2.2 | Read intent fresh every reconcile. Report every field the provider does not act on in `UpToDate=False/UnsupportedByProvider`, one phrase per field. | AWS `internal/intent/{intent,unsupported}.go` | FR-B5.*, FR-B6.6 |
| R2.3 | Build all conditions in one file so that reason vocabulary does not drift. | AWS `controllers/awsmachine/conditions.go` | FR-B6.7 |
| R2.4 | Lost status writes must not repeat platform operations. | Proxmox findings, "Lost status writes…" | FR-B7.4 |
| R2.5 | Read Secrets uncached (`client.CacheOptions.DisableFor`) so that RBAC can stay `get`-only. A cached read starts an informer that needs `list`/`watch` and hangs in-cluster. | Proxmox findings, second review #1 | FR-B10.2 |
| R2.6 | Gate failure backoff in status (`nextAttempt`), not in the requeue delay. Event-driven reconciles bypass requeue delays. | Proxmox findings, "Failed tasks back off" | FR-B9.2 |
| R2.7 | Put a generation-changed predicate on the `VirtualMachine` watch. Without it, the core's status writes trigger full provider rounds. | Proxmox findings, second review #9 | FR-B7.2 |
| R2.8 | Make decisions from live state, not a lagging summary. (Proxmox: `/cluster/resources` lags `/status/current`.) | Proxmox findings, "The resource listing lags" | FR-B6.2: decide from VMI conditions, not `printableStatus` alone |
| R2.9 | A parameter the platform rejects must not cause a retry storm. Make it terminal until the inputs change. | Proxmox findings, second review #11 | FR-B9.3 |
| R2.10 | Host the core in-process, in one manager with one Deployment. That means one provider per cluster. | AWS README "How it runs"; Proxmox `controllers/controllers.go` | FR-B11.1 |
| R2.11 | Proxmox needed provider-only `staticIPPrefixLength` and `gateway` (one value for every interface) because the portable API refuses prefix and gateway. | Proxmox user guide, "ProxmoxMachine spec" | Spec A2 |
| R2.12 | AWS rejects a create that carries spec fields, and the controller writes resolved fields into the spec. Proxmox mirrors resolved fields into spec. | AWS README, Proxmox user guide | Spec D6 does not copy this. The child `kubevirt.io` VM is the resolved, inspectable artifact. |

## R3. KubeVirt facts (`kubevirt/kubevirt@v1.10.0`)

Paths are under `staging/src/kubevirt.io/api/core/v1/` unless noted.

| # | Fact | Source | Used in |
|---|---|---|---|
| R3.1 | `VirtualMachineRunStrategy` values: `Always`, `Halted`, `Manual`, `RerunOnFailure`, `Once`, `WaitAsReceiver`. | `types.go` ~L2120 | B5 power |
| R3.2 | `StopOptions.GracePeriod *int64` "updates the VMIs terminationGracePeriodSeconds during shutdown". `VirtualMachineInstanceSpec.TerminationGracePeriodSeconds` exists. `DefaultGracePeriodSeconds = 30`. | `types.go` L39, L143, L3000 | B5 `powerOffMode` |
| R3.3 | `PauseOptions` exists, backing the VMI `pause`/`unpause` subresources. The VMI condition type is `Paused`, and the VM condition type is `Paused`. | `types.go` L779, L2496, L2967 | B5/B6 Suspended |
| R3.4 | VMI `Hostname` must pass `validation.IsDNS1123Label`, so **no dots**. `Subdomain` must be a DNS-1123 subdomain and produces `<hostname>.<subdomain>.<ns>.svc.<cluster-domain>`. | `types.go` L162–167; `pkg/virt-api/webhooks/validating-webhook/admitters/vmi-create-admitter.go` `validateHostNameNotConformingToDNSLabelRules` | B5 `hostName` |
| R3.5 | NoCloud meta-data carries `instance-id`, `local-hostname` (from the VMI hostname), and `public-keys`. | `pkg/cloud-init/cloud-init.go` `NoCloudMetadata`, `readCloudInitNoCloudMetaData` | B5 hostname/ssh |
| R3.6 | `CloudInitNoCloudSource` has `secretRef` (user data) and `networkDataSecretRef`. The Secret is read through the first-found key of `userdata`/`userData` and `networkdata`/`networkData`. **Arbitrary key names are not honored.** | `schema.go` L173; `pkg/cloud-init/cloud-init.go` L235–238 | B5 bootstrap: the provider writes a derived Secret |
| R3.7 | `accessCredentials[].sshPublicKey` has `source.secret` and `propagationMethod` ∈ {`configDrive`, `noCloud`, `qemuGuestAgent{users}`}. | `schema.go` L1660–1712 | B5 `sshPublicKeys` |
| R3.8 | `Bootloader{bios|efi}`. `EFI.SecureBoot` **defaults to true** when `efi` is set and "requires SMM to be enabled". `EFI.Persistent` defaults to false. | `schema.go` L274–301 | A1 / B5 firmware |
| R3.9 | `TPMDevice{enabled, persistent}`, both defaulting as documented: `enabled` true, `persistent` false. | `schema.go` L644–650 | A1 / B5 TPM |
| R3.10 | `Interface` has `model`, a binding method (`bridge`, `masquerade`, …) or `binding` plugin, `macAddress`, `bootOrder`, and `dhcpOptions`. Networks are `pod: {}` or `multus: {networkName}`. | `schema.go` L1455–1490, L1584–1592, L1819 | B5 network |
| R3.11 | VMI status `interfaces[]` has `name` (= the network/interface name), `mac`, `ipAddress`, `ipAddresses`, `interfaceName` (in-guest), and `infoSource` (`domain`, `guest-agent`, `multus-status`, `pod-status`). | `types.go` L984–999 | B6 addresses |
| R3.12 | VMI phases: `Pending`, `Scheduling`, `Scheduled`, `Running`, `Succeeded`, `Failed`, `WaitingForSync`, `Unknown`. | `types.go` L1206–1225 | B6 power mapping |
| R3.13 | VM `printableStatus` values: `Stopped`, `Provisioning`, `Starting`, `Running`, `Paused`, `Stopping`, `Terminating`, `CrashLoopBackOff`, `Migrating`, `Unknown`, `ErrorUnschedulable`, `ErrImagePull`, `ImagePullBackOff`, `ErrorPvcNotFound`, `DataVolumeError`, `WaitingForVolumeBinding`, `WaitingForReceiver`, `ErrorVMStateInUse`. | `types.go` L2188–2233 | B6 power mapping |
| R3.14 | VM status has `observedGeneration`, `desiredGeneration`, `runStrategy`, `startFailure{consecutiveFailCount, retryAfterTimestamp}`, `instancetypeRef`, and `preferenceRef`. VM condition `RestartRequired` is "added when changes made to the VM can't be live-propagated to the VMI". | `types.go` L2240–2330, L2499 | B6 `UpToDate` |
| R3.15 | `InstancetypeMatcher{name, kind, revisionName, inferFromVolume, inferFromVolumeFailurePolicy}`. `kind` ∈ {`VirtualMachineInstancetype`, `VirtualMachineClusterInstancetype`}, defaulting to **cluster**. `PreferenceMatcher` has the same shape. Instancetype API is `instancetype.kubevirt.io/v1beta1`. | `types.go` L4234–4322; `staging/src/kubevirt.io/api/instancetype/v1beta1` | B5 sizing |
| R3.16 | VMI status has `nodeName`, `guestOSInfo`, `migrationState`, and `evacuationNodeName`. | `types.go` L323–357, L1006 | B6 `providerMetadata` |
| R3.17 | `EvictionStrategy` ∈ {`None`, `LiveMigrate`, `LiveMigrateIfPossible`, `External`}. `VMRolloutStrategy` `LiveUpdate` propagates VM changes to the running VMI when possible. | `types.go` L2921–2924, L3501 | B2 provider-only fields; B6 `UpToDate` |
| R3.18 | `kubevirt.io/api` `v1.10.0` requires `go 1.26.0` and `k8s.io/api`/`apimachinery v0.36.4`. | `staging/src/kubevirt.io/api/go.mod` | Risk K1 |
| R3.19 | **Resolved in review.** The VMI `Paused` condition reasons are `PausedByUser`, `PausedIOError`, and `PausedByMigrationMonitor`. | `pkg/virt-handler/vm.go` `calculatePausedCondition` ~L1110–1147 | B5/B6: only `PausedByUser` is treated as `Suspended` and is unpaused by the provider. `PausedByMigrationMonitor` is reported as `Migrating`. |
| R3.21 | A cloud-init volume with neither user-data nor network-data is rejected. `noCloud` SSH propagation requires a NoCloud volume, and `configDrive` propagation requires a ConfigDrive volume. `qemuGuestAgent` propagation requires at least one user. On amd64, Secure Boot requires SMM. | `vmi-create-admitter.go` ~L1985, ~L1710–1735, ~L1625–1650 | B5 bootstrap rows, B2.3 `sshKeyPropagation` |
| R3.22 | Network data is read only when `networkDataSecretRef` is set. | `pkg/cloud-init/cloud-init.go` `resolveNoCloudSecrets` | FR-B5.2 |
| R3.23 | `inferFromVolume` is removed from the matcher once it has been applied. | `types.go` ~L4255 | B5: the provider resolves defaults itself and does not use `inferFromVolume` |
| R3.24 | DataSource default labels: `instancetype.kubevirt.io/default-instancetype`, `…/default-instancetype-kind`, `…/default-preference`, and `…/default-preference-kind`. | `staging/src/kubevirt.io/api/instancetype/register.go` L43–46 | B5 `instanceType` unset; B2.3 `preference` |
| R3.25 | Calling `stop` on `Always` patches the VMI grace period and the runStrategy. On `Halted`, a stop still takes effect if its `gracePeriod` is shorter than the VMI's. | `pkg/virt-api/rest/lifecycle.go` `StopVMRequestHandler` | B5 `Hard`: stop before the SSA |
| R3.26 | **VERIFY:** KubeVirt on arm64 boots UEFI only (no BIOS), and SMM and Secure Boot are x86-only. Podman machines on macOS (applehv/libkrun) expose no `/dev/kvm`, so KubeVirt needs `useEmulation: true`. KubeVirt does not emulate a different guest architecture. | KubeVirt arm64 docs; Podman machine docs | §8.3 `local-arm64` profile |
| R3.20 | **VERIFY:** the minimum KubeVirt feature gates, and the `KubeVirt` CR config, needed for: persistent EFI/TPM (`vmStateStorageClass`), disk expansion to the guest (`ExpandDisks`), declarative volume hotplug, and `LiveUpdate` rollout. | KubeVirt user guide | B11 install docs; e2e setup |

## R4. CDI facts (`kubevirt/containerized-data-importer@v1.66.1`)

Paths are under `staging/src/kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1/types.go`.

| # | Fact | Source | Used in |
|---|---|---|---|
| R4.1 | `StorageSpec` has `accessModes`, `selector`, `resources`, `volumeName`, `storageClassName`, `volumeMode`, `dataSource`, and `dataSourceRef`. It has **no `volumeAttributesClassName`**. | ~L78–108 | B5: the provider patches `spec.volumeAttributesClassName` on the resulting PVC |
| R4.2 | `DataVolumeSourceRef{kind, namespace?, name}` with kind `DataSource`. A DataVolume may reference a DataSource in **another namespace**. | ~L305 | B5 image; FR-B10.4 |
| R4.3 | `DataSourceSource{pvc{namespace,name} \| snapshot{namespace,name} \| dataSource{namespace,name}}`. A DataSource in namespace A may point at a PVC or snapshot in namespace B. | ~L540–552 | FR-B10.4 confused-deputy guard |
| R4.4 | `DataVolumeSource` has `http`, `s3`, `gcs`, `registry`, `pvc`, `upload`, `blank`, `imageio`, `vddk`, and `snapshot{namespace,name}`. | ~L133–159 | B5 `disks[].source` |
| R4.5 | `CDIConfigSpec.DataVolumeTTLSeconds` (DataVolume garbage collection) is **deprecated and removed in v1.62**. Completed DataVolumes are no longer garbage-collected. | ~L1088 | B4: DataVolume and PVC remain 1:1 for the provider's purposes |
| R4.6 | **Confirmed in review.** CDI authorizes the DataVolume creator, taken from the admission userInfo (here, the provider's ServiceAccount). A same-namespace clone is always allowed. A cross-namespace clone is allowed if the creator can `create datavolumes/source` **or** `create pods` in the source namespace. | CDI `authorize_utils.go` L144–148, L231–262, L307–323 | FR-B10.4 |
| R4.7 | **VERIFY:** whether CDI can create a DataVolume from `sourceRef` with `storage: {}` and no size, inferring the size from the source. | CDI docs | B5 `bootDisk.sizeGiB` unset |
| R4.8 | **VERIFY:** whether CDI recreates a PVC that was deleted while its DataVolume still exists. | CDI datavolume controller | FR-B4.4 design choice |
| R4.9 | **VERIFY:** whether the DataVolume is the PVC's controller owner. | CDI | FR-B3.2 |
| R4.10 | **VERIFY:** whether filesystem overhead inflates the PVC request above `sizeGiB`. If it does, a day-2 patch to exactly `sizeGiB` would look like a shrink. | CDI `filesystemOverhead` | B5 resize: patch only when the new request is greater than the current PVC request |
| R4.11 | **VERIFY:** whether DataVolume labels propagate to the PVC. | CDI | FR-B7.2 PVC mapping. If they don't, the provider labels PVCs itself |
| R4.12 | **VERIFY:** the name of CDI's bind-immediate annotation, for WaitForFirstConsumer storage. | CDI | §8.3 / day-2 disk add |
| R4.13 | DataSource reference chains are limited to depth 1. | `cdi_types.go` ~L164 | FR-B10.4 |

## R5. Kubernetes facts

| # | Fact | Consequence |
|---|---|---|
| R5.1 | `PersistentVolumeClaim.spec.volumeAttributesClassName` and `VolumeAttributesClass` are GA in Kubernetes 1.34 (KEP-3751). On older servers, the field may be pruned silently. | B5: after patching, read the PVC back. If the field was not persisted, report `UnsupportedByProvider`. |
| R5.2 | CRD validation ratcheting is GA in 1.30. Tightened CEL rules don't block updates to stored objects whose offending fields are unchanged. | A3 compatibility note |
| R5.3 | Metadata-only informers (`PartialObjectMetadata`) receive an update on every object change, including status, because `resourceVersion` changes. | A5 watch design |

## R6. Name collisions

| # | Fact | Consequence |
|---|---|---|
| R6.1 | CAPK ships kind `KubevirtMachine` (lowercase v) in `infrastructure.cluster.x-k8s.io`. | Name ours `KubeVirtMachine` in `infrastructure.kubevirt.vm-api.io`. The kinds differ only by case, which is still confusing, so docs always use fully qualified resource names. Short name is `kvm`, which is not used by CAPK. |
| R6.2 | KubeVirt's own kind is `VirtualMachine` in `kubevirt.io`, and the VM API's is `VirtualMachine` in `vm-api.io`. Both claim short name `vm`. | Docs and code always qualify the kinds as `virtualmachines.vm-api.io` and `virtualmachines.kubevirt.io`. |
