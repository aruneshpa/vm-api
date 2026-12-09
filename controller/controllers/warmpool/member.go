// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package warmpool

import (
	"math"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

// IsMember reports whether vm is an unclaimed member of pool: labelled with
// the pool and controlled by it.
func IsMember(pool *vmv1alpha1.VirtualMachineWarmPool, vm *vmv1alpha1.VirtualMachine) bool {
	return vm.Labels[vmv1alpha1.LabelWarmPool] == pool.Name && metav1.IsControlledBy(vm, pool)
}

// IsReady reports the VirtualMachine's Ready condition.
func IsReady(vm *vmv1alpha1.VirtualMachine) bool {
	return meta.IsStatusConditionTrue(vm.Status.Conditions, vmv1alpha1.VirtualMachineConditionReady)
}

// ReadyForClaim reports whether an unclaimed member may be handed to a claim
// (spec 004 FR-4.3). hash is the pool's current template hash.
func ReadyForClaim(pool *vmv1alpha1.VirtualMachineWarmPool, vm *vmv1alpha1.VirtualMachine, hash string) bool {
	if pool.DeletionTimestamp != nil || vm.DeletionTimestamp != nil || !IsMember(pool, vm) || !IsReady(vm) {
		return false
	}
	if pool.Spec.UpdateStrategy == vmv1alpha1.PoolUpdateRecreate &&
		vm.Labels[vmv1alpha1.LabelWarmPoolTemplateHash] != hash {
		return false
	}
	switch vm.Status.PowerState {
	case vmv1alpha1.PowerStateOn:
		// Under either warm state: a member not yet suspended is the fastest
		// to claim, and a pool that cannot suspend keeps members on.
		return true
	case vmv1alpha1.PowerStateSuspended:
		return pool.Spec.WarmState == vmv1alpha1.WarmStateSuspended
	default:
		// PoweredOff (a lost suspend) or empty (still provisioning).
		return false
	}
}

// Aged reports whether an unclaimed member is past the pool's maxMemberAge.
func Aged(pool *vmv1alpha1.VirtualMachineWarmPool, vm *vmv1alpha1.VirtualMachine, now time.Time) bool {
	return ageLeft(pool, vm, now) < 0
}

// ageLeft is how long the member has before it ages out; it is positive
// forever when the pool sets no maxMemberAge.
func ageLeft(pool *vmv1alpha1.VirtualMachineWarmPool, vm *vmv1alpha1.VirtualMachine, now time.Time) time.Duration {
	if pool.Spec.MaxMemberAge == nil || pool.Spec.MaxMemberAge.Duration <= 0 {
		return time.Duration(math.MaxInt64)
	}
	return pool.Spec.MaxMemberAge.Duration - now.Sub(vm.CreationTimestamp.Time)
}

// UpToDateReason returns the reason of the VirtualMachine's UpToDate
// condition when it is False.
func UpToDateReason(vm *vmv1alpha1.VirtualMachine) (string, string) {
	c := meta.FindStatusCondition(vm.Status.Conditions, vmv1alpha1.VirtualMachineConditionUpToDate)
	if c == nil || c.Status != metav1.ConditionFalse {
		return "", ""
	}
	return c.Reason, c.Message
}
