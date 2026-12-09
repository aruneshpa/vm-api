// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

// +kubebuilder:validation:Enum=PoweredOn;PoweredOff;Suspended

// PowerState describes a virtual machine's power state.
//
// The values are spelled "PoweredOn" and "PoweredOff" rather than "On" and
// "Off" because "On", "Off", "Yes", and "No" are boolean
// literals in YAML 1.1, which kubectl follows, so an unquoted
// `powerState: On` parses as the boolean true and is rejected by the API
// server.
//
// Suspended does not generalize cleanly, and is retained as a capability-gated
// value rather than a universally supported one.
//
// The preconditions differ sharply. GCE can suspend, but not an instance with
// attached accelerators, not one on Spot capacity, only where the guest
// cooperates with ACPI S3, and only for a bounded period after which the
// instance is terminated — while still billing for the preserved memory. EC2
// does not suspend at all; it hibernates, only for instances created with
// hibernation configured, and notably not on the GPU-bearing P and G families.
// Azure draws a distinction this enum cannot express at all, between a stopped
// instance that still holds its allocation and one that has been deallocated.
//
// A provider whose machines can be suspended declares it with the label
// vm-api.io/supports-suspend: "true" on the CRD of its provider kind. A provider
// that declares support but cannot suspend a particular machine reports that
// through the UpToDate condition with reason PowerStateUnsupported, never with
// the general UnsupportedByProvider, so that a consumer can tell a power
// refusal from an unrelated unsupported field. It does not reject the write:
// the generic API server cannot evaluate provider-dependent validity without
// knowing which provider will service the object, and on EC2 the answer depends
// on a field of the provider object that the portable object's webhook cannot
// see. Note also that hibernation is not separately observable on EC2 — a
// hibernated instance reports the stopped state with a distinguishing reason
// code — so Suspended is not reliably reflected back through the status
// contract either.
type PowerState string

const (
	// PowerStateOn indicates the VM should be powered on.
	PowerStateOn PowerState = "PoweredOn"

	// PowerStateOff indicates the VM should be powered off.
	PowerStateOff PowerState = "PoweredOff"

	// PowerStateSuspended indicates the VM should be suspended.
	PowerStateSuspended PowerState = "Suspended"
)

// +kubebuilder:validation:Enum=Hard;Soft;TrySoft

// PowerOpMode describes how a power-off or suspend operation is performed.
//
// This does not generalize evenly, and the values are capability-gated rather
// than universal. On GCE, TrySoft is the only implementable value: stopping an
// instance always signals the guest and then forces after a fixed grace period,
// there is no hard-only stop, and nothing surfaces a guest's refusal. On EC2,
// TrySoft and Hard both map cleanly, but Soft — fail if the guest does not
// comply — has no representation, because EC2 never reports that the guest
// declined. vSphere implements all three.
//
// A related gap this field does not close: some platforms take arguments to the
// power operation itself rather than to the machine. Stopping a GCE instance
// with local SSDs requires answering whether that data is discarded, which is
// destructive and irreversible, and a purely declarative desired state has
// nowhere to carry it.
type PowerOpMode string

const (
	// PowerOpModeHard powers off the VM without involving the guest.
	PowerOpModeHard PowerOpMode = "Hard"

	// PowerOpModeSoft asks the guest to shut down and fails if it does not.
	PowerOpModeSoft PowerOpMode = "Soft"

	// PowerOpModeTrySoft attempts a guest shutdown, then falls back to hard.
	PowerOpModeTrySoft PowerOpMode = "TrySoft"
)

