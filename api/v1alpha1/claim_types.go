// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// +kubebuilder:validation:Enum=Running;Suspended

// OperatingMode is a claim's desired mode: the consumer's suspend and resume
// signal.
type OperatingMode string

const (
	// OperatingModeRunning means the claimed machine should be running.
	OperatingModeRunning OperatingMode = "Running"

	// OperatingModeSuspended means the claimed machine should be suspended.
	OperatingModeSuspended OperatingMode = "Suspended"
)

// +kubebuilder:validation:Enum=PowerOff;None

// SuspendFallback says what to do when the provider cannot suspend the
// claimed machine.
type SuspendFallback string

const (
	// SuspendFallbackPowerOff powers the machine off instead. Its guest memory
	// is lost; its disks are kept.
	SuspendFallbackPowerOff SuspendFallback = "PowerOff"

	// SuspendFallbackNone leaves the machine running.
	SuspendFallbackNone SuspendFallback = "None"
)

// +kubebuilder:validation:Enum=Delete;Retain

// ShutdownPolicy says what happens when a claim's shutdown time passes.
type ShutdownPolicy string

const (
	// ShutdownPolicyDelete deletes the claim, and with it the machine.
	ShutdownPolicyDelete ShutdownPolicy = "Delete"

	// ShutdownPolicyRetain deletes the machine and keeps the claim, in phase
	// Expired.
	ShutdownPolicyRetain ShutdownPolicy = "Retain"
)

// ClaimPhase is a summary of a claim's conditions, for display. It is derived,
// never an independent source of truth:
//
//	Pending     Bound is not True
//	Running     mode Running and Ready=True
//	Resuming    mode Running and Ready is not True
//	Running     mode Suspended and Suspended=False/UnsupportedByProvider
//	            (suspendFallback None: the machine stays on)
//	Suspending  mode Suspended and Suspended is not True, otherwise
//	Suspended   mode Suspended and Suspended=True
//	Expired     the shutdown time passed under ShutdownPolicy Retain
//	Failed      the claimed machine was lost
//	Releasing   the claim is being deleted; its machine is being torn down
//	            (takes precedence over every row above)
type ClaimPhase string

const (
	// ClaimPhasePending means the claim is not yet bound to a machine.
	ClaimPhasePending ClaimPhase = "Pending"
	// ClaimPhaseRunning means the machine is running and usable.
	ClaimPhaseRunning ClaimPhase = "Running"
	// ClaimPhaseResuming means the machine is being resumed or started.
	ClaimPhaseResuming ClaimPhase = "Resuming"
	// ClaimPhaseSuspending means the machine is being suspended.
	ClaimPhaseSuspending ClaimPhase = "Suspending"
	// ClaimPhaseSuspended means the machine is suspended.
	ClaimPhaseSuspended ClaimPhase = "Suspended"
	// ClaimPhaseExpired means the claim's shutdown time passed and its machine
	// was deleted.
	ClaimPhaseExpired ClaimPhase = "Expired"
	// ClaimPhaseFailed means the claimed machine was lost. A failed claim is
	// never re-bound.
	ClaimPhaseFailed ClaimPhase = "Failed"
	// ClaimPhaseReleasing means the claim is being deleted and its machine
	// torn down. A consumer, such as an identity broker, revokes whatever it
	// issued for the claim once it sees this phase.
	ClaimPhaseReleasing ClaimPhase = "Releasing"
)

// VirtualMachineWarmPoolReference names a pool in the claim's namespace.
type VirtualMachineWarmPoolReference struct {
	// +kubebuilder:validation:MinLength=1
	// +required

	// Name is the pool's name.
	Name string `json:"name"`
}

// +kubebuilder:validation:XValidation:rule="size(self.timeout) <= 32 && duration(self.timeout) >= duration('10s')",message="idle.timeout must be a duration of at least 10s"

// IdlePolicy suspends a claimed machine automatically after a period without
// activity.
type IdlePolicy struct {
	// +required

	// Timeout is how long after the claim's activity Lease was last renewed
	// the machine is suspended. The consumer renews the Lease named in
	// status.leaseName while it uses the machine.
	Timeout metav1.Duration `json:"timeout"`
}

