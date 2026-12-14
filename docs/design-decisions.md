# API design decisions

This page records why some parts of the `v1alpha1` API look the way they do. What each field means is in the Go doc comments in `api/v1alpha1`. This page covers the reasoning behind them.

## Rules for changing the API

- Reject at admission only what can **never** be valid, on any platform.
- Report validity that depends on the provider through conditions (`UpToDate=False` with reason `UnsupportedByProvider` or `InvalidConfiguration`).
- Make a field immutable only for a stated reason. Immutability can be relaxed later without breaking anyone, but it can't be added later without breaking someone.
- Promote a field into the portable API only if more than one platform can honor it.

## Firmware, Secure Boot, and vTPM

`spec.firmware` is portable because every reference platform exposes all three settings:

| Platform | Firmware type | Secure Boot | vTPM |
|---|---|---|---|
| vSphere (VM Operator) | `bootOptions.firmware` BIOS/EFI | `efiSecureBootEnabled` | vTPM device |
| GCE | from the image (`guestOsFeatures` UEFI_COMPATIBLE) | `shieldedInstanceConfig.enableSecureBoot` | `shieldedInstanceConfig.enableVtpm` |
| EC2 | `BootMode` (legacy-bios / uefi) | AMI property | AMI property (`TpmSupport`) |
| Proxmox | `bios: seabios\|ovmf` | `efidisk0` pre-enrolled keys | `tpmstate0` |
| KubeVirt | `firmware.bootloader.bios\|efi` | `efi.secureBoot` | `devices.tpm` |

Where a setting belongs to the image, as on EC2, the provider honors a request that the image satisfies. Otherwise it reports `UnsupportedByProvider`.

- **`type` is immutable once set.** A guest installed under one firmware doesn't boot under the other. The rule lives on `VirtualMachineSpec`, not on the field: a field-level `self == oldSelf` is skipped when the old value is absent, so it would let a user unset `type` and then set a different value.
- **Only an explicit `type: BIOS` with `secureBoot: true` is rejected.** With `type` omitted, Secure Boot is accepted, because on GCE and EC2 the image supplies UEFI.
- **The vTPM's state must survive power cycles.** Measured boot and disk encryption, the reasons to ask for a vTPM, depend on that. A provider that can only offer an ephemeral TPM reports `UnsupportedByProvider`.

## Prefix and gateway on static addresses

The API used to leave out a prefix on purpose: on EC2 and GCE the prefix belongs to the attached network, so a caller-supplied one is redundant or contradictory. That holds where the platform configures the guest from a subnet. It doesn't hold where the provider configures the guest itself:

- **Proxmox** added provider-only prefix and gateway fields. They hold a single value for all interfaces, so they can't describe two static NICs on different subnets.
- **vSphere** guest customization takes an IP, a mask, and gateways per adapter.
- **KubeVirt** on a Multus L2 network configures the guest through cloud-init network-config, which needs `ip/prefix` and a route.

Three of five platforms need the prefix and gateway. On the other two, the provider can check them for consistency. So `addresses` items accept a bare address or CIDR notation, and each interface has `gateway4` and `gateway6`.

- A bare address keeps its old meaning: the network supplies the prefix.
- Where the network defines the prefix, a supplied prefix that disagrees is reported as `InvalidConfiguration`. It isn't rejected at admission, because only the provider can see the subnet.
- Several interfaces may each set a gateway. Providers that render guest configuration install one default route per gateway, with metric `100 + interface index`, so the first interface wins. A provider that supports only one default route reports the extra gateways as `UnsupportedByProvider`.
- Existing providers can now receive CIDR strings. Each provider documents whether it accepts them, and one that doesn't reports `InvalidConfiguration`.

An alternative was to carry the prefix and gateway on a network object, such as IPAM data on a NetworkAttachmentDefinition. That works for managed IPAM, but an L2 network with operator-assigned addresses has no such object. A provider may still fill in a bare address's prefix from the network.

## Validation rules

These combinations can never be valid on any platform, so admission rejects them:

- `instanceType` with both or neither of `name` and `resources`;
- `resources` without both `cpus` and `memory`;
- a disk with zero or several sources;
- a blank disk with no size.

A blank **boot** disk with a size is allowed: a blank boot disk plus network boot is a legitimate install path on vSphere, Proxmox, and KubeVirt. A provider that can't boot one reports it.

CRD validation ratcheting keeps already stored objects updatable as long as the offending field doesn't change. Call out the tightening in release notes anyway.

## What `Ready` means

`Ready` means the machine has converged to its desired power state and is healthy in that state. The reason names the state (`Running`, `Stopped`, `Suspended`). A machine powered off on request is `Ready` with reason `Stopped`.

The alternative was `Ready=False` for every machine that isn't running. That makes `Ready` useless for a fleet that is deliberately powered off, and providers already reported `InfrastructureReady=True` for stopped machines. The core copies `InfrastructureReady` into `Ready`.

## How the core tracks provider objects

The core watches each provider kind it has adopted, and deletes a provider object only when it controls that object. Both are described in [implementing a provider](implementing-a-provider.md#how-the-core-observes-your-resource).

## Considered and deferred

| Candidate | Why it isn't in the API yet |
|---|---|
| `macAddress` per interface | vSphere, Proxmox, and KubeVirt honor it, but EC2 and GCE can't set it. Providers can offer it on their own resource. Revisit with capability discovery. |
| Cross-namespace image references | Not needed so far. On KubeVirt, a same-namespace `DataSource` can point at a shared golden-image namespace. |
| Guest OS type | Every platform can derive it from the image, so a field would duplicate image metadata. |
| Restart and host-maintenance policy | The roadmap leaves HA and live migration to providers. |
| Accelerators, Sysprep, Ignition | Already deferred by the roadmap. |
| SSH keys from a Secret | Public keys aren't secret. |
