// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package claim

import (
	"context"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
	"github.com/vm-api/vm-api/controller/controllers/warmpool"
	"github.com/vm-api/vm-api/controller/internal/stamp"
)

// actuate drives a bound claim's machine and reports its state (FR-4.5 to
// FR-4.7, FR-4.9, FR-5). Power decisions read only the claim spec, the
// machine, and CRD labels, never the claim status (plan §3.1.8).
func (r *Reconciler) actuate(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim) (ctrl.Result, error) {
	vm, err := r.machine(ctx, claim)
	if err != nil {
		return ctrl.Result{}, err
	}
	if vm == nil {
		setCondition(claim, vmv1alpha1.ClaimConditionReady, metav1.ConditionFalse, vmv1alpha1.ReasonVirtualMachineLost,
			"virtual machine "+claim.Status.VirtualMachineName+" no longer exists")
		claim.Status.Addresses = nil
		return ctrl.Result{}, nil
	}

	// A cold-started machine is the claim's to repair (FR-4.4.5).
	if repair, err := r.Stamper.EnsureProviderObject(ctx, r.Resolver, vm); err != nil {
		return ctrl.Result{}, err
	} else if repair == stamp.RepairLost || repair == stamp.RepairDeleted {
		setCondition(claim, vmv1alpha1.ClaimConditionReady, metav1.ConditionFalse, vmv1alpha1.ReasonVirtualMachineLost,
			"the provider object of "+vm.Name+" was deleted")
		return ctrl.Result{}, nil
	}

	supports, err := r.Resolver.SupportsSuspend(ctx, infraGK(vm))
	if err != nil {
		return ctrl.Result{}, err
	}
	if resuming(claim, vm) {
		// The idle timer restarts on every resume, recorded before idle() runs
		// and before the VM is patched, so the deadline never depends on claim
		// status (FR-5.3). This also re-creates a Lease that went missing.
		if err := r.renewLease(ctx, claim); err != nil {
			return ctrl.Result{}, err
		}
	} else if claim.Status.LeaseName == "" {
		// The Lease create at bind failed; FR-5.1 says it always exists.
		if _, err := r.ensureLease(ctx, claim, false); err != nil {
			return ctrl.Result{}, err
		}
	}

	var result ctrl.Result
	if claim.Spec.OperatingMode != vmv1alpha1.OperatingModeSuspended && claim.Spec.Idle != nil {
		// When the timer fires, claim now carries operatingMode Suspended, and
		// is actuated below like any other suspend.
		next, err := r.idle(ctx, claim, vm)
		if err != nil {
			return ctrl.Result{}, err
		}
		result.RequeueAfter = next
	}

	desired := vm.DeepCopy()
	applyPower(claim, desired, supports)
	if desired.Spec.PowerState != vm.Spec.PowerState ||
		desired.Annotations[vmv1alpha1.AnnotationSuspendFallback] != vm.Annotations[vmv1alpha1.AnnotationSuspendFallback] {
		if claim.Status.ObservedGeneration == claim.Generation && claimPowerSettled(claim) {
			r.event(claim, corev1.EventTypeWarning, "PowerStateOverridden",
				"%s had powerState %s; restoring %s", vm.Name, vm.Spec.PowerState, desired.Spec.PowerState)
		}
		patch := client.MergeFrom(vm.DeepCopy())
		vm.Spec.PowerState = desired.Spec.PowerState
		vm.Annotations = desired.Annotations
		if err := r.Patch(ctx, vm, patch); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
	}

	r.status(claim, vm)
	return result, nil
}

// resuming reports whether a Running claim's machine still shows the
// Suspended mode it is leaving: a spec powerState other than PoweredOn, or a
// suspend-fallback marker. With fallback None the machine never left
// PoweredOn, so the marker is the only sign of the resume. Both read the VM,
// never the claim status (plan §3.1.8).
func resuming(claim *vmv1alpha1.VirtualMachineClaim, vm *vmv1alpha1.VirtualMachine) bool {
	if claim.Spec.OperatingMode == vmv1alpha1.OperatingModeSuspended {
		return false
	}
	_, marked := vm.Annotations[vmv1alpha1.AnnotationSuspendFallback]
	return marked || vm.Spec.PowerState != vmv1alpha1.PowerStateOn
}

// machine returns the claim's machine, or nil when it is gone or no longer
// controlled by the claim. A cache miss is confirmed uncached, since the
// cache may lag a bind this process just made.
func (r *Reconciler) machine(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim) (*vmv1alpha1.VirtualMachine, error) {
	key := client.ObjectKey{Namespace: claim.Namespace, Name: claim.Status.VirtualMachineName}
	vm := &vmv1alpha1.VirtualMachine{}
	err := r.Get(ctx, key, vm)
	if apierrors.IsNotFound(err) || (err == nil && !metav1.IsControlledBy(vm, claim)) {
		err = r.Reader.Get(ctx, key, vm)
	}
	switch {
	case apierrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, err
	case !metav1.IsControlledBy(vm, claim) || vm.DeletionTimestamp != nil:
		return nil, nil
	}
	return vm, nil
}