// ClaimLifecycle bounds a claim's lifetime.
type ClaimLifecycle struct {
	// +optional

	// ShutdownTime is when the claim expires.
	ShutdownTime *metav1.Time `json:"shutdownTime,omitempty"`

	// +kubebuilder:default=Delete
	// +optional

	// ShutdownPolicy says what happens at ShutdownTime.
	ShutdownPolicy ShutdownPolicy `json:"shutdownPolicy,omitempty"`
}

// VirtualMachineClaimSpec is the desired state of a claim.
type VirtualMachineClaimSpec struct {
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="poolRef is immutable"
	// +required

	// PoolRef names the pool the machine is taken from.
	PoolRef VirtualMachineWarmPoolReference `json:"poolRef"`

	// +kubebuilder:default=Running
	// +optional

	// OperatingMode is the desired mode of the claimed machine. Set it to
	// Suspended to suspend the machine and to Running to resume it.
	//
	// The idle timeout, when configured, also writes this field. A consumer
	// that applies this object declaratively should therefore leave
	// operatingMode out of its manifest and change it only by patch, or a
	// re-apply resumes every machine the timeout suspended.
	OperatingMode OperatingMode `json:"operatingMode,omitempty"`

	// +optional

	// Idle configures automatic suspend after inactivity.
	Idle *IdlePolicy `json:"idle,omitempty"`

	// +kubebuilder:default=PowerOff
	// +optional

	// SuspendFallback says what to do when the provider cannot suspend the
	// machine.
	SuspendFallback SuspendFallback `json:"suspendFallback,omitempty"`

	// +optional

	// Lifecycle bounds the claim's lifetime.
	Lifecycle *ClaimLifecycle `json:"lifecycle,omitempty"`
}

// VirtualMachineClaimStatus is the observed state of a claim.
type VirtualMachineClaimStatus struct {
	// +optional

	// VirtualMachineName is the claimed VirtualMachine, set once at bind.
	VirtualMachineName string `json:"virtualMachineName,omitempty"`

	// +optional

	// Phase summarizes the conditions. See ClaimPhase.
	Phase ClaimPhase `json:"phase,omitempty"`

	// +optional
	// +listType=atomic

	// Addresses are the claimed machine's observed addresses, refreshed after
	// every resume.
	Addresses []VirtualMachineAddress `json:"addresses,omitempty"`

	// +optional

	// LeaseName is the coordination.k8s.io Lease the consumer renews to show
	// activity.
	LeaseName string `json:"leaseName,omitempty"`

	// +optional

	// LastSuspendTime is when the machine was last observed suspended.
	LastSuspendTime *metav1.Time `json:"lastSuspendTime,omitempty"`

	// +optional

	// LastResumeTime is when the machine was last observed running after a
	// resume.
	LastResumeTime *metav1.Time `json:"lastResumeTime,omitempty"`

	// +optional

	// ObservedGeneration is the spec generation most recently reconciled.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// +optional
	// +listType=map
	// +listMapKey=type

	// Conditions are Bound, Ready, and Suspended.
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:storageversion
// +kubebuilder:resource:shortName=vmclaim,categories=vm-api
// +kubebuilder:printcolumn:name="Pool",type=string,JSONPath=`.spec.poolRef.name`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.operatingMode`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="VM",type=string,JSONPath=`.status.virtualMachineName`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 63",message="a claim name must be at most 63 characters, because it is used as a label value"
// The write-once rule on status.virtualMachineName sits on the root, not on
// status, so that removing status whole cannot bypass it (spec 004 FR-3.1).
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.status) || !has(oldSelf.status.virtualMachineName) || (has(self.status) && has(self.status.virtualMachineName) && self.status.virtualMachineName == oldSelf.status.virtualMachineName)",message="status.virtualMachineName is set once, at bind"

// VirtualMachineClaim takes one virtual machine from a VirtualMachineWarmPool
// and owns it from then on. Its spec.operatingMode suspends and resumes that
// machine.
type VirtualMachineClaim struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +optional

	Spec VirtualMachineClaimSpec `json:"spec,omitempty"`

	// +optional

	Status VirtualMachineClaimStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// VirtualMachineClaimList is a list of VirtualMachineClaim objects.
type VirtualMachineClaimList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []VirtualMachineClaim `json:"items"`
}

func init() {
	SchemeBuilder.Register(&VirtualMachineClaim{}, &VirtualMachineClaimList{})
}
