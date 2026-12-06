// © Broadcom. All Rights Reserved.
// The term “Broadcom” refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Command controller runs the provider-agnostic VM API core controllers: the
// VirtualMachine reconciler, warm pools, and claims.
package main

import (
	"flag"
	"os"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlsig "sigs.k8s.io/controller-runtime/pkg/manager/signals"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	vmv1alpha1 "github.com/vm-api/vm-api/api/v1alpha1"
	"github.com/vm-api/vm-api/controller/controllers"
)

func main() {
	var metricsAddr string
	var probeAddr string
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. \"0\" disables it.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	var leaderElect bool
	var leaderElectionID string
	var opts controllers.Options
	flag.BoolVar(&leaderElect, "leader-elect", false,
		"Use leader election. Required when running more than one replica: the warm pool and claim controllers assume a single active host.")
	flag.StringVar(&leaderElectionID, "leader-election-id", "vm-api-controller.vm-api.io", "The leader election Lease name.")
	flag.DurationVar(&opts.WarmClaimGracePeriod, "warm-claim-grace-period", 2*time.Second,
		"How long an unbound claim waits for a warm member before it cold-starts one.")
	flag.IntVar(&opts.MaxConcurrentReconciles, "max-concurrent-reconciles", 10,
		"Concurrent reconciles of the warm pool and claim controllers.")
	flag.Parse()

	log := ctrl.Log.WithName("vm-api-controller")
	ctrl.SetLogger(log)

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		log.Error(err, "unable to add client-go scheme")
		os.Exit(1)
	}
	if err := vmv1alpha1.AddToScheme(scheme); err != nil {
		log.Error(err, "unable to add vm-api.io scheme")
		os.Exit(1)
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       leaderElectionID,
		Metrics: metricsserver.Options{
			BindAddress: metricsAddr,
		},
	})
	if err != nil {
		log.Error(err, "unable to start manager")
		os.Exit(1)
	}

	if err := controllers.AddAll(mgr, opts); err != nil {
		log.Error(err, "unable to create controllers")
		os.Exit(1)
	}

	log.Info("starting manager")
	if err := mgr.Start(ctrlsig.SetupSignalHandler()); err != nil {
		log.Error(err, "problem running manager")
		os.Exit(1)
	}
}
