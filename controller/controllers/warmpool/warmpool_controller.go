// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package warmpool reconciles VirtualMachineWarmPools: it keeps the requested
// number of unclaimed members stamped from the pool's template, in the pool's
// warm power state (spec 004 FR-4.2, FR-4.3).
package warmpool

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
	"github.com/vm-api/vm-api/controller/internal/stamp"
)

// Options configure the pool controller.
type Options struct {
	// MaxConcurrentReconciles defaults to 10.
	MaxConcurrentReconciles int
	// SkipNameValidation lets tests start the controller more than once in a
	// process.
	SkipNameValidation bool
	// WrapClient, if set, wraps the controller's client. Tests use it to
	// inject faults and interleavings.
	WrapClient func(client.Client) client.Client
}

// +kubebuilder:rbac:groups=vm-api.io,resources=virtualmachinewarmpools,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=vm-api.io,resources=virtualmachinewarmpools/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=vm-api.io,resources=virtualmachinewarmpools/finalizers,verbs=update
// +kubebuilder:rbac:groups=vm-api.io,resources=virtualmachines,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconciler reconciles VirtualMachineWarmPools.
type Reconciler struct {
	client.Client
	Reader   client.Reader
	Resolver *stamp.Resolver
	Stamper  *stamp.Stamper
	Recorder record.EventRecorder

	creates *stamp.Expectations
	deletes *stamp.Expectations
	now     func() time.Time
}

// AddToManager registers the pool controller.
func AddToManager(mgr ctrl.Manager, opts Options) error {
	if opts.MaxConcurrentReconciles <= 0 {
		opts.MaxConcurrentReconciles = 10
	}
	c := mgr.GetClient()
	if opts.WrapClient != nil {
		c = opts.WrapClient(c)
	}
	resolver := &stamp.Resolver{Mapper: mgr.GetRESTMapper(), CRDs: mgr.GetClient(), Reader: mgr.GetAPIReader()}
	r := &Reconciler{
		Client:   c,
		Reader:   mgr.GetAPIReader(),
		Resolver: resolver,
		Stamper:  &stamp.Stamper{Client: c, Reader: mgr.GetAPIReader(), Scheme: mgr.GetScheme()},
		Recorder: mgr.GetEventRecorderFor("vm-api-warmpool"),
		creates:  stamp.NewExpectations(),
		deletes:  stamp.NewExpectations(),
		now:      time.Now,
	}

	crd := &metav1.PartialObjectMetadata{}
	crd.SetGroupVersionKind(stamp.CRDGVK)
	b := ctrl.NewControllerManagedBy(mgr).
		For(&vmv1alpha1.VirtualMachineWarmPool{}).
		Watches(&vmv1alpha1.VirtualMachine{}, &memberHandler{r: r}).
		WatchesMetadata(crd, r.crdHandler()).
		Named("vm-api-warmpool")
	copts := controller.Options{MaxConcurrentReconciles: opts.MaxConcurrentReconciles}
	if opts.SkipNameValidation {
		skip := true
		copts.SkipNameValidation = &skip
	}
	return b.WithOptions(copts).Complete(r)
}

