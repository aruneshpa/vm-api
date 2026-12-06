// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package warmpool_test

import (
	"context"
	"reflect"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
)

// stubKnobs change how the stub provider behaves in one namespace (plan §3.2).
type stubKnobs struct {
	// RefuseSuspend reports UpToDate=False/PowerStateUnsupported for
	// Suspended and stays powered on.
	RefuseSuspend bool
	// UnrelatedUnsupported reports UpToDate=False/UnsupportedByProvider for
	// some other field, which must not trigger the suspend fallback.
	UnrelatedUnsupported bool
	// LoseSuspend reports PoweredOff while Suspended is desired, as KubeVirt
	// does when a paused VMI dies.
	LoseSuspend bool
	// NotReady never reports InfrastructureReady.
	NotReady bool
}

// stubNotReady, set to "true" on one provider object, keeps that object from
// reporting InfrastructureReady, like the NotReady knob does for a namespace.
const stubNotReady = "stub.vm-api.io/not-ready"

var (
	knobsMu sync.Mutex
	knobs   = map[string]stubKnobs{}
)

func setKnobs(ns string, k stubKnobs) {
	knobsMu.Lock()
	defer knobsMu.Unlock()
	knobs[ns] = k
}

func knobsFor(ns string) stubKnobs {
	knobsMu.Lock()
	defer knobsMu.Unlock()
	return knobs[ns]
}

var stubKinds = []string{"StubVirtualMachine", "StubNoSuspendMachine"}

// runStubProvider is a polling test double of a provider controller: for each
// stub provider object it reports the power state its generic machine asks
// for, readiness, and an address.
func runStubProvider(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
		for _, kind := range stubKinds {
			list := &unstructured.UnstructuredList{}
			list.SetGroupVersionKind(schema.GroupVersionKind{Group: stubGroup, Version: "v1alpha1", Kind: kind + "List"})
			if err := k8sClient.List(ctx, list); err != nil {
				continue
			}
			for i := range list.Items {
				stubReconcile(ctx, &list.Items[i])
			}
		}
	}
}

func stubReconcile(ctx context.Context, p *unstructured.Unstructured) {
	vmName := p.GetAnnotations()[vmv1alpha1.AnnotationVirtualMachine]
	if vmName == "" || p.GetDeletionTimestamp() != nil {
		return
	}
	vm := &vmv1alpha1.VirtualMachine{}
	if err := k8sClient.Get(ctx, client.ObjectKey{Namespace: p.GetNamespace(), Name: vmName}, vm); err != nil {
		return
	}
	k := knobsFor(p.GetNamespace())

	observed := string(vm.Spec.PowerState)
	upToDate := map[string]any{"type": "UpToDate", "status": "True", "reason": "Reported", "message": ""}
	switch {
	case vm.Spec.PowerState == vmv1alpha1.PowerStateSuspended && k.RefuseSuspend:
		observed = string(vmv1alpha1.PowerStateOn)
		upToDate = map[string]any{"type": "UpToDate", "status": "False",
			"reason": vmv1alpha1.VirtualMachineReasonPowerStateUnsupported, "message": "this machine cannot be suspended"}
	case vm.Spec.PowerState == vmv1alpha1.PowerStateSuspended && k.LoseSuspend:
		observed = string(vmv1alpha1.PowerStateOff)
	case k.UnrelatedUnsupported:
		upToDate = map[string]any{"type": "UpToDate", "status": "False",
			"reason": vmv1alpha1.VirtualMachineReasonUnsupportedByProvider, "message": "cpu hot-plug is unsupported"}
	}
	status := map[string]any{
		"powerState": observed,
		"providerID": "stub://" + string(p.GetUID()),
		"addresses":  []any{map[string]any{"interface": "eth0", "type": "InternalIP", "address": "10.0.0.7"}},
	}
	conds := []any{upToDate}
	if !k.NotReady && p.GetAnnotations()[stubNotReady] != "true" {
		conds = append(conds, map[string]any{"type": "InfrastructureReady", "status": "True", "reason": "Reported", "message": ""})
	}
	status["conditions"] = conds
	if old, _, _ := unstructured.NestedMap(p.Object, "status"); reflect.DeepEqual(old, status) {
		return
	}
	p.Object["status"] = status
	_ = k8sClient.Status().Update(ctx, p)
}
