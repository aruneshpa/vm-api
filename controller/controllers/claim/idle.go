// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package claim

import (
	"context"
	"fmt"
	"strconv"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
	"github.com/vm-api/vm-api/controller/controllers/warmpool"
)

// LeaseName is the name of a claim's activity Lease (FR-5.1).
func LeaseName(claim *vmv1alpha1.VirtualMachineClaim) string { return claim.Name + "-activity" }

// ensureLease makes sure the claim's activity Lease exists and is controlled
// by this claim's UID, and returns it. The Lease is read uncached and never
// watched: heartbeats do not wake this controller (FR-5.3).
//
// A Lease of that name that this claim does not control (one left by a
// deleted claim of the same name before garbage collection removed it, or a
// foreign one) is never trusted: its renewTime says nothing about this claim,
// and trusting it would idle-suspend a fresh claim at once. It is deleted,
// preconditioned on its UID, and re-created. fresh sets renewTime to now on a
// Lease that is kept, for a first bind and for a resume; a recover() re-bind
// keeps the renewTime it finds.
//
// status.leaseName is set only once the Lease exists, so a failed create is
// retried by the next reconcile.
func (r *Reconciler) ensureLease(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim, fresh bool) (*coordinationv1.Lease, error) {
	key := client.ObjectKey{Namespace: claim.Namespace, Name: LeaseName(claim)}
	lease := &coordinationv1.Lease{}
	err := r.Reader.Get(ctx, key, lease)
	switch {
	case err == nil && !metav1.IsControlledBy(lease, claim):
		uid := lease.UID
		if err := r.Delete(ctx, lease, client.Preconditions{UID: &uid}); err != nil && !apierrors.IsNotFound(err) {
			return nil, err
		}
		r.event(claim, corev1.EventTypeNormal, "LeaseReplaced",
			"lease %s was not this claim's; replaced it", key.Name)
	case err == nil && lease.DeletionTimestamp != nil:
		// Ours but going: create again once it is gone.
		return nil, fmt.Errorf("lease %s is being deleted", key.Name)
	case err == nil:
		if !fresh {
			claim.Status.LeaseName = lease.Name
			return lease, nil
		}
		err := r.touchLease(ctx, lease)
		if err == nil {
			claim.Status.LeaseName = lease.Name
			return lease, nil
		}
		if !apierrors.IsNotFound(err) {
			return nil, err
		}
		// Deleted since the read: create it below.
	case !apierrors.IsNotFound(err):
		return nil, err
	}

	now := metav1.NewMicroTime(r.now())
	lease = &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{
			Name:      key.Name,
			Namespace: key.Namespace,
			Labels:    map[string]string{vmv1alpha1.LabelClaim: claim.Name},
		},
		Spec: coordinationv1.LeaseSpec{RenewTime: &now, AcquireTime: &now},
	}
	if err := controllerutil.SetControllerReference(claim, lease, r.Scheme()); err != nil {
		return nil, err
	}
	if err := r.Create(ctx, lease); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return nil, err
		}
		if err := r.Reader.Get(ctx, key, lease); err != nil {
			return nil, err
		}
		if !metav1.IsControlledBy(lease, claim) {
			return nil, fmt.Errorf("lease %s was re-created by someone else", key.Name)
		}
		if fresh {
			if err := r.touchLease(ctx, lease); err != nil {
				return nil, err
			}
		}
	}
	claim.Status.LeaseName = lease.Name
	return lease, nil
}

// touchLease sets the Lease's renewTime to now.
func (r *Reconciler) touchLease(ctx context.Context, lease *coordinationv1.Lease) error {
	patch := client.MergeFrom(lease.DeepCopy())
	t := metav1.NewMicroTime(r.now())
	lease.Spec.RenewTime = &t
	return r.Patch(ctx, lease, patch)
}

// renewLease restarts the claim's idle timer, on a bind and on a resume. A
// Lease that went missing (garbage-collected, or deleted by hand) is
// re-created here rather than trusted from status.leaseName (FR-5.1, FR-5.3).
// The in-memory deadline is re-armed from the write, so idle() needs no
// second read in the same reconcile.
func (r *Reconciler) renewLease(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim) error {
	r.mu.Lock()
	delete(r.deadlines, claim.UID)
	r.mu.Unlock()
	lease, err := r.ensureLease(ctx, claim, true)
	if err != nil {
		return err
	}
	if claim.Spec.Idle != nil && lease.Spec.RenewTime != nil {
		r.mu.Lock()
		r.deadlines[claim.UID] = lease.Spec.RenewTime.Add(claim.Spec.Idle.Timeout.Duration)
		r.mu.Unlock()
	}
	return nil
}

// idle runs the idle timer of a Running claim (FR-5.3, FR-5.4). When the
// deadline has passed and the machine is up, it sets the claim's
// operatingMode to Suspended. It returns when to look again.
func (r *Reconciler) idle(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim, vm *vmv1alpha1.VirtualMachine) (time.Duration, error) {
	timeout := claim.Spec.Idle.Timeout.Duration
	now := r.now()
	r.mu.Lock()
	deadline, ok := r.deadlines[claim.UID]
	r.mu.Unlock()
	if !ok || !now.Before(deadline) {
		// One uncached read per timeout period, independent of the heartbeat rate.
		// ensureLease re-creates a missing Lease (FR-5.3) whatever
		// status.leaseName says, and replaces one this claim does not control.
		lease, err := r.ensureLease(ctx, claim, false)
		if err != nil {
			return 0, err
		}
		renewed := now
		if lease.Spec.RenewTime != nil {
			renewed = lease.Spec.RenewTime.Time
		}
		deadline = renewed.Add(timeout)
		r.mu.Lock()
		r.deadlines[claim.UID] = deadline
		r.mu.Unlock()
	}
	if now.Before(deadline) {
		return deadline.Sub(now), nil
	}
	if vm.Status.PowerState != vmv1alpha1.PowerStateOn || !warmpool.IsReady(vm) {
		return timeout, nil // not up yet: nothing to idle out
	}

	// Preconditioned on the claim's resourceVersion: a consumer that just
	// wrote the claim wins, and the timer is re-evaluated next time.
	patch := client.MergeFromWithOptions(claim.DeepCopy(), client.MergeFromWithOptimisticLock{})
	claim.Spec.OperatingMode = vmv1alpha1.OperatingModeSuspended
	if claim.Annotations == nil {
		claim.Annotations = map[string]string{}
	}
	// The patch bumps the generation by one; the marker names that generation,
	// so it goes stale by itself on the next spec change.
	claim.Annotations[vmv1alpha1.AnnotationSuspendedBy] = strconv.FormatInt(claim.Generation+1, 10)
	if err := r.Patch(ctx, claim, patch); err != nil {
		if apierrors.IsConflict(err) {
			return time.Second, nil
		}
		return 0, client.IgnoreNotFound(err)
	}
	r.mu.Lock()
	delete(r.deadlines, claim.UID)
	r.mu.Unlock()
	r.event(claim, corev1.EventTypeNormal, "IdleTimeout", "no activity for %s; suspending %s", timeout, vm.Name)
	return 0, nil
}
