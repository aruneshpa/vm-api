// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package warmpool_test

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlmgr "sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/vm-api/vm-api/controller/controllers"
)

const stubGroup = "infrastructure.stub.vm-api.io"

// testGracePeriod is the claim controller's warm-claim grace period in tests.
const testGracePeriod = 500 * time.Millisecond

func mustDuration(s string) metav1.Duration {
	d, err := time.ParseDuration(s)
	Expect(err).ToNot(HaveOccurred())
	return metav1.Duration{Duration: d}
}

func keyOf(o client.Object) types.NamespacedName {
	return types.NamespacedName{Namespace: o.GetNamespace(), Name: o.GetName()}
}

// startManager runs the controllers under test in one manager.
func startManager(ctx context.Context) {
	mgr, err := ctrlmgr.New(cfg, ctrlmgr.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
	})
	Expect(err).ToNot(HaveOccurred())
	Expect(controllers.AddAll(mgr, controllers.Options{
		WarmClaimGracePeriod: testGracePeriod,
		WrapPoolClient:       func(c client.Client) client.Client { return &faultClient{Client: c, who: "pool"} },
		WrapClaimClient:      func(c client.Client) client.Client { return &faultClient{Client: c, who: "claim"} },
	})).To(Succeed())
	go func() {
		defer GinkgoRecover()
		Expect(mgr.Start(ctx)).To(Succeed())
	}()
}
