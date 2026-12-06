// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Command powerbench measures the latency of a vm-api.io VirtualMachine
// power-state round trip, hop by hop. It patches spec.powerState on an
// existing, running VM, then timestamps when each layer observes the change:
//
//	ack       the API server acknowledged the patch
//	provider  the provider object's status.powerState reached the target
//	platform  the platform object reached the target (KubeVirt: the VMI's
//	          Paused condition), when -platform-resource is set
//	generic   the generic VM's status.powerState reached the target
//
// Every duration is measured from just before the patch is sent. It is a
// spec 004 Phase 0 tool (SC-5), not part of the shipped controller.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
)

var vmGVR = schema.GroupVersionResource{Group: "vm-api.io", Version: "v1alpha1", Resource: "virtualmachines"}

type hop struct {
	name string
	gvr  schema.GroupVersionResource
	// name of the object, or empty with a label selector
	object   string
	selector string
	reached  func(u *unstructured.Unstructured, target string) bool
}

func main() {
	var (
		kubeconfig = flag.String("kubeconfig", os.Getenv("KUBECONFIG"), "kubeconfig path")
		namespace  = flag.String("namespace", "default", "namespace of the VM")
		vmName     = flag.String("vm", "", "name of a running vm-api.io VirtualMachine")
		iterations = flag.Int("iterations", 20, "suspend/resume round trips")
		settle     = flag.Duration("settle", 2*time.Second, "pause between operations")
		timeout    = flag.Duration("timeout", 3*time.Minute, "per-operation timeout")
		platform   = flag.String("platform-resource", "kubevirt.io/v1/virtualmachineinstances",
			"group/version/resource of the platform object, or empty to skip")
		platformSel = flag.String("platform-selector", "",
			"label selector for the platform object (default: infrastructure.kubevirt.vm-api.io/machine=<provider name>)")
	)
	flag.Parse()
	if *vmName == "" {
		fmt.Fprintln(os.Stderr, "-vm is required")
		os.Exit(2)
	}

	cfg, err := clientcmd.BuildConfigFromFlags("", *kubeconfig)
	must(err)
	dc, err := dynamic.NewForConfig(cfg)
	must(err)
	ctx := context.Background()

	vm, err := dc.Resource(vmGVR).Namespace(*namespace).Get(ctx, *vmName, metav1.GetOptions{})
	must(err)
	ref, _, _ := unstructured.NestedStringMap(vm.Object, "spec", "infrastructureRef")
	providerGVR, err := resolveGVR(ref["apiGroup"], ref["kind"])
	must(err)

	hops := []hop{
		{name: "provider", gvr: providerGVR, object: ref["name"], reached: statusPower},
	}
	if *platform != "" {
		parts := strings.Split(*platform, "/")
		if len(parts) != 3 {
			must(fmt.Errorf("-platform-resource must be group/version/resource"))
		}
		sel := *platformSel
		if sel == "" {
			sel = "infrastructure.kubevirt.vm-api.io/machine=" + ref["name"]
		}
		hops = append(hops, hop{name: "platform",
			gvr:      schema.GroupVersionResource{Group: parts[0], Version: parts[1], Resource: parts[2]},
			selector: sel, reached: vmiPaused})
	}
	hops = append(hops, hop{name: "generic", gvr: vmGVR, object: *vmName, reached: statusPower})

	results := map[string]map[string][]time.Duration{} // target -> hop -> samples
	for i := 0; i < *iterations; i++ {
		for _, target := range []string{"Suspended", "PoweredOn"} {
			d, err := measure(ctx, dc, *namespace, *vmName, target, hops, *timeout)
			if err != nil {
				fmt.Fprintf(os.Stderr, "iteration %d %s: %v\n", i, target, err)
				os.Exit(1)
			}
			if results[target] == nil {
				results[target] = map[string][]time.Duration{}
			}
			for k, v := range d {
				results[target][k] = append(results[target][k], v)
			}
			fmt.Fprintf(os.Stderr, "iteration %d %-9s %v\n", i, target, d)
			time.Sleep(*settle)
		}
	}

	order := []string{"ack"}
	for _, h := range hops {
		order = append(order, h.name)
	}
	fmt.Printf("| Operation | Hop | n | p50 | p90 | p99 | max |\n|---|---|---|---|---|---|---|\n")
	for _, target := range []string{"Suspended", "PoweredOn"} {
		op := map[string]string{"Suspended": "suspend", "PoweredOn": "resume"}[target]
		for _, h := range order {
			s := results[target][h]
			sort.Slice(s, func(a, b int) bool { return s[a] < s[b] })
			fmt.Printf("| %s | %s | %d | %s | %s | %s | %s |\n", op, h, len(s),
				pct(s, 50), pct(s, 90), pct(s, 99), pct(s, 100))
		}
	}
}

