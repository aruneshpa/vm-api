// © Broadcom. All Rights Reserved.
// The term “Broadcom” refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package virtualmachine_test

import (
	"context"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

// These specs exercise the CRD's admission rules against a real API server.
// They also prove the CRD installs at all, which is where the API server
// enforces the CEL cost budget.
var _ = Describe("VirtualMachine admission", func() {
	var (
		ctx       context.Context
		namespace string
	)

	BeforeEach(func() {
		ctx = context.Background()
		namespace = newNamespace()
	})

	AfterEach(func() {
		_ = k8sClient.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})
	})

	newVM := func(mutate func(*vmv1alpha1.VirtualMachineSpec)) *vmv1alpha1.VirtualMachine {
		vm := &vmv1alpha1.VirtualMachine{
			ObjectMeta: metav1.ObjectMeta{Name: "vm-" + uuid.NewString(), Namespace: namespace},
			Spec: vmv1alpha1.VirtualMachineSpec{
				InfrastructureRef: vmv1alpha1.ObjectReference{
					APIGroup: "infrastructure.example.com", Kind: "Example", Name: "x",
				},
			},
		}
		mutate(&vm.Spec)
		return vm
	}
	image := &vmv1alpha1.ObjectReference{APIGroup: "cdi.kubevirt.io", Kind: "DataSource", Name: "img"}
	mem := resource.MustParse("2Gi")

	DescribeTable("rejects values that can never be valid",
		func(mutate func(*vmv1alpha1.VirtualMachineSpec), message string) {
			err := k8sClient.Create(ctx, newVM(mutate))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(message))
		},
		Entry("both instanceType.name and resources", func(s *vmv1alpha1.VirtualMachineSpec) {
			s.InstanceType = &vmv1alpha1.InstanceTypeSpec{Name: "small",
				Resources: &vmv1alpha1.ResourceSpec{CPUs: 2, Memory: &mem}}
		}, "exactly one of name or resources must be set"),
		Entry("empty instanceType", func(s *vmv1alpha1.VirtualMachineSpec) {
			s.InstanceType = &vmv1alpha1.InstanceTypeSpec{}
		}, "exactly one of name or resources must be set"),
		Entry("resources with only cpus", func(s *vmv1alpha1.VirtualMachineSpec) {
			s.InstanceType = &vmv1alpha1.InstanceTypeSpec{Resources: &vmv1alpha1.ResourceSpec{CPUs: 2}}
		}, "resources must set both cpus and memory"),
		Entry("a disk with two sources", func(s *vmv1alpha1.VirtualMachineSpec) {
			s.Disks = []vmv1alpha1.DiskSpec{{Name: "d", SizeGiB: ptr.To[int64](1),
				Source: vmv1alpha1.DiskSource{Image: image, Blank: true}}}
		}, "exactly one of image, snapshot, or blank must be set"),
		Entry("a disk with no source", func(s *vmv1alpha1.VirtualMachineSpec) {
			s.Disks = []vmv1alpha1.DiskSpec{{Name: "d", Source: vmv1alpha1.DiskSource{}}}
		}, "exactly one of image, snapshot, or blank must be set"),
		Entry("a blank data disk without a size", func(s *vmv1alpha1.VirtualMachineSpec) {
			s.Disks = []vmv1alpha1.DiskSpec{{Name: "d", Source: vmv1alpha1.DiskSource{Blank: true}}}
		}, "a blank disk must set sizeGiB"),
		Entry("a blank boot disk without a size", func(s *vmv1alpha1.VirtualMachineSpec) {
			s.BootDisk = &vmv1alpha1.BootDiskSpec{Source: vmv1alpha1.DiskSource{Blank: true}}
		}, "a blank disk must set sizeGiB"),
		Entry("secureBoot with BIOS firmware", func(s *vmv1alpha1.VirtualMachineSpec) {
			s.Firmware = &vmv1alpha1.FirmwareSpec{Type: vmv1alpha1.FirmwareTypeBIOS, SecureBoot: ptr.To(true)}
		}, "secureBoot cannot be enabled with BIOS firmware"),
		Entry("a malformed address", func(s *vmv1alpha1.VirtualMachineSpec) {
			s.Network = &vmv1alpha1.NetworkSpec{Interfaces: []vmv1alpha1.NetworkInterfaceSpec{{
				Name: "eth0", Addresses: []string{"not-an-ip"}}}}
		}, "each address must be an IP address"),
		Entry("an IPv6 gateway4", func(s *vmv1alpha1.VirtualMachineSpec) {
			s.Network = &vmv1alpha1.NetworkSpec{Interfaces: []vmv1alpha1.NetworkInterfaceSpec{{
				Name: "eth0", Gateway4: ptr.To("fd00::1")}}}
		}, "gateway4 must be an IPv4 address"),
		Entry("an IPv4 gateway6", func(s *vmv1alpha1.VirtualMachineSpec) {
			s.Network = &vmv1alpha1.NetworkSpec{Interfaces: []vmv1alpha1.NetworkInterfaceSpec{{
				Name: "eth0", Gateway6: ptr.To("10.0.0.1")}}}
		}, "gateway6 must be an IPv6 address"),
		Entry("more than 16 addresses", func(s *vmv1alpha1.VirtualMachineSpec) {
			addrs := make([]string, 17)
			for i := range addrs {
				addrs[i] = "10.0.0.1"
			}
			s.Network = &vmv1alpha1.NetworkSpec{Interfaces: []vmv1alpha1.NetworkInterfaceSpec{{
				Name: "eth0", Addresses: addrs}}}
		}, "must have at most 16 items"),
	)

	It("accepts a fully specified VM", func() {
		vm := newVM(func(s *vmv1alpha1.VirtualMachineSpec) {
			s.InstanceType = &vmv1alpha1.InstanceTypeSpec{Resources: &vmv1alpha1.ResourceSpec{CPUs: 2, Memory: &mem}}
			s.Firmware = &vmv1alpha1.FirmwareSpec{Type: vmv1alpha1.FirmwareTypeUEFI, SecureBoot: ptr.To(true), TPM: ptr.To(true)}
			s.BootDisk = &vmv1alpha1.BootDiskSpec{Source: vmv1alpha1.DiskSource{Image: image}, SizeGiB: ptr.To[int64](30)}
			s.Disks = []vmv1alpha1.DiskSpec{{Name: "data", Source: vmv1alpha1.DiskSource{Blank: true}, SizeGiB: ptr.To[int64](20)}}
			s.Network = &vmv1alpha1.NetworkSpec{Interfaces: []vmv1alpha1.NetworkInterfaceSpec{
				{Name: "primary"},
				{Name: "storage", Addresses: []string{"192.168.50.10/24", "fd00::10/64", "10.0.0.5"},
					Gateway4: ptr.To("192.168.50.1"), Gateway6: ptr.To("fd00::1")},
			}}
		})
		Expect(k8sClient.Create(ctx, vm)).To(Succeed())
	})

	It("accepts secureBoot with firmware type left to the image", func() {
		Expect(k8sClient.Create(ctx, newVM(func(s *vmv1alpha1.VirtualMachineSpec) {
			s.Firmware = &vmv1alpha1.FirmwareSpec{SecureBoot: ptr.To(true)}
		}))).To(Succeed())
	})

	It("accepts a blank boot disk with a size, for network boot", func() {
		Expect(k8sClient.Create(ctx, newVM(func(s *vmv1alpha1.VirtualMachineSpec) {
			s.BootDisk = &vmv1alpha1.BootDiskSpec{Source: vmv1alpha1.DiskSource{Blank: true}, SizeGiB: ptr.To[int64](10)}
		}))).To(Succeed())
	})

	Describe("firmware.type immutability", func() {
		It("may be set on an object that never had it", func() {
			vm := newVM(func(*vmv1alpha1.VirtualMachineSpec) {})
			Expect(k8sClient.Create(ctx, vm)).To(Succeed())
			vm.Spec.Firmware = &vmv1alpha1.FirmwareSpec{Type: vmv1alpha1.FirmwareTypeUEFI}
			Expect(k8sClient.Update(ctx, vm)).To(Succeed())
		})

		It("may not be changed", func() {
			vm := newVM(func(s *vmv1alpha1.VirtualMachineSpec) {
				s.Firmware = &vmv1alpha1.FirmwareSpec{Type: vmv1alpha1.FirmwareTypeUEFI}
			})
			Expect(k8sClient.Create(ctx, vm)).To(Succeed())
			vm.Spec.Firmware.Type = vmv1alpha1.FirmwareTypeBIOS
			err := k8sClient.Update(ctx, vm)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("firmware.type is immutable once set"))
		})

		It("may not be removed, so it cannot be re-set to something else", func() {
			vm := newVM(func(s *vmv1alpha1.VirtualMachineSpec) {
				s.Firmware = &vmv1alpha1.FirmwareSpec{Type: vmv1alpha1.FirmwareTypeUEFI}
			})
			Expect(k8sClient.Create(ctx, vm)).To(Succeed())
			vm.Spec.Firmware = nil
			err := k8sClient.Update(ctx, vm)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("firmware.type is immutable once set"))
		})

		It("leaves secureBoot mutable", func() {
			vm := newVM(func(s *vmv1alpha1.VirtualMachineSpec) {
				s.Firmware = &vmv1alpha1.FirmwareSpec{Type: vmv1alpha1.FirmwareTypeUEFI, SecureBoot: ptr.To(false)}
			})
			Expect(k8sClient.Create(ctx, vm)).To(Succeed())
			vm.Spec.Firmware.SecureBoot = ptr.To(true)
			Expect(k8sClient.Update(ctx, vm)).To(Succeed())
		})
	})
})
