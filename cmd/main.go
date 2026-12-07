/*
Copyright 2022.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package main is the entry point of the argocd-complementary-operator manager.
package main

import (
	"flag"
	"os"
	"time"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	userv1 "github.com/openshift/api/user/v1"
	argocduserv1alpha1 "github.com/snapp-incubator/argocd-complementary-operator/api/v1alpha1"
	"github.com/snapp-incubator/argocd-complementary-operator/internal/controller"

	//+kubebuilder:scaffold:imports
	argov1alpha1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
)

//nolint:gochecknoglobals // Kubebuilder scaffolding: the manager's scheme (filled in init) and the setup logger
var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

//nolint:gochecknoinits // Kubebuilder scaffolding: registers the API types in the scheme
func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(argov1alpha1.AddToScheme(scheme))
	utilruntime.Must(argocduserv1alpha1.AddToScheme(scheme))
	utilruntime.Must(userv1.AddToScheme(scheme))

	//+kubebuilder:scaffold:scheme
}

func main() {
	var (
		metricsAddr string
		probeAddr   string
		election    leaderElection
	)

	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&election.enabled, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.DurationVar(&election.leaseDuration, "leader-elect-lease-duration", defaultLeaseDuration,
		"How long a candidate waits before it takes over a lease that was not renewed.")
	flag.DurationVar(&election.renewDeadline, "leader-elect-renew-deadline", defaultRenewDeadline,
		"How long the leader keeps trying to renew its lease before it gives up and exits.")
	flag.DurationVar(&election.retryPeriod, "leader-elect-retry-period", defaultRetryPeriod,
		"How long the leader election clients wait between two attempts.")

	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), managerOptions(probeAddr, election))
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	setupControllers(mgr)

	//+kubebuilder:scaffold:builder

	err = mgr.AddHealthzCheck("healthz", healthz.Ping)
	if err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}

	err = mgr.AddReadyzCheck("readyz", healthz.Ping)
	if err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")

	err = mgr.Start(ctrl.SetupSignalHandler())
	if err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

// The leader election defaults are OpenShift's (library-go): the leader
// survives an API server that does not answer for up to a minute. With the
// controller-runtime defaults (15s, 10s, 2s) one renewal that hung for ten
// seconds on a slow API server ended the leadership and restarted the pod.
const (
	defaultLeaseDuration = 137 * time.Second
	defaultRenewDeadline = 107 * time.Second
	defaultRetryPeriod   = 26 * time.Second
)

// leaderElection holds the leader election flags of the manager.
type leaderElection struct {
	enabled       bool
	leaseDuration time.Duration
	renewDeadline time.Duration
	retryPeriod   time.Duration
}

// managerOptions returns the options of the controller manager.
func managerOptions(probeAddr string, election leaderElection) ctrl.Options {
	return ctrl.Options{
		Scheme:                 scheme,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         election.enabled,
		LeaderElectionID:       "e9600511.snappcloud.io",
		LeaseDuration:          &election.leaseDuration,
		RenewDeadline:          &election.renewDeadline,
		RetryPeriod:            &election.retryPeriod,
		// main exits as soon as the manager stops, so the lease can be given
		// up at once; a new pod then does not wait LeaseDuration in a rollout.
		LeaderElectionReleaseOnCancel: true,
		// Scope the Secret/ConfigMap informer caches to the user-argocd
		// namespace. The operator only ever reads the argocd static-user
		// ConfigMap and Secret there, but the default cache would watch every
		// Secret/ConfigMap cluster-wide (tens of thousands on large clusters),
		// blowing up cold-start memory and OOMKilling the manager. Restricting
		// these two types keeps memory bounded regardless of cluster size.
		Cache: cache.Options{
			ByObject: map[client.Object]cache.ByObject{
				&corev1.Secret{}: {
					Namespaces: map[string]cache.Config{controller.UserArgocdNS: {}},
				},
				&corev1.ConfigMap{}: {
					Namespaces: map[string]cache.Config{controller.UserArgocdNS: {}},
				},
			},
		},
	}
}

// setupControllers registers the reconcilers with the manager and exits when one fails.
func setupControllers(mgr ctrl.Manager) {
	//nolint:exhaustruct_v5 // SetupWithManager fills Recorder, GroupCRDInstalled and GroupMembershipAuthoritative
	err := (&controller.ArgocdUserReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr)
	if err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "ArgocdUser")
		os.Exit(1)
	}

	err = (&controller.NamespaceReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr)
	if err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Namespace")
		os.Exit(1)
	}
}