// Reconcile keeps the pool's members.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)
	pool := &vmv1alpha1.VirtualMachineWarmPool{}
	if err := r.Get(ctx, req.NamespacedName, pool); err != nil {
		if apierrors.IsNotFound(err) {
			r.creates.Forget(req.String())
			r.deletes.Forget(req.String())
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if pool.DeletionTimestamp != nil {
		// Garbage collection removes the unclaimed members (spec 003 FR-30).
		return ctrl.Result{}, nil
	}
	key := req.String()
	base := pool.DeepCopy()
	hash := stamp.Hash(&pool.Spec.Template)
	pool.Status.TemplateHash = hash
	pool.Status.ObservedGeneration = pool.Generation
	pool.Status.Selector = labels.SelectorFromSet(labels.Set{vmv1alpha1.LabelWarmPool: pool.Name}).String()

	res, rerr := r.Resolver.Resolve(ctx, pool.Namespace, pool.Spec.Template.Spec.InfrastructureRef)
	var resErr *stamp.ResolveError
	switch {
	case errors.As(rerr, &resErr):
		r.setCondition(pool, vmv1alpha1.WarmPoolConditionTemplateResolved, metav1.ConditionFalse, resErr.Reason, resErr.Message)
		res = nil
	case rerr != nil:
		return ctrl.Result{}, rerr
	default:
		r.setCondition(pool, vmv1alpha1.WarmPoolConditionTemplateResolved, metav1.ConditionTrue, vmv1alpha1.ReasonResolved, "")
	}

	members, err := r.members(ctx, pool)
	if err != nil {
		return ctrl.Result{}, err
	}
	r.clearExpectations(key, members)

	var result ctrl.Result
	failure := ""
	members, err = r.repair(ctx, pool, members)
	if err != nil {
		failure = err.Error()
	}

	// No new batch while earlier writes are unobserved (spec 003 FR-23).
	if len(r.creates.Pending(key)) == 0 && len(r.deletes.Pending(key)) == 0 {
		if err := r.scale(ctx, pool, res, hash, members); err != nil {
			failure = err.Error()
		}
	} else {
		result.RequeueAfter = time.Second
	}

	suspendSupported := r.warm(ctx, pool, res, hash, members)

	if failure != "" {
		r.setCondition(pool, vmv1alpha1.WarmPoolConditionReplicaFailure, metav1.ConditionTrue, "Error", failure)
	} else {
		r.setCondition(pool, vmv1alpha1.WarmPoolConditionReplicaFailure, metav1.ConditionFalse, "NoFailure", "")
	}
	if res != nil {
		switch {
		case suspendSupported:
			r.setCondition(pool, vmv1alpha1.WarmPoolConditionSuspendSupported, metav1.ConditionTrue, vmv1alpha1.ReasonDeclared, "")
		case !res.SupportsSuspend:
			r.setCondition(pool, vmv1alpha1.WarmPoolConditionSuspendSupported, metav1.ConditionFalse, vmv1alpha1.ReasonNotDeclared,
				fmt.Sprintf("the CRD of %s does not carry %s=true", res.StampedGVK.GroupKind(), vmv1alpha1.LabelSupportsSuspend))
		}
	}

	if next := r.status(pool, hash, members); next > 0 && (result.RequeueAfter == 0 || next < result.RequeueAfter) {
		result.RequeueAfter = next
	}
	if res == nil && result.RequeueAfter == 0 {
		result.RequeueAfter = 30 * time.Second
	}
	if err := r.Status().Patch(ctx, pool, client.MergeFrom(base)); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if failure != "" {
		log.Info("pool reconcile had failures", "failure", failure)
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	return result, nil
}

// members lists the pool's unclaimed members, excluding those being deleted.
func (r *Reconciler) members(ctx context.Context, pool *vmv1alpha1.VirtualMachineWarmPool) ([]*vmv1alpha1.VirtualMachine, error) {
	list := &vmv1alpha1.VirtualMachineList{}
	if err := r.List(ctx, list, client.InNamespace(pool.Namespace),
		client.MatchingLabels{vmv1alpha1.LabelWarmPool: pool.Name}); err != nil {
		return nil, err
	}
	var out []*vmv1alpha1.VirtualMachine
	for i := range list.Items {
		vm := &list.Items[i]
		if IsMember(pool, vm) && vm.DeletionTimestamp == nil {
			out = append(out, vm)
		}
	}
	return out, nil
}

// clearExpectations clears creates that the cache now shows and deletes it no
// longer shows, in case their events were missed or arrived first.
func (r *Reconciler) clearExpectations(key string, members []*vmv1alpha1.VirtualMachine) {
	present := map[string]bool{}
	for _, m := range members {
		present[m.Name] = true
	}
	for _, n := range r.creates.Pending(key) {
		if present[n] {
			r.creates.Observe(key, n)
		}
	}
	for _, n := range r.deletes.Pending(key) {
		if !present[n] {
			r.deletes.Observe(key, n)
		}
	}
}

// repair re-creates missing provider objects of never-adopted members, and
// deletes members whose adopted backend vanished (spec 004 FR-4.1.6).
func (r *Reconciler) repair(ctx context.Context, pool *vmv1alpha1.VirtualMachineWarmPool,
	members []*vmv1alpha1.VirtualMachine) ([]*vmv1alpha1.VirtualMachine, error) {
	kept := make([]*vmv1alpha1.VirtualMachine, 0, len(members))
	var errs []error
	for _, vm := range members {
		repair, err := r.Stamper.EnsureProviderObject(ctx, r.Resolver, vm)
		if err != nil {
			errs = append(errs, err)
		}
		switch repair {
		case stamp.RepairDeleted:
			r.deletes.Expect(key(pool), vm.Name)
			continue
		case stamp.RepairLost:
			if err := r.deleteMember(ctx, pool, vm, "its provider object was deleted"); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		kept = append(kept, vm)
	}
	return kept, errors.Join(errs...)
}

// scale stamps or deletes members toward spec.replicas, replaces stale members
// under Recreate, and replaces members that never became ready.
func (r *Reconciler) scale(ctx context.Context, pool *vmv1alpha1.VirtualMachineWarmPool, res *stamp.Resolved,
	hash string, members []*vmv1alpha1.VirtualMachine) error {
	errs := make([]error, 0, len(members)+1) // at most one per member, plus the create
	timeout := memberReadyTimeout(pool)

	// Replace members stuck not ready, and stale members under Recreate, but
	// only while the template resolves, so the pool is never emptied without a
	// way to refill it.
	var healthy []*vmv1alpha1.VirtualMachine
	for _, vm := range members {
		switch {
		case res != nil && pool.Spec.UpdateStrategy == vmv1alpha1.PoolUpdateRecreate &&
			vm.Labels[vmv1alpha1.LabelWarmPoolTemplateHash] != hash:
			errs = append(errs, r.deleteMember(ctx, pool, vm, "its template is out of date"))
		case res != nil && notReadyFor(vm, r.now()) > timeout:
			r.event(pool, corev1.EventTypeWarning, "MemberProvisioningTimeout",
				"member %s was not ready within %s; replacing it", vm.Name, timeout)
			errs = append(errs, r.deleteMember(ctx, pool, vm, "it was not ready in time"))
		default:
			healthy = append(healthy, vm)
		}
	}

	want := int(ptrOr(pool.Spec.Replicas, 1))
	fresh, aged := splitAged(pool, healthy, r.now())
	freshReady := 0
	for _, vm := range fresh {
		if ReadyForClaim(pool, vm, hash) {
			freshReady++
		}
	}
	p := planAging(want, len(fresh), freshReady, aged)

	if p.create > 0 && res != nil {
		errs = append(errs, r.create(ctx, pool, res, hash, p.create))
	}
	if p.scaleDown > 0 {
		sort.SliceStable(fresh, func(i, j int) bool { return deletePriority(fresh[i], fresh[j], hash) })
		for _, vm := range fresh[:p.scaleDown] {
			errs = append(errs, r.deleteMember(ctx, pool, vm, "the pool is scaling down"))
		}
	}
	for _, vm := range p.retire {
		r.event(pool, corev1.EventTypeNormal, "MemberAged",
			"member %s is older than maxMemberAge %s and has been replaced", vm.Name, pool.Spec.MaxMemberAge.Duration)
		errs = append(errs, r.deleteMember(ctx, pool, vm, "it exceeded maxMemberAge"))
	}
	return errors.Join(errs...)
}

// splitAged separates members past maxMemberAge from fresh ones. Aged members
// come back oldest first.
func splitAged(pool *vmv1alpha1.VirtualMachineWarmPool, members []*vmv1alpha1.VirtualMachine,
	now time.Time) (fresh, aged []*vmv1alpha1.VirtualMachine) {
	for _, vm := range members {
		if Aged(pool, vm, now) {
			aged = append(aged, vm)
		} else {
			fresh = append(fresh, vm)
		}
	}
	sort.SliceStable(aged, func(i, j int) bool { return aged[i].CreationTimestamp.Before(&aged[j].CreationTimestamp) })
	return fresh, aged
}

// agingPlan is what one reconcile does about counts and ages.
type agingPlan struct {
	create    int                          // fresh members to stamp
	scaleDown int                          // surplus fresh members to delete
	retire    []*vmv1alpha1.VirtualMachine // aged members to delete
}

// planAging decides creates and deletes, make-before-break: aged members are
// replaced by fresh ones before they go, and each stays as claimable cover
// until a fresh member is ready to take its place. Without aged members it
// is plain scaling toward want. It is a pure function, for testing.
func planAging(want, fresh, freshReady int, aged []*vmv1alpha1.VirtualMachine) agingPlan {
	var p agingPlan
	switch {
	case fresh < want:
		p.create = want - fresh
	case fresh > want:
		p.scaleDown = fresh - want
		freshReady = min(freshReady, want)
	}
	// Keep only as many aged members as there are fresh ones still missing
	// from a full, ready pool; retire the oldest first.
	cover := max(0, want-freshReady)
	if len(aged) > cover {
		p.retire = aged[:len(aged)-cover]
	}
	return p
}

// create stamps n members in slow-start batches of 1, 2, 4, ... so that a
// systematic failure costs one call, not n (spec 003 FR-24).
func (r *Reconciler) create(ctx context.Context, pool *vmv1alpha1.VirtualMachineWarmPool, res *stamp.Resolved,
	hash string, n int) error {
	for batch := 1; n > 0; batch *= 2 {
		size := min(batch, n)
		errc := make(chan error, size)
		for range size {
			go func() {
				name, err := r.Stamper.Stamp(ctx, pool, &pool.Spec.Template, res, stamp.Options{
					Prefix:     pool.Name,
					Labels:     map[string]string{vmv1alpha1.LabelWarmPool: pool.Name, vmv1alpha1.LabelWarmPoolTemplateHash: hash},
					PowerState: vmv1alpha1.PowerStateOn,
				})
				if name != "" {
					// Also after a partial stamp: the machine exists and
					// EnsureProviderObject finishes it, so it must be counted.
					r.creates.Expect(key(pool), name)
				}
				if err == nil {
					r.event(pool, corev1.EventTypeNormal, "SuccessfulCreate", "created member %s", name)
				} else {
					r.event(pool, corev1.EventTypeWarning, "FailedCreate", "creating a member: %v", err)
				}
				errc <- err
			}()
		}
		var errs []error
		for range size {
			if err := <-errc; err != nil {
				errs = append(errs, err)
			}
		}
		if len(errs) > 0 {
			return errors.Join(errs...)
		}
		n -= size
	}
	return nil
}

// deleteMember deletes an unclaimed member, preconditioned on the UID and
// resourceVersion the pool read. A claim's adoption changes the
// resourceVersion, so the pool never deletes a machine that a claim took after
// the pool's read (spec 004 FR-4.2.6).
func (r *Reconciler) deleteMember(ctx context.Context, pool *vmv1alpha1.VirtualMachineWarmPool,
	vm *vmv1alpha1.VirtualMachine, why string) error {
	err := r.Delete(ctx, vm, client.Preconditions{UID: &vm.UID, ResourceVersion: &vm.ResourceVersion})
	switch {
	case err == nil:
		r.deletes.Expect(key(pool), vm.Name)
		r.event(pool, corev1.EventTypeNormal, "SuccessfulDelete", "deleted member %s: %s", vm.Name, why)
		return nil
	case apierrors.IsNotFound(err), apierrors.IsConflict(err):
		return nil // gone, or changed (perhaps claimed) since the read: re-list next time
	default:
		r.event(pool, corev1.EventTypeWarning, "FailedDelete", "deleting member %s: %v", vm.Name, err)
		return err
	}
}

// warm drives members toward the pool's warm state (spec 004 FR-4.2.8). It
// reports whether suspending is currently supported for this pool.
func (r *Reconciler) warm(ctx context.Context, pool *vmv1alpha1.VirtualMachineWarmPool, res *stamp.Resolved,
	hash string, members []*vmv1alpha1.VirtualMachine) bool {
	if res == nil {
		// The template does not resolve, so whether its kind can suspend is
		// unknown: leave every member's power state as it is, rather than
		// resuming a suspended pool only to suspend it again (spec 004 FR-4.2.8).
		return false
	}
	suspend := pool.Spec.WarmState == vmv1alpha1.WarmStateSuspended && res.SupportsSuspend
	if c := meta.FindStatusCondition(pool.Status.Conditions, vmv1alpha1.WarmPoolConditionSuspendSupported); suspend && c != nil &&
		c.Status == metav1.ConditionFalse && c.Reason == vmv1alpha1.VirtualMachineReasonPowerStateUnsupported && c.Message == hash {
		suspend = false // refused for this template; retried when it changes
	}
	for _, vm := range members {
		if reason, _ := UpToDateReason(vm); suspend && reason == vmv1alpha1.VirtualMachineReasonPowerStateUnsupported {
			r.setCondition(pool, vmv1alpha1.WarmPoolConditionSuspendSupported, metav1.ConditionFalse,
				vmv1alpha1.VirtualMachineReasonPowerStateUnsupported, hash)
			suspend = false
		}
	}
	for _, vm := range members {
		want := vm.Spec.PowerState
		switch {
		case !suspend:
			want = vmv1alpha1.PowerStateOn
		case vm.Spec.PowerState == vmv1alpha1.PowerStateSuspended && vm.Status.PowerState == vmv1alpha1.PowerStateOff:
			want = vmv1alpha1.PowerStateOn // the suspend was lost: boot it, then suspend it again
		case vm.Spec.PowerState == vmv1alpha1.PowerStateOn && vm.Status.PowerState == vmv1alpha1.PowerStateOn &&
			IsReady(vm) && vm.Labels[vmv1alpha1.LabelWarmPoolTemplateHash] == hash:
			want = vmv1alpha1.PowerStateSuspended
		}
		if want == vm.Spec.PowerState {
			continue
		}
		patch := client.MergeFromWithOptions(vm.DeepCopy(), client.MergeFromWithOptimisticLock{})
		vm.Spec.PowerState = want
		if err := r.Patch(ctx, vm, patch); err != nil && !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) {
			ctrl.LoggerFrom(ctx).Error(err, "setting a member's power state", "member", vm.Name)
		}
	}
	return suspend
}

// status fills in counts and readiness, and returns when the earliest
// not-ready member will hit its timeout, or 0.
func (r *Reconciler) status(pool *vmv1alpha1.VirtualMachineWarmPool, hash string, members []*vmv1alpha1.VirtualMachine) time.Duration {
	var ready, suspended, upToDate int32
	var next time.Duration
	timeout := memberReadyTimeout(pool)
	for _, vm := range members {
		if ReadyForClaim(pool, vm, hash) {
			ready++
		} else if left := timeout - notReadyFor(vm, r.now()); left > 0 && (next == 0 || left < next) {
			next = left
		}
		if left := ageLeft(pool, vm, r.now()); left > 0 && (next == 0 || left < next) {
			next = left // wake up when the member ages out
		}
		if vm.Status.PowerState == vmv1alpha1.PowerStateSuspended {
			suspended++
		}
		if vm.Labels[vmv1alpha1.LabelWarmPoolTemplateHash] == hash {
			upToDate++
		}
	}
	pool.Status.Replicas = int32(len(members)) //nolint:gosec // bounded by replicas
	pool.Status.ReadyReplicas, pool.Status.SuspendedReplicas, pool.Status.UpToDateReplicas = ready, suspended, upToDate
	// ready >= want, not ==: while aged members are replaced make-before-
	// break the pool briefly holds more ready members than it wants.
	if want := ptrOr(pool.Spec.Replicas, 1); ready >= want && int32(len(members)) >= want { //nolint:gosec // bounded
		r.setCondition(pool, vmv1alpha1.WarmPoolConditionReady, metav1.ConditionTrue, vmv1alpha1.ReasonMembersReady, "")
	} else {
		r.setCondition(pool, vmv1alpha1.WarmPoolConditionReady, metav1.ConditionFalse, vmv1alpha1.ReasonMembersNotReady,
			fmt.Sprintf("%d of %d members ready for a claim", ready, want))
	}
	return next
}

func (r *Reconciler) setCondition(pool *vmv1alpha1.VirtualMachineWarmPool, t string, s metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&pool.Status.Conditions, metav1.Condition{
		Type: t, Status: s, Reason: reason, Message: msg, ObservedGeneration: pool.Generation,
	})
}

func (r *Reconciler) event(pool *vmv1alpha1.VirtualMachineWarmPool, kind, reason, format string, args ...any) {
	if r.Recorder != nil {
		r.Recorder.Eventf(pool, kind, reason, format, args...)
	}
}

// crdHandler re-enqueues pools when a CRD changes. A created CRD, for example
// a provider installing its template kind, or any other change, re-enqueues
// the pools whose template did not resolve. A changed supports-suspend label,
// or a deleted CRD, re-enqueues every pool, since it can change a resolved
// pool's warm state or resolution.
func (r *Reconciler) crdHandler() handler.EventHandler {
	enqueue := func(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request], all bool) {
		for _, req := range r.pools(ctx, all) {
			q.Add(req)
		}
	}
	return handler.Funcs{
		CreateFunc: func(ctx context.Context, _ event.TypedCreateEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueue(ctx, q, false)
		},
		UpdateFunc: func(ctx context.Context, e event.TypedUpdateEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			changed := e.ObjectOld.GetLabels()[vmv1alpha1.LabelSupportsSuspend] != e.ObjectNew.GetLabels()[vmv1alpha1.LabelSupportsSuspend]
			enqueue(ctx, q, changed)
		},
		DeleteFunc: func(ctx context.Context, _ event.TypedDeleteEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueue(ctx, q, true)
		},
	}
}