// applyPower sets vm's desired power state and fallback marker from the
// claim's mode (FR-4.5, FR-4.7). Suspended is written only over a desired
// PoweredOn that is observed PoweredOn and Ready, or over a machine already
// observed Suspended; the fallbacks write PoweredOff or PoweredOn, never
// Suspended.
func applyPower(claim *vmv1alpha1.VirtualMachineClaim, vm *vmv1alpha1.VirtualMachine, supportsSuspend bool) {
	if vm.Annotations == nil {
		vm.Annotations = map[string]string{}
	}
	if claim.Spec.OperatingMode != vmv1alpha1.OperatingModeSuspended {
		vm.Spec.PowerState = vmv1alpha1.PowerStateOn
		delete(vm.Annotations, vmv1alpha1.AnnotationSuspendFallback)
		return
	}
	fallback := vmv1alpha1.SuspendFallback(vm.Annotations[vmv1alpha1.AnnotationSuspendFallback])
	if fallback == "" {
		reason, _ := warmpool.UpToDateReason(vm)
		if !supportsSuspend || (vm.Spec.PowerState == vmv1alpha1.PowerStateSuspended &&
			reason == vmv1alpha1.VirtualMachineReasonPowerStateUnsupported) {
			fallback = claim.Spec.SuspendFallback
			if fallback == "" {
				fallback = vmv1alpha1.SuspendFallbackPowerOff
			}
			vm.Annotations[vmv1alpha1.AnnotationSuspendFallback] = string(fallback)
		}
	}
	switch fallback {
	case vmv1alpha1.SuspendFallbackPowerOff:
		vm.Spec.PowerState = vmv1alpha1.PowerStateOff
	case vmv1alpha1.SuspendFallbackNone:
		vm.Spec.PowerState = vmv1alpha1.PowerStateOn
	default:
		switch {
		case vm.Spec.PowerState == vmv1alpha1.PowerStateSuspended:
			// Already asked for; a lost suspend is reported, not re-driven.
		case vm.Spec.PowerState != vmv1alpha1.PowerStateOn:
			// Never Suspended over a desired PoweredOff (a manual edit being
			// restored, say): VM Operator rejects that transition, and KubeVirt
			// never starts a machine only to freeze it (R4.9). Power on first.
			vm.Spec.PowerState = vmv1alpha1.PowerStateOn
		case vm.Status.PowerState == vmv1alpha1.PowerStateSuspended ||
			(vm.Status.PowerState == vmv1alpha1.PowerStateOn && warmpool.IsReady(vm)):
			vm.Spec.PowerState = vmv1alpha1.PowerStateSuspended
		default:
			// Still booting (a cold start, or the power-on above): suspend it
			// once it is observed up and Ready, as the pool does, since some
			// providers never boot a machine stamped Suspended.
		}
	}
}

// claimPowerSettled reports whether the claim had already converged, so a
// differing VM power state is someone else's edit, not a mode change.
func claimPowerSettled(claim *vmv1alpha1.VirtualMachineClaim) bool {
	switch claim.Spec.OperatingMode {
	case vmv1alpha1.OperatingModeSuspended:
		return meta.IsStatusConditionTrue(claim.Status.Conditions, vmv1alpha1.ClaimConditionSuspended)
	default:
		return meta.IsStatusConditionTrue(claim.Status.Conditions, vmv1alpha1.ClaimConditionReady)
	}
}

