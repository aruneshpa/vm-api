// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

var bases = filepath.Join("..", "..", "..", "config", "crd", "bases")

// wantStripped is the exact set of VirtualMachineSpec transition rules. If a
// type change adds, removes, or edits one, this list must be updated
// deliberately: a rule that mixes oldSelf with other logic would lose that
// other logic when stripped, and must be split first.
var wantStripped = []string{
	"!has(oldSelf.firmware) || !has(oldSelf.firmware.type) || (has(self.firmware) && has(self.firmware.type) && self.firmware.type == oldSelf.firmware.type)",
	"self == oldSelf", // infrastructureRef
	"self == oldSelf", // bootDisk.source
	"self == oldSelf", // bootDisk.storageClassName
	"self == oldSelf", // disks[].source
	"self == oldSelf", // disks[].storageClassName
	"self == oldSelf", // network.hostName
	"self >= oldSelf", // bootDisk.sizeGiB
	"self >= oldSelf", // disks[].sizeGiB
}

// TestVirtualMachineSpecTransitionRules pins the rules that the pool's
// template must lose, read from the VirtualMachine CRD's own spec.
func TestVirtualMachineSpecTransitionRules(t *testing.T) {
	vm := load(t, "vm-api.io_virtualmachines.yaml")
	var got []string
	collect(vm.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"], func(r apiextensionsv1.ValidationRule) {
		if strings.Contains(r.Rule, "oldSelf") {
			got = append(got, r.Rule)
		}
	})
	sort.Strings(got)
	want := append([]string(nil), wantStripped...)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("VirtualMachineSpec transition rules changed:\n got %q\nwant %q", got, want)
	}
}

// TestPoolTemplate checks the committed pool CRD against the VirtualMachine
// CRD: its template.spec carries every non-transition rule of
// VirtualMachineSpec and none of its transition rules.
func TestPoolTemplate(t *testing.T) {
	vm := load(t, "vm-api.io_virtualmachines.yaml")
	pool := load(t, "vm-api.io_virtualmachinewarmpools.yaml")
	tmpl := pool.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["template"]

	var transition int
	collect(tmpl, func(r apiextensionsv1.ValidationRule) {
		if strings.Contains(r.Rule, "oldSelf") {
			transition++
		}
	})
	if transition != 0 {
		t.Fatalf("pool template still has %d transition rule(s)", transition)
	}

	var vmRules, tmplRules []string
	collect(vm.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"], func(r apiextensionsv1.ValidationRule) {
		if !strings.Contains(r.Rule, "oldSelf") {
			vmRules = append(vmRules, r.Rule)
		}
	})
	collect(tmpl.Properties["spec"], func(r apiextensionsv1.ValidationRule) { tmplRules = append(tmplRules, r.Rule) })
	sort.Strings(vmRules)
	sort.Strings(tmplRules)
	if !reflect.DeepEqual(vmRules, tmplRules) {
		t.Fatalf("pool template.spec rules differ from VirtualMachineSpec's non-transition rules:\n got %q\nwant %q",
			tmplRules, vmRules)
	}
}

// TestStripIsTextual checks that stripping changes nothing but the removed
// items, and is idempotent: stripping the committed file is a no-op.
func TestStripIsTextual(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join(bases, "vm-api.io_virtualmachinewarmpools.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	out, stripped, err := Strip(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(stripped) != 0 || string(out) != string(doc) {
		t.Fatalf("committed pool CRD is not stripped (or Strip is not idempotent): %d rule(s) removed", len(stripped))
	}
}

// TestStripFixture covers the shapes controller-gen emits: a list with a
// mixed set of rules, a folded rule, a list whose every item goes, and rules
// outside the template that must stay.
func TestStripFixture(t *testing.T) {
	in := `---
spec:
  versions:
  - name: v1alpha1
    schema:
      openAPIV3Schema:
        properties:
          spec:
            properties:
              other:
                type: string
                x-kubernetes-validations:
                - rule: self == oldSelf
              template:
                properties:
                  a:
                    type: integer
                    x-kubernetes-validations:
                    - message: keep
                      rule: self > 0
                    - message: drop
                      rule: self >= oldSelf
                  b:
                    type: string
                    x-kubernetes-validations:
                    - message: drop
                      rule: '!has(oldSelf.x) || (has(self.x)
                        && self.x == oldSelf.x)'
                x-kubernetes-validations:
                - rule: self == oldSelf
            type: object
`
	want := `---
spec:
  versions:
  - name: v1alpha1
    schema:
      openAPIV3Schema:
        properties:
          spec:
            properties:
              other:
                type: string
                x-kubernetes-validations:
                - rule: self == oldSelf
              template:
                properties:
                  a:
                    type: integer
                    x-kubernetes-validations:
                    - message: keep
                      rule: self > 0
                  b:
                    type: string
            type: object
`
	out, stripped, err := Strip([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	if len(stripped) != 3 {
		t.Fatalf("stripped %d rules, want 3: %q", len(stripped), stripped)
	}
}

func load(t *testing.T, name string) *apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(bases, name))
	if err != nil {
		t.Fatal(err)
	}
	crd := &apiextensionsv1.CustomResourceDefinition{}
	if err := yaml.Unmarshal(b, crd); err != nil {
		t.Fatal(err)
	}
	return crd
}

func collect(s apiextensionsv1.JSONSchemaProps, f func(apiextensionsv1.ValidationRule)) {
	for _, r := range s.XValidations {
		f(r)
	}
	for _, p := range s.Properties {
		collect(p, f)
	}
	if s.Items != nil && s.Items.Schema != nil {
		collect(*s.Items.Schema, f)
	}
	if s.AdditionalProperties != nil && s.AdditionalProperties.Schema != nil {
		collect(*s.AdditionalProperties.Schema, f)
	}
}