// pools lists every pool if all, otherwise those whose template did not
// resolve.
func (r *Reconciler) pools(ctx context.Context, all bool) []reconcile.Request {
	list := &vmv1alpha1.VirtualMachineWarmPoolList{}
	if err := r.List(ctx, list); err != nil {
		return nil
	}
	var out []reconcile.Request
	for _, p := range list.Items {
		if all || !meta.IsStatusConditionTrue(p.Status.Conditions, vmv1alpha1.WarmPoolConditionTemplateResolved) {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: p.Namespace, Name: p.Name}})
		}
	}
	return out
}

// memberHandler maps VirtualMachine events to their pool, and clears
// expectations as creates, deletes, and adoptions are observed.
type memberHandler struct{ r *Reconciler }

func poolRequest(o client.Object) (reconcile.Request, bool) {
	name := o.GetLabels()[vmv1alpha1.LabelWarmPool]
	if name == "" {
		return reconcile.Request{}, false
	}
	return reconcile.Request{NamespacedName: types.NamespacedName{Namespace: o.GetNamespace(), Name: name}}, true
}

func (h *memberHandler) Create(_ context.Context, e event.TypedCreateEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
	if req, ok := poolRequest(e.Object); ok {
		h.r.creates.Observe(req.String(), e.Object.GetName())
		q.Add(req)
	}
}

