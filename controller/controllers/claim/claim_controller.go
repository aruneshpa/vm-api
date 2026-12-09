// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package claim reconciles VirtualMachineClaims: it binds a claim to a warm
// pool member (or cold-starts one), translates the claim's operatingMode into
// the machine's powerState, runs the idle timer, and reports status (spec 004
// FR-4.4 to FR-4.10, FR-5).
package claim

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
	"github.com/vm-api/vm-api/controller/controllers/warmpool"
	"github.com/vm-api/vm-api/controller/internal/stamp"
)

// poolRefIndex indexes claims by spec.poolRef.name.
const poolRefIndex = "spec.poolRef.name"

// DefaultGracePeriod is how long an unbound claim waits for a warm member
// before it cold-starts one.
const DefaultGracePeriod = 2 * time.Second

// reservationTTL bounds how long a worker's pick is hidden from other workers.
const reservationTTL = 30 * time.Second

// contendedRetry is how soon a claim whose candidates all conflicted, or were
// reserved by other workers, looks again.
const contendedRetry = 100 * time.Millisecond

// Options configure the claim controller.
type Options struct {
	// GracePeriod is how long an unbound claim waits for a warm member before
	// a cold start. Defaults to DefaultGracePeriod.
	GracePeriod time.Duration
	// MaxConcurrentReconciles defaults to 10.
	MaxConcurrentReconciles int
	// SkipNameValidation lets tests start the controller more than once in a
	// process.
	SkipNameValidation bool
	// WrapClient, if set, wraps the controller's client. Tests use it to
	// inject faults and interleavings.
	WrapClient func(client.Client) client.Client
}

// +kubebuilder:rbac:groups=vm-api.io,resources=virtualmachineclaims,verbs=get;list;watch;update;patch;delete
// +kubebuilder:rbac:groups=vm-api.io,resources=virtualmachineclaims/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=vm-api.io,resources=virtualmachineclaims/finalizers,verbs=update
// +kubebuilder:rbac:groups=vm-api.io,resources=virtualmachinewarmpools,verbs=get;list;watch
// +kubebuilder:rbac:groups=vm-api.io,resources=virtualmachines,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;create;update;patch;delete
// +kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconciler reconciles VirtualMachineClaims.
type Reconciler struct {
	client.Client
	// Reader is an uncached reader, for bind recovery, deletion, and Leases.
	Reader   client.Reader
	Resolver *stamp.Resolver
	Stamper  *stamp.Stamper
	Recorder record.EventRecorder
	Grace    time.Duration

	now func() time.Time

	mu sync.Mutex
	// reserved hides a worker's pick from the other workers (FR-4.4.2).
	reserved map[types.UID]time.Time
	// recovered records claims whose uncached recovery list already ran in
	// this process; boundTo records this process's own adopts and stamps.
	recovered map[types.UID]bool
	boundTo   map[types.UID]string
	// firstSeen is when an unbound claim was first reconciled, for the grace
	// period.
	firstSeen map[types.UID]time.Time
	// deadlines is each claim's idle deadline from its last Lease read.
	deadlines map[types.UID]time.Time
}

