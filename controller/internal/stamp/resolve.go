// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package stamp creates VirtualMachine and provider-object pairs from a
// portable template and a provider template, implementing the stamping
// contract of spec 003 (§6.3, §7) as adopted by spec 004 (FR-4.1). Warm pools
// and claims use it today; VirtualMachineSet is meant to.
//
// Like the rest of the core it never imports provider types: provider
// templates and provider objects are handled as unstructured objects, and
// CRDs are read as metadata only.
package stamp

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

var crdGVK = schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}

// ResolveError says why a provider template cannot be used. Reason is one of
// TemplateNotFound, TemplateKindNotAllowed, and TemplateInvalid.
type ResolveError struct {
	Reason  string
	Message string
}

func (e *ResolveError) Error() string { return e.Reason + ": " + e.Message }

// Resolved is a provider template ready to stamp from.
type Resolved struct {
	// Template is the provider template object.
	Template *unstructured.Unstructured
	// StampedGVK is the provider kind each stamped machine gets.
	StampedGVK schema.GroupVersionKind
	// SupportsSuspend reports whether the stamped kind's CRD declares
	// vm-api.io/supports-suspend: "true" (spec 004 D11).
	SupportsSuspend bool
}

// Resolver resolves and allow-lists provider templates.
type Resolver struct {
	// Mapper maps kinds to resources and preferred versions.
	Mapper meta.RESTMapper
	// CRDs reads CustomResourceDefinitions as metadata. A manager's cached
	// client is right here: it starts a metadata-only informer on first use.
	CRDs client.Reader
	// Reader reads provider templates. Templates are of kinds unknown at
	// startup and are read off the hot path, so an uncached reader is used.
	Reader client.Reader
}

// Resolve resolves the provider template that ref names in namespace.
//
// It refuses a template whose kind's CRD is not labelled as a provider
// template, or whose stamped kind's CRD does not carry the contract-version
// label, so that a template reference cannot be used to make this
// controller create arbitrary kinds (spec 003 FR-32, spec 004 D10).
func (r *Resolver) Resolve(ctx context.Context, namespace string, ref vmv1alpha1.ObjectReference) (*Resolved, error) {
	gk := schema.GroupKind{Group: ref.APIGroup, Kind: ref.Kind}
	tmplMapping, err := r.Mapper.RESTMapping(gk)
	if err != nil {
		if meta.IsNoMatchError(err) {
			return nil, &ResolveError{vmv1alpha1.ReasonTemplateKindNotAllowed,
				fmt.Sprintf("%s is not a served kind", gk)}
		}
		return nil, err
	}
	tmplCRD, err := r.crd(ctx, tmplMapping)
	if err != nil {
		return nil, err
	}
	if tmplCRD == nil || tmplCRD.Labels[vmv1alpha1.LabelProviderTemplate] != "true" ||
		!hasKey(tmplCRD.Labels, vmv1alpha1.LabelContractVersion) {
		return nil, &ResolveError{vmv1alpha1.ReasonTemplateKindNotAllowed,
			fmt.Sprintf("%s is not a VM API provider template kind: its CRD must carry the labels %s and %s=true",
				gk, vmv1alpha1.LabelContractVersion, vmv1alpha1.LabelProviderTemplate)}
	}

	stampedKind := strings.TrimSuffix(ref.Kind, "Template")
	if override := tmplCRD.Annotations[vmv1alpha1.AnnotationStampedKind]; override != "" {
		stampedKind = override
	}
	if stampedKind == ref.Kind || stampedKind == "" {
		return nil, &ResolveError{vmv1alpha1.ReasonTemplateKindNotAllowed,
			fmt.Sprintf("cannot derive the stamped kind from %s", gk)}
	}
	stampedMapping, err := r.Mapper.RESTMapping(schema.GroupKind{Group: ref.APIGroup, Kind: stampedKind})
	if err != nil {
		if meta.IsNoMatchError(err) {
			return nil, &ResolveError{vmv1alpha1.ReasonTemplateKindNotAllowed,
				fmt.Sprintf("stamped kind %s.%s is not served", stampedKind, ref.APIGroup)}
		}
		return nil, err
	}
	stampedCRD, err := r.crd(ctx, stampedMapping)
	if err != nil {
		return nil, err
	}
	if stampedCRD == nil || !hasKey(stampedCRD.Labels, vmv1alpha1.LabelContractVersion) {
		return nil, &ResolveError{vmv1alpha1.ReasonTemplateKindNotAllowed,
			fmt.Sprintf("stamped kind %s.%s is not a VM API provider kind: its CRD must carry the label %s",
				stampedKind, ref.APIGroup, vmv1alpha1.LabelContractVersion)}
	}

	tmpl := &unstructured.Unstructured{}
	tmpl.SetGroupVersionKind(tmplMapping.GroupVersionKind)
	if err := r.Reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ref.Name}, tmpl); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, &ResolveError{vmv1alpha1.ReasonTemplateNotFound,
				fmt.Sprintf("%s %s/%s not found", ref.Kind, namespace, ref.Name)}
		}
		return nil, err
	}
	if _, ok, _ := unstructured.NestedMap(tmpl.Object, "spec", "template", "spec"); !ok {
		return nil, &ResolveError{vmv1alpha1.ReasonTemplateInvalid,
			fmt.Sprintf("%s %s/%s has no spec.template.spec object", ref.Kind, namespace, ref.Name)}
	}

	return &Resolved{
		Template:        tmpl,
		StampedGVK:      stampedMapping.GroupVersionKind,
		SupportsSuspend: stampedCRD.Labels[vmv1alpha1.LabelSupportsSuspend] == "true",
	}, nil
}

// crd returns the metadata of the CRD that serves mapping, or nil for a kind
// that is not CRD-backed (a built-in such as RoleBinding).
func (r *Resolver) crd(ctx context.Context, mapping *meta.RESTMapping) (*metav1.PartialObjectMetadata, error) {
	m := &metav1.PartialObjectMetadata{}
	m.SetGroupVersionKind(crdGVK)
	name := mapping.Resource.Resource + "." + mapping.Resource.Group
	if err := r.CRDs.Get(ctx, client.ObjectKey{Name: name}, m); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return m, nil
}

func hasKey(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

// CRDGVK is the GroupVersionKind of CustomResourceDefinition, for
// metadata-only watches.
var CRDGVK = crdGVK

// SupportsSuspend reports whether the CRD of the provider kind gk declares
// vm-api.io/supports-suspend: "true" (spec 004 D11). A kind that is not
// CRD-backed, or not served, does not.
func (r *Resolver) SupportsSuspend(ctx context.Context, gk schema.GroupKind) (bool, error) {
	mapping, err := r.Mapper.RESTMapping(gk)
	if err != nil {
		if meta.IsNoMatchError(err) {
			return false, nil
		}
		return false, err
	}
	crd, err := r.crd(ctx, mapping)
	if err != nil || crd == nil {
		return false, err
	}
	return crd.Labels[vmv1alpha1.LabelSupportsSuspend] == "true", nil
}
