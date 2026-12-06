// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package stamp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

// ErrNameTaken is returned by Stamp for a fixed name that a machine not owned
// by the caller already holds. The caller picks a new name.
var ErrNameTaken = errors.New("the name is taken by a machine this owner does not control")

const nameAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// Name returns prefix-<5 random lowercase alphanumerics>, the member naming
// scheme of spec 003 FR-15. A prefix of at most 57 characters keeps the result
// within 63.
func Name(prefix string) string {
	b := make([]byte, 5)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(nameAlphabet))))
		if err != nil {
			panic(err) // crypto/rand does not fail on supported platforms
		}
		b[i] = nameAlphabet[n.Int64()]
	}
	return prefix + "-" + string(b)
}

// Hash returns a stable, label-safe hash of a template: 10 lowercase base32
// characters of the SHA-256 of its canonical JSON. encoding/json sorts map
// keys, so the result does not depend on map iteration order.
func Hash(t *vmv1alpha1.VirtualMachineTemplateSpec) string {
	b, err := json.Marshal(t)
	if err != nil {
		panic(err) // the type always marshals
	}
	sum := sha256.Sum256(b)
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:]))[:10]
}

// Options parameterize one Stamp call.
type Options struct {
	// Prefix is the name prefix of a randomly named machine.
	Prefix string
	// Name is a fixed name. When set, Prefix is ignored, an existing machine of
	// that name controlled by the owner counts as success, and a name held by
	// anything else yields ErrNameTaken.
	Name string
	// Labels are added to the VirtualMachine's labels.
	Labels map[string]string
	// ProviderLabels are added to the provider object's labels.
	ProviderLabels map[string]string
	// PowerState is the stamped VirtualMachine's spec.powerState.
	PowerState vmv1alpha1.PowerState
}

// Stamper creates machines.
type Stamper struct {
	// Client writes, and reads through the cache.
	Client client.Client
	// Reader reads without a cache, for existence checks that must not see a
	// stale cache.
	Reader client.Reader
	Scheme *runtime.Scheme
}

// Stamp creates one VirtualMachine controlled by owner, then its provider
// object, following spec 003 FR-15 to FR-18: names generated here so the
// backlink is known up front; the VirtualMachine first; the provider object
// with a non-controller owner reference to the VirtualMachine, which the core
// upgrades on adoption. It returns the machine's name, also with an error
// when the VirtualMachine was created but a later step failed, so the caller
// can count the partial machine; EnsureProviderObject finishes it.
func (s *Stamper) Stamp(ctx context.Context, owner client.Object, tmpl *vmv1alpha1.VirtualMachineTemplateSpec,
	res *Resolved, opts Options) (string, error) {
	const attempts = 5
	for i := 0; ; i++ {
		name := opts.Name
		if name == "" {
			name = Name(opts.Prefix)
		}
		created, err := s.stampNamed(ctx, owner, tmpl, res, opts, name)
		if err == nil {
			return name, nil
		}
		if created {
			return name, err
		}
		if opts.Name != "" || !errors.Is(err, ErrNameTaken) || i == attempts-1 {
			return "", err
		}
	}
}

// stampNamed stamps under name. created reports whether a VirtualMachine
// controlled by owner exists under that name afterwards.
func (s *Stamper) stampNamed(ctx context.Context, owner client.Object, tmpl *vmv1alpha1.VirtualMachineTemplateSpec,
	res *Resolved, opts Options, name string) (created bool, err error) {
	vm := &vmv1alpha1.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   owner.GetNamespace(),
			Labels:      merge(tmpl.Metadata.Labels, opts.Labels),
			Annotations: merge(tmpl.Metadata.Annotations, map[string]string{vmv1alpha1.AnnotationStampedFrom: stampedFrom(res)}),
		},
		Spec: *tmpl.Spec.DeepCopy(),
	}
	vm.Spec.InfrastructureRef = vmv1alpha1.ObjectReference{
		APIGroup: res.StampedGVK.Group, Kind: res.StampedGVK.Kind, Name: name,
	}
	vm.Spec.PowerState = opts.PowerState
	if err := controllerutil.SetControllerReference(owner, vm, s.Scheme); err != nil {
		return false, err
	}

	if err := s.Client.Create(ctx, vm); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return false, err
		}
		if opts.Name == "" {
			return false, ErrNameTaken
		}
		// A fixed name: a machine this owner already controls is a retry of an
		// earlier, partial stamp.
		existing := &vmv1alpha1.VirtualMachine{}
		if err := s.Reader.Get(ctx, client.ObjectKeyFromObject(vm), existing); err != nil {
			return false, err
		}
		if !metav1.IsControlledBy(existing, owner) {
			return false, ErrNameTaken
		}
		vm = existing
	}

	if err := s.createProviderObject(ctx, vm, res, opts); err != nil {
		if errors.Is(err, ErrNameTaken) {
			return false, err // the machine was deleted to free the name
		}
		return true, err
	}

	// Nudge the core: it watches VirtualMachines with no predicate, so this
	// write triggers adoption now rather than after its pre-adoption poll.
	patch := client.MergeFrom(vm.DeepCopy())
	if vm.Annotations == nil {
		vm.Annotations = map[string]string{}
	}
	vm.Annotations[vmv1alpha1.AnnotationInfrastructureCreated] = time.Now().UTC().Format(time.RFC3339Nano)
	return true, client.IgnoreNotFound(s.Client.Patch(ctx, vm, patch))
}