// AddToManager registers the claim controller.
func AddToManager(mgr ctrl.Manager, opts Options) error {
	if opts.MaxConcurrentReconciles <= 0 {
		opts.MaxConcurrentReconciles = 10
	}
	if opts.GracePeriod <= 0 {
		opts.GracePeriod = DefaultGracePeriod
	}
	ctx := context.Background()
	if err := mgr.GetFieldIndexer().IndexField(ctx, &vmv1alpha1.VirtualMachineClaim{}, poolRefIndex,
		func(o client.Object) []string {
			return []string{o.(*vmv1alpha1.VirtualMachineClaim).Spec.PoolRef.Name}
		}); err != nil {
		return err
	}
	c := mgr.GetClient()
	if opts.WrapClient != nil {
		c = opts.WrapClient(c)
	}
	r := &Reconciler{
		Client:    c,
		Reader:    mgr.GetAPIReader(),
		Resolver:  &stamp.Resolver{Mapper: mgr.GetRESTMapper(), CRDs: mgr.GetClient(), Reader: mgr.GetAPIReader()},
		Stamper:   &stamp.Stamper{Client: c, Reader: mgr.GetAPIReader(), Scheme: mgr.GetScheme()},
		Recorder:  mgr.GetEventRecorderFor("vm-api-claim"),
		Grace:     opts.GracePeriod,
		now:       time.Now,
		reserved:  map[types.UID]time.Time{},
		recovered: map[types.UID]bool{},
		boundTo:   map[types.UID]string{},
		firstSeen: map[types.UID]time.Time{},
		deadlines: map[types.UID]time.Time{},
	}
	copts := controller.Options{MaxConcurrentReconciles: opts.MaxConcurrentReconciles}
	if opts.SkipNameValidation {
		skip := true
		copts.SkipNameValidation = &skip
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&vmv1alpha1.VirtualMachineClaim{}).
		Owns(&vmv1alpha1.VirtualMachine{}).
		Watches(&vmv1alpha1.VirtualMachine{}, handler.EnqueueRequestsFromMapFunc(r.pendingClaimsOfMember)).
		Watches(&vmv1alpha1.VirtualMachineWarmPool{}, handler.EnqueueRequestsFromMapFunc(r.pendingClaimsOfPool)).
		Named("vm-api-claim").
		WithOptions(copts).
		Complete(r)
}

// Reconcile binds, actuates, and reports one claim.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	claim := &vmv1alpha1.VirtualMachineClaim{}
	if err := r.Get(ctx, req.NamespacedName, claim); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if claim.DeletionTimestamp != nil {
		return r.finalize(ctx, claim)
	}
	if !controllerutil.ContainsFinalizer(claim, vmv1alpha1.FinalizerClaimProtection) {
		// Added and carried on in the same reconcile: no extra hop before bind.
		patch := client.MergeFrom(claim.DeepCopy())
		controllerutil.AddFinalizer(claim, vmv1alpha1.FinalizerClaimProtection)
		if err := r.Patch(ctx, claim, patch); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
	}
	base := claim.DeepCopy()

	// Until reconcile returns, Status.ObservedGeneration is the generation
	// the previous reconcile saw, which tells a mode change from an edit.
	result, err := r.reconcile(ctx, claim)
	claim.Status.ObservedGeneration = claim.Generation
	claim.Status.Phase = phase(claim)
	if perr := r.Status().Patch(ctx, claim, client.MergeFrom(base)); perr != nil && !apierrors.IsNotFound(perr) {
		return ctrl.Result{}, errors.Join(err, perr)
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	return result, nil
}

func (r *Reconciler) reconcile(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim) (ctrl.Result, error) {
	// Lifecycle first: an expired claim ignores its mode and idle timer (FR-4.8).
	if lc := claim.Spec.Lifecycle; lc != nil && lc.ShutdownTime != nil {
		if left := lc.ShutdownTime.Sub(r.now()); left <= 0 {
			return r.expire(ctx, claim)
		}
	}

	if claim.Status.VirtualMachineName == "" {
		res, bound, err := r.bind(ctx, claim)
		if err != nil || !bound {
			return withShutdown(claim, res, r.now()), err
		}
	}

	res, err := r.actuate(ctx, claim)
	return withShutdown(claim, res, r.now()), err
}

