// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package warmpool_test

import (
	"context"
	"sync"
	"sync/atomic"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

// op intercepts one client call. next performs the real call. For a Get, obj
// is filled in only by next.
type op func(ctx context.Context, obj client.Object, next func() error) error

// faults are the interceptions armed for one controller in one namespace.
type faults struct {
	Create, Delete, Patch op
	// Get intercepts the controller's cached Gets, for example to simulate an
	// informer that lags a write.
	Get op
}

var (
	faultsMu sync.Mutex
	armed    = map[string]faults{} // "<who>/<namespace>"
)

// arm sets the interceptions of controller who ("pool" or "claim") for
// objects in namespace ns.
func arm(who, ns string, f faults) {
	faultsMu.Lock()
	defer faultsMu.Unlock()
	armed[who+"/"+ns] = f
}

func armedFor(who, ns string) faults {
	faultsMu.Lock()
	defer faultsMu.Unlock()
	return armed[who+"/"+ns]
}

// once makes f fire for the first call that it accepts (returns true from
// match), and pass every other call straight through. fired reports whether
// it has.
func once(match func(client.Object) bool, f op) (op, *atomic.Bool) {
	var fired atomic.Bool
	return func(ctx context.Context, obj client.Object, next func() error) error {
		if !match(obj) || !fired.CompareAndSwap(false, true) {
			return next()
		}
		return f(ctx, obj, next)
	}, &fired
}

// faultClient wraps a controller's client with the armed interceptions.
type faultClient struct {
	client.Client
	who string
}

func (c *faultClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	next := func() error { return c.Client.Get(ctx, key, obj, opts...) }
	if f := armedFor(c.who, key.Namespace).Get; f != nil {
		return f(ctx, obj, next)
	}
	return next()
}

func (c *faultClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	next := func() error { return c.Client.Create(ctx, obj, opts...) }
	if f := armedFor(c.who, obj.GetNamespace()).Create; f != nil {
		return f(ctx, obj, next)
	}
	return next()
}

func (c *faultClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	next := func() error { return c.Client.Delete(ctx, obj, opts...) }
	if f := armedFor(c.who, obj.GetNamespace()).Delete; f != nil {
		return f(ctx, obj, next)
	}
	return next()
}

func (c *faultClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	next := func() error { return c.Client.Patch(ctx, obj, patch, opts...) }
	if f := armedFor(c.who, obj.GetNamespace()).Patch; f != nil {
		return f(ctx, obj, next)
	}
	return next()
}
