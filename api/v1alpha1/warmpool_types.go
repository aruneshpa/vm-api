// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TemplateMetadata is the metadata a template stamps onto every object it
// creates. Only labels and annotations are carried; names, owners, and
// finalizers belong to the controller that stamps.
type TemplateMetadata struct {
	// +kubebuilder:validation:MaxProperties=64
	// +optional

	// Labels are copied onto every stamped object.
	Labels map[string]string `json:"labels,omitempty"`

	// +kubebuilder:validation:MaxProperties=64
	// +optional

	// Annotations are copied onto every stamped object.
	Annotations map[string]string `json:"annotations,omitempty"`
}

// VirtualMachineTemplateSpec is an inline, portable machine template: the
// labels, annotations, and spec of every VirtualMachine a controller stamps
// from it. It is the template shape shared by VirtualMachineWarmPool and the
// planned VirtualMachineSet.
//
// Spec.InfrastructureRef has a different meaning here than on a
// VirtualMachine: it names a provider *template* object (a <Kind>Template that
// carries the provider half of the machine in spec.template.spec), not a
// provider object. Each stamped VirtualMachine gets its own provider object,
// cloned from that template, and an infrastructureRef rewritten to name it.
//
// The template is freely mutable. The transition rules of VirtualMachineSpec
// (immutability, grow-only sizes) govern the stamped machines, not the
// template: they are removed from the template's schema at generation time.
//
// Fields that identify a single machine are refused, because every stamped
// machine would receive the same value.
//
// +kubebuilder:validation:XValidation:rule="!has(self.spec.network) || !has(self.spec.network.hostName)",message="template.spec.network.hostName must be empty: every stamped machine would get the same host name"
// +kubebuilder:validation:XValidation:rule="!has(self.spec.network) || !has(self.spec.network.interfaces) || self.spec.network.interfaces.all(i, !has(i.addresses) || size(i.addresses) == 0)",message="template.spec.network.interfaces[].addresses must be empty: every stamped machine would get the same static address"
// +kubebuilder:validation:XValidation:rule="!has(self.spec.powerState) || self.spec.powerState == 'PoweredOn'",message="template.spec.powerState must be PoweredOn: power is owned by the pool and its claims"
// +kubebuilder:validation:XValidation:rule="!has(self.metadata) || !has(self.metadata.labels) || self.metadata.labels.all(k, !k.startsWith('vm-api.io/'))",message="template labels must not use the reserved vm-api.io/ prefix"
// +kubebuilder:validation:XValidation:rule="!has(self.metadata) || !has(self.metadata.annotations) || self.metadata.annotations.all(k, !k.startsWith('vm-api.io/'))",message="template annotations must not use the reserved vm-api.io/ prefix"
type VirtualMachineTemplateSpec struct {
	// +optional

	// Metadata is stamped onto every VirtualMachine created from this template.
	Metadata TemplateMetadata `json:"metadata,omitempty"`

	// +required

	// Spec is the portable spec of every stamped VirtualMachine.
	// Spec.InfrastructureRef names a provider template, not a provider object.
	Spec VirtualMachineSpec `json:"spec"`
}

// +kubebuilder:validation:Enum=Running;Suspended

// WarmState is the power state in which unclaimed pool members wait.
type WarmState string

const (
	// WarmStateRunning keeps unclaimed members powered on: the lowest claim
	// latency, at the cost of holding their compute.
	WarmStateRunning WarmState = "Running"

	// WarmStateSuspended suspends unclaimed members once they are ready, so
	// claiming one means resuming it. What a suspend frees is provider-specific:
	// on KubeVirt it is a pause, which frees CPU but keeps guest memory and the
	// node reservation.
	WarmStateSuspended WarmState = "Suspended"
)

// +kubebuilder:validation:Enum=OnReplenish;Recreate

// PoolUpdateStrategy says what a template change does to unclaimed members.
// Claimed machines are never touched by a template change.
type PoolUpdateStrategy string

const (
	// PoolUpdateOnReplenish keeps stale unclaimed members claimable; new
	// members are stamped from the current template.
	PoolUpdateOnReplenish PoolUpdateStrategy = "OnReplenish"

	// PoolUpdateRecreate deletes stale unclaimed members and replaces them.
	PoolUpdateRecreate PoolUpdateStrategy = "Recreate"
)

// +kubebuilder:validation:Enum=Allowed;Disallowed

// ColdStartPolicy says whether a claim may create a machine of its own when
// the pool has no member ready for it.
type ColdStartPolicy string

const (
	// ColdStartAllowed lets a claim stamp its own machine after a short grace
	// period.
	ColdStartAllowed ColdStartPolicy = "Allowed"

	// ColdStartDisallowed makes a claim wait for a pool member.
	ColdStartDisallowed ColdStartPolicy = "Disallowed"
)