// bind binds an unbound claim to a machine (FR-4.4). It reports whether the
// claim is now bound.
func (r *Reconciler) bind(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim) (ctrl.Result, bool, error) {
	// 1. Recover a bind whose status write was lost.
	if name, err := r.recover(ctx, claim); err != nil {
		return ctrl.Result{}, false, err
	} else if name != "" {
		reason := vmv1alpha1.ReasonWarm
		if claim.Annotations[vmv1alpha1.AnnotationColdStartName] == name {
			reason = vmv1alpha1.ReasonColdStart
		}
		return ctrl.Result{}, true, r.bound(ctx, claim, name, reason, false)
	}

	// A cold start already under way is finished before the pool gates: a
	// claim that controls a machine is bound to it even if its pool has since
	// gone or turned Disallowed, and never raced by a warm member.
	cold := claim.Annotations[vmv1alpha1.AnnotationColdStartName]
	if cold != "" {
		if ok, err := r.controls(ctx, claim, cold); err != nil {
			return ctrl.Result{}, false, err
		} else if ok {
			r.mu.Lock()
			r.boundTo[claim.UID] = cold
			r.mu.Unlock()
			return ctrl.Result{}, true, r.bound(ctx, claim, cold, vmv1alpha1.ReasonColdStart, false)
		}
	}

	// 0. A missing or deleting pool binds nothing.
	pool := &vmv1alpha1.VirtualMachineWarmPool{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: claim.Namespace, Name: claim.Spec.PoolRef.Name}, pool); err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, false, err
		}
		pool = nil
	}
	if pool == nil || pool.DeletionTimestamp != nil {
		setCondition(claim, vmv1alpha1.ClaimConditionBound, metav1.ConditionFalse, vmv1alpha1.ReasonPoolNotFound,
			fmt.Sprintf("warm pool %q is missing or being deleted", claim.Spec.PoolRef.Name))
		return ctrl.Result{}, false, nil
	}

	if cold == "" {
		// 2-3. Pick and adopt a warm member.
		name, contended, err := r.adopt(ctx, claim, pool)
		if err != nil {
			return ctrl.Result{}, false, err
		}
		if name != "" {
			return ctrl.Result{}, true, r.bound(ctx, claim, name, vmv1alpha1.ReasonWarm, true)
		}
		if contended {
			// Members are there but changed under the cache read, or another
			// worker holds them: look again shortly rather than cold-start a
			// machine with a warm one at hand.
			return ctrl.Result{RequeueAfter: contendedRetry}, false, nil
		}

		// 5. Cold path.
		if pool.Spec.ColdStart == vmv1alpha1.ColdStartDisallowed {
			setCondition(claim, vmv1alpha1.ClaimConditionBound, metav1.ConditionFalse, vmv1alpha1.ReasonPoolExhausted,
				"no member is ready for a claim and the pool does not allow cold starts")
			return ctrl.Result{}, false, nil
		}
		if wait := r.graceLeft(claim, pool); wait > 0 {
			setCondition(claim, vmv1alpha1.ClaimConditionBound, metav1.ConditionFalse, vmv1alpha1.ReasonPoolExhausted,
				"waiting for a member to become ready for a claim")
			return ctrl.Result{RequeueAfter: wait}, false, nil
		}
	}
	name, err := r.coldStart(ctx, claim, pool)
	if err != nil {
		return ctrl.Result{}, false, err
	}
	if name == "" {
		return ctrl.Result{Requeue: true}, false, nil
	}
	return ctrl.Result{}, true, r.bound(ctx, claim, name, vmv1alpha1.ReasonColdStart, true)
}

// controls reports, through the uncached reader, whether the claim controls a
// live machine named name.
func (r *Reconciler) controls(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim, name string) (bool, error) {
	vm := &vmv1alpha1.VirtualMachine{}
	err := r.Reader.Get(ctx, client.ObjectKey{Namespace: claim.Namespace, Name: name}, vm)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return metav1.IsControlledBy(vm, claim) && vm.DeletionTimestamp == nil, nil
}

// unrecord makes the next bind re-list the claim's machines uncached. It is
// called whenever a machine may exist that this process's record does not
// show: after a cold-start name is written, and on any cold-start or adopt
// failure, which may have left a machine behind. Otherwise a reconcile from a
// cache that lags the write-ahead annotation would trust "nothing to
// recover" and adopt a warm member next to the claim's cold one.
func (r *Reconciler) unrecord(uid types.UID) {
	r.mu.Lock()
	delete(r.recovered, uid)
	r.mu.Unlock()
}