// createProviderObject creates the provider half of vm, or accepts one an
// earlier, partial stamp already created.
func (s *Stamper) createProviderObject(ctx context.Context, vm *vmv1alpha1.VirtualMachine, res *Resolved, opts Options) error {
	obj, err := ProviderObject(vm, res, opts.ProviderLabels)
	if err != nil {
		return err
	}
	err = s.Client.Create(ctx, obj)
	if err == nil || !apierrors.IsAlreadyExists(err) {
		return err
	}
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(res.StampedGVK)
	if err := s.Reader.Get(ctx, client.ObjectKeyFromObject(obj), existing); err != nil {
		return err
	}
	if existing.GetAnnotations()[vmv1alpha1.AnnotationVirtualMachine] == vm.Name && ownedBy(existing, vm.UID) {
		return nil
	}
	// An unrelated object holds the name. The VirtualMachine's
	// infrastructureRef is immutable and now names that foreign object, so the
	// VirtualMachine must go (spec 003 FR-15).
	if err := s.Client.Delete(ctx, vm, client.Preconditions{UID: &vm.UID}); client.IgnoreNotFound(err) != nil {
		return err
	}
	return ErrNameTaken
}

// ProviderObject builds the provider object for vm from the resolved template.
func ProviderObject(vm *vmv1alpha1.VirtualMachine, res *Resolved, labels map[string]string) (*unstructured.Unstructured, error) {
	spec, _, err := unstructured.NestedMap(res.Template.Object, "spec", "template", "spec")
	if err != nil {
		return nil, err
	}
	tmplLabels, _, _ := unstructured.NestedStringMap(res.Template.Object, "spec", "template", "metadata", "labels")
	tmplAnnotations, _, _ := unstructured.NestedStringMap(res.Template.Object, "spec", "template", "metadata", "annotations")

	obj := &unstructured.Unstructured{Object: map[string]any{"spec": runtime.DeepCopyJSONValue(spec)}}
	obj.SetGroupVersionKind(res.StampedGVK)
	obj.SetName(vm.Name)
	obj.SetNamespace(vm.Namespace)
	if l := merge(tmplLabels, labels); len(l) > 0 {
		obj.SetLabels(l)
	}
	tgk := res.Template.GroupVersionKind().GroupKind()
	obj.SetAnnotations(merge(tmplAnnotations, map[string]string{
		vmv1alpha1.AnnotationVirtualMachine:      vm.Name,
		vmv1alpha1.AnnotationClonedFromGroupKind: tgk.String(),
		vmv1alpha1.AnnotationClonedFromName:      res.Template.GetName(),
	}))
	// Not a controller reference: the core sets that on adoption (spec 003
	// FR-18). This one makes the object collectable if the VirtualMachine goes
	// before adoption.
	obj.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: vmv1alpha1.GroupVersion.String(),
		Kind:       "VirtualMachine",
		Name:       vm.Name,
		UID:        vm.UID,
		Controller: ptr.To(false),
	}})
	return obj, nil
}

// StampedFrom parses a VirtualMachine's vm-api.io/stamped-from annotation.
func StampedFrom(vm *vmv1alpha1.VirtualMachine) (vmv1alpha1.ObjectReference, bool) {
	v := vm.Annotations[vmv1alpha1.AnnotationStampedFrom]
	parts := strings.Split(v, "/")
	if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		return vmv1alpha1.ObjectReference{}, false
	}
	return vmv1alpha1.ObjectReference{APIGroup: parts[0], Kind: parts[1], Name: parts[2]}, true
}

func stampedFrom(res *Resolved) string {
	gvk := res.Template.GroupVersionKind()
	return fmt.Sprintf("%s/%s/%s", gvk.Group, gvk.Kind, res.Template.GetName())
}

func ownedBy(o client.Object, uid any) bool {
	for _, ref := range o.GetOwnerReferences() {
		if ref.UID == uid {
			return true
		}
	}
	return false
}

func merge(maps ...map[string]string) map[string]string {
	var out map[string]string
	for _, m := range maps {
		for k, v := range m {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = v
		}
	}
	return out
}

// ProviderGVK returns the GroupVersionKind a VirtualMachine's infrastructureRef
// names, with the version from the mapper.
func ProviderGVK(r *Resolver, vm *vmv1alpha1.VirtualMachine) (schema.GroupVersionKind, error) {
	m, err := r.Mapper.RESTMapping(schema.GroupKind{Group: vm.Spec.InfrastructureRef.APIGroup, Kind: vm.Spec.InfrastructureRef.Kind})
	if err != nil {
		return schema.GroupVersionKind{}, err
	}
	return m.GroupVersionKind, nil
}
