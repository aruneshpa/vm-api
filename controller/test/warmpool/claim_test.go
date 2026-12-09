// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package warmpool_test

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

// claimEvents lists the events recorded for claim with reason.
func claimEvents(g Gomega, ctx context.Context, claim *vmv1alpha1.VirtualMachineClaim, reason string) []corev1.Event {
	list := &corev1.EventList{}
	g.Expect(k8sClient.List(ctx, list, client.InNamespace(claim.Namespace))).To(Succeed())
	var out []corev1.Event
	for _, e := range list.Items {
		if e.InvolvedObject.UID == claim.UID && e.Reason == reason {
			out = append(out, e)
		}
	}
	return out
}

// Claim reconcile (spec 004 FR-4.4 to FR-4.10, FR-5; T040-T046).
var _ = Describe("VirtualMachineClaim", func() {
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

	readyPool := func(name, kind string, replicas int32, mutate func(*vmv1alpha1.VirtualMachineWarmPool)) *vmv1alpha1.VirtualMachineWarmPool {
		GinkgoHelper()
		pool := newPool(ns, name, kind, replicas, mutate)
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(getPool(g, ctx, pool).Status.ReadyReplicas).To(BeEquivalentTo(replicas))
		}).Should(Succeed())
		return pool
	}

	It("binds a warm member, and the pool refills (US2)", func() {
		pool := readyPool("p", "StubVirtualMachineTemplate", 1, nil)
		before := poolMembers(Default, ctx, ns, "p")[0]

		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(cur.Status.VirtualMachineName).To(Equal(before.Name))
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.ClaimConditionBound).Reason).To(Equal(vmv1alpha1.ReasonWarm))
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.ClaimConditionReady).Status).To(Equal(metav1.ConditionTrue))
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
			g.Expect(cur.Status.Addresses).ToNot(BeEmpty())
			g.Expect(cur.Status.LeaseName).To(Equal("c-activity"))
			g.Expect(cur.Finalizers).To(ContainElement(vmv1alpha1.FinalizerClaimProtection))
		}).Should(Succeed())

		vm := boundVM(Default, ctx, c)
		Expect(vm.Labels).ToNot(HaveKey(vmv1alpha1.LabelWarmPool))
		Expect(vm.Labels).ToNot(HaveKey(vmv1alpha1.LabelWarmPoolTemplateHash))
		Expect(vm.Labels).To(HaveKeyWithValue(vmv1alpha1.LabelClaim, "c"))
		Expect(metav1.IsControlledBy(vm, getClaim(Default, ctx, c))).To(BeTrue())
		Expect(vm.OwnerReferences).To(HaveLen(1))

		lease := &coordinationv1.Lease{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: "c-activity"}, lease)).To(Succeed())
		Expect(lease.Spec.RenewTime).ToNot(BeNil())

		Eventually(func(g Gomega) {
			ms := poolMembers(g, ctx, ns, "p")
			g.Expect(ms).To(HaveLen(1))
			g.Expect(ms[0].Name).ToNot(Equal(before.Name))
			g.Expect(getPool(g, ctx, pool).Status.ReadyReplicas).To(BeEquivalentTo(1))
		}).Should(Succeed())
	})

	It("binds a suspended member and resumes it, then suspends and resumes on request (US3, US4)", func() {
		readyPool("p", "StubVirtualMachineTemplate", 1, func(p *vmv1alpha1.VirtualMachineWarmPool) {
			p.Spec.WarmState = vmv1alpha1.WarmStateSuspended
		})
		Eventually(func(g Gomega) {
			ms := poolMembers(g, ctx, ns, "p")
			g.Expect(ms).To(HaveLen(1))
			g.Expect(ms[0].Status.PowerState).To(Equal(vmv1alpha1.PowerStateSuspended))
		}).Should(Succeed())

		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
			g.Expect(boundVM(g, ctx, c).Status.PowerState).To(Equal(vmv1alpha1.PowerStateOn))
		}).Should(Succeed())

		setMode(ctx, c, vmv1alpha1.OperatingModeSuspended)
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseSuspended))
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.ClaimConditionSuspended).Reason).To(Equal(vmv1alpha1.ReasonRequested))
			g.Expect(cur.Status.LastSuspendTime).ToNot(BeNil())
			g.Expect(boundVM(g, ctx, c).Spec.PowerState).To(Equal(vmv1alpha1.PowerStateSuspended))
		}).Should(Succeed())

		setMode(ctx, c, vmv1alpha1.OperatingModeRunning)
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
			g.Expect(cur.Status.LastResumeTime).ToNot(BeNil())
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.ClaimConditionSuspended).Status).To(Equal(metav1.ConditionFalse))
		}).Should(Succeed())
	})

	It("binds straight into Suspended", func() {
		readyPool("p", "StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", func(c *vmv1alpha1.VirtualMachineClaim) { c.Spec.OperatingMode = vmv1alpha1.OperatingModeSuspended })
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseSuspended))
		}).Should(Succeed())
	})

	It("cold-starts when the pool is empty (US7)", func() {
		readyPool("p", "StubVirtualMachineTemplate", 0, nil)
		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.ClaimConditionBound).Reason).To(Equal(vmv1alpha1.ReasonColdStart))
			g.Expect(cur.Status.VirtualMachineName).To(Equal(cur.Annotations[vmv1alpha1.AnnotationColdStartName]))
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
		}).Should(Succeed())
		vm := boundVM(Default, ctx, c)
		Expect(metav1.IsControlledBy(vm, getClaim(Default, ctx, c))).To(BeTrue())
		Expect(vm.Labels).To(HaveKeyWithValue(vmv1alpha1.LabelClaim, "c"))
		Expect(vm.Labels).ToNot(HaveKey(vmv1alpha1.LabelWarmPool))
	})

	It("cold-starts a Suspended claim powered on, then suspends it", func() {
		readyPool("p", "StubVirtualMachineTemplate", 0, nil)
		c := newClaim(ns, "c", "p", func(c *vmv1alpha1.VirtualMachineClaim) { c.Spec.OperatingMode = vmv1alpha1.OperatingModeSuspended })
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseSuspended))
			g.Expect(boundVM(g, ctx, c).Status.PowerState).To(Equal(vmv1alpha1.PowerStateSuspended))
		}).Should(Succeed())
	})

	It("waits, unbound, when the pool is exhausted and cold starts are disallowed (US7)", func() {
		readyPool("p", "StubVirtualMachineTemplate", 0, func(p *vmv1alpha1.VirtualMachineWarmPool) {
			p.Spec.ColdStart = vmv1alpha1.ColdStartDisallowed
		})
		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.ClaimConditionBound).Reason).To(Equal(vmv1alpha1.ReasonPoolExhausted))
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhasePending))
		}).Should(Succeed())

		// A member arriving binds the waiting claim.
		Eventually(func(g Gomega) {
			cur := getPool(g, ctx, &vmv1alpha1.VirtualMachineWarmPool{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "p"}})
			cur.Spec.Replicas = ptr.To[int32](1)
			g.Expect(k8sClient.Update(ctx, cur)).To(Succeed())
		}).Should(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
		}).Should(Succeed())
	})

	It("reports a missing or deleted pool (FR-4.4.0)", func() {
		c := newClaim(ns, "c", "nope", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(condition(getClaim(g, ctx, c).Status.Conditions, vmv1alpha1.ClaimConditionBound).Reason).
				To(Equal(vmv1alpha1.ReasonPoolNotFound))
		}).Should(Succeed())
	})

	DescribeTable("falls back when the provider cannot suspend (US6)",
		func(kind string, refuse bool, fallback vmv1alpha1.SuspendFallback, wantPower vmv1alpha1.PowerState,
			wantStatus metav1.ConditionStatus, wantReason string, wantPhase vmv1alpha1.ClaimPhase) {
			setKnobs(ns, stubKnobs{RefuseSuspend: refuse})
			readyPool("p", kind+"Template", 1, nil)
			c := newClaim(ns, "c", "p", func(c *vmv1alpha1.VirtualMachineClaim) { c.Spec.SuspendFallback = fallback })
			Expect(k8sClient.Create(ctx, c)).To(Succeed())
			Eventually(func(g Gomega) {
				g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
			}).Should(Succeed())
			setMode(ctx, c, vmv1alpha1.OperatingModeSuspended)
			Eventually(func(g Gomega) {
				cur := getClaim(g, ctx, c)
				susp := condition(cur.Status.Conditions, vmv1alpha1.ClaimConditionSuspended)
				g.Expect(susp.Status).To(Equal(wantStatus))
				g.Expect(susp.Reason).To(Equal(wantReason))
				g.Expect(cur.Status.Phase).To(Equal(wantPhase))
				vm := boundVM(g, ctx, c)
				g.Expect(vm.Spec.PowerState).To(Equal(wantPower))
				g.Expect(vm.Annotations).To(HaveKeyWithValue(vmv1alpha1.AnnotationSuspendFallback, string(fallback)))
			}).Should(Succeed())

			// Running clears the marker and powers the machine on.
			setMode(ctx, c, vmv1alpha1.OperatingModeRunning)
			Eventually(func(g Gomega) {
				g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
				g.Expect(boundVM(g, ctx, c).Annotations).ToNot(HaveKey(vmv1alpha1.AnnotationSuspendFallback))
			}).Should(Succeed())
		},
		Entry("undeclared capability, PowerOff", "StubNoSuspendMachine", false, vmv1alpha1.SuspendFallbackPowerOff,
			vmv1alpha1.PowerStateOff, metav1.ConditionTrue, vmv1alpha1.ReasonFellBackToPowerOff, vmv1alpha1.ClaimPhaseSuspended),
		Entry("undeclared capability, None", "StubNoSuspendMachine", false, vmv1alpha1.SuspendFallbackNone,
			vmv1alpha1.PowerStateOn, metav1.ConditionFalse, vmv1alpha1.VirtualMachineReasonUnsupportedByProvider, vmv1alpha1.ClaimPhaseRunning),
		Entry("refused at runtime, PowerOff", "StubVirtualMachine", true, vmv1alpha1.SuspendFallbackPowerOff,
			vmv1alpha1.PowerStateOff, metav1.ConditionTrue, vmv1alpha1.ReasonFellBackToPowerOff, vmv1alpha1.ClaimPhaseSuspended),
	)

	It("never falls back on an unrelated UnsupportedByProvider", func() {
		setKnobs(ns, stubKnobs{UnrelatedUnsupported: true})
		readyPool("p", "StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", func(c *vmv1alpha1.VirtualMachineClaim) { c.Spec.OperatingMode = vmv1alpha1.OperatingModeSuspended })
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseSuspended))
			vm := boundVM(g, ctx, c)
			g.Expect(vm.Spec.PowerState).To(Equal(vmv1alpha1.PowerStateSuspended))
			g.Expect(vm.Annotations).ToNot(HaveKey(vmv1alpha1.AnnotationSuspendFallback))
		}).Should(Succeed())
	})

	It("reports a lost suspend (R4.9)", func() {
		readyPool("p", "StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", func(c *vmv1alpha1.VirtualMachineClaim) { c.Spec.OperatingMode = vmv1alpha1.OperatingModeSuspended })
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseSuspended))
		}).Should(Succeed())
		setKnobs(ns, stubKnobs{LoseSuspend: true})
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.ClaimConditionSuspended).Reason).To(Equal(vmv1alpha1.ReasonSuspendLost))
		}).Should(Succeed())
	})

	It("restores a power state edited behind its back (D1)", func() {
		readyPool("p", "StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) { g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning)) }).Should(Succeed())
		Eventually(func(g Gomega) {
			vm := boundVM(g, ctx, c)
			vm.Spec.PowerState = vmv1alpha1.PowerStateOff
			g.Expect(k8sClient.Update(ctx, vm)).To(Succeed())
		}).Should(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(boundVM(g, ctx, c).Spec.PowerState).To(Equal(vmv1alpha1.PowerStateOn))
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
		}).Should(Succeed())
		// FR-4.5: the restore is announced.
		Eventually(func(g Gomega) {
			g.Expect(claimEvents(g, ctx, getClaim(g, ctx, c), "PowerStateOverridden")).ToNot(BeEmpty())
		}).Should(Succeed())
	})

	It("gives each of many concurrent claims its own member (US8)", func() {
		const n = 6
		readyPool("p", "StubVirtualMachineTemplate", 4, nil)
		for i := range n {
			Expect(k8sClient.Create(ctx, newClaim(ns, fmt.Sprintf("c%d", i), "p", nil))).To(Succeed())
		}
		Eventually(func(g Gomega) {
			seen := map[string]bool{}
			for i := range n {
				cur := getClaim(g, ctx, newClaim(ns, fmt.Sprintf("c%d", i), "p", nil))
				g.Expect(cur.Status.VirtualMachineName).ToNot(BeEmpty())
				seen[cur.Status.VirtualMachineName] = true
			}
			g.Expect(seen).To(HaveLen(n))
		}, "20s").Should(Succeed())
		list := &vmv1alpha1.VirtualMachineList{}
		Expect(k8sClient.List(ctx, list, client.InNamespace(ns), client.HasLabels{vmv1alpha1.LabelClaim})).To(Succeed())
		Expect(list.Items).To(HaveLen(n), "no claim bound a second machine")
	})

	It("deletes its machine before it goes (FR-4.10)", func() {
		readyPool("p", "StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		var name string
		Eventually(func(g Gomega) { name = boundVM(g, ctx, c).Name }).Should(Succeed())
		Expect(k8sClient.Delete(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			err := k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &vmv1alpha1.VirtualMachine{})
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
			g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, keyOf(c), &vmv1alpha1.VirtualMachineClaim{}))).To(BeTrue())
		}).Should(Succeed())
	})

	It("reports Releasing while its machine is torn down", func() {
		readyPool("p", "StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		var vm *vmv1alpha1.VirtualMachine
		Eventually(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
			vm = boundVM(g, ctx, c)
		}).Should(Succeed())
		// Hold the machine, so the release window stays open long enough to see.
		Eventually(func(g Gomega) {
			cur := &vmv1alpha1.VirtualMachine{}
			g.Expect(k8sClient.Get(ctx, keyOf(vm), cur)).To(Succeed())
			controllerutil.AddFinalizer(cur, "test.vm-api.io/hold")
			g.Expect(k8sClient.Update(ctx, cur)).To(Succeed())
		}).Should(Succeed())
		Expect(k8sClient.Delete(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseReleasing))
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.ClaimConditionReady).Reason).To(Equal(vmv1alpha1.ReasonReleasing))
			g.Expect(cur.Status.Addresses).To(BeEmpty())
		}).Should(Succeed())
		Eventually(func(g Gomega) {
			cur := &vmv1alpha1.VirtualMachine{}
			g.Expect(k8sClient.Get(ctx, keyOf(vm), cur)).To(Succeed())
			controllerutil.RemoveFinalizer(cur, "test.vm-api.io/hold")
			g.Expect(k8sClient.Update(ctx, cur)).To(Succeed())
		}).Should(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, keyOf(c), &vmv1alpha1.VirtualMachineClaim{}))).To(BeTrue())
		}).Should(Succeed())
	})

	It("reports a machine deleted out from under it (FR-4.9)", func() {
		readyPool("p", "StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		var vm *vmv1alpha1.VirtualMachine
		Eventually(func(g Gomega) { vm = boundVM(g, ctx, c) }).Should(Succeed())
		Expect(k8sClient.Delete(ctx, vm)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseFailed))
			g.Expect(cur.Status.VirtualMachineName).To(Equal(vm.Name), "never re-bound")
		}).Should(Succeed())
	})

	It("expires under Retain: the machine goes, the claim stays (FR-4.8)", func() {
		readyPool("p", "StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", func(c *vmv1alpha1.VirtualMachineClaim) {
			c.Spec.Lifecycle = &vmv1alpha1.ClaimLifecycle{
				ShutdownTime:   ptr.To(metav1.NewTime(time.Now().Add(3 * time.Second))),
				ShutdownPolicy: vmv1alpha1.ShutdownPolicyRetain,
			}
		})
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		var name string
		Eventually(func(g Gomega) { name = boundVM(g, ctx, c).Name }).Should(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseExpired))
			err := k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &vmv1alpha1.VirtualMachine{})
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
		}).Should(Succeed())
	})

	It("suspends an idle claim, and the timer restarts on resume (US5, FR-5)", func() {
		readyPool("p", "StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", func(c *vmv1alpha1.VirtualMachineClaim) {
			c.Spec.Idle = &vmv1alpha1.IdlePolicy{Timeout: mustDuration("10s")}
		})
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) { g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning)) }).Should(Succeed())

		// Heartbeats hold it off.
		renew := func() {
			GinkgoHelper()
			Eventually(func(g Gomega) {
				l := &coordinationv1.Lease{}
				g.Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: "c-activity"}, l)).To(Succeed())
				l.Spec.RenewTime = ptr.To(metav1.NewMicroTime(time.Now()))
				g.Expect(k8sClient.Update(ctx, l)).To(Succeed())
			}).Should(Succeed())
		}
		for range 3 {
			time.Sleep(4 * time.Second)
			renew()
		}
		Expect(getClaim(Default, ctx, c).Spec.OperatingMode).To(Equal(vmv1alpha1.OperatingModeRunning))

		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(cur.Spec.OperatingMode).To(Equal(vmv1alpha1.OperatingModeSuspended))
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseSuspended))
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.ClaimConditionSuspended).Reason).To(Equal(vmv1alpha1.ReasonIdleTimeout))
		}, "20s").Should(Succeed())

		setMode(ctx, c, vmv1alpha1.OperatingModeRunning)
		Eventually(func(g Gomega) { g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning)) }).Should(Succeed())
		l := &coordinationv1.Lease{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: "c-activity"}, l)).To(Succeed())
		Expect(time.Since(l.Spec.RenewTime.Time)).To(BeNumerically("<", 5*time.Second), "renewTime was bumped on resume")
	})
})