// recover finds a machine this claim already controls (FR-4.4.1): once per
// claim through the uncached reader, then from this process's own record.
func (r *Reconciler) recover(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim) (string, error) {
	r.mu.Lock()
	name, seen := r.boundTo[claim.UID], r.recovered[claim.UID]
	r.mu.Unlock()
	if name != "" || seen {
		return name, nil
	}
	list := &vmv1alpha1.VirtualMachineList{}
	if err := r.Reader.List(ctx, list, client.InNamespace(claim.Namespace),
		client.MatchingLabels{vmv1alpha1.LabelClaim: claim.Name}); err != nil {
		return "", err
	}
	for i := range list.Items {
		vm := &list.Items[i]
		if metav1.IsControlledBy(vm, claim) && vm.DeletionTimestamp == nil {
			name = vm.Name
			break
		}
	}
	r.mu.Lock()
	r.recovered[claim.UID] = true
	if name != "" {
		r.boundTo[claim.UID] = name
	}
	r.mu.Unlock()
	return name, nil
}

// adopt takes a Ready-for-claim member of pool with one optimistic-lock patch
// (FR-4.4.2, FR-4.4.3). It returns "" when nothing was adopted; contended then
// tells "candidates existed, but all conflicted or were reserved" from "no
// candidate", since only the latter may lead to a cold start.
func (r *Reconciler) adopt(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim,
	pool *vmv1alpha1.VirtualMachineWarmPool) (name string, contended bool, err error) {
	list := &vmv1alpha1.VirtualMachineList{}
	if err := r.List(ctx, list, client.InNamespace(pool.Namespace),
		client.MatchingLabels{vmv1alpha1.LabelWarmPool: pool.Name}); err != nil {
		return "", false, err
	}
	hash := stamp.Hash(&pool.Spec.Template)
	var candidates []*vmv1alpha1.VirtualMachine
	for i := range list.Items {
		if vm := &list.Items[i]; warmpool.ReadyForClaim(pool, vm, hash) {
			candidates = append(candidates, vm)
		}
	}

	for len(candidates) > 0 {
		vm, rest := r.pick(pool, candidates, hash)
		candidates = rest
		if vm == nil {
			return "", true, nil // every candidate left is reserved by another worker
		}
		err := r.adoptOne(ctx, claim, vm)
		r.release(vm.UID)
		switch {
		case err == nil:
			r.mu.Lock()
			r.boundTo[claim.UID] = vm.Name
			r.mu.Unlock()
			return vm.Name, false, nil
		case apierrors.IsConflict(err), apierrors.IsNotFound(err):
			contended = true
			continue // changed or taken since the cache read: try the next one
		default:
			// The adopt may have been applied. Never move on to another member,
			// which could bind two; recover through the uncached list instead.
			r.unrecord(claim.UID)
			return "", false, err
		}
	}
	return "", contended, nil
}

// pick reserves a random unreserved candidate of the best rank, and returns
// it with the remaining candidates.
func (r *Reconciler) pick(pool *vmv1alpha1.VirtualMachineWarmPool, candidates []*vmv1alpha1.VirtualMachine,
	hash string) (*vmv1alpha1.VirtualMachine, []*vmv1alpha1.VirtualMachine) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	best := -1
	var top []int
	for i, vm := range candidates {
		if t, ok := r.reserved[vm.UID]; ok && now.Before(t) {
			continue
		}
		rk := rank(vm, hash, warmpool.Aged(pool, vm, now))
		switch {
		case best < 0 || rk < best:
			best, top = rk, []int{i}
		case rk == best:
			top = append(top, i)
		}
	}
	if len(top) == 0 {
		return nil, nil
	}
	i := top[rand.IntN(len(top))] //nolint:gosec // spreading picks, not security
	vm := candidates[i]
	r.reserved[vm.UID] = now.Add(reservationTTL)
	rest := append(append([]*vmv1alpha1.VirtualMachine{}, candidates[:i]...), candidates[i+1:]...)
	return vm, rest
}

func (r *Reconciler) release(uid types.UID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.reserved, uid)
	now := r.now()
	for k, t := range r.reserved {
		if now.After(t) {
			delete(r.reserved, k)
		}
	}
}