// Condition types reported on a VirtualMachine.
//
// Conditions are where provider-dependent outcomes are reported, and this is a
// deliberate split from admission-time validation.
//
// A field is rejected at admission only when it can never be valid — a
// malformed reference, or a change to an immutable field. Anything whose
// validity depends on the provider, the platform's current capacity, or the
// machine's current state is accepted and then reported here. Two reasons:
//
// The generic API server cannot evaluate provider-dependent validity. The
// object being admitted is a portable VirtualMachine, and its webhook would
// have to know which provider will service it — which would mean importing
// provider code, the one thing this API is built to avoid.
//
// And validating desired state against observed state is the wrong idiom. If a
// field could only be changed while the machine is off, rejecting the edit
// would mean comparing spec against status.powerState, which lags: a user
// powers off, status has not caught up, and the edit is refused for a reason
// that is no longer true. Accepting the edit and reconciling when the machine
// reaches the required state is both correct and the established Kubernetes
// pattern — the same reason a Cluster API cluster can sit provisioning for a
// long time without anything being wrong.
const (
	// VirtualMachineConditionReady summarizes whether the machine has
	// converged to its desired power state and is healthy in that state. The
	// reason names the state: a machine deliberately powered off and stopped
	// as asked is Ready with reason Stopped, not unready. It mirrors
	// InfrastructureReady.
	VirtualMachineConditionReady = "Ready"

	// VirtualMachineConditionInfrastructureReady reports whether the provider
	// object has been adopted and is reporting a healthy backend machine in
	// its desired power state.
	VirtualMachineConditionInfrastructureReady = "InfrastructureReady"

	// VirtualMachineConditionUpToDate reports whether the backend machine
	// matches this object's spec.
	//
	// This is the condition that carries accepted-but-not-yet-applied changes.
	// False with reason RequiresPowerOff means the edit is valid and pending,
	// not refused.
	VirtualMachineConditionUpToDate = "UpToDate"
)

// Condition reasons. These name why a condition is not yet true, and are the
// vocabulary a provider uses instead of failing a request outright.
const (
	// VirtualMachineReasonRequiresPowerOff indicates a spec change was
	// accepted but cannot be applied while the machine is running. The
	// provider applies it the next time the machine is powered off.
	//
	// Several fields are in this category on at least one platform: instance
	// type and bootstrap data can only be changed on a stopped EC2 instance,
	// for example.
	VirtualMachineReasonRequiresPowerOff = "RequiresPowerOff"

	// VirtualMachineReasonUnsupportedByProvider indicates the provider cannot
	// honor a field this API defines.
	//
	// This is the honest reporting path for capability gaps, and it is why
	// such fields are not rejected at admission. A provider that cannot
	// suspend, or cannot supply an external address, says so here rather than
	// silently ignoring the request or failing the write.
	VirtualMachineReasonUnsupportedByProvider = "UnsupportedByProvider"

	// VirtualMachineReasonWaitingForCapacity indicates the platform has no
	// capacity for the request right now and the provider will retry.
	//
	// Explicitly not terminal. EC2's InsufficientInstanceCapacity and GCE's
	// ZONE_RESOURCE_POOL_EXHAUSTED both succeed on retry, sometimes only in a
	// different zone or with a different instance type.
	VirtualMachineReasonWaitingForCapacity = "WaitingForCapacity"

	// VirtualMachineReasonRateLimited indicates the platform is throttling the
	// operation, or enforcing a cooldown between successive changes.
	//
	// EBS volume modification is the clearest case: a second resize of the
	// same volume is refused for a period measured in hours, so an accepted
	// size change can legitimately remain unapplied for a long time.
	VirtualMachineReasonRateLimited = "RateLimited"

	// VirtualMachineReasonPreempted indicates the backend machine was
	// reclaimed by the platform because it was running on spot or preemptible
	// capacity.
	//
	// A normal outcome for such machines rather than a fault. Note that on
	// some platforms reclamation destroys the machine and its disks, so a
	// subsequent reconcile may produce a different backend instance than the
	// one originally created.
	VirtualMachineReasonPreempted = "Preempted"

	// VirtualMachineReasonProviderError indicates the provider failed for a
	// reason that does not fall into the categories above. The condition
	// message carries the platform's own error.
	VirtualMachineReasonProviderError = "ProviderError"

	// VirtualMachineReasonPowerStateUnsupported indicates the provider cannot
	// put this machine into the requested power state, typically Suspended, even
	// though its kind declares suspend support: for example an EC2 instance
	// that was not created with hibernation configured.
	//
	// It outranks every other non-blocking UpToDate reason, because the core
	// mirrors a single reason and a power refusal must not be hidden behind an
	// unrelated unsupported field. Warm pools and claims fall back on it.
	VirtualMachineReasonPowerStateUnsupported = "PowerStateUnsupported"
)