// VirtualMachineWarmPoolSpec is the desired state of a warm pool.
//
// +kubebuilder:validation:XValidation:rule="!has(self.maxMemberAge) || (size(self.maxMemberAge) <= 32 && duration(self.maxMemberAge) >= duration('10m'))",message="maxMemberAge must be at least 10m: a shorter age would replace members before they could be claimed"
type VirtualMachineWarmPoolSpec struct {
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=1
	// +optional

	// Replicas is the number of unclaimed members to keep. A claimed machine
	// leaves the pool, and the pool stamps a replacement.
	Replicas *int32 `json:"replicas,omitempty"`

	// +required

	// Template describes every member.
	Template VirtualMachineTemplateSpec `json:"template"`

	// +kubebuilder:default=Running
	// +optional

	// WarmState is the power state unclaimed members wait in.
	WarmState WarmState `json:"warmState,omitempty"`

	// +kubebuilder:default=OnReplenish
	// +optional

	// UpdateStrategy says what a template change does to unclaimed members.
	UpdateStrategy PoolUpdateStrategy `json:"updateStrategy,omitempty"`

	// +kubebuilder:default=Allowed
	// +optional

	// ColdStart says whether a claim may stamp its own machine when no member
	// is ready.
	ColdStart ColdStartPolicy `json:"coldStart,omitempty"`

	// +kubebuilder:default="30m"
	// +optional

	// MemberReadyTimeout is how long a member may take to become ready, or
	// stay not ready after having been ready, before it is replaced. Size it
	// above the slowest image import on the platform.
	MemberReadyTimeout *metav1.Duration `json:"memberReadyTimeout,omitempty"`

	// +optional

	// MaxMemberAge bounds how long an unclaimed member may wait in the pool,
	// counted from its creation. A member past it is replaced make-before-
	// break: the pool stamps a fresh member first, and deletes the aged one
	// only once the pool again has Replicas fresh members ready for a claim.
	// Until then the aged member stays claimable, ranked like a stale one.
	//
	// It bounds staleness the template hash cannot see, such as a boot
	// image source that now resolves to a newer, patched image. Claimed
	// machines are never touched. Unset means members never age out.
	MaxMemberAge *metav1.Duration `json:"maxMemberAge,omitempty"`
}

// VirtualMachineWarmPoolStatus is the observed state of a warm pool.
type VirtualMachineWarmPoolStatus struct {
	// +optional

	// Replicas is the number of unclaimed members, ready or not.
	Replicas int32 `json:"replicas,omitempty"`

	// +optional

	// ReadyReplicas is the number of members ready for a claim.
	ReadyReplicas int32 `json:"readyReplicas,omitempty"`

	// +optional

	// SuspendedReplicas is the number of members observed suspended.
	SuspendedReplicas int32 `json:"suspendedReplicas,omitempty"`

	// +optional

	// UpToDateReplicas is the number of members stamped from the current
	// template.
	UpToDateReplicas int32 `json:"upToDateReplicas,omitempty"`

	// +optional

	// Selector selects the unclaimed members, serialized for the scale
	// subresource. It matches VirtualMachines, not Pods, so a
	// HorizontalPodAutoscaler can drive this pool only with object or external
	// metrics.
	Selector string `json:"selector,omitempty"`

	// +optional

	// TemplateHash is the hash of the current template.
	TemplateHash string `json:"templateHash,omitempty"`

	// +optional

	// ObservedGeneration is the spec generation most recently reconciled.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// +optional
	// +listType=map
	// +listMapKey=type

	// Conditions are Ready, TemplateResolved, SuspendSupported, and
	// ReplicaFailure.
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:subresource:scale:specpath=.spec.replicas,statuspath=.status.replicas,selectorpath=.status.selector
// +kubebuilder:storageversion
// +kubebuilder:resource:shortName=vmwp,categories=vm-api
// +kubebuilder:printcolumn:name="Desired",type=integer,JSONPath=`.spec.replicas`
// +kubebuilder:printcolumn:name="Ready",type=integer,JSONPath=`.status.readyReplicas`
// +kubebuilder:printcolumn:name="Suspended",type=integer,JSONPath=`.status.suspendedReplicas`
// +kubebuilder:printcolumn:name="Up-To-Date",type=integer,JSONPath=`.status.upToDateReplicas`
// +kubebuilder:printcolumn:name="WarmState",type=string,JSONPath=`.spec.warmState`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 57",message="a pool name must be at most 57 characters, so that every member name <pool>-<5 characters> fits in 63"

// VirtualMachineWarmPool keeps a number of unclaimed, pre-provisioned virtual
// machines, stamped from a template, ready for a VirtualMachineClaim to take.
type VirtualMachineWarmPool struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +optional

	Spec VirtualMachineWarmPoolSpec `json:"spec,omitempty"`

	// +optional

	Status VirtualMachineWarmPoolStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// VirtualMachineWarmPoolList is a list of VirtualMachineWarmPool objects.
type VirtualMachineWarmPoolList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []VirtualMachineWarmPool `json:"items"`
}

func init() {
	SchemeBuilder.Register(&VirtualMachineWarmPool{}, &VirtualMachineWarmPoolList{})
}