// rank orders candidates: current template before stale (an aged member,
// past the pool's maxMemberAge, counts as stale), then powered on before
// suspended. Lower is better.
func rank(vm *vmv1alpha1.VirtualMachine, hash string, aged bool) int {
	rk := 0
	// A current template outranks speed: under OnReplenish a template change
	// is usually an image or security update, and a stale running member
	// must not win over a current suspended one just to save a resume.
	if aged || vm.Labels[vmv1alpha1.LabelWarmPoolTemplateHash] != hash {
		rk += 2
	}
	if vm.Status.PowerState != vmv1alpha1.PowerStateOn {
		rk++
	}
	return rk
}

// adoptOne is the conditional adopt: one merge patch carrying the
// resourceVersion read, that moves the machine from the pool to the claim and
// sets its power state.
func (r *Reconciler) adoptOne(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim, vm *vmv1alpha1.VirtualMachine) error {
	supports, err := r.Resolver.SupportsSuspend(ctx, infraGK(vm))
	if err != nil {
		return err
	}
	vm = vm.DeepCopy()
	patch := client.MergeFromWithOptions(vm.DeepCopy(), client.MergeFromWithOptimisticLock{})
	delete(vm.Labels, vmv1alpha1.LabelWarmPool)
	delete(vm.Labels, vmv1alpha1.LabelWarmPoolTemplateHash)
	vm.Labels[vmv1alpha1.LabelClaim] = claim.Name
	refs := []metav1.OwnerReference{*metav1.NewControllerRef(claim, vmv1alpha1.GroupVersion.WithKind("VirtualMachineClaim"))}
	for _, ref := range vm.OwnerReferences {
		if ref.Controller == nil || !*ref.Controller {
			refs = append(refs, ref)
		}
	}
	vm.OwnerReferences = refs
	applyPower(claim, vm, supports)
	return r.Patch(ctx, vm, patch)
}

// graceLeft is how much longer an unbound claim waits for a warm member. A
// pool with no members at all, and none on the way, has nothing to wait for.
func (r *Reconciler) graceLeft(claim *vmv1alpha1.VirtualMachineClaim, pool *vmv1alpha1.VirtualMachineWarmPool) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	first, ok := r.firstSeen[claim.UID]
	if !ok {
		first = r.now()
		r.firstSeen[claim.UID] = first
	}
	if pool.Status.Replicas == 0 && (pool.Spec.Replicas == nil || *pool.Spec.Replicas == 0) {
		return 0
	}
	return r.Grace - r.now().Sub(first)
}

// coldStart stamps a machine for the claim under a write-ahead name
// (FR-4.4.5). It returns "" when the name had to be rotated. Any error leaves
// the next bind to re-list uncached, since the machine may exist.
func (r *Reconciler) coldStart(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim,
	pool *vmv1alpha1.VirtualMachineWarmPool) (_ string, err error) {
	defer func() {
		if err != nil {
			r.unrecord(claim.UID)
		}
	}()
	res, err := r.Resolver.Resolve(ctx, pool.Namespace, pool.Spec.Template.Spec.InfrastructureRef)
	var re *stamp.ResolveError
	if errors.As(err, &re) {
		setCondition(claim, vmv1alpha1.ClaimConditionBound, metav1.ConditionFalse, vmv1alpha1.ReasonPoolExhausted,
			"cannot cold-start: "+re.Error())
		return "", nil
	}
	if err != nil {
		return "", err
	}

	name := claim.Annotations[vmv1alpha1.AnnotationColdStartName]
	if name == "" {
		if name, err = r.writeAheadName(ctx, claim, pool); err != nil {
			return "", err
		}
	}
	_, err = r.Stamper.Stamp(ctx, claim, &pool.Spec.Template, res, stamp.Options{
		Name:       name,
		Labels:     map[string]string{vmv1alpha1.LabelClaim: claim.Name},
		PowerState: vmv1alpha1.PowerStateOn, // a stamped Suspended machine never boots on some providers (R4.9)
	})
	if errors.Is(err, stamp.ErrNameTaken) {
		// Someone else holds the name: rotate it, then stamp next time.
		_, err = r.writeAheadName(ctx, claim, pool)
		return "", err
	}
	if err != nil {
		r.event(claim, corev1.EventTypeWarning, "FailedColdStart", "cold-starting %s: %v", name, err)
		return "", err
	}
	r.mu.Lock()
	r.boundTo[claim.UID] = name
	r.mu.Unlock()
	r.event(claim, corev1.EventTypeNormal, "ColdStarted", "no warm member was ready; created %s", name)
	return name, nil
}