// status derives the claim's Ready and Suspended conditions from its machine
// (FR-4.6).
func (r *Reconciler) status(claim *vmv1alpha1.VirtualMachineClaim, vm *vmv1alpha1.VirtualMachine) {
	now := metav1.NewTime(r.now())
	_, upToDateMsg := warmpool.UpToDateReason(vm)
	wasReady := meta.IsStatusConditionTrue(claim.Status.Conditions, vmv1alpha1.ClaimConditionReady)
	prevSusp := meta.FindStatusCondition(claim.Status.Conditions, vmv1alpha1.ClaimConditionSuspended)
	wasSuspended := prevSusp != nil && prevSusp.Status == metav1.ConditionTrue

	observed := vm.Status.PowerState
	fallback := vm.Annotations[vmv1alpha1.AnnotationSuspendFallback]

	if claim.Spec.OperatingMode != vmv1alpha1.OperatingModeSuspended {
		if observed == vmv1alpha1.PowerStateOn && warmpool.IsReady(vm) && len(vm.Status.Addresses) > 0 {
			setCondition(claim, vmv1alpha1.ClaimConditionReady, metav1.ConditionTrue, vmv1alpha1.ReasonRunning, "")
			claim.Status.Addresses = vm.Status.Addresses
			if !wasReady && claim.Status.LastSuspendTime != nil {
				claim.Status.LastResumeTime = &now
			}
		} else {
			setCondition(claim, vmv1alpha1.ClaimConditionReady, metav1.ConditionFalse, vmv1alpha1.ReasonResuming,
				orDefault(upToDateMsg, "waiting for "+vm.Name+" to be running, ready, and addressed"))
		}
		setCondition(claim, vmv1alpha1.ClaimConditionSuspended, metav1.ConditionFalse, vmv1alpha1.ReasonNotSuspended, "")
		return
	}

	setCondition(claim, vmv1alpha1.ClaimConditionReady, metav1.ConditionFalse, vmv1alpha1.ReasonSuspended, "operatingMode is Suspended")
	requested := vmv1alpha1.ReasonRequested
	if claim.Annotations[vmv1alpha1.AnnotationSuspendedBy] == strconv.FormatInt(claim.Generation, 10) {
		requested = vmv1alpha1.ReasonIdleTimeout
	}
	switch {
	case observed == vmv1alpha1.PowerStateSuspended:
		setCondition(claim, vmv1alpha1.ClaimConditionSuspended, metav1.ConditionTrue, requested, "")
	case fallback == string(vmv1alpha1.SuspendFallbackPowerOff) && observed == vmv1alpha1.PowerStateOff:
		setCondition(claim, vmv1alpha1.ClaimConditionSuspended, metav1.ConditionTrue, vmv1alpha1.ReasonFellBackToPowerOff,
			"the provider cannot suspend this machine, so it was powered off")
	case fallback == string(vmv1alpha1.SuspendFallbackNone):
		setCondition(claim, vmv1alpha1.ClaimConditionSuspended, metav1.ConditionFalse, vmv1alpha1.VirtualMachineReasonUnsupportedByProvider,
			"the provider cannot suspend this machine and suspendFallback is None; it keeps running")
	case observed == vmv1alpha1.PowerStateOff && wasSuspended && prevSusp.Reason != vmv1alpha1.ReasonFellBackToPowerOff:
		if prevSusp.Reason != vmv1alpha1.ReasonSuspendLost {
			r.event(claim, corev1.EventTypeWarning, "SuspendLost",
				"%s lost its suspended state and is off; the next resume is a cold boot", vm.Name)
		}
		setCondition(claim, vmv1alpha1.ClaimConditionSuspended, metav1.ConditionTrue, vmv1alpha1.ReasonSuspendLost,
			"the machine lost its suspended state and is powered off; the next resume is a cold boot")
	default:
		setCondition(claim, vmv1alpha1.ClaimConditionSuspended, metav1.ConditionFalse, vmv1alpha1.ReasonNotSuspended,
			orDefault(upToDateMsg, "waiting for "+vm.Name+" to suspend"))
	}
	if !wasSuspended && meta.IsStatusConditionTrue(claim.Status.Conditions, vmv1alpha1.ClaimConditionSuspended) {
		claim.Status.LastSuspendTime = &now
	}
}

// phase summarizes the conditions (see ClaimPhase).
func phase(claim *vmv1alpha1.VirtualMachineClaim) vmv1alpha1.ClaimPhase {
	ready := meta.FindStatusCondition(claim.Status.Conditions, vmv1alpha1.ClaimConditionReady)
	susp := meta.FindStatusCondition(claim.Status.Conditions, vmv1alpha1.ClaimConditionSuspended)
	switch {
	case claim.DeletionTimestamp != nil:
		return vmv1alpha1.ClaimPhaseReleasing
	case ready != nil && ready.Reason == vmv1alpha1.ReasonExpired:
		return vmv1alpha1.ClaimPhaseExpired
	case ready != nil && ready.Reason == vmv1alpha1.ReasonVirtualMachineLost:
		return vmv1alpha1.ClaimPhaseFailed
	case claim.Status.VirtualMachineName == "":
		return vmv1alpha1.ClaimPhasePending
	case claim.Spec.OperatingMode == vmv1alpha1.OperatingModeSuspended:
		switch {
		case susp != nil && susp.Status == metav1.ConditionTrue:
			return vmv1alpha1.ClaimPhaseSuspended
		case susp != nil && susp.Reason == vmv1alpha1.VirtualMachineReasonUnsupportedByProvider:
			return vmv1alpha1.ClaimPhaseRunning
		}
		return vmv1alpha1.ClaimPhaseSuspending
	case ready != nil && ready.Status == metav1.ConditionTrue:
		return vmv1alpha1.ClaimPhaseRunning
	default:
		return vmv1alpha1.ClaimPhaseResuming
	}
}

func infraGK(vm *vmv1alpha1.VirtualMachine) schema.GroupKind {
	return schema.GroupKind{Group: vm.Spec.InfrastructureRef.APIGroup, Kind: vm.Spec.InfrastructureRef.Kind}
}

func orDefault(s, d string) string {
	if s != "" {
		return s
	}
	return d
}
