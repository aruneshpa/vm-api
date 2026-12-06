// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package warmpool_test

import (
	"context"
	"errors"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

func isVM(o client.Object) bool { _, ok := o.(*vmv1alpha1.VirtualMachine); return ok }

func isProviderObject(o client.Object) bool { _, ok := o.(*unstructured.Unstructured); return ok }

// takeBehindPoolsBack does what a claim's adopt does to a member, from outside
// the controllers: it moves the VM off the pool, which bumps its
// resourceVersion.
func takeBehindPoolsBack(ctx context.Context, name, ns string) {
	GinkgoHelper()
	patch := fmt.Sprintf(`{"metadata":{"labels":{%q:null,%q:null,%q:"thief"}},"spec":{"powerState":"PoweredOn"}}`,
		vmv1alpha1.LabelWarmPool, vmv1alpha1.LabelWarmPoolTemplateHash, vmv1alpha1.LabelClaim)
	vm := &vmv1alpha1.VirtualMachine{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
	Expect(k8sClient.Patch(ctx, vm, client.RawPatch(types.MergePatchType, []byte(patch)))).To(Succeed())
}

func claimedVMs(g Gomega, ctx context.Context, ns string) []vmv1alpha1.VirtualMachine {
	list := &vmv1alpha1.VirtualMachineList{}
	g.Expect(k8sClient.List(ctx, list, client.InNamespace(ns), client.HasLabels{vmv1alpha1.LabelClaim})).To(Succeed())
	return list.Items
}

// Race and crash invariants, by fault injection (spec 004 US8, US13, B1-B3,
// FR-4.1.6, FR-4.4.1, FR-4.4.3, FR-4.4.5; T031, T041, T043).
var _ = Describe("Invariants under races and faults", func() {
	var (
		ctx context.Context
		ns  string
	)
	BeforeEach(func() {
		ctx = context.Background()
		ns = newNamespace()
		newTemplate(ctx, ns, "StubVirtualMachineTemplate", "t")
	})
	AfterEach(func() {
		arm("pool", ns, faults{})
		arm("claim", ns, faults{})
	})

	readyPool := func(replicas int32, mutate func(*vmv1alpha1.VirtualMachineWarmPool)) *vmv1alpha1.VirtualMachineWarmPool {
		GinkgoHelper()
		pool := newPool(ns, "p", "StubVirtualMachineTemplate", replicas, mutate)
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(getPool(g, ctx, pool).Status.ReadyReplicas).To(BeEquivalentTo(replicas))
		}).Should(Succeed())
		return pool
	}
	setReplicas := func(pool *vmv1alpha1.VirtualMachineWarmPool, n int32) {
		GinkgoHelper()
		Eventually(func(g Gomega) {
			cur := getPool(g, ctx, pool)
			cur.Spec.Replicas = ptr.To(n)
			g.Expect(k8sClient.Update(ctx, cur)).To(Succeed())
		}).Should(Succeed())
	}

	It("US13: a member adopted between the pool's read and its delete survives", func() {
		pool := readyPool(1, nil)
		var victim string
		del, fired := once(isVM, func(ctx context.Context, obj client.Object, next func() error) error {
			victim = obj.GetName()
			takeBehindPoolsBack(ctx, obj.GetName(), obj.GetNamespace())
			err := next()
			Expect(apierrors.IsConflict(err)).To(BeTrue(), "the resourceVersion precondition must fail: %v", err)
			return err
		})
		arm("pool", ns, faults{Delete: del})
		setReplicas(pool, 0)
		Eventually(fired.Load).Should(BeTrue())
		Consistently(func(g Gomega) {
			vm := &vmv1alpha1.VirtualMachine{}
			g.Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: victim}, vm)).To(Succeed())
			g.Expect(vm.DeletionTimestamp).To(BeNil())
		}, "1s").Should(Succeed())
	})

	It("B1: a pool power patch on a member adopted after the read fails and leaves its power alone", func() {
		// Armed before the pool exists, so its first suspend patch is the one
		// intercepted.
		var victim string
		patch, fired := once(func(o client.Object) bool {
			vm, ok := o.(*vmv1alpha1.VirtualMachine)
			return ok && vm.Spec.PowerState == vmv1alpha1.PowerStateSuspended // the pool's suspend patch
		}, func(ctx context.Context, obj client.Object, next func() error) error {
			victim = obj.GetName()
			takeBehindPoolsBack(ctx, obj.GetName(), obj.GetNamespace())
			err := next()
			Expect(apierrors.IsConflict(err)).To(BeTrue(), "the optimistic lock must fail: %v", err)
			return err
		})
		arm("pool", ns, faults{Patch: patch})
		Expect(k8sClient.Create(ctx, newPool(ns, "p", "StubVirtualMachineTemplate", 1, func(p *vmv1alpha1.VirtualMachineWarmPool) {
			p.Spec.WarmState = vmv1alpha1.WarmStateSuspended
		}))).To(Succeed())
		Eventually(fired.Load).Should(BeTrue())
		Consistently(func(g Gomega) {
			vm := &vmv1alpha1.VirtualMachine{}
			g.Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: victim}, vm)).To(Succeed())
			g.Expect(vm.Spec.PowerState).To(Equal(vmv1alpha1.PowerStateOn))
		}, "1s").Should(Succeed())
	})

	It("B2: a member whose provider object was never created is re-stamped, and counted meanwhile", func() {
		var partial string
		create, fired := once(isProviderObject, func(_ context.Context, obj client.Object, _ func() error) error {
			partial = obj.GetName()
			return errors.New("injected: crash before the provider object")
		})
		arm("pool", ns, faults{Create: create})
		pool := newPool(ns, "p", "StubVirtualMachineTemplate", 1, nil)
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		Eventually(fired.Load).Should(BeTrue())
		Eventually(func(g Gomega) {
			ms := poolMembers(g, ctx, ns, "p")
			g.Expect(ms).To(HaveLen(1))
			g.Expect(ms[0].Name).To(Equal(partial), "the partial member is finished, not replaced")
			g.Expect(ms[0].Status.Ready).To(BeTrue())
		}, "30s").Should(Succeed())
		p := providerObject(ns, "StubVirtualMachine", partial)
		Expect(k8sClient.Get(ctx, keyOf(p), p)).To(Succeed())
		Expect(p.GetAnnotations()).To(HaveKeyWithValue(vmv1alpha1.AnnotationVirtualMachine, partial))
	})

	It("B2: such a member is deleted when its template is gone", func() {
		var partial string
		create, fired := once(isProviderObject, func(ctx context.Context, obj client.Object, _ func() error) error {
			partial = obj.GetName()
			tmpl := providerObject(ns, "StubVirtualMachineTemplate", "t")
			Expect(k8sClient.Delete(ctx, tmpl)).To(Succeed())
			return errors.New("injected: crash before the provider object")
		})
		arm("pool", ns, faults{Create: create})
		pool := newPool(ns, "p", "StubVirtualMachineTemplate", 1, nil)
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		Eventually(fired.Load).Should(BeTrue())
		Eventually(func(g Gomega) {
			err := k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: partial}, &vmv1alpha1.VirtualMachine{})
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
			g.Expect(condition(getPool(g, ctx, pool).Status.Conditions, vmv1alpha1.WarmPoolConditionTemplateResolved).Reason).
				To(Equal(vmv1alpha1.ReasonTemplateNotFound))
		}, "30s").Should(Succeed())
	})

	It("B3: a member being deleted is never adopted", func() {
		readyPool(1, func(p *vmv1alpha1.VirtualMachineWarmPool) { p.Spec.ColdStart = vmv1alpha1.ColdStartDisallowed })
		doomed := poolMembers(Default, ctx, ns, "p")[0]
		Eventually(func(g Gomega) {
			vm := &vmv1alpha1.VirtualMachine{}
			g.Expect(k8sClient.Get(ctx, keyOf(&doomed), vm)).To(Succeed())
			controllerutil.AddFinalizer(vm, "test.vm-api.io/hold")
			g.Expect(k8sClient.Update(ctx, vm)).To(Succeed())
		}).Should(Succeed())
		Expect(k8sClient.Delete(ctx, &doomed)).To(Succeed())
		DeferCleanup(func() {
			Eventually(func(g Gomega) {
				vm := &vmv1alpha1.VirtualMachine{}
				if err := k8sClient.Get(ctx, keyOf(&doomed), vm); apierrors.IsNotFound(err) {
					return
				}
				controllerutil.RemoveFinalizer(vm, "test.vm-api.io/hold")
				g.Expect(k8sClient.Update(ctx, vm)).To(Succeed())
			}).Should(Succeed())
		})

		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(cur.Status.VirtualMachineName).ToNot(BeEmpty())
			g.Expect(cur.Status.VirtualMachineName).ToNot(Equal(doomed.Name))
		}, "20s").Should(Succeed())
	})

	It("FR-4.4.3: a non-conflict error after the adopt applied never binds a second machine", func() {
		readyPool(2, nil)
		adopt, fired := once(func(o client.Object) bool {
			vm, ok := o.(*vmv1alpha1.VirtualMachine)
			return ok && vm.Labels[vmv1alpha1.LabelClaim] != "" && vm.Labels[vmv1alpha1.LabelWarmPool] == ""
		}, func(_ context.Context, _ client.Object, next func() error) error {
			Expect(next()).To(Succeed())
			return apierrors.NewInternalError(errors.New("injected: response lost after the adopt applied"))
		})
		arm("claim", ns, faults{Patch: adopt})
		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(fired.Load).Should(BeTrue())
		Eventually(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
		}).Should(Succeed())
		Consistently(func(g Gomega) {
			vms := claimedVMs(g, ctx, ns)
			g.Expect(vms).To(HaveLen(1))
			g.Expect(getClaim(g, ctx, c).Status.VirtualMachineName).To(Equal(vms[0].Name))
		}, "1s").Should(Succeed())
	})

	It("FR-4.4.5: a cold start interrupted after its VM was created reuses its name", func() {
		readyPool(0, nil)
		create, fired := once(isProviderObject, func(_ context.Context, _ client.Object, _ func() error) error {
			return errors.New("injected: crash before the provider object")
		})
		arm("claim", ns, faults{Create: create})
		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(fired.Load).Should(BeTrue())
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
			g.Expect(cur.Status.VirtualMachineName).To(Equal(cur.Annotations[vmv1alpha1.AnnotationColdStartName]))
			g.Expect(claimedVMs(g, ctx, ns)).To(HaveLen(1))
		}, "20s").Should(Succeed())
	})

	It("FR-4.4.5: a cold-start name held by someone else is rotated", func() {
		readyPool(0, nil)
		foreign := &vmv1alpha1.VirtualMachine{
			ObjectMeta: metav1.ObjectMeta{Name: "p-taken", Namespace: ns},
			Spec: vmv1alpha1.VirtualMachineSpec{
				InfrastructureRef: vmv1alpha1.ObjectReference{APIGroup: stubGroup, Kind: "StubVirtualMachine", Name: "p-taken"},
			},
		}
		Expect(k8sClient.Create(ctx, foreign)).To(Succeed())
		c := newClaim(ns, "c", "p", func(c *vmv1alpha1.VirtualMachineClaim) {
			c.Annotations = map[string]string{vmv1alpha1.AnnotationColdStartName: "p-taken"}
		})
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
			g.Expect(cur.Status.VirtualMachineName).ToNot(Equal("p-taken"))
			g.Expect(cur.Annotations[vmv1alpha1.AnnotationColdStartName]).To(Equal(cur.Status.VirtualMachineName))
		}, "20s").Should(Succeed())
		got := &vmv1alpha1.VirtualMachine{}
		Expect(k8sClient.Get(ctx, keyOf(foreign), got)).To(Succeed())
		Expect(got.OwnerReferences).To(BeEmpty())
		Expect(got.Labels).ToNot(HaveKey(vmv1alpha1.LabelClaim))
	})

	It("US8 / SC-3: ten claims racing for five members each get exactly one machine", func() {
		for iter := range 3 {
			By(fmt.Sprintf("iteration %d", iter))
			ins := newNamespace()
			newTemplate(ctx, ins, "StubVirtualMachineTemplate", "t")
			pool := newPool(ins, "p", "StubVirtualMachineTemplate", 5, nil)
			Expect(k8sClient.Create(ctx, pool)).To(Succeed())
			Eventually(func(g Gomega) {
				g.Expect(getPool(g, ctx, pool).Status.ReadyReplicas).To(BeEquivalentTo(5))
			}).Should(Succeed())
			for i := range 10 {
				Expect(k8sClient.Create(ctx, newClaim(ins, fmt.Sprintf("c%d", i), "p", nil))).To(Succeed())
			}
			Eventually(func(g Gomega) {
				owner := map[string]string{}
				for i := range 10 {
					cur := getClaim(g, ctx, newClaim(ins, fmt.Sprintf("c%d", i), "p", nil))
					g.Expect(cur.Status.VirtualMachineName).ToNot(BeEmpty())
					g.Expect(owner).ToNot(HaveKey(cur.Status.VirtualMachineName), "a machine bound to two claims")
					owner[cur.Status.VirtualMachineName] = cur.Name
				}
				vms := claimedVMs(g, ctx, ins)
				g.Expect(vms).To(HaveLen(10), "a claim owns more than one machine")
				for _, vm := range vms {
					g.Expect(owner[vm.Name]).To(Equal(vm.Labels[vmv1alpha1.LabelClaim]))
				}
			}, "30s").Should(Succeed())
		}
	})
})