// Labels, annotations, and finalizers used by warm pools, claims, and the
// shared stamping machinery. Every key is under the reserved vm-api.io/ prefix.
const (
	// LabelWarmPool names the pool that owns an unclaimed member.
	LabelWarmPool = "vm-api.io/warm-pool"

	// LabelWarmPoolTemplateHash is the hash of the pool template a member was
	// stamped from.
	LabelWarmPoolTemplateHash = "vm-api.io/warm-pool-template-hash"

	// LabelClaim names the claim that owns a machine, and labels the claim's
	// activity Lease.
	LabelClaim = "vm-api.io/claim"

	// AnnotationStampedFrom records "<group>/<kind>/<name>" of the provider
	// template a VirtualMachine was stamped from.
	AnnotationStampedFrom = "vm-api.io/stamped-from"

	// AnnotationClonedFromGroupKind and AnnotationClonedFromName record the
	// template a provider object was cloned from.
	AnnotationClonedFromGroupKind = "vm-api.io/cloned-from-group-kind"
	AnnotationClonedFromName      = "vm-api.io/cloned-from-name"

	// AnnotationInfrastructureCreated is written onto a stamped VirtualMachine
	// once its provider object exists, to trigger the core's adoption at once.
	AnnotationInfrastructureCreated = "vm-api.io/infrastructure-created"

	// AnnotationSuspendFallback records, on a claimed machine, that a suspend
	// fallback was taken: PowerOff or None.
	AnnotationSuspendFallback = "vm-api.io/suspend-fallback"

	// AnnotationSuspendedBy, on a claim, records that the idle timeout, not the
	// consumer, set operatingMode Suspended. It is for reporting only.
	AnnotationSuspendedBy = "vm-api.io/suspended-by"

	// AnnotationColdStartName is a claim's write-ahead name for a cold start.
	AnnotationColdStartName = "vm-api.io/cold-start-name"

	// AnnotationVirtualMachine is the provider object's backlink to its
	// generic VirtualMachine.
	AnnotationVirtualMachine = "vm-api.io/virtual-machine"

	// LabelContractVersion, on a CRD, marks a provider kind that implements
	// this contract version. Only kinds carrying it may be stamped.
	LabelContractVersion = "vm-api.io/v1alpha1"

	// LabelProviderTemplate, on a CRD, marks a provider template kind.
	LabelProviderTemplate = "vm-api.io/provider-template"

	// LabelSupportsSuspend, on a provider kind's CRD, declares that the
	// provider honors powerState Suspended.
	LabelSupportsSuspend = "vm-api.io/supports-suspend"

	// AnnotationStampedKind, on a template CRD, overrides the stamped kind,
	// which otherwise is the template kind without its "Template" suffix.
	AnnotationStampedKind = "vm-api.io/stamped-kind"

	// FinalizerClaimProtection keeps a claim until its machine is gone.
	FinalizerClaimProtection = "vm-api.io/claim-protection"
)

// Warm pool and claim condition types.
const (
	// WarmPoolConditionReady is True when every unclaimed member is ready for
	// a claim.
	WarmPoolConditionReady = "Ready"
	// WarmPoolConditionTemplateResolved reports whether the pool's provider
	// template resolves and is allowed.
	WarmPoolConditionTemplateResolved = "TemplateResolved"
	// WarmPoolConditionSuspendSupported reports whether members can be
	// suspended.
	WarmPoolConditionSuspendSupported = "SuspendSupported"
	// WarmPoolConditionReplicaFailure is True while creating or deleting
	// members fails.
	WarmPoolConditionReplicaFailure = "ReplicaFailure"

	// ClaimConditionBound reports whether the claim owns a machine.
	ClaimConditionBound = "Bound"
	// ClaimConditionReady is True when the machine is running and reachable.
	ClaimConditionReady = "Ready"
	// ClaimConditionSuspended is True when the machine is suspended, or was
	// powered off in its place.
	ClaimConditionSuspended = "Suspended"
)

// Warm pool and claim condition reasons.
const (
	ReasonTemplateNotFound       = "TemplateNotFound"
	ReasonTemplateKindNotAllowed = "TemplateKindNotAllowed"
	ReasonTemplateInvalid        = "TemplateInvalid"
	ReasonResolved               = "Resolved"
	ReasonNotDeclared            = "NotDeclared"
	ReasonDeclared               = "Declared"
	ReasonMembersReady           = "MembersReady"
	ReasonMembersNotReady        = "MembersNotReady"

	ReasonWarm          = "Warm"
	ReasonColdStart     = "ColdStart"
	ReasonPoolExhausted = "PoolExhausted"
	ReasonPoolNotFound  = "PoolNotFound"

	ReasonRunning            = "Running"
	ReasonResuming           = "Resuming"
	ReasonSuspended          = "Suspended"
	ReasonVirtualMachineLost = "VirtualMachineLost"
	ReasonExpired            = "Expired"
	ReasonReleasing          = "Releasing"

	ReasonRequested          = "Requested"
	ReasonIdleTimeout        = "IdleTimeout"
	ReasonFellBackToPowerOff = "FellBackToPowerOff"
	ReasonSuspendLost        = "SuspendLost"
	ReasonNotSuspended       = "NotSuspended"
)