func (h *memberHandler) Update(_ context.Context, e event.TypedUpdateEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
	oldReq, oldOK := poolRequest(e.ObjectOld)
	newReq, newOK := poolRequest(e.ObjectNew)
	if oldOK {
		if !newOK { // adopted by a claim: the pool will never see it as a member
			h.r.creates.Observe(oldReq.String(), e.ObjectNew.GetName())
		}
		q.Add(oldReq)
	}
	if newOK && (!oldOK || newReq != oldReq) {
		q.Add(newReq)
	}
}

func (h *memberHandler) Delete(_ context.Context, e event.TypedDeleteEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
	if req, ok := poolRequest(e.Object); ok {
		h.r.deletes.Observe(req.String(), e.Object.GetName())
		h.r.creates.Observe(req.String(), e.Object.GetName())
		q.Add(req)
	}
}

func (h *memberHandler) Generic(_ context.Context, e event.TypedGenericEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
	if req, ok := poolRequest(e.Object); ok {
		q.Add(req)
	}
}

var _ handler.EventHandler = &memberHandler{}

func key(pool *vmv1alpha1.VirtualMachineWarmPool) string {
	return types.NamespacedName{Namespace: pool.Namespace, Name: pool.Name}.String()
}

func memberReadyTimeout(pool *vmv1alpha1.VirtualMachineWarmPool) time.Duration {
	if pool.Spec.MemberReadyTimeout != nil && pool.Spec.MemberReadyTimeout.Duration > 0 {
		return pool.Spec.MemberReadyTimeout.Duration
	}
	return 30 * time.Minute
}