// writeAheadName records a new cold-start name on the claim before anything
// is created under it, so a retry finds its own machine.
func (r *Reconciler) writeAheadName(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim,
	pool *vmv1alpha1.VirtualMachineWarmPool) (string, error) {
	name := stamp.Name(pool.Name)
	patch := client.MergeFromWithOptions(claim.DeepCopy(), client.MergeFromWithOptimisticLock{})
	if claim.Annotations == nil {
		claim.Annotations = map[string]string{}
	}
	claim.Annotations[vmv1alpha1.AnnotationColdStartName] = name
	if err := r.Patch(ctx, claim, patch); err != nil {
		return "", err
	}
	// From here a machine may exist under name before this process records it.
	r.unrecord(claim.UID)
	return name, nil
}

// bound records the bind in status and creates the claim's Lease (FR-4.4.4).
// first is a bind made in this pass, which starts the idle timer at the bind
// time (FR-5.1); a recovered bind keeps the renewTime of its own Lease.
func (r *Reconciler) bound(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim, name, reason string, first bool) error {
	claim.Status.VirtualMachineName = name
	setCondition(claim, vmv1alpha1.ClaimConditionBound, metav1.ConditionTrue, reason, "bound to "+name)
	r.mu.Lock()
	delete(r.firstSeen, claim.UID)
	r.mu.Unlock()
	var err error
	if first {
		err = r.renewLease(ctx, claim)
	} else {
		_, err = r.ensureLease(ctx, claim, false)
	}
	if err != nil {
		return err
	}
	if reason == vmv1alpha1.ReasonWarm {
		r.event(claim, corev1.EventTypeNormal, "Bound", "bound to warm member %s", name)
	}
	return nil
}

// expire ends a claim whose shutdown time passed (FR-4.8).
func (r *Reconciler) expire(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim) (ctrl.Result, error) {
	if claim.Spec.Lifecycle.ShutdownPolicy != vmv1alpha1.ShutdownPolicyRetain {
		if err := r.Delete(ctx, claim); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}
	gone, err := r.deleteMachines(ctx, claim)
	if err != nil {
		return ctrl.Result{}, err
	}
	setCondition(claim, vmv1alpha1.ClaimConditionReady, metav1.ConditionFalse, vmv1alpha1.ReasonExpired,
		"the claim's shutdown time passed and its machine was deleted")
	claim.Status.Addresses = nil
	if !gone {
		return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
	}
	return ctrl.Result{}, nil
}

