// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package warmpool

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

func agedMembers(names ...string) []*vmv1alpha1.VirtualMachine {
	out := make([]*vmv1alpha1.VirtualMachine, 0, len(names))
	for _, n := range names {
		vm := &vmv1alpha1.VirtualMachine{}
		vm.Name = n
		out = append(out, vm)
	}
	return out
}

func TestPlanAgingMakeBeforeBreak(t *testing.T) {
	cases := []struct {
		name                    string
		want, fresh, freshReady int
		aged                    []string // oldest first
		create, scaleDown       int
		retire                  []string
	}{
		{name: "no aging, fill", want: 3, fresh: 1, freshReady: 1, create: 2},
		{name: "no aging, scale down", want: 1, fresh: 3, freshReady: 3, scaleDown: 2},
		{name: "steady", want: 2, fresh: 2, freshReady: 2},
		{name: "all aged: replace first, keep all as cover", want: 2, aged: []string{"a", "b"}, create: 2},
		{name: "replacements booting: still covered", want: 2, fresh: 2, aged: []string{"a", "b"}},
		{name: "one replacement ready: retire the oldest", want: 2, fresh: 2, freshReady: 1, aged: []string{"a", "b"}, retire: []string{"a"}},
		{name: "replacements ready: retire all", want: 2, fresh: 2, freshReady: 2, aged: []string{"a", "b"}, retire: []string{"a", "b"}},
		{name: "scaled to zero: retire aged too", want: 0, aged: []string{"a"}, retire: []string{"a"}},
		{name: "surplus fresh and aged", want: 1, fresh: 2, freshReady: 2, aged: []string{"a"}, scaleDown: 1, retire: []string{"a"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := planAging(c.want, c.fresh, c.freshReady, agedMembers(c.aged...))
			var retired []string
			for _, vm := range p.retire {
				retired = append(retired, vm.Name)
			}
			if p.create != c.create || p.scaleDown != c.scaleDown || len(retired) != len(c.retire) {
				t.Fatalf("got create=%d scaleDown=%d retire=%v, want create=%d scaleDown=%d retire=%v",
					p.create, p.scaleDown, retired, c.create, c.scaleDown, c.retire)
			}
			for i := range retired {
				if retired[i] != c.retire[i] {
					t.Fatalf("retire=%v, want %v", retired, c.retire)
				}
			}
		})
	}
}

func TestAged(t *testing.T) {
	now := time.Now()
	pool := &vmv1alpha1.VirtualMachineWarmPool{}
	vm := &vmv1alpha1.VirtualMachine{}
	vm.CreationTimestamp = metav1.NewTime(now.Add(-2 * time.Hour))
	if Aged(pool, vm, now) {
		t.Fatal("aged without maxMemberAge")
	}
	pool.Spec.MaxMemberAge = &metav1.Duration{Duration: time.Hour}
	if !Aged(pool, vm, now) {
		t.Fatal("not aged two hours in, with maxMemberAge 1h")
	}
	pool.Spec.MaxMemberAge.Duration = 3 * time.Hour
	if Aged(pool, vm, now) {
		t.Fatal("aged two hours in, with maxMemberAge 3h")
	}
}
