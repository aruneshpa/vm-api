// © Broadcom. All Rights Reserved.
// The term “Broadcom” refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package virtualmachine reconciles a vm-api.io VirtualMachine by adopting
// the provider object its spec.infrastructureRef names, mirroring that
// object's status onto fixed contract paths, and deleting it when the
// generic object is deleted.
package virtualmachine

import (
	"context"
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/source"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
	"github.com/vm-api/vm-api/controller/internal/contract"
)

const (
	// finalizerName is set on every generic VirtualMachine this controller
	// adopts a provider object for, so the provider object can be deleted
	// before the generic object is allowed to go away.
	finalizerName = "vm-api.io/virtualmachine"

	// annotationKey is the annotation a provider object carries to declare
	// which generic VirtualMachine adopted it. Providers must use the same
	// annotation key to establish the relationship.
	annotationKey = "vm-api.io/virtual-machine"

	// pollRequeueDelay is the delay used to requeue while waiting on state
	// this controller cannot watch directly: a provider object that does
	// not exist yet or does not yet link back, and a provider object that
	// has not yet reported an address.
	pollRequeueDelay = 10 * time.Second

	readyConditionType               = "Ready"
	infrastructureReadyConditionType = "InfrastructureReady"
	upToDateConditionType            = "UpToDate"
)

// +kubebuilder:rbac:groups=vm-api.io,resources=virtualmachines,verbs=get;list;watch;update;patch;delete
// +kubebuilder:rbac:groups=vm-api.io,resources=virtualmachines/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// Provider-resource RBAC must be supplied by the deployment for its chosen
// infrastructure API groups and resources: get, list, watch, patch and
// delete. The list and watch verbs back the per-kind watch the core adds
// once it has adopted an object of that kind.

// AddToManager adds this package's controller to the provided manager.
func AddToManager(mgr manager.Manager) error {
	r := &Reconciler{
		Client:   mgr.GetClient(),
		Mapper:   mgr.GetRESTMapper(),
		Recorder: mgr.GetEventRecorderFor("vm-api-virtualmachine"),
		cache:    mgr.GetCache(),
	}

	c, err := ctrl.NewControllerManagedBy(mgr).
		For(&vmv1alpha1.VirtualMachine{}).
		Named("vm-api-virtualmachine").
		Build(r)
	if err != nil {
		return err
	}
	r.controller = c
	return nil
}

// Reconciler reconciles a vm-api.io VirtualMachine.
type Reconciler struct {
	client.Client
	Mapper   meta.RESTMapper
	Recorder record.EventRecorder

	cache      cache.Cache
	controller controller.Controller

	// watchedMu guards watched, the provider kinds a watch has been
	// registered for. A kind is recorded only once its watch has started,
	// so a failed registration is retried by the next reconcile.
	watchedMu sync.Mutex
	watched   map[schema.GroupVersionKind]struct{}
}

// ensureProviderWatch starts a metadata-only watch on the given provider
// kind the first time an object of that kind is adopted. Events on any
// object of the kind map to its controlling generic VirtualMachine through
// the owner reference the core itself sets.
//
// This is how provider status changes reach the generic object after
// readiness without the core importing any provider type: the kind is only
// known at runtime, from spec.infrastructureRef, so it cannot be watched
// statically. Metadata-only is enough, because every object change bumps
// resourceVersion and the reconcile re-reads the full object anyway.
func (r *Reconciler) ensureProviderWatch(gvk schema.GroupVersionKind) error {
	if r.controller == nil || r.cache == nil {
		return nil
	}

	r.watchedMu.Lock()
	defer r.watchedMu.Unlock()

	if _, ok := r.watched[gvk]; ok {
		return nil
	}

	obj := &metav1.PartialObjectMetadata{}
	obj.SetGroupVersionKind(gvk)

	if err := r.controller.Watch(source.Kind[client.Object](
		r.cache,
		obj,
		handler.EnqueueRequestForOwner(r.Scheme(), r.RESTMapper(),
			&vmv1alpha1.VirtualMachine{}, handler.OnlyControllerOwner()),
	)); err != nil {
		return fmt.Errorf("failed to watch provider kind %s: %w", gvk, err)
	}

	if r.watched == nil {
		r.watched = map[schema.GroupVersionKind]struct{}{}
	}
	r.watched[gvk] = struct{}{}
	return nil
}