// notReadyFor is how long a member has been not ready: since its creation if
// it never was, otherwise since its Ready condition last changed.
func notReadyFor(vm *vmv1alpha1.VirtualMachine, now time.Time) time.Duration {
	c := meta.FindStatusCondition(vm.Status.Conditions, vmv1alpha1.VirtualMachineConditionReady)
	if c != nil && c.Status == metav1.ConditionTrue {
		return 0
	}
	since := vm.CreationTimestamp.Time
	if c != nil && c.Reason != "NotAdopted" && !c.LastTransitionTime.IsZero() && c.LastTransitionTime.After(since) {
		since = c.LastTransitionTime.Time
	}
	return now.Sub(since)
}

// deletePriority orders members for scale-down: not ready first, then stale,
// then newest (spec 004 FR-4.2.6).
func deletePriority(a, b *vmv1alpha1.VirtualMachine, hash string) bool {
	if IsReady(a) != IsReady(b) {
		return !IsReady(a)
	}
	aStale := a.Labels[vmv1alpha1.LabelWarmPoolTemplateHash] != hash
	bStale := b.Labels[vmv1alpha1.LabelWarmPoolTemplateHash] != hash
	if aStale != bStale {
		return aStale
	}
	return a.CreationTimestamp.After(b.CreationTimestamp.Time)
}

func ptrOr(p *int32, d int32) int32 {
	if p == nil {
		return d
	}
	return *p
}