// measure opens one watch per hop before patching, so that no event is missed,
// then patches spec.powerState and waits until every hop has reached target.
func measure(ctx context.Context, dc dynamic.Interface, ns, vm, target string, hops []hop,
	timeout time.Duration) (map[string]time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	type event struct {
		hop string
		at  time.Time
	}
	events := make(chan event, len(hops))
	var watches []watch.Interface
	defer func() {
		for _, w := range watches {
			w.Stop()
		}
	}()
	for _, h := range hops {
		opts := metav1.ListOptions{LabelSelector: h.selector}
		if h.object != "" {
			opts.FieldSelector = "metadata.name=" + h.object
		}
		w, err := dc.Resource(h.gvr).Namespace(ns).Watch(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("watch %s: %w", h.name, err)
		}
		watches = append(watches, w)
		go func(h hop, w watch.Interface) {
			for ev := range w.ResultChan() {
				u, ok := ev.Object.(*unstructured.Unstructured)
				if ok && ev.Type != watch.Deleted && h.reached(u, target) {
					events <- event{h.name, time.Now()}
					return
				}
			}
		}(h, w)
	}

	patch := fmt.Sprintf(`{"spec":{"powerState":%q}}`, target)
	start := time.Now()
	if _, err := dc.Resource(vmGVR).Namespace(ns).Patch(ctx, vm, types.MergePatchType, []byte(patch),
		metav1.PatchOptions{}); err != nil {
		return nil, err
	}
	out := map[string]time.Duration{"ack": time.Since(start)}
	for len(out) < len(hops)+1 {
		select {
		case e := <-events:
			out[e.hop] = e.at.Sub(start)
		case <-ctx.Done():
			return out, fmt.Errorf("timed out waiting for %s (have %v)", target, out)
		}
	}
	return out, nil
}

// statusPower reports whether status.powerState equals target. The initial
// ADDED event of a watch also counts, which is correct: if the state is
// already reached when the watch opens, that is before the patch, so the
// patch is a no-op and measure never sends one -- callers alternate targets.
func statusPower(u *unstructured.Unstructured, target string) bool {
	ps, _, _ := unstructured.NestedString(u.Object, "status", "powerState")
	return ps == target
}

// vmiPaused reports whether a KubeVirt VMI's Paused condition matches target.
func vmiPaused(u *unstructured.Unstructured, target string) bool {
	paused := false
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		m, ok := c.(map[string]any)
		if ok && m["type"] == "Paused" && m["status"] == "True" {
			paused = true
		}
	}
	return paused == (target == "Suspended")
}

func resolveGVR(group, kind string) (schema.GroupVersionResource, error) {
	// The bench targets known providers; keep discovery out of the hot loop.
	switch group + "/" + kind {
	case "infrastructure.kubevirt.vm-api.io/KubeVirtMachine":
		return schema.GroupVersionResource{Group: group, Version: "v1alpha1", Resource: "kubevirtmachines"}, nil
	}
	return schema.GroupVersionResource{}, fmt.Errorf("unknown provider kind %s/%s", group, kind)
}

func pct(s []time.Duration, p int) string {
	if len(s) == 0 {
		return "-"
	}
	i := (len(s)*p + 99) / 100
	if i < 1 {
		i = 1
	}
	if i > len(s) {
		i = len(s)
	}
	return s[i-1].Round(time.Millisecond).String()
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
