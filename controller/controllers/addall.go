// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package controllers registers every VM API core controller with a manager.
// A provider that hosts the core calls AddAll where it called
// virtualmachine.AddToManager (spec 004 D12).
package controllers

import (
	"time"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/vm-api/vm-api/controller/controllers/claim"
	"github.com/vm-api/vm-api/controller/controllers/virtualmachine"
	"github.com/vm-api/vm-api/controller/controllers/warmpool"
)

// Options configure the core controllers.
type Options struct {
	// WarmClaimGracePeriod is how long an unbound claim waits for a warm
	// member before it cold-starts one. Defaults to 2s.
	WarmClaimGracePeriod time.Duration
	// MaxConcurrentReconciles applies to the pool and claim controllers.
	// Defaults to 10.
	MaxConcurrentReconciles int
	// SkipNameValidation lets tests start the controllers more than once in a
	// process.
	SkipNameValidation bool
	// WrapPoolClient and WrapClaimClient, if set, wrap the pool and claim
	// controllers' clients. Tests use them to inject faults.
	WrapPoolClient, WrapClaimClient func(client.Client) client.Client
}

// AddAll registers the VirtualMachine, warm pool, and claim controllers.
//
// The pool and claim controllers keep in-memory expectations and
// reservations that are complete only when one process runs them, so the
// manager must use leader election when it runs more than one replica.
func AddAll(mgr ctrl.Manager, opts Options) error {
	if err := virtualmachine.AddToManager(mgr); err != nil {
		return err
	}
	if err := warmpool.AddToManager(mgr, warmpool.Options{
		MaxConcurrentReconciles: opts.MaxConcurrentReconciles,
		SkipNameValidation:      opts.SkipNameValidation,
		WrapClient:              opts.WrapPoolClient,
	}); err != nil {
		return err
	}
	return claim.AddToManager(mgr, claim.Options{
		GracePeriod:             opts.WarmClaimGracePeriod,
		MaxConcurrentReconciles: opts.MaxConcurrentReconciles,
		SkipNameValidation:      opts.SkipNameValidation,
		WrapClient:              opts.WrapClaimClient,
	})
}
