// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package claim

import (
	"testing"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

func TestRankPrefersCurrentTemplateOverSpeed(t *testing.T) {
	member := func(hash string, ps vmv1alpha1.PowerState) *vmv1alpha1.VirtualMachine {
		vm := &vmv1alpha1.VirtualMachine{}
		vm.Labels = map[string]string{vmv1alpha1.LabelWarmPoolTemplateHash: hash}
		vm.Status.PowerState = ps
		return vm
	}
	order := []*vmv1alpha1.VirtualMachine{
		member("h", vmv1alpha1.PowerStateOn),
		member("h", vmv1alpha1.PowerStateSuspended),
		member("old", vmv1alpha1.PowerStateOn),
		member("old", vmv1alpha1.PowerStateSuspended),
	}
	for i := 1; i < len(order); i++ {
		if rank(order[i-1], "h", false) >= rank(order[i], "h", false) {
			t.Fatalf("candidate %d does not outrank candidate %d", i-1, i)
		}
	}
}