// isControlledBy reports whether the provider object carries a controller
// owner reference naming this exact generic object, by UID.
func isControlledBy(vm *vmv1alpha1.VirtualMachine, provider *unstructured.Unstructured) bool {
	for _, ref := range provider.GetOwnerReferences() {
		if ref.Controller != nil && *ref.Controller && ref.UID == vm.UID {
			return true
		}
	}
	return false
}

// mayDeleteProvider reports whether deleting the generic object may delete
// the provider object: it is controlled by this generic object, or it is
// mutually linked and has no controller yet.
func mayDeleteProvider(vm *vmv1alpha1.VirtualMachine, provider *unstructured.Unstructured) bool {
	if isControlledBy(vm, provider) {
		return true
	}
	return isMutuallyLinked(vm, provider) && !hasController(provider)
}

// hasController reports whether the provider object has any controller
// owner reference at all.
func hasController(provider *unstructured.Unstructured) bool {
	for _, ref := range provider.GetOwnerReferences() {
		if ref.Controller != nil && *ref.Controller {
			return true
		}
	}
	return false
}

// Reconcile adopts the provider object named by spec.infrastructureRef once
// linkage is mutual, mirrors its status onto the fixed contract paths, and
// deletes it when the generic object is deleted.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	vm := &vmv1alpha1.VirtualMachine{}
	if err := r.Get(ctx, req.NamespacedName, vm); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !vm.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, vm)
	}

	return r.reconcileNormal(ctx, vm)
}

// providerGVK resolves the provider object's GroupVersionKind from
// spec.infrastructureRef, using the RESTMapper's preferred version for the
// named group/kind. The generic object's InfrastructureRef carries no
// version, since the core does not know a provider's served versions ahead
// of time.
func (r *Reconciler) providerGVK(ref vmv1alpha1.ObjectReference) (schema.GroupVersionKind, error) {
	mapping, err := r.Mapper.RESTMapping(schema.GroupKind{Group: ref.APIGroup, Kind: ref.Kind})
	if err != nil {
		return schema.GroupVersionKind{}, fmt.Errorf(
			"failed to resolve preferred version for %s/%s: %w", ref.APIGroup, ref.Kind, err)
	}
	return mapping.GroupVersionKind, nil
}

// getProvider Gets the provider object named by spec.infrastructureRef as
// unstructured, importing no provider types. It never creates the object.
func (r *Reconciler) getProvider(
	ctx context.Context,
	vm *vmv1alpha1.VirtualMachine) (*unstructured.Unstructured, error) {
	gvk, err := r.providerGVK(vm.Spec.InfrastructureRef)
	if err != nil {
		return nil, err
	}

	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvk)

	if err := r.Get(ctx, types.NamespacedName{
		Namespace: vm.Namespace,
		Name:      vm.Spec.InfrastructureRef.Name,
	}, obj); err != nil {
		return nil, err
	}

	return obj, nil
}

// isMutuallyLinked reports whether the provider object's annotation names
// this generic object back. The generic object's own spec.infrastructureRef
// naming the provider object is a given, since that is how the provider
// object was found.
func isMutuallyLinked(vm *vmv1alpha1.VirtualMachine, provider *unstructured.Unstructured) bool {
	return provider.GetAnnotations()[annotationKey] == vm.Name
}

// conflictingOwner returns a non-nil error when the provider object already
// carries a controller owner reference naming a generic VirtualMachine
// other than the given one.
func conflictingOwner(vm *vmv1alpha1.VirtualMachine, provider *unstructured.Unstructured) error {
	for _, ref := range provider.GetOwnerReferences() {
		if ref.Controller == nil || !*ref.Controller {
			continue
		}
		if ref.APIVersion != vmv1alpha1.GroupVersion.String() || ref.Kind != "VirtualMachine" {
			continue
		}
		// Compared by UID, not name: a generic VirtualMachine deleted and
		// recreated under the same name is a different object, and must not
		// inherit its predecessor's infrastructure.
		if ref.UID != vm.UID {
			return fmt.Errorf(
				"provider object %s/%s is already controlled by generic VirtualMachine %q",
				provider.GetNamespace(), provider.GetName(), ref.Name)
		}
	}
	return nil
}

