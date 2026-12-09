// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package warmpool_test

import (
	"context"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

// Admission rules of the pool and claim CRDs, against a real API server
// (spec 004 FR-1.3, FR-1.4, FR-2.4, FR-3.1, FR-3.1a, T010, T011).
var _ = Describe("Warm pool and claim admission", func() {
	var (
		ctx context.Context
		ns  string
	)
	BeforeEach(func() {
		ctx = context.Background()
		ns = newNamespace()
	})

	image := func(name string) vmv1alpha1.DiskSource {
		return vmv1alpha1.DiskSource{Image: &vmv1alpha1.ObjectReference{APIGroup: "cdi.kubevirt.io", Kind: "DataSource", Name: name}}
	}
	newPool := func(name string, mutate func(*vmv1alpha1.VirtualMachineTemplateSpec)) *vmv1alpha1.VirtualMachineWarmPool {
		p := &vmv1alpha1.VirtualMachineWarmPool{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: vmv1alpha1.VirtualMachineWarmPoolSpec{
				Template: vmv1alpha1.VirtualMachineTemplateSpec{
					Spec: vmv1alpha1.VirtualMachineSpec{
						InfrastructureRef: vmv1alpha1.ObjectReference{
							APIGroup: stubGroup, Kind: "StubVirtualMachineTemplate", Name: "t",
						},
						BootDisk: &vmv1alpha1.BootDiskSpec{Source: image("fedora"), SizeGiB: ptr.To[int64](10)},
						Disks:    []vmv1alpha1.DiskSpec{{Name: "data", Source: image("data"), SizeGiB: ptr.To[int64](5)}},
					},
				},
			},
		}
		if mutate != nil {
			mutate(&p.Spec.Template)
		}
		return p
	}

	DescribeTable("rejects a template that would collide across members or take power",
		func(mutate func(*vmv1alpha1.VirtualMachineTemplateSpec), message string) {
			err := k8sClient.Create(ctx, newPool("p", mutate))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(message))
		},
		Entry("a host name", func(t *vmv1alpha1.VirtualMachineTemplateSpec) {
			t.Spec.Network = &vmv1alpha1.NetworkSpec{HostName: ptr.To("web")}
		}, "hostName must be empty"),
		Entry("a static address", func(t *vmv1alpha1.VirtualMachineTemplateSpec) {
			t.Spec.Network = &vmv1alpha1.NetworkSpec{Interfaces: []vmv1alpha1.NetworkInterfaceSpec{
				{Name: "primary", Addresses: []string{"10.0.0.5/24"}},
			}}
		}, "addresses must be empty"),
		Entry("a non-default power state", func(t *vmv1alpha1.VirtualMachineTemplateSpec) {
			t.Spec.PowerState = vmv1alpha1.PowerStateSuspended
		}, "powerState must be PoweredOn"),
		Entry("a reserved label", func(t *vmv1alpha1.VirtualMachineTemplateSpec) {
			t.Metadata.Labels = map[string]string{"vm-api.io/warm-pool": "x"}
		}, "reserved vm-api.io/ prefix"),
		Entry("a reserved annotation", func(t *vmv1alpha1.VirtualMachineTemplateSpec) {
			t.Metadata.Annotations = map[string]string{"vm-api.io/claim": "x"}
		}, "reserved vm-api.io/ prefix"),
	)

	It("still applies VirtualMachineSpec's non-transition rules to the template", func() {
		err := k8sClient.Create(ctx, newPool("p", func(t *vmv1alpha1.VirtualMachineTemplateSpec) {
			t.Spec.BootDisk.Source = vmv1alpha1.DiskSource{}
		}))
		Expect(err).To(MatchError(ContainSubstring("exactly one of image, snapshot, or blank")))
	})

	It("rejects a pool name longer than 57 characters", func() {
		err := k8sClient.Create(ctx, newPool(strings.Repeat("p", 58), nil))
		Expect(err).To(MatchError(ContainSubstring("at most 57 characters")))
		Expect(k8sClient.Create(ctx, newPool(strings.Repeat("p", 57), nil))).To(Succeed())
	})

	DescribeTable("bounds maxMemberAge from below",
		func(age string, ok bool) {
			pool := newPool("p-"+strings.ToLower(age), nil)
			d := mustDuration(age)
			pool.Spec.MaxMemberAge = &d
			err := k8sClient.Create(ctx, pool)
			if ok {
				Expect(err).ToNot(HaveOccurred())
			} else {
				Expect(err).To(MatchError(ContainSubstring("maxMemberAge must be at least 10m")))
			}
		},
		Entry("10m", "10m", true),
		Entry("24h", "24h", true),
		Entry("5m", "5m", false),
	)

	It("accepts edits to the template that a VirtualMachine would refuse (FR-1.4)", func() {
		pool := newPool("p", nil)
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())

		// The controllers write these objects too: retry only on conflicts,
		// so an admission rejection still fails the update.
		update := func(obj client.Object, mutate func()) error {
			return retry.RetryOnConflict(retry.DefaultRetry, func() error {
				if err := k8sClient.Get(ctx, keyOf(obj), obj); err != nil {
					return err
				}
				mutate()
				return k8sClient.Update(ctx, obj)
			})
		}
		Expect(update(pool, func() {
			pool.Spec.Template.Spec.BootDisk.Source = image("ubuntu")
			pool.Spec.Template.Spec.BootDisk.SizeGiB = ptr.To[int64](5) // shrink
			pool.Spec.Template.Spec.Disks[0].Source = image("other")
			pool.Spec.Template.Spec.InfrastructureRef.Name = "t-v2"
			pool.Spec.Template.Spec.Firmware = &vmv1alpha1.FirmwareSpec{Type: vmv1alpha1.FirmwareTypeUEFI}
		})).To(Succeed())
		Expect(update(pool, func() { pool.Spec.Template.Spec.Firmware.Type = vmv1alpha1.FirmwareTypeBIOS })).To(Succeed())

		// The same edits stay refused on a VirtualMachine.
		vm := &vmv1alpha1.VirtualMachine{
			ObjectMeta: metav1.ObjectMeta{Name: "vm", Namespace: ns},
			Spec: vmv1alpha1.VirtualMachineSpec{
				InfrastructureRef: vmv1alpha1.ObjectReference{APIGroup: stubGroup, Kind: "StubVirtualMachine", Name: "vm"},
				BootDisk:          &vmv1alpha1.BootDiskSpec{Source: image("fedora"), SizeGiB: ptr.To[int64](10)},
			},
		}
		Expect(k8sClient.Create(ctx, vm)).To(Succeed())
		Expect(update(vm, func() { vm.Spec.BootDisk.Source = image("ubuntu") })).To(MatchError(ContainSubstring("immutable")))
	})

	Describe("claims", func() {
		newClaim := func(name string) *vmv1alpha1.VirtualMachineClaim {
			return &vmv1alpha1.VirtualMachineClaim{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
				Spec:       vmv1alpha1.VirtualMachineClaimSpec{PoolRef: vmv1alpha1.VirtualMachineWarmPoolReference{Name: "p"}},
			}
		}

		It("defaults the mode and fallback", func() {
			c := newClaim("c")
			Expect(k8sClient.Create(ctx, c)).To(Succeed())
			Expect(c.Spec.OperatingMode).To(Equal(vmv1alpha1.OperatingModeRunning))
			Expect(c.Spec.SuspendFallback).To(Equal(vmv1alpha1.SuspendFallbackPowerOff))
		})

		It("rejects a name longer than 63 characters", func() {
			Expect(k8sClient.Create(ctx, newClaim(strings.Repeat("c", 64)))).To(
				MatchError(ContainSubstring("at most 63 characters")))
		})

		It("keeps poolRef immutable", func() {
			c := newClaim("c")
			Expect(k8sClient.Create(ctx, c)).To(Succeed())
			c.Spec.PoolRef.Name = "other"
			Expect(k8sClient.Update(ctx, c)).To(MatchError(ContainSubstring("poolRef is immutable")))
		})

		DescribeTable("validates idle.timeout",
			func(timeout string, ok bool) {
				c := newClaim("c")
				c.Spec.Idle = &vmv1alpha1.IdlePolicy{Timeout: mustDuration(timeout)}
				err := k8sClient.Create(ctx, c)
				if ok {
					Expect(err).ToNot(HaveOccurred())
				} else {
					Expect(err).To(MatchError(ContainSubstring("at least 10s")))
				}
			},
			Entry("10s", "10s", true),
			Entry("5m", "5m0s", true),
			Entry("9s", "9s", false),
		)

		It("sets status.virtualMachineName once (FR-3.1)", func() {
			// The claim controller writes this claim too, so use patches that
			// carry no resourceVersion and cannot conflict.
			c := newClaim("c")
			Expect(k8sClient.Create(ctx, c)).To(Succeed())
			setName := func(name string) error {
				cur := &vmv1alpha1.VirtualMachineClaim{}
				Expect(k8sClient.Get(ctx, keyOf(c), cur)).To(Succeed())
				patch := client.MergeFrom(cur.DeepCopy())
				cur.Status.VirtualMachineName = name
				if name == "" {
					// A merge patch drops an empty omitempty field; send null explicitly.
					return k8sClient.Status().Patch(ctx, cur, client.RawPatch(types.MergePatchType,
						[]byte(`{"status":{"virtualMachineName":null}}`)))
				}
				return k8sClient.Status().Patch(ctx, cur, patch)
			}
			Expect(setName("vm-a")).To(Succeed())
			Expect(setName("vm-b")).To(MatchError(ContainSubstring("set once")))
			Expect(setName("")).To(MatchError(ContainSubstring("set once")))
		})

		It("keeps status.virtualMachineName when status is removed whole (FR-3.1, F7)", func() {
			c := newClaim("c")
			Expect(k8sClient.Create(ctx, c)).To(Succeed())
			Expect(k8sClient.Status().Patch(ctx, c, client.RawPatch(types.MergePatchType,
				[]byte(`{"status":{"virtualMachineName":"vm-a"}}`)))).To(Succeed())
			Expect(k8sClient.Status().Patch(ctx, c, client.RawPatch(types.MergePatchType,
				[]byte(`{"status":null}`)))).To(MatchError(ContainSubstring("set once")))
			cur := &vmv1alpha1.VirtualMachineClaim{}
			Expect(k8sClient.Get(ctx, keyOf(c), cur)).To(Succeed())
			Expect(cur.Status.VirtualMachineName).To(Equal("vm-a"))
		})
	})
})
