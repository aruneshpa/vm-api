// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package warmpool_test

import (
	"context"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

func providerObject(ns, kind, name string) *unstructured.Unstructured {
	p := &unstructured.Unstructured{}
	p.SetGroupVersionKind(schema.GroupVersionKind{Group: stubGroup, Version: "v1alpha1", Kind: kind})
	p.SetNamespace(ns)
	p.SetName(name)
	return p
}

// Pool reconcile (spec 004 FR-4.1 to FR-4.3; T024-T026, T031).
var _ = Describe("VirtualMachineWarmPool", func() {
	var (
		ctx context.Context
		ns  string
	)
	BeforeEach(func() {
		ctx = context.Background()
		ns = newNamespace()
		newTemplate(ctx, ns, "StubVirtualMachineTemplate", "t")
		newTemplate(ctx, ns, "StubNoSuspendMachineTemplate", "t")
	})

	It("stamps members and their provider objects, and the core adopts them (US1)", func() {
		pool := newPool(ns, "p", "StubVirtualMachineTemplate", 3, nil)
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())

		Eventually(func(g Gomega) {
			cur := getPool(g, ctx, pool)
			g.Expect(cur.Status.ReadyReplicas).To(BeEquivalentTo(3))
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.WarmPoolConditionReady).Status).To(Equal(metav1.ConditionTrue))
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.WarmPoolConditionTemplateResolved).Status).To(Equal(metav1.ConditionTrue))
		}).Should(Succeed())

		members := poolMembers(Default, ctx, ns, "p")
		Expect(members).To(HaveLen(3))
		hash := getPool(Default, ctx, pool).Status.TemplateHash
		for _, vm := range members {
			Expect(vm.Name).To(MatchRegexp(`^p-[a-z0-9]{5}$`))
			Expect(vm.Labels).To(HaveKeyWithValue("app", "agent"))
			Expect(vm.Labels).To(HaveKeyWithValue(vmv1alpha1.LabelWarmPoolTemplateHash, hash))
			Expect(metav1.IsControlledBy(&vm, getPool(Default, ctx, pool))).To(BeTrue())
			Expect(vm.Spec.InfrastructureRef).To(Equal(vmv1alpha1.ObjectReference{APIGroup: stubGroup, Kind: "StubVirtualMachine", Name: vm.Name}))
			Expect(vm.Annotations).To(HaveKeyWithValue(vmv1alpha1.AnnotationStampedFrom, stubGroup+"/StubVirtualMachineTemplate/t"))
			Expect(vm.Annotations).To(HaveKey(vmv1alpha1.AnnotationInfrastructureCreated))

			p := providerObject(ns, "StubVirtualMachine", vm.Name)
			Expect(k8sClient.Get(ctx, keyOf(p), p)).To(Succeed())
			Expect(p.GetAnnotations()).To(HaveKeyWithValue(vmv1alpha1.AnnotationVirtualMachine, vm.Name))
			Expect(p.GetLabels()).To(HaveKeyWithValue("from-template", "yes"))
			cpus, _, _ := unstructured.NestedInt64(p.Object, "spec", "cpus")
			Expect(cpus).To(BeEquivalentTo(2))
			refs := p.GetOwnerReferences()
			Expect(refs).To(HaveLen(1))
			Expect(refs[0].UID).To(Equal(vm.UID))
			Expect(ptr.Deref(refs[0].Controller, false)).To(BeTrue(), "the core upgrades the stamped reference on adoption")
		}
	})

	It("suspends Ready members when warmState is Suspended", func() {
		pool := newPool(ns, "p", "StubVirtualMachineTemplate", 2, func(p *vmv1alpha1.VirtualMachineWarmPool) {
			p.Spec.WarmState = vmv1alpha1.WarmStateSuspended
		})
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getPool(g, ctx, pool)
			g.Expect(cur.Status.SuspendedReplicas).To(BeEquivalentTo(2))
			g.Expect(cur.Status.ReadyReplicas).To(BeEquivalentTo(2))
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.WarmPoolConditionSuspendSupported).Reason).To(Equal(vmv1alpha1.ReasonDeclared))
		}).Should(Succeed())
	})

	It("keeps members on when the stamped kind does not declare suspend (D11)", func() {
		pool := newPool(ns, "p", "StubNoSuspendMachineTemplate", 1, func(p *vmv1alpha1.VirtualMachineWarmPool) {
			p.Spec.WarmState = vmv1alpha1.WarmStateSuspended
		})
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getPool(g, ctx, pool)
			g.Expect(cur.Status.ReadyReplicas).To(BeEquivalentTo(1))
			c := condition(cur.Status.Conditions, vmv1alpha1.WarmPoolConditionSuspendSupported)
			g.Expect(c.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(c.Reason).To(Equal(vmv1alpha1.ReasonNotDeclared))
		}).Should(Succeed())
		Consistently(func(g Gomega) {
			for _, vm := range poolMembers(g, ctx, ns, "p") {
				g.Expect(vm.Spec.PowerState).To(Equal(vmv1alpha1.PowerStateOn))
			}
		}, "500ms").Should(Succeed())
	})

	It("stops suspending a template the provider refuses (PowerStateUnsupported)", func() {
		setKnobs(ns, stubKnobs{RefuseSuspend: true})
		pool := newPool(ns, "p", "StubVirtualMachineTemplate", 1, func(p *vmv1alpha1.VirtualMachineWarmPool) {
			p.Spec.WarmState = vmv1alpha1.WarmStateSuspended
		})
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getPool(g, ctx, pool)
			c := condition(cur.Status.Conditions, vmv1alpha1.WarmPoolConditionSuspendSupported)
			g.Expect(c.Reason).To(Equal(vmv1alpha1.VirtualMachineReasonPowerStateUnsupported))
			ms := poolMembers(g, ctx, ns, "p")
			g.Expect(ms).To(HaveLen(1))
			g.Expect(ms[0].Spec.PowerState).To(Equal(vmv1alpha1.PowerStateOn))
		}).Should(Succeed())
	})

	It("refuses a template kind that is not labelled as a provider template (US12)", func() {
		pool := newPool(ns, "p", "RogueTemplate", 1, nil)
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		Eventually(func(g Gomega) {
			c := condition(getPool(g, ctx, pool).Status.Conditions, vmv1alpha1.WarmPoolConditionTemplateResolved)
			g.Expect(c.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(c.Reason).To(Equal(vmv1alpha1.ReasonTemplateKindNotAllowed))
		}).Should(Succeed())
		Consistently(func(g Gomega) { g.Expect(poolMembers(g, ctx, ns, "p")).To(BeEmpty()) }, "300ms").Should(Succeed())
	})

	It("reports a missing provider template", func() {
		pool := newPool(ns, "p", "StubVirtualMachineTemplate", 1, func(p *vmv1alpha1.VirtualMachineWarmPool) {
			p.Spec.Template.Spec.InfrastructureRef.Name = "missing"
		})
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		Eventually(func(g Gomega) {
			c := condition(getPool(g, ctx, pool).Status.Conditions, vmv1alpha1.WarmPoolConditionTemplateResolved)
			g.Expect(c.Reason).To(Equal(vmv1alpha1.ReasonTemplateNotFound))
		}).Should(Succeed())
	})

	It("scales down, deleting not-Ready members first, then the newest (FR-4.2.6)", func() {
		// Three members created over a second apart, since creation
		// timestamps have one-second resolution: a (oldest), b, c (newest).
		pool := newPool(ns, "p", "StubVirtualMachineTemplate", 1, nil)
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		var order []string
		for i := int32(1); i <= 3; i++ {
			if i > 1 {
				time.Sleep(1100 * time.Millisecond)
				Eventually(func(g Gomega) {
					cur := getPool(g, ctx, pool)
					cur.Spec.Replicas = ptr.To(i)
					g.Expect(k8sClient.Update(ctx, cur)).To(Succeed())
				}).Should(Succeed())
			}
			Eventually(func(g Gomega) {
				g.Expect(getPool(g, ctx, pool).Status.ReadyReplicas).To(BeEquivalentTo(i))
				ms := poolMembers(g, ctx, ns, "p")
				g.Expect(ms).To(HaveLen(int(i)))
				for _, vm := range ms {
					if !slices.Contains(order, vm.Name) {
						order = append(order, vm.Name)
					}
				}
			}).Should(Succeed())
		}
		Expect(order).To(HaveLen(3))
		a, b := order[0], order[1]

		// Make the oldest member not Ready. Newest-first alone would keep a;
		// deleting the not-Ready member first keeps b.
		Eventually(func(g Gomega) {
			p := providerObject(ns, "StubVirtualMachine", a)
			g.Expect(k8sClient.Get(ctx, keyOf(p), p)).To(Succeed())
			ann := p.GetAnnotations()
			ann[stubNotReady] = "true"
			p.SetAnnotations(ann)
			g.Expect(k8sClient.Update(ctx, p)).To(Succeed())
		}).Should(Succeed())
		Eventually(func(g Gomega) {
			vm := &vmv1alpha1.VirtualMachine{}
			g.Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: a}, vm)).To(Succeed())
			g.Expect(condition(vm.Status.Conditions, vmv1alpha1.VirtualMachineConditionReady).Status).ToNot(Equal(metav1.ConditionTrue))
			g.Expect(getPool(g, ctx, pool).Status.ReadyReplicas).To(BeEquivalentTo(2))
		}).Should(Succeed())

		Eventually(func(g Gomega) {
			cur := getPool(g, ctx, pool)
			cur.Spec.Replicas = ptr.To[int32](1)
			g.Expect(k8sClient.Update(ctx, cur)).To(Succeed())
		}).Should(Succeed())
		Eventually(func(g Gomega) {
			ms := poolMembers(g, ctx, ns, "p")
			g.Expect(ms).To(HaveLen(1))
			g.Expect(ms[0].Name).To(Equal(b), "the not-Ready member and then the newest go first")
			g.Expect(getPool(g, ctx, pool).Status.Replicas).To(BeEquivalentTo(1))
		}).Should(Succeed())
	})

	It("replaces a member whose adopted backend was deleted out of band (FR-4.1.6)", func() {
		pool := newPool(ns, "p", "StubVirtualMachineTemplate", 1, nil)
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		var first vmv1alpha1.VirtualMachine
		Eventually(func(g Gomega) {
			ms := poolMembers(g, ctx, ns, "p")
			g.Expect(ms).To(HaveLen(1))
			g.Expect(ms[0].Status.ProviderID).ToNot(BeEmpty())
			first = ms[0]
		}).Should(Succeed())
		Expect(k8sClient.Delete(ctx, providerObject(ns, "StubVirtualMachine", first.Name))).To(Succeed())
		Eventually(func(g Gomega) {
			ms := poolMembers(g, ctx, ns, "p")
			g.Expect(ms).To(HaveLen(1))
			g.Expect(ms[0].Name).ToNot(Equal(first.Name))
			g.Expect(ms[0].Status.Ready).To(BeTrue())
		}, "30s").Should(Succeed())
	})

	It("replaces stale members under Recreate", func() {
		pool := newPool(ns, "p", "StubVirtualMachineTemplate", 2, func(p *vmv1alpha1.VirtualMachineWarmPool) {
			p.Spec.UpdateStrategy = vmv1alpha1.PoolUpdateRecreate
		})
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		Eventually(func(g Gomega) { g.Expect(getPool(g, ctx, pool).Status.ReadyReplicas).To(BeEquivalentTo(2)) }).Should(Succeed())
		Eventually(func(g Gomega) {
			cur := getPool(g, ctx, pool)
			cur.Spec.Template.Metadata.Labels["app"] = "agent-v2"
			g.Expect(k8sClient.Update(ctx, cur)).To(Succeed())
		}).Should(Succeed())
		Eventually(func(g Gomega) {
			cur := getPool(g, ctx, pool)
			g.Expect(cur.Status.UpToDateReplicas).To(BeEquivalentTo(2))
			g.Expect(cur.Status.ReadyReplicas).To(BeEquivalentTo(2))
			for _, vm := range poolMembers(g, ctx, ns, "p") {
				g.Expect(vm.Labels).To(HaveKeyWithValue("app", "agent-v2"))
			}
		}, "20s").Should(Succeed())
	})

	It("never lists another pool's or a claimed machine as a member", func() {
		pool := newPool(ns, "p", "StubVirtualMachineTemplate", 1, nil)
		other := newPool(ns, "q", "StubVirtualMachineTemplate", 1, nil)
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		Expect(k8sClient.Create(ctx, other)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(getPool(g, ctx, pool).Status.ReadyReplicas).To(BeEquivalentTo(1))
			g.Expect(getPool(g, ctx, other).Status.ReadyReplicas).To(BeEquivalentTo(1))
		}).Should(Succeed())

		// A claimed machine: bound from p, then given p's label back.
		claim := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, claim)).To(Succeed())
		var claimed string
		Eventually(func(g Gomega) {
			vm := boundVM(g, ctx, claim)
			claimed = vm.Name
		}).Should(Succeed())
		Eventually(func(g Gomega) {
			vm := &vmv1alpha1.VirtualMachine{}
			g.Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: claimed}, vm)).To(Succeed())
			vm.Labels[vmv1alpha1.LabelWarmPool] = "p"
			g.Expect(k8sClient.Update(ctx, vm)).To(Succeed())
		}).Should(Succeed())

		// Another pool's member carrying p's label.
		qm := poolMembers(Default, ctx, ns, "q")
		Expect(qm).To(HaveLen(1))
		Eventually(func(g Gomega) {
			vm := &vmv1alpha1.VirtualMachine{}
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(&qm[0]), vm)).To(Succeed())
			vm.Labels[vmv1alpha1.LabelWarmPool] = "p"
			g.Expect(k8sClient.Update(ctx, vm)).To(Succeed())
		}).Should(Succeed())

		// A VM carrying the pool label but not controlled by the pool.
		stray := &vmv1alpha1.VirtualMachine{
			ObjectMeta: metav1.ObjectMeta{Name: "stray", Namespace: ns, Labels: map[string]string{vmv1alpha1.LabelWarmPool: "p"}},
			Spec: vmv1alpha1.VirtualMachineSpec{
				InfrastructureRef: vmv1alpha1.ObjectReference{APIGroup: stubGroup, Kind: "StubVirtualMachine", Name: "stray"},
			},
		}
		Expect(k8sClient.Create(ctx, stray)).To(Succeed())

		// p refills to one member of its own, and deletes none of the others.
		Eventually(func(g Gomega) {
			cur := getPool(g, ctx, pool)
			g.Expect(cur.Status.Replicas).To(BeEquivalentTo(1))
			g.Expect(cur.Status.ReadyReplicas).To(BeEquivalentTo(1))
		}).Should(Succeed())
		Consistently(func(g Gomega) {
			g.Expect(getPool(g, ctx, pool).Status.Replicas).To(BeEquivalentTo(1))
			g.Expect(getClaim(g, ctx, claim).Status.VirtualMachineName).To(Equal(claimed))
			for _, name := range []string{claimed, qm[0].Name, "stray"} {
				vm := &vmv1alpha1.VirtualMachine{}
				g.Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, vm)).To(Succeed())
				g.Expect(vm.DeletionTimestamp).To(BeNil(), name)
			}
			var own int
			for _, vm := range poolMembers(g, ctx, ns, "p") {
				if metav1.IsControlledBy(&vm, getPool(g, ctx, pool)) {
					own++
				}
			}
			g.Expect(own).To(Equal(1))
		}, "1s").Should(Succeed())
	})

	It("leaves members' power alone while the template does not resolve (F5)", func() {
		pool := newPool(ns, "p", "StubVirtualMachineTemplate", 1, func(p *vmv1alpha1.VirtualMachineWarmPool) {
			p.Spec.WarmState = vmv1alpha1.WarmStateSuspended
		})
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getPool(g, ctx, pool)
			g.Expect(cur.Status.SuspendedReplicas).To(BeEquivalentTo(1))
			g.Expect(cur.Status.ReadyReplicas).To(BeEquivalentTo(1))
		}).Should(Succeed())

		Expect(k8sClient.Delete(ctx, providerObject(ns, "StubVirtualMachineTemplate", "t"))).To(Succeed())
		// Nothing watches templates: touch the pool so it reconciles.
		Eventually(func(g Gomega) {
			cur := getPool(g, ctx, pool)
			if cur.Annotations == nil {
				cur.Annotations = map[string]string{}
			}
			cur.Annotations["test.vm-api.io/touch"] = "1"
			g.Expect(k8sClient.Update(ctx, cur)).To(Succeed())
		}).Should(Succeed())
		Eventually(func(g Gomega) {
			c := condition(getPool(g, ctx, pool).Status.Conditions, vmv1alpha1.WarmPoolConditionTemplateResolved)
			g.Expect(c.Reason).To(Equal(vmv1alpha1.ReasonTemplateNotFound))
		}).Should(Succeed())
		Consistently(func(g Gomega) {
			ms := poolMembers(g, ctx, ns, "p")
			g.Expect(ms).To(HaveLen(1))
			g.Expect(ms[0].Spec.PowerState).To(Equal(vmv1alpha1.PowerStateSuspended))
			c := condition(getPool(g, ctx, pool).Status.Conditions, vmv1alpha1.WarmPoolConditionSuspendSupported)
			g.Expect(c.Reason).To(Equal(vmv1alpha1.ReasonDeclared))
		}, "1s").Should(Succeed())
	})
})