// finalize deletes the claim's machines (see deleteMachines), and releases
// the claim only once they are gone (FR-4.10).
func (r *Reconciler) finalize(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(claim, vmv1alpha1.FinalizerClaimProtection) {
		return ctrl.Result{}, nil
	}
	// Report Releasing first, so a consumer that issued credentials for this
	// claim sees the release before the machine is gone, whoever deleted it.
	if claim.Status.Phase != vmv1alpha1.ClaimPhaseReleasing {
		base := claim.DeepCopy()
		setCondition(claim, vmv1alpha1.ClaimConditionReady, metav1.ConditionFalse, vmv1alpha1.ReasonReleasing,
			"the claim is being deleted; its machine is being torn down")
		claim.Status.Phase = vmv1alpha1.ClaimPhaseReleasing
		claim.Status.Addresses = nil
		if err := r.Status().Patch(ctx, claim, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
	}
	gone, err := r.deleteMachines(ctx, claim)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !gone {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	patch := client.MergeFrom(claim.DeepCopy())
	controllerutil.RemoveFinalizer(claim, vmv1alpha1.FinalizerClaimProtection)
	if err := r.Patch(ctx, claim, patch); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	r.forget(claim.UID)
	return ctrl.Result{}, nil
}

// deleteMachines deletes the machines this claim controls, and reports
// whether none remain. They are found through the uncached reader by label,
// so a machine adopted mid-bind is caught too, and also by the names the
// claim records (status.virtualMachineName, the cold-start name), so a
// machine whose label was removed cannot outlive the claim.
func (r *Reconciler) deleteMachines(ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim) (bool, error) {
	list := &vmv1alpha1.VirtualMachineList{}
	if err := r.Reader.List(ctx, list, client.InNamespace(claim.Namespace),
		client.MatchingLabels{vmv1alpha1.LabelClaim: claim.Name}); err != nil {
		return false, err
	}
	seen := map[string]bool{}
	for i := range list.Items {
		seen[list.Items[i].Name] = true
	}
	for _, name := range []string{claim.Status.VirtualMachineName, claim.Annotations[vmv1alpha1.AnnotationColdStartName]} {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		vm := vmv1alpha1.VirtualMachine{}
		err := r.Reader.Get(ctx, client.ObjectKey{Namespace: claim.Namespace, Name: name}, &vm)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		list.Items = append(list.Items, vm)
	}
	gone := true
	for i := range list.Items {
		vm := &list.Items[i]
		if !metav1.IsControlledBy(vm, claim) {
			continue
		}
		gone = false
		if vm.DeletionTimestamp == nil {
			if err := r.Delete(ctx, vm, client.Preconditions{UID: &vm.UID}); err != nil && !apierrors.IsNotFound(err) {
				return false, err
			}
		}
	}
	return gone, nil
}

func (r *Reconciler) forget(uid types.UID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.recovered, uid)
	delete(r.boundTo, uid)
	delete(r.firstSeen, uid)
	delete(r.deadlines, uid)
}

// pendingClaimsOfMember wakes the unbound claims of a pool when one of its
// members changes, for example when it becomes ready for a claim.
func (r *Reconciler) pendingClaimsOfMember(ctx context.Context, o client.Object) []reconcile.Request {
	pool := o.GetLabels()[vmv1alpha1.LabelWarmPool]
	if pool == "" {
		return nil
	}
	return r.pendingClaims(ctx, o.GetNamespace(), pool)
}

func (r *Reconciler) pendingClaimsOfPool(ctx context.Context, o client.Object) []reconcile.Request {
	return r.pendingClaims(ctx, o.GetNamespace(), o.GetName())
}

func (r *Reconciler) pendingClaims(ctx context.Context, namespace, pool string) []reconcile.Request {
	list := &vmv1alpha1.VirtualMachineClaimList{}
	if err := r.List(ctx, list, client.InNamespace(namespace), client.MatchingFields{poolRefIndex: pool}); err != nil {
		return nil
	}
	var out []reconcile.Request
	for _, c := range list.Items {
		if c.Status.VirtualMachineName == "" {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: c.Namespace, Name: c.Name}})
		}
	}
	return out
}

func (r *Reconciler) event(claim *vmv1alpha1.VirtualMachineClaim, kind, reason, format string, args ...any) {
	if r.Recorder != nil {
		r.Recorder.Eventf(claim, kind, reason, format, args...)
	}
}

func setCondition(claim *vmv1alpha1.VirtualMachineClaim, t string, s metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&claim.Status.Conditions, metav1.Condition{
		Type: t, Status: s, Reason: reason, Message: msg, ObservedGeneration: claim.Generation,
	})
}

// withShutdown makes sure the claim is reconciled again at its shutdown time.
func withShutdown(claim *vmv1alpha1.VirtualMachineClaim, res ctrl.Result, now time.Time) ctrl.Result {
	lc := claim.Spec.Lifecycle
	if lc == nil || lc.ShutdownTime == nil {
		return res
	}
	left := lc.ShutdownTime.Sub(now)
	if left > 0 && (res.RequeueAfter == 0 || left < res.RequeueAfter) {
		res.RequeueAfter = left
	}
	return res
}