func (r *Reconciler) reconcileNormal(
	ctx context.Context,
	vm *vmv1alpha1.VirtualMachine) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(vm, finalizerName) {
		base := vm.DeepCopy()
		controllerutil.AddFinalizer(vm, finalizerName)
		if err := r.Patch(ctx, vm, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to add finalizer: %w", err)
		}
		return ctrl.Result{}, nil
	}

	provider, err := r.getProvider(ctx, vm)
	if err != nil {
		if apierrors.IsNotFound(err) {
			// The provider object may not exist yet: nothing besides this
			// generic object's own changes wakes this reconciler, since a
			// provider's concrete GVK is not known ahead of time and so
			// cannot be statically watched. Requeue until it shows up.
			return ctrl.Result{RequeueAfter: pollRequeueDelay},
				r.setNotAdopted(ctx, vm, "provider object not found")
		}
		return ctrl.Result{}, fmt.Errorf("failed to get provider object: %w", err)
	}

	if !isMutuallyLinked(vm, provider) {
		return ctrl.Result{RequeueAfter: pollRequeueDelay}, r.setNotAdopted(ctx, vm,
			"provider object does not name this generic VirtualMachine back")
	}

	if err := conflictingOwner(vm, provider); err != nil {
		return ctrl.Result{RequeueAfter: pollRequeueDelay}, r.setNotAdopted(ctx, vm, err.Error())
	}

	if err := r.ensureOwnerReference(ctx, vm, provider); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to set owner reference: %w", err)
	}

	if err := r.ensureProviderWatch(provider.GroupVersionKind()); err != nil {
		return ctrl.Result{}, err
	}

	return r.reconcileStatus(ctx, vm, provider)
}

// ensureOwnerReference sets a controller owner reference on the provider
// object naming the generic object, patched with an optimistic lock and
// skipped when the owner reference list is already correct. Owner
// references are a shared list — a plain merge patch would replace it
// wholesale with no conflict detection against a concurrent writer.
func (r *Reconciler) ensureOwnerReference(
	ctx context.Context,
	vm *vmv1alpha1.VirtualMachine,
	provider *unstructured.Unstructured) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		base := provider.DeepCopy()

		isController := true
		blockOwnerDeletion := true
		ownerRef := metav1.OwnerReference{
			APIVersion:         vmv1alpha1.GroupVersion.String(),
			Kind:               "VirtualMachine",
			Name:               vm.Name,
			UID:                vm.UID,
			Controller:         &isController,
			BlockOwnerDeletion: &blockOwnerDeletion,
		}

		refs := provider.GetOwnerReferences()
		found := false
		for i := range refs {
			if refs[i].UID == ownerRef.UID {
				refs[i] = ownerRef
				found = true
				break
			}
		}
		if !found {
			refs = append(refs, ownerRef)
		}
		provider.SetOwnerReferences(refs)

		if apiequality.Semantic.DeepEqual(base.GetOwnerReferences(), provider.GetOwnerReferences()) {
			return nil
		}

		return r.Patch(ctx, provider, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
	})
}

// setNotAdopted reports that this generic object has no adopted
// infrastructure and waits; it never recreates or writes the provider
// object.
func (r *Reconciler) setNotAdopted(
	ctx context.Context,
	vm *vmv1alpha1.VirtualMachine,
	message string) error {
	base := vm.DeepCopy()

	vm.Status.Ready = false
	setCondition(&vm.Status.Conditions, vm.Generation, readyConditionType,
		metav1.ConditionFalse, "NotAdopted", message)
	setCondition(&vm.Status.Conditions, vm.Generation, infrastructureReadyConditionType,
		metav1.ConditionFalse, "NotAdopted", message)

	if apiequality.Semantic.DeepEqual(base.Status, vm.Status) {
		return nil
	}

	return r.Status().Patch(ctx, vm, client.MergeFrom(base))
}

