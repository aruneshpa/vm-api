// © Broadcom. All Rights Reserved.
// The term “Broadcom” refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package virtualmachine

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

func TestMayDeleteProvider(t *testing.T) {
	vm := &vmv1alpha1.VirtualMachine{ObjectMeta: metav1.ObjectMeta{Name: "vm", UID: types.UID("vm-uid")}}
	yes := true

	controlledBy := func(uid string) []metav1.OwnerReference {
		return []metav1.OwnerReference{{
			APIVersion: vmv1alpha1.GroupVersion.String(), Kind: "VirtualMachine",
			Name: "vm", UID: types.UID(uid), Controller: &yes,
		}}
	}

	cases := []struct {
		name   string
		linked bool
		owners []metav1.OwnerReference
		want   bool
	}{
		{name: "controlled by this VM", linked: true, owners: controlledBy("vm-uid"), want: true},
		{name: "controlled by this VM but backlink removed", linked: false, owners: controlledBy("vm-uid"), want: true},
		{name: "linked, not yet adopted", linked: true, want: true},
		{name: "unlinked and unowned (mistyped reference)", linked: false, want: false},
		{name: "linked but controlled by a same-named predecessor", linked: true, owners: controlledBy("old-uid"), want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &unstructured.Unstructured{}
			if tc.linked {
				p.SetAnnotations(map[string]string{annotationKey: vm.Name})
			}
			p.SetOwnerReferences(tc.owners)
			if got := mayDeleteProvider(vm, p); got != tc.want {
				t.Fatalf("mayDeleteProvider() = %v, want %v", got, tc.want)
			}
		})
	}
}
