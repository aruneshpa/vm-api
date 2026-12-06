// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package stamp

import (
	"context"
	"errors"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

// reasonNotAdopted is the reason the core writes on InfrastructureReady while
// it has not adopted a provider object.
const reasonNotAdopted = "NotAdopted"

// Repair is the outcome of EnsureProviderObjects for one VirtualMachine.
type Repair int

const (
	// RepairNone means nothing was wrong, or nothing could be decided.
	RepairNone Repair = iota
	// RepairRestamped means a missing provider object was re-created.
	RepairRestamped
	// RepairDeleted means the machine was never adopted, its provider object
	// is missing, and its template no longer resolves, so it was deleted.
	RepairDeleted
	// RepairLost means the machine had been adopted but its provider object
	// is gone. It is not re-stamped, because a new backend would silently
	// replace the guest state; the caller decides (spec 004 FR-4.1.6).
	RepairLost
)

// EnsureProviderObject repairs a stamped VirtualMachine whose provider object
// went missing (spec 003 FR-19, spec 004 FR-4.1.6). It is a no-op for every
// machine the core does not report NotAdopted, so it costs no API call for
// healthy machines.
func (s *Stamper) EnsureProviderObject(ctx context.Context, r *Resolver, vm *vmv1alpha1.VirtualMachine) (Repair, error) {
	if vm.DeletionTimestamp != nil {
		return RepairNone, nil
	}
	ref, ok := StampedFrom(vm)
	if !ok {
		return RepairNone, nil
	}
	c := meta.FindStatusCondition(vm.Status.Conditions, vmv1alpha1.VirtualMachineConditionInfrastructureReady)
	if c == nil || c.Reason != reasonNotAdopted {
		return RepairNone, nil
	}

	gvk, err := ProviderGVK(r, vm)
	if err != nil {
		return RepairNone, err
	}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvk)
	err = s.Reader.Get(ctx, client.ObjectKey{Namespace: vm.Namespace, Name: vm.Spec.InfrastructureRef.Name}, obj)
	if err == nil {
		return RepairNone, nil // present: adoption is in progress, or a link problem the user must see
	}
	if !apierrors.IsNotFound(err) {
		return RepairNone, err
	}

	if vm.Status.ProviderID != "" {
		return RepairLost, nil
	}

	res, err := r.Resolve(ctx, vm.Namespace, ref)
	var re *ResolveError
	if errors.As(err, &re) {
		del := s.Client.Delete(ctx, vm, client.Preconditions{UID: &vm.UID, ResourceVersion: &vm.ResourceVersion})
		if del != nil && !apierrors.IsNotFound(del) && !apierrors.IsConflict(del) {
			return RepairNone, del
		}
		return RepairDeleted, nil
	}
	if err != nil {
		return RepairNone, err
	}
	if res.StampedGVK.GroupKind() != gvk.GroupKind() {
		return RepairNone, nil // the template now stamps another kind; leave the machine alone
	}
	if err := s.createProviderObject(ctx, vm, res, Options{}); err != nil && !errors.Is(err, ErrNameTaken) {
		return RepairNone, err
	}
	return RepairRestamped, nil
}