func (r *Reconciler) reconcileStatus(
	ctx context.Context,
	vm *vmv1alpha1.VirtualMachine,
	provider *unstructured.Unstructured) (ctrl.Result, error) {
	base := vm.DeepCopy()

	status, err := contract.ReadStatus(provider)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to read provider status: %w", err)
	}

	vm.Status.PowerState = vmv1alpha1.PowerState(status.PowerState)
	vm.Status.ProviderID = status.ProviderID
	vm.Status.ProviderMetadata = status.ProviderMetadata
	vm.Status.ObservedGeneration = vm.Generation

	vm.Status.Addresses = nil
	for _, a := range status.Addresses {
		vm.Status.Addresses = append(vm.Status.Addresses, vmv1alpha1.VirtualMachineAddress{
			Interface: a.Interface,
			Type:      vmv1alpha1.VirtualMachineAddressType(a.Type),
			Address:   a.Address,
		})
	}

	ready := status.Ready != nil && *status.Ready == corev1.ConditionTrue
	vm.Status.Ready = ready

	if status.Ready != nil {
		conditionStatus := metav1.ConditionFalse
		if ready {
			conditionStatus = metav1.ConditionTrue
		}
		setCondition(&vm.Status.Conditions, vm.Generation, readyConditionType,
			conditionStatus, orDefault(status.ReadyReason, "Reported"), status.ReadyMessage)
		setCondition(&vm.Status.Conditions, vm.Generation, infrastructureReadyConditionType,
			conditionStatus, orDefault(status.ReadyReason, "Reported"), status.ReadyMessage)
	} else {
		setCondition(&vm.Status.Conditions, vm.Generation, readyConditionType,
			metav1.ConditionUnknown, "Waiting", "provider object has not reported readiness")
		setCondition(&vm.Status.Conditions, vm.Generation, infrastructureReadyConditionType,
			metav1.ConditionUnknown, "Waiting", "provider object has not reported readiness")
	}

	if status.UpToDate != nil {
		conditionStatus := metav1.ConditionFalse
		if *status.UpToDate == corev1.ConditionTrue {
			conditionStatus = metav1.ConditionTrue
		}
		setCondition(&vm.Status.Conditions, vm.Generation, upToDateConditionType,
			conditionStatus, orDefault(status.UpToDateReason, "Reported"), status.UpToDateMessage)
	}

	if !apiequality.Semantic.DeepEqual(base.Status, vm.Status) {
		if err := r.Status().Patch(ctx, vm, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to patch status: %w", err)
		}
	}

	if !ready && len(vm.Status.Addresses) == 0 {
		return ctrl.Result{RequeueAfter: pollRequeueDelay}, nil
	}

	return ctrl.Result{}, nil
}

func (r *Reconciler) reconcileDelete(
	ctx context.Context,
	vm *vmv1alpha1.VirtualMachine) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(vm, finalizerName) {
		return ctrl.Result{}, nil
	}

	provider, err := r.getProvider(ctx, vm)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("failed to get provider object: %w", err)
		}
		// The provider object is gone; the generic object can go too.
		base := vm.DeepCopy()
		controllerutil.RemoveFinalizer(vm, finalizerName)
		if err := r.Patch(ctx, vm, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to remove finalizer: %w", err)
		}
		return ctrl.Result{}, nil
	}

	// Delete only an object this generic VirtualMachine controls, or one
	// that is mutually linked and not yet controlled by anything. The second
	// case covers the window between adding the finalizer and setting the
	// owner reference, which happen in separate reconciles, and in which a
	// provider may already have provisioned infrastructure that must not
	// leak. Anything else -- a mistyped reference, or an object owned by
	// another generic VirtualMachine -- is left alone: a reference alone is
	// not ownership.
	if !mayDeleteProvider(vm, provider) {
		if r.Recorder != nil {
			r.Recorder.Eventf(vm, corev1.EventTypeWarning, "ProviderNotOwned",
				"not deleting %s %s/%s: it is not controlled by this VirtualMachine",
				provider.GetKind(), provider.GetNamespace(), provider.GetName())
		}
		base := vm.DeepCopy()
		controllerutil.RemoveFinalizer(vm, finalizerName)
		if err := r.Patch(ctx, vm, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to remove finalizer: %w", err)
		}
		return ctrl.Result{}, nil
	}

	if err := r.Delete(ctx, provider); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, fmt.Errorf("failed to delete provider object: %w", err)
	}

	// Requeue and wait for the provider object to actually be gone before
	// dropping the finalizer, so the generic object does not disappear
	// ahead of the backend VM.
	return ctrl.Result{RequeueAfter: time.Second}, nil
}

func setCondition(
	conditions *[]metav1.Condition,
	generation int64,
	condType string,
	status metav1.ConditionStatus,
	reason, message string) {
	newCond := metav1.Condition{
		Type:               condType,
		Status:             status,
		ObservedGeneration: generation,
		Reason:             reason,
		Message:            message,
	}

	for i := range *conditions {
		if (*conditions)[i].Type == condType {
			existing := (*conditions)[i]
			newCond.LastTransitionTime = existing.LastTransitionTime
			if existing.Status != status {
				newCond.LastTransitionTime = metav1.Now()
			}
			(*conditions)[i] = newCond
			return
		}
	}

	newCond.LastTransitionTime = metav1.Now()
	*conditions = append(*conditions, newCond)
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
