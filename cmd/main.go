/*
Copyright 2026.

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

// Command manager runs the authentik operator.
package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"os"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
	"rka.sh/authentik-operator/internal/authentik"
	"rka.sh/authentik-operator/internal/controller"
)

// version is stamped at build time with -ldflags "-X main.version=...".
var version = "dev"

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(authentikv1alpha1.AddToScheme(scheme))
}

func main() {
	var metricsAddr string
	var probeAddr string
	var enableLeaderElection bool
	var secureMetrics bool
	var enableHTTP2 bool
	var watchNamespaces string
	var allowCrossNamespaceRefs bool

	flag.StringVar(&metricsAddr, "metrics-bind-address", "0",
		"The address the metrics endpoint binds to. Use :8443 for HTTPS or :8080 for HTTP, or 0 to disable.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081",
		"The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager, ensuring only one active manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"Serve the metrics endpoint over HTTPS with authn/authz.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"Enable HTTP/2 for the metrics and webhook servers.")
	flag.StringVar(&watchNamespaces, "watch-namespaces", "",
		"Comma-separated list of namespaces to watch. Empty means all namespaces.")
	flag.BoolVar(&allowCrossNamespaceRefs, "allow-cross-namespace-references", false,
		"Allow a Flow, PropertyMapping, CertificateKeyPair, provider or service connection "+
			"reference to name another namespace. Off by default: it makes one namespace's "+
			"configuration another's dependency. It does NOT apply to connectionRef, which "+
			"never crosses namespaces - use a ClusterAuthentikConnection to share credentials.")

	opts := zap.Options{Development: false}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	// HTTP/2 is disabled by default: it has a history of DoS-shaped CVEs
	// (Rapid Reset et al) and the operator's own endpoints gain nothing from it.
	var tlsOpts []func(*tls.Config)
	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, func(c *tls.Config) {
			c.NextProtos = []string{"http/1.1"}
		})
	}

	metricsOpts := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}
	if secureMetrics {
		metricsOpts.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	cacheOpts := cache.Options{
		ByObject: map[client.Object]cache.ByObject{
			// Hash Secret values in the cache. The watch only needs to notice
			// that a value changed; holding the plaintext of every Secret in
			// every watched namespace is blast radius with no benefit.
			&corev1.Secret{}: {Transform: controller.HashSecretData},
		},
	}
	if watchNamespaces != "" {
		cacheOpts.DefaultNamespaces = map[string]cache.Config{}
		for _, ns := range strings.Split(watchNamespaces, ",") {
			if ns = strings.TrimSpace(ns); ns != "" {
				cacheOpts.DefaultNamespaces[ns] = cache.Config{}
			}
		}
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:  scheme,
		Metrics: metricsOpts,
		Cache:   cacheOpts,
		// Secret reads bypass the cache, because the cached copies are hashed
		// and carry no usable data. This costs one API call per credential read
		// and keeps plaintext out of the process for longer than an instant.
		Client: client.Options{
			Cache: &client.CacheOptions{
				DisableFor: []client.Object{&corev1.Secret{}},
			},
		},
		WebhookServer:          webhook.NewServer(webhook.Options{TLSOpts: tlsOpts}),
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "authentik-operator.rka.sh",
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	// Controllers are registered here as they land; see setupControllers.
	if err := setupControllers(mgr, controller.ReferencePolicy{
		AllowCrossNamespace: allowCrossNamespaceRefs,
	}); err != nil {
		setupLog.Error(err, "unable to set up controllers")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager", "version", version)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

// setupControllers wires every reconciler into the manager.
//
// All controllers share one ConnectionResolver, and therefore one reference
// cache, so a flow slug resolved for one resource does not have to be looked up
// again for the next. Entries stay partitioned per authentik instance.
func setupControllers(mgr ctrl.Manager, references controller.ReferencePolicy) error {
	resolver := &controller.ConnectionResolver{
		Client:          mgr.GetClient(),
		Cache:           authentik.NewRefCache(authentik.DefaultCacheTTL),
		UserAgentSuffix: version,
	}

	if err := (&controller.AuthentikConnectionReconciler{
		Client:   mgr.GetClient(),
		Resolver: resolver,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create AuthentikConnection controller: %w", err)
	}

	if err := (&controller.ClusterAuthentikConnectionReconciler{
		Client:   mgr.GetClient(),
		Resolver: resolver,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create ClusterAuthentikConnection controller: %w", err)
	}

	if err := (&controller.OAuth2ProviderReconciler{
		Client:     mgr.GetClient(),
		Scheme:     mgr.GetScheme(),
		Recorder:   mgr.GetEventRecorder("oauth2provider-controller"),
		Resolver:   resolver,
		References: references,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create OAuth2Provider controller: %w", err)
	}

	if err := (&controller.ApplicationReconciler{
		Client:     mgr.GetClient(),
		Scheme:     mgr.GetScheme(),
		Recorder:   mgr.GetEventRecorder("application-controller"),
		Resolver:   resolver,
		References: references,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create Application controller: %w", err)
	}

	if err := (&controller.PolicyBindingReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorder("policybinding-controller"),
		Resolver: resolver,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create PolicyBinding controller: %w", err)
	}

	if err := (&controller.SAMLProviderReconciler{
		Client:     mgr.GetClient(),
		Scheme:     mgr.GetScheme(),
		Recorder:   mgr.GetEventRecorder("samlprovider-controller"),
		Resolver:   resolver,
		References: references,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create SAMLProvider controller: %w", err)
	}

	if err := (&controller.ProxyProviderReconciler{
		Client:     mgr.GetClient(),
		Scheme:     mgr.GetScheme(),
		Recorder:   mgr.GetEventRecorder("proxyprovider-controller"),
		Resolver:   resolver,
		References: references,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create ProxyProvider controller: %w", err)
	}

	if err := (&controller.OutpostReconciler{
		Client:     mgr.GetClient(),
		Scheme:     mgr.GetScheme(),
		Recorder:   mgr.GetEventRecorder("outpost-controller"),
		Resolver:   resolver,
		References: references,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create Outpost controller: %w", err)
	}

	if err := (&controller.KubernetesServiceConnectionReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorder("kubernetesserviceconnection-controller"),
		Resolver: resolver,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create KubernetesServiceConnection controller: %w", err)
	}

	if err := (&controller.DockerServiceConnectionReconciler{
		Client:     mgr.GetClient(),
		Scheme:     mgr.GetScheme(),
		Recorder:   mgr.GetEventRecorder("dockerserviceconnection-controller"),
		Resolver:   resolver,
		References: references,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create DockerServiceConnection controller: %w", err)
	}

	// The adopt-only kinds. Everything else references these rather than
	// naming a flow slug or key pair name inline, so they reconcile first in
	// practice and dependants converge once they report an ID.
	if err := (&controller.FlowReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Resolver: resolver,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create Flow controller: %w", err)
	}

	if err := (&controller.PropertyMappingReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Resolver: resolver,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create PropertyMapping controller: %w", err)
	}

	if err := (&controller.CertificateKeyPairReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Resolver: resolver,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("unable to create CertificateKeyPair controller: %w", err)
	}

	return nil
}