// ObjectReference references another object in the same namespace, by group,
// kind, and name. It is the single reference shape used everywhere in this API:
// for the infrastructure object, the boot image, a snapshot, and a network.
//
// Two deliberate omissions.
//
// There is no namespace field, and the scope of a referent therefore follows
// from its kind: a namespaced kind resolves in the VirtualMachine's own
// namespace, and a cluster-scoped kind resolves globally. The infrastructure
// object is namespaced, so a VirtualMachine cannot reach across a namespace
// boundary to adopt one. A StorageClass is cluster-scoped, so naming one is not
// a cross-namespace reference at all.
//
// What this shape cannot yet express is a reference to a namespaced object in a
// *different* namespace, which is a real gap rather than a decision. Catalogs
// are routinely shared: an EC2 AMI is regional and account-scoped, a GCE image
// is global and commonly lives in another project entirely, and instance types
// and network definitions are shared across workloads. Requiring a copy of
// every such object in every namespace does not scale, and a cross-namespace
// reference cannot be added without also deciding how the referent grants
// permission — the problem ReferenceGrant solves in Gateway API. That decision
// is open.
//
// There is no version field. Naming a version here would pin it into every
// referring object, so a provider could not roll its API forward without
// rewriting every VirtualMachine that points at it. Instead the group and kind
// identify the resource and the served version is resolved at runtime — for the
// infrastructure object, through API discovery to the group's preferred served
// version. This mirrors Cluster API's
// ContractVersionedObjectReference, which made the same move away from a
// versioned reference for the same reason.
//
// Group and kind are required rather than defaulted. Defaulting them would bake
// in an assumption about which group owns a referent — but whether images and
// networks are portable types or provider-owned ones is deliberately still open
// (see the repository README), and a provider must be free to point these at
// its own types. Being explicit costs three lines of YAML and buys that
// freedom.
type ObjectReference struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	// +required

	// APIGroup of the referent, as a fully qualified domain name — for example
	// "vm-api.io" or "infrastructure.vsphere.vm-api.io".
	APIGroup string `json:"apiGroup"`

	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-zA-Z]([-a-zA-Z0-9]*[a-zA-Z0-9])?$`
	// +required

	// Kind of the referent — for example "VSphereVirtualMachine" or
	// "VirtualMachineImage".
	Kind string `json:"kind"`

	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	// +required

	// Name of the referent.
	Name string `json:"name"`
}

// SecretKeySelector selects a single key from a Secret in the same namespace.
type SecretKeySelector struct {
	// +kubebuilder:validation:MinLength=1
	// +required

	// Name of the Secret.
	Name string `json:"name"`

	// +kubebuilder:validation:MinLength=1
	// +required

	// Key within the Secret's data.
	Key string `json:"key"`
}

// +kubebuilder:validation:Enum=InternalIP;ExternalIP;InternalDNS;ExternalDNS

// VirtualMachineAddressType describes the reachability scope of an address.
type VirtualMachineAddressType string

const (
	VirtualMachineAddressInternalIP  VirtualMachineAddressType = "InternalIP"
	VirtualMachineAddressExternalIP  VirtualMachineAddressType = "ExternalIP"
	VirtualMachineAddressInternalDNS VirtualMachineAddressType = "InternalDNS"
	VirtualMachineAddressExternalDNS VirtualMachineAddressType = "ExternalDNS"
)

// VirtualMachineAddress is an observed network address for a virtual machine.
type VirtualMachineAddress struct {
	// +optional

	// Interface names the entry in spec.network.interfaces this address belongs
	// to, where the provider can attribute it. Empty when the provider reports
	// addresses without per-interface attribution.
	Interface string `json:"interface,omitempty"`

	// +required

	// Type describes the reachability scope of this address.
	Type VirtualMachineAddressType `json:"type"`

	// +kubebuilder:validation:MinLength=1
	// +required

	// Address is the IP address or DNS name.
	Address string `json:"address"`
}
