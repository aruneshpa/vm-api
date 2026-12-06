// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Command crdstrip removes transition rules (CEL rules that reference oldSelf)
// from the inline machine template of a generated CRD.
//
// A VirtualMachineWarmPool embeds VirtualMachineSpec as spec.template.spec.
// Its transition rules -- infrastructureRef and disk sources are immutable,
// sizes only grow -- govern a VirtualMachine over its life. Carried into the
// pool's schema they would freeze the pool's template, which is meant to be
// freely editable (spec 004 FR-1.4, spec 003 FR-5). controller-gen cannot omit
// a type's markers where that type is embedded, so this step runs after it.
//
// Usage: crdstrip <crd.yaml>...
//
// It rewrites each file in place, touching only x-kubernetes-validations
// items in the subtree rooted at properties.spec.properties.template of every
// version, including that node itself. It edits the text rather than
// re-marshalling, so the rest of controller-gen's output is byte-for-byte
// unchanged. It is idempotent.
package main

import (
	"bytes"
	"fmt"
	"os"
	"strings"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: crdstrip <crd.yaml>...")
		os.Exit(2)
	}
	for _, path := range os.Args[1:] {
		in, err := os.ReadFile(path)
		if err != nil {
			fail(err)
		}
		out, stripped, err := Strip(in)
		if err != nil {
			fail(fmt.Errorf("%s: %w", path, err))
		}
		if !bytes.Equal(in, out) {
			if err := os.WriteFile(path, out, 0o644); err != nil { //nolint:gosec // a generated manifest
				fail(err)
			}
		}
		fmt.Fprintf(os.Stderr, "crdstrip: %s: %d transition rule(s) removed from spec.template\n",
			path, len(stripped))
	}
}

// templatePath is the key path, below a version entry, of the subtree whose
// transition rules are removed.
var templatePath = []string{"schema", "openAPIV3Schema", "properties", "spec", "properties", "template"}

// Strip removes oldSelf rules under spec.template of every version of the CRD
// in doc. It returns the rewritten document and the rules it removed, in
// document order.
func Strip(doc []byte) ([]byte, []string, error) {
	lines := strings.SplitAfter(string(doc), "\n")
	keep := make([]bool, len(lines))
	for i := range keep {
		keep[i] = true
	}
	var stripped []string

	// Track the mapping-key path of each line by indentation.
	var stack []frame
	inTemplate := -1 // indent of the template key while inside its subtree

	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], "\n")
		trimmed := strings.TrimLeft(line, " ")
		if trimmed == "" || trimmed == "---" {
			continue
		}
		indent := len(line) - len(trimmed)
		// A list item "- key: v" opens a mapping whose keys sit at indent+2.
		itemOffset := 0
		if strings.HasPrefix(trimmed, "- ") {
			itemOffset = 2
			trimmed = trimmed[2:]
		}
		keyIndent := indent + itemOffset
		for len(stack) > 0 && stack[len(stack)-1].indent >= keyIndent {
			stack = stack[:len(stack)-1]
		}
		if inTemplate >= 0 && keyIndent <= inTemplate {
			inTemplate = -1
		}
		key, _, isKey := strings.Cut(trimmed, ":")
		if !isKey || strings.ContainsAny(key, " \"'") {
			continue // a continuation of a multi-line scalar
		}
		stack = append(stack, frame{keyIndent, key})

		if inTemplate < 0 && pathEndsWith(stack, templatePath) {
			inTemplate = keyIndent
			continue
		}
		if inTemplate < 0 || key != "x-kubernetes-validations" || itemOffset != 0 {
			continue
		}

		// The list's items start with "- " at the key's own indent.
		listIndent := keyIndent
		end := i + 1
		var items [][2]int // [start, end) line ranges
		for end < len(lines) {
			l := strings.TrimRight(lines[end], "\n")
			t := strings.TrimLeft(l, " ")
			ind := len(l) - len(t)
			if t != "" && ind == listIndent && strings.HasPrefix(t, "- ") {
				items = append(items, [2]int{end, end + 1})
			} else if t != "" && ind > listIndent && len(items) > 0 {
				items[len(items)-1][1] = end + 1
			} else {
				break
			}
			end++
		}
		removed := 0
		for _, it := range items {
			rule := ruleOf(lines[it[0]:it[1]])
			if strings.Contains(rule, "oldSelf") {
				stripped = append(stripped, rule)
				for j := it[0]; j < it[1]; j++ {
					keep[j] = false
				}
				removed++
			}
		}
		if removed > 0 && removed == len(items) {
			keep[i] = false // the now-empty key itself
		}
		i = end - 1
	}

	if len(stripped) == 0 {
		return doc, nil, nil
	}
	var b strings.Builder
	for i, l := range lines {
		if keep[i] {
			b.WriteString(l)
		}
	}
	return []byte(b.String()), stripped, nil
}

// ruleOf returns the rule of one x-kubernetes-validations item, joining a
// value that controller-gen folded across lines.
func ruleOf(item []string) string {
	var parts []string
	in := false
	ruleIndent := 0
	for _, raw := range item {
		l := strings.TrimRight(raw, "\n")
		t := strings.TrimLeft(l, " ")
		ind := len(l) - len(t)
		t = strings.TrimPrefix(t, "- ")
		if strings.HasPrefix(t, "rule:") {
			in, ruleIndent = true, ind
			parts = append(parts, strings.TrimSpace(strings.TrimPrefix(t, "rule:")))
			continue
		}
		if in && ind > ruleIndent {
			parts = append(parts, strings.TrimSpace(t))
			continue
		}
		in = false
	}
	return strings.Join(parts, " ")
}

// frame is one mapping key on the path to the current line.
type frame struct {
	indent int
	key    string
}

func pathEndsWith(stack []frame, suffix []string) bool {
	if len(stack) < len(suffix) {
		return false
	}
	off := len(stack) - len(suffix)
	for i, k := range suffix {
		if stack[off+i].key != k {
			return false
		}
	}
	return true
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "crdstrip:", err)
	os.Exit(1)
}
