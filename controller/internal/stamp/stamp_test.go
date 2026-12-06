// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package stamp

import (
	"regexp"
	"strings"
	"testing"
	"time"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

func TestName(t *testing.T) {
	re := regexp.MustCompile(`^p-[a-z0-9]{5}$`)
	seen := map[string]bool{}
	for range 200 {
		n := Name("p")
		if !re.MatchString(n) {
			t.Fatalf("bad name %q", n)
		}
		seen[n] = true
	}
	if len(seen) < 190 {
		t.Fatalf("names are not random enough: %d distinct of 200", len(seen))
	}
	if got := len(Name(strings.Repeat("x", 57))); got != 63 {
		t.Fatalf("name of a 57-character prefix has %d characters, want 63", got)
	}
}

func TestHash(t *testing.T) {
	a := &vmv1alpha1.VirtualMachineTemplateSpec{
		Metadata: vmv1alpha1.TemplateMetadata{Labels: map[string]string{"a": "1", "b": "2", "c": "3"}},
		Spec:     vmv1alpha1.VirtualMachineSpec{Tags: map[string]string{"x": "1", "y": "2"}},
	}
	h := Hash(a)
	if !regexp.MustCompile(`^[a-z2-7]{10}$`).MatchString(h) {
		t.Fatalf("hash %q is not 10 lowercase base32 characters", h)
	}
	for range 50 { // map iteration order varies between runs of the loop
		if Hash(a.DeepCopy()) != h {
			t.Fatal("hash is not stable")
		}
	}
	b := a.DeepCopy()
	b.Spec.Tags["y"] = "3"
	if Hash(b) == h {
		t.Fatal("hash did not change with the template")
	}
	c := a.DeepCopy()
	c.Spec.InfrastructureRef.Name = "other-template"
	if Hash(c) == h {
		t.Fatal("hash does not cover the provider template reference")
	}
}

func TestExpectations(t *testing.T) {
	now := time.Unix(0, 0)
	e := NewExpectations()
	e.now = func() time.Time { return now }

	e.Expect("ns/p", "p-1", "p-2")
	if got := len(e.Pending("ns/p")); got != 2 {
		t.Fatalf("pending = %d, want 2", got)
	}
	e.Observe("ns/p", "p-1")
	if got := e.Pending("ns/p"); len(got) != 1 || got[0] != "p-2" {
		t.Fatalf("pending = %v, want [p-2]", got)
	}
	now = now.Add(DefaultExpectationsTTL + time.Second)
	if got := len(e.Pending("ns/p")); got != 0 {
		t.Fatalf("pending after TTL = %d, want 0", got)
	}
	e.Expect("ns/q", "q-1")
	e.Forget("ns/q")
	if got := len(e.Pending("ns/q")); got != 0 {
		t.Fatalf("pending after Forget = %d, want 0", got)
	}
}

func TestStampedFrom(t *testing.T) {
	vm := &vmv1alpha1.VirtualMachine{}
	vm.Annotations = map[string]string{vmv1alpha1.AnnotationStampedFrom: "g.example.com/KindTemplate/t1"}
	ref, ok := StampedFrom(vm)
	if !ok || ref.APIGroup != "g.example.com" || ref.Kind != "KindTemplate" || ref.Name != "t1" {
		t.Fatalf("got %+v %v", ref, ok)
	}
	vm.Annotations[vmv1alpha1.AnnotationStampedFrom] = "bad"
	if _, ok := StampedFrom(vm); ok {
		t.Fatal("parsed a malformed annotation")
	}
}
