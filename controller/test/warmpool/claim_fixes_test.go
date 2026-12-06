// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package warmpool_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

// Regressions for the claim controller review of spec 004: the Lease
// lifecycle (FR-5.1, FR-5.3), the cold path's recovery record (FR-4.4.1,
// FR-4.4.5), adopt contention (FR-4.4.3), never Suspended over PoweredOff
// (FR-4.5), and deletion by recorded name (FR-4.10).
var _ = Describe("Claim controller regressions", func() {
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
	AfterEach(func() {
		arm("pool", ns, faults{})
		arm("claim", ns, faults{})
	})

	readyPool := func(kind string, replicas int32, mutate func(*vmv1alpha1.VirtualMachineWarmPool)) *vmv1alpha1.VirtualMachineWarmPool {
		GinkgoHelper()
		pool := newPool(ns, "p", kind, replicas, mutate)
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(getPool(g, ctx, pool).Status.ReadyReplicas).To(BeEquivalentTo(replicas))
		}).Should(Succeed())
		return pool
	}
	getLease := func(g Gomega, name string) *coordinationv1.Lease {
		l := &coordinationv1.Lease{}
		g.Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, l)).To(Succeed())
		return l
	}
	ageLease := func(name string, ago time.Duration) {
		GinkgoHelper()
		Eventually(func(g Gomega) {
			l := getLease(g, name)
			l.Spec.RenewTime = ptr.To(metav1.NewMicroTime(time.Now().Add(-ago)))
			g.Expect(k8sClient.Update(ctx, l)).To(Succeed())
		}).Should(Succeed())
	}
	// expectOwnLease asserts the claim's Lease is controlled by the claim's
	// UID and was renewed within the last few seconds.
	expectOwnLease := func(g Gomega, c *vmv1alpha1.VirtualMachineClaim) {
		cur := getClaim(g, ctx, c)
		l := getLease(g, c.Name+"-activity")
		g.Expect(metav1.IsControlledBy(l, cur)).To(BeTrue(), "the Lease is controlled by this claim's UID")
		g.Expect(l.Spec.RenewTime).ToNot(BeNil())
		g.Expect(time.Since(l.Spec.RenewTime.Time)).To(BeNumerically("<", 5*time.Second))
	}
	idle := func(timeout string) func(*vmv1alpha1.VirtualMachineClaim) {
		return func(c *vmv1alpha1.VirtualMachineClaim) {
			c.Spec.Idle = &vmv1alpha1.IdlePolicy{Timeout: mustDuration(timeout)}
		}
	}

	It("replaces a Lease left by a deleted claim of the same name, and starts the timer at bind (F1)", func() {
		pool := readyPool("StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", idle("60s"))
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) { g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning)) }).Should(Succeed())
		oldUID := getClaim(Default, ctx, c).UID

		Expect(k8sClient.Delete(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, keyOf(c), &vmv1alpha1.VirtualMachineClaim{}))).To(BeTrue())
		}, "20s").Should(Succeed())
		// The predecessor's Lease outlives it until GC (envtest has none), and
		// had been idle for an hour.
		ageLease("c-activity", time.Hour)
		Eventually(func(g Gomega) { g.Expect(getPool(g, ctx, pool).Status.ReadyReplicas).To(BeEquivalentTo(1)) }).Should(Succeed())

		c2 := newClaim(ns, "c", "p", idle("60s"))
		Expect(k8sClient.Create(ctx, c2)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c2).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
			expectOwnLease(g, c2)
		}).Should(Succeed())
		Expect(getLease(Default, "c-activity").OwnerReferences[0].UID).ToNot(Equal(oldUID))
		Consistently(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c2).Spec.OperatingMode).ToNot(Equal(vmv1alpha1.OperatingModeSuspended))
		}, "3s").Should(Succeed(), "with a 60s idle timeout a fresh claim is not suspended")
	})

	It("replaces a foreign Lease of its name (F1)", func() {
		readyPool("StubVirtualMachineTemplate", 1, nil)
		foreign := &coordinationv1.Lease{
			ObjectMeta: metav1.ObjectMeta{Name: "c-activity", Namespace: ns},
			Spec:       coordinationv1.LeaseSpec{RenewTime: ptr.To(metav1.NewMicroTime(time.Now().Add(-time.Hour)))},
		}
		Expect(k8sClient.Create(ctx, foreign)).To(Succeed())
		c := newClaim(ns, "c", "p", idle("60s"))
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
			expectOwnLease(g, c)
		}).Should(Succeed())
		Consistently(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Spec.OperatingMode).ToNot(Equal(vmv1alpha1.OperatingModeSuspended))
		}, "3s").Should(Succeed())
	})

	It("re-creates a deleted Lease on resume, whatever status.leaseName says (F1)", func() {
		readyPool("StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
			g.Expect(cur.Status.LeaseName).To(Equal("c-activity"))
		}).Should(Succeed())
		Expect(k8sClient.Delete(ctx, getLease(Default, "c-activity"))).To(Succeed())

		setMode(ctx, c, vmv1alpha1.OperatingModeSuspended)
		Eventually(func(g Gomega) { g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseSuspended)) }).Should(Succeed())
		setMode(ctx, c, vmv1alpha1.OperatingModeRunning)
		Eventually(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
			expectOwnLease(g, c)
		}).Should(Succeed())
	})

	It("re-creates a deleted Lease at the idle deadline instead of suspending (F1)", func() {
		readyPool("StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", idle("10s"))
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) { g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning)) }).Should(Succeed())
		Expect(k8sClient.Delete(ctx, getLease(Default, "c-activity"))).To(Succeed())
		Eventually(func(g Gomega) {
			l := getLease(g, "c-activity")
			g.Expect(metav1.IsControlledBy(l, getClaim(g, ctx, c))).To(BeTrue())
		}, "15s").Should(Succeed())
		Expect(getClaim(Default, ctx, c).Spec.OperatingMode).ToNot(Equal(vmv1alpha1.OperatingModeSuspended),
			"a missing Lease restarts the timer rather than suspending")
	})

	It("with suspendFallback None, Running restarts the idle timer (F3)", func() {
		readyPool("StubNoSuspendMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", func(c *vmv1alpha1.VirtualMachineClaim) {
			idle("10s")(c)
			c.Spec.SuspendFallback = vmv1alpha1.SuspendFallbackNone
		})
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(cur.Spec.OperatingMode).To(Equal(vmv1alpha1.OperatingModeSuspended))
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.ClaimConditionSuspended).Reason).
				To(Equal(vmv1alpha1.VirtualMachineReasonUnsupportedByProvider))
		}, "25s").Should(Succeed())
		setMode(ctx, c, vmv1alpha1.OperatingModeRunning)
		Eventually(func(g Gomega) {
			g.Expect(boundVM(g, ctx, c).Annotations).ToNot(HaveKey(vmv1alpha1.AnnotationSuspendFallback))
			expectOwnLease(g, c)
		}).Should(Succeed())
		Consistently(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Spec.OperatingMode).To(Equal(vmv1alpha1.OperatingModeRunning))
		}, "5s").Should(Succeed(), "a restarted 10s timer does not fire within 5s")
	})

	It("finishes a partial cold start even after the pool turns Disallowed (F2)", func() {
		pool := readyPool("StubVirtualMachineTemplate", 0, nil)
		var failing atomic.Bool
		failing.Store(true)
		arm("claim", ns, faults{Create: func(_ context.Context, obj client.Object, next func() error) error {
			if isProviderObject(obj) && failing.Load() {
				return errors.New("injected: provider object create refused (e.g. object-count quota)")
			}
			return next()
		}})
		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		var cold string
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			cold = cur.Annotations[vmv1alpha1.AnnotationColdStartName]
			g.Expect(cold).ToNot(BeEmpty())
			vm := &vmv1alpha1.VirtualMachine{}
			g.Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: cold}, vm)).To(Succeed())
			g.Expect(metav1.IsControlledBy(vm, cur)).To(BeTrue())
		}).Should(Succeed())
		Eventually(func(g Gomega) {
			cur := getPool(g, ctx, pool)
			cur.Spec.ColdStart = vmv1alpha1.ColdStartDisallowed
			cur.Spec.Replicas = ptr.To[int32](1)
			g.Expect(k8sClient.Update(ctx, cur)).To(Succeed())
		}).Should(Succeed())
		Eventually(func(g Gomega) { g.Expect(getPool(g, ctx, pool).Status.ReadyReplicas).To(BeEquivalentTo(1)) }).Should(Succeed())
		failing.Store(false)

		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(cur.Status.VirtualMachineName).To(Equal(cold))
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.ClaimConditionBound).Reason).To(Equal(vmv1alpha1.ReasonColdStart))
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
		}, "20s").Should(Succeed())
		Consistently(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Status.VirtualMachineName).To(Equal(cold))
			g.Expect(claimedVMs(g, ctx, ns)).To(HaveLen(1), "the warm member was never adopted")
			g.Expect(poolMembers(g, ctx, ns, "p")).To(HaveLen(1))
		}, "2s").Should(Succeed())
	})

	It("binds its partial cold start, never a warm member, when the cache lags the cold-start name (F2)", func() {
		pool := readyPool("StubVirtualMachineTemplate", 0, nil)
		var lagOnce atomic.Bool
		create, fired := once(isProviderObject, func(ctx context.Context, _ client.Object, _ func() error) error {
			// While the cold stamp is half done, a warm member becomes ready.
			Eventually(func(g Gomega) {
				cur := getPool(g, ctx, pool)
				cur.Spec.Replicas = ptr.To[int32](1)
				g.Expect(k8sClient.Update(ctx, cur)).To(Succeed())
			}).Should(Succeed())
			Eventually(func(g Gomega) { g.Expect(getPool(g, ctx, pool).Status.ReadyReplicas).To(BeEquivalentTo(1)) }).Should(Succeed())
			lagOnce.Store(true)
			return errors.New("injected: provider object create failed once")
		})
		get := func(_ context.Context, obj client.Object, next func() error) error {
			err := next()
			if c, ok := obj.(*vmv1alpha1.VirtualMachineClaim); ok && err == nil && lagOnce.CompareAndSwap(true, false) {
				// The informer has not yet delivered the write-ahead annotation.
				delete(c.Annotations, vmv1alpha1.AnnotationColdStartName)
			}
			return err
		}
		arm("claim", ns, faults{Create: create, Get: get})

		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(fired.Load, "20s").Should(BeTrue())
		var cold string
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			cold = cur.Annotations[vmv1alpha1.AnnotationColdStartName]
			g.Expect(cold).ToNot(BeEmpty())
			g.Expect(cur.Status.VirtualMachineName).To(Equal(cold))
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
		}, "20s").Should(Succeed())
		Expect(lagOnce.Load()).To(BeFalse(), "the lagging read happened")
		Consistently(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			var owned []string
			for _, vm := range claimedVMs(g, ctx, ns) {
				if metav1.IsControlledBy(&vm, cur) {
					owned = append(owned, vm.Name)
				}
			}
			g.Expect(owned).To(ConsistOf(cold), "one claim, one machine")
		}, "2s").Should(Succeed())
	})

	It("requeues rather than cold-starts while its candidates conflict (F4)", func() {
		readyPool("StubVirtualMachineTemplate", 1, nil)
		var conflicts atomic.Int32
		var until atomic.Int64
		until.Store(time.Now().Add(time.Hour).UnixNano()) // set for real at claim create
		arm("claim", ns, faults{Patch: func(_ context.Context, obj client.Object, next func() error) error {
			vm, ok := obj.(*vmv1alpha1.VirtualMachine)
			adopting := ok && vm.Labels[vmv1alpha1.LabelClaim] != "" && vm.Labels[vmv1alpha1.LabelWarmPool] == ""
			if adopting && time.Now().UnixNano() < until.Load() {
				conflicts.Add(1)
				return apierrors.NewConflict(schema.GroupResource{Group: vmv1alpha1.GroupVersion.Group, Resource: "virtualmachines"},
					vm.Name, errors.New("injected: the cached copy is one resourceVersion behind"))
			}
			return next()
		}})
		// The conflicts outlast the grace period, so a claim that falls through
		// to the cold path on a conflict would cold-start.
		until.Store(time.Now().Add(3 * testGracePeriod).UnixNano())
		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			cur := getClaim(g, ctx, c)
			g.Expect(condition(cur.Status.Conditions, vmv1alpha1.ClaimConditionBound).Reason).To(Equal(vmv1alpha1.ReasonWarm))
			g.Expect(cur.Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
		}).Should(Succeed())
		Expect(conflicts.Load()).To(BeNumerically(">", 1))
		cur := getClaim(Default, ctx, c)
		Expect(cur.Annotations).ToNot(HaveKey(vmv1alpha1.AnnotationColdStartName))
		Expect(claimedVMs(Default, ctx, ns)).To(HaveLen(1))
	})

	It("never writes Suspended over a desired PoweredOff (P1)", func() {
		readyPool("StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", func(c *vmv1alpha1.VirtualMachineClaim) { c.Spec.OperatingMode = vmv1alpha1.OperatingModeSuspended })
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) { g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseSuspended)) }).Should(Succeed())

		var violations, poweredOn atomic.Int32
		arm("claim", ns, faults{Patch: func(ctx context.Context, obj client.Object, next func() error) error {
			if vm, ok := obj.(*vmv1alpha1.VirtualMachine); ok {
				server := &vmv1alpha1.VirtualMachine{}
				if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(vm), server); err == nil &&
					server.Spec.PowerState == vmv1alpha1.PowerStateOff {
					switch vm.Spec.PowerState {
					case vmv1alpha1.PowerStateSuspended:
						violations.Add(1)
					case vmv1alpha1.PowerStateOn:
						poweredOn.Add(1)
					}
				}
			}
			return next()
		}})
		// A manual edit, which the claim restores.
		Eventually(func(g Gomega) {
			vm := boundVM(g, ctx, c)
			vm.Spec.PowerState = vmv1alpha1.PowerStateOff
			g.Expect(k8sClient.Update(ctx, vm)).To(Succeed())
		}).Should(Succeed())
		Eventually(func(g Gomega) {
			vm := boundVM(g, ctx, c)
			g.Expect(vm.Spec.PowerState).To(Equal(vmv1alpha1.PowerStateSuspended))
			g.Expect(vm.Status.PowerState).To(Equal(vmv1alpha1.PowerStateSuspended))
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseSuspended))
		}, "20s").Should(Succeed())
		Expect(violations.Load()).To(BeZero(), "Suspended was written over PoweredOff")
		Expect(poweredOn.Load()).To(BeNumerically(">", 0), "it powered on first")
	})

	It("keeps its finalizer while a machine it controls exists, even unlabelled (FR-4.10)", func() {
		readyPool("StubVirtualMachineTemplate", 1, nil)
		c := newClaim(ns, "c", "p", nil)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		var name string
		Eventually(func(g Gomega) {
			g.Expect(getClaim(g, ctx, c).Status.Phase).To(Equal(vmv1alpha1.ClaimPhaseRunning))
			name = boundVM(g, ctx, c).Name
		}).Should(Succeed())
		vm := &vmv1alpha1.VirtualMachine{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
		Expect(k8sClient.Patch(ctx, vm, client.RawPatch(types.MergePatchType,
			[]byte(fmt.Sprintf(`{"metadata":{"labels":{%q:null}}}`, vmv1alpha1.LabelClaim))))).To(Succeed())

		Expect(k8sClient.Delete(ctx, c)).To(Succeed())
		Eventually(func(g Gomega) {
			err := k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &vmv1alpha1.VirtualMachine{})
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the machine was deleted")
			g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, keyOf(c), &vmv1alpha1.VirtualMachineClaim{}))).To(BeTrue())
		}).Should(Succeed())
	})
})
