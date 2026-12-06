// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package warmpool_test

import (
	"context"

	. "github.com/onsi/gomega"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

// newTemplate creates a provider template of kind in ns.
func newTemplate(ctx context.Context, ns, kind, name string) {
	t := &unstructured.Unstructured{}
	t.SetGroupVersionKind(schema.GroupVersionKind{Group: stubGroup, Version: "v1alpha1", Kind: kind})
	t.SetNamespace(ns)
	t.SetName(name)
	t.Object["spec"] = map[string]any{"template": map[string]any{
		"metadata": map[string]any{"labels": map[string]any{"from-template": "yes"}},
		"spec":     map[string]any{"cpus": int64(2)},
	}}
	ExpectWithOffset(1, k8sClient.Create(ctx, t)).To(Succeed())
}

// poolSpec is a pool of replicas members stamped from template t of kind.
func newPool(ns, name, kind string, replicas int32, mutate func(*vmv1alpha1.VirtualMachineWarmPool)) *vmv1alpha1.VirtualMachineWarmPool {
	p := &vmv1alpha1.VirtualMachineWarmPool{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: vmv1alpha1.VirtualMachineWarmPoolSpec{
			Replicas: ptr.To(replicas),
			Template: vmv1alpha1.VirtualMachineTemplateSpec{
				Metadata: vmv1alpha1.TemplateMetadata{Labels: map[string]string{"app": "agent"}},
				Spec: vmv1alpha1.VirtualMachineSpec{
					InfrastructureRef: vmv1alpha1.ObjectReference{APIGroup: stubGroup, Kind: kind, Name: "t"},
				},
			},
		},
	}
	if mutate != nil {
		mutate(p)
	}
	return p
}

func newClaim(ns, name, pool string, mutate func(*vmv1alpha1.VirtualMachineClaim)) *vmv1alpha1.VirtualMachineClaim {
	c := &vmv1alpha1.VirtualMachineClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       vmv1alpha1.VirtualMachineClaimSpec{PoolRef: vmv1alpha1.VirtualMachineWarmPoolReference{Name: pool}},
	}
	if mutate != nil {
		mutate(c)
	}
	return c
}

// poolMembers lists the unclaimed members of a pool.
func poolMembers(g Gomega, ctx context.Context, ns, pool string) []vmv1alpha1.VirtualMachine {
	list := &vmv1alpha1.VirtualMachineList{}
	g.Expect(k8sClient.List(ctx, list, client.InNamespace(ns), client.MatchingLabels{vmv1alpha1.LabelWarmPool: pool})).To(Succeed())
	var out []vmv1alpha1.VirtualMachine
	for _, vm := range list.Items {
		if vm.DeletionTimestamp == nil {
			out = append(out, vm)
		}
	}
	return out
}

func getClaim(g Gomega, ctx context.Context, c *vmv1alpha1.VirtualMachineClaim) *vmv1alpha1.VirtualMachineClaim {
	out := &vmv1alpha1.VirtualMachineClaim{}
	g.Expect(k8sClient.Get(ctx, keyOf(c), out)).To(Succeed())
	return out
}

func getPool(g Gomega, ctx context.Context, p *vmv1alpha1.VirtualMachineWarmPool) *vmv1alpha1.VirtualMachineWarmPool {
	out := &vmv1alpha1.VirtualMachineWarmPool{}
	g.Expect(k8sClient.Get(ctx, keyOf(p), out)).To(Succeed())
	return out
}

func condition(conds []metav1.Condition, t string) metav1.Condition {
	if c := meta.FindStatusCondition(conds, t); c != nil {
		return *c
	}
	return metav1.Condition{}
}

// boundVM returns the claim's machine once it is bound.
func boundVM(g Gomega, ctx context.Context, c *vmv1alpha1.VirtualMachineClaim) *vmv1alpha1.VirtualMachine {
	cur := getClaim(g, ctx, c)
	g.Expect(cur.Status.VirtualMachineName).ToNot(BeEmpty())
	vm := &vmv1alpha1.VirtualMachine{}
	g.Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: cur.Status.VirtualMachineName}, vm)).To(Succeed())
	return vm
}

func setMode(ctx context.Context, c *vmv1alpha1.VirtualMachineClaim, mode vmv1alpha1.OperatingMode) {
	EventuallyWithOffset(1, func(g Gomega) {
		cur := getClaim(g, ctx, c)
		cur.Spec.OperatingMode = mode
		g.Expect(k8sClient.Update(ctx, cur)).To(Succeed())
	}).Should(Succeed())
}
