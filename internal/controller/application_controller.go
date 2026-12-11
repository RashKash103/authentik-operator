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

package controller

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/recorder"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
	"rka.sh/authentik-operator/internal/authentik"
)

// applicationProviderIndexKey indexes Applications by every provider they
// reference, so that a provider becoming ready can enqueue exactly the
// Applications waiting on it instead of every Application in the cluster.
const applicationProviderIndexKey = ".spec.providerRefs"

// applicationSlugIndexKey indexes Applications by slug, so a binding that
// names an existing application by slug can find a resource managing it.
const applicationSlugIndexKey = ".spec.slug"

// ApplicationReconciler reconciles an Application.
type ApplicationReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder recorder.EventRecorder
	Resolver *ConnectionResolver
	// References decides whether references may cross namespaces.
	References ReferencePolicy
}

// +kubebuilder:rbac:groups=authentik.k8s.rka.sh,resources=applications,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=authentik.k8s.rka.sh,resources=applications/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=authentik.k8s.rka.sh,resources=applications/finalizers,verbs=update
// +kubebuilder:rbac:groups=authentik.k8s.rka.sh,resources=oauth2providers,verbs=get;list;watch
// +kubebuilder:rbac:groups=authentik.k8s.rka.sh,resources=policybindings,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile brings one Application in line with authentik.
func (r *ApplicationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var app authentikv1alpha1.Application
	if err := r.Get(ctx, req.NamespacedName, &app); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	akClient, connErr := r.Resolver.Resolve(ctx, app.Spec.ConnectionRef, app.Namespace)

	if !app.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, &app, akClient, connErr)
	}

	if connErr != nil {
		return r.fail(ctx, &app, connErr)
	}

	if controllerutil.AddFinalizer(&app, Finalizer) {
		// Persist the finalizer before creating anything remotely. The other
		// order can leak an authentik object: if the process dies after the
		// create, nothing records that cleanup is owed.
		if err := r.Update(ctx, &app); err != nil {
			return ctrl.Result{}, err
		}
	}

	providerID, backchannelIDs, err := r.resolveProviderRefs(ctx, &app, akClient)
	if err != nil {
		// An Application applied before its provider is ordinary, not an
		// error condition to give up on: fail() requeues for it.
		return r.fail(ctx, &app, err)
	}

	adapter := &applicationAdapter{
		client:                 akClient,
		app:                    &app,
		providerID:             providerID,
		backchannelProviderIDs: backchannelIDs,
	}
	outcome, err := Sync(ctx, SyncRequest{
		Object: &app, Adapter: adapter, Recorder: r.Recorder, Scheme: r.Scheme,
		Cluster: akClient.Cluster(),
	})
	if err != nil {
		return r.fail(ctx, &app, err)
	}

	r.recordIdentity(&app, outcome, adapter)

	var result ctrl.Result
	if app.ManagementPolicy() == authentikv1alpha1.ManagementPolicyObserve {
		// Access gating writes the provider; observing writes nothing, so it
		// reports drift instead.
		result = MarkOutcome(&app.Status.Conditions, &app, outcome)
	} else {
		meta.RemoveStatusCondition(&app.Status.Conditions, authentikv1alpha1.ConditionDriftDetected)
		result = r.markAccess(&app, adapter)
	}
	if err := r.Status().Update(ctx, &app); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if result.RequeueAfter > 0 {
		// Bindings are usually created by PolicyBinding resources, whose
		// changes enqueue this application; the requeue catches bindings made
		// in authentik directly, and observed drift.
		return result, nil
	}

	logger.V(1).Info("reconciled application",
		"application", app.ApplicationName(), "slug", app.Spec.Slug,
		"created", outcome.Created, "adopted", outcome.Adopted, "updated", outcome.Updated)
	return ctrl.Result{}, nil
}

// reconcileDelete tears down the authentik application and releases the
// finalizer.
//
// Provider references are deliberately not resolved here: deleting an
// application needs only its slug, and requiring a resolvable provider would
// wedge deletion whenever the provider was removed first.
func (r *ApplicationReconciler) reconcileDelete(
	ctx context.Context,
	app *authentikv1alpha1.Application,
	akClient authentik.Client,
	connErr error,
) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(app, Finalizer) {
		return ctrl.Result{}, nil
	}

	// Without a usable connection the remote object cannot be removed. Keep
	// retrying rather than dropping the finalizer, which would silently leave
	// an application behind in authentik.
	if connErr != nil {
		MarkNotReady(&app.Status.Conditions, ConnectionProblemReason(connErr),
			"cannot delete the authentik application: "+connErr.Error(), app.Generation)
		if err := r.Status().Update(ctx, app); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		return ctrl.Result{RequeueAfter: retryAfterFailure}, nil
	}

	adapter := &applicationAdapter{client: akClient, app: app}
	done, err := Finalize(ctx, SyncRequest{Object: app, Adapter: adapter, Recorder: r.Recorder})
	if err != nil {
		return ctrl.Result{RequeueAfter: retryAfterFailure}, nil //nolint:nilerr // reported via condition
	}
	if !done {
		return ctrl.Result{RequeueAfter: retryAfterFailure}, nil
	}

	controllerutil.RemoveFinalizer(app, Finalizer)
	return ctrl.Result{}, client.IgnoreNotFound(r.Update(ctx, app))
}

// resolveProviderRefs turns every provider reference into the numeric primary
// key authentik expects.
//
// Resolution is shared with every other consumer of ProviderReference, so a
// reference to an existing authentik provider and a cross-namespace reference
// behave identically wherever they appear.
func (r *ApplicationReconciler) resolveProviderRefs(
	ctx context.Context, app *authentikv1alpha1.Application, ak authentik.Client,
) (primary *int32, backchannel []int32, err error) {
	scope := ReferenceScope{
		Namespace:    app.Namespace,
		AuthentikURL: ak.BaseURL(),
		Policy:       r.References,
	}

	if app.Spec.ProviderRef != nil {
		id, refErr := resolveProviderReference(ctx, r.Client, ak, scope,
			"spec.providerRef", *app.Spec.ProviderRef)
		if refErr != nil {
			return nil, nil, refErr
		}
		primary = &id
	}

	for i, ref := range app.Spec.BackchannelProviderRefs {
		field := fmt.Sprintf("spec.backchannelProviderRefs[%d]", i)
		id, refErr := resolveProviderReference(ctx, r.Client, ak, scope, field, ref)
		if refErr != nil {
			return nil, nil, refErr
		}
		backchannel = append(backchannel, id)
	}

	return primary, backchannel, nil
}

// recordIdentity writes the authentik identity of the application onto status.
func (r *ApplicationReconciler) recordIdentity(
	app *authentikv1alpha1.Application, outcome SyncOutcome, adapter *applicationAdapter,
) {
	status := app.ManagedStatus()
	status.RemoteID = outcome.RemoteID
	// Applications are deliberately unscoped, so the slug is already what
	// authentik holds; taking it from the adapter keeps the two in step.
	status.RemoteName = adapter.DesiredName()
	status.AuthentikURL = adapter.client.BaseURL()
	status.Adopted = status.Adopted || outcome.Adopted
	status.EffectiveDeletionPolicy = app.DeletionPolicy()
	now := metav1.Now()
	status.LastSyncedTime = &now

	// Report what authentik holds, not what was declared: a withheld provider
	// is not attached, and status must not say it is.
	app.Status.ProviderID = nil
	app.Status.BackchannelProviderIDs = nil
	if adapter.observed != nil {
		app.Status.ProviderID = adapter.observed.Provider.Get()
		app.Status.BackchannelProviderIDs = adapter.observed.BackchannelProviders
	}
	enabled := adapter.enabledBindings
	app.Status.EnabledBindings = &enabled
	if adapter.observed != nil {
		app.Status.LaunchURL = adapter.observed.GetLaunchUrl()
	}
}

// markAccess sets Ready from the application's access state after a
// successful sync.
//
// The sync itself succeeded, so Synced is true in every case. Ready answers a
// different question: is the application usable as declared? A restricted
// application with no enabled binding is not, whether that means nobody can
// use it yet or everybody can.
func (r *ApplicationReconciler) markAccess(
	app *authentikv1alpha1.Application, adapter *applicationAdapter,
) ctrl.Result {
	if !app.AccessRestricted() || adapter.enabledBindings > 0 {
		MarkReady(&app.Status.Conditions, app.Generation)
		return ctrl.Result{}
	}

	SetCondition(&app.Status.Conditions, authentikv1alpha1.ConditionSynced, metav1.ConditionTrue,
		authentikv1alpha1.ReasonSucceeded, "", app.Generation)
	if adapter.providerAttached() {
		MarkNotReady(&app.Status.Conditions, authentikv1alpha1.ReasonAccessUnrestricted,
			"the application has no enabled policy binding, so every user can use it. "+
				"Bind a group, user or policy to it with a PolicyBinding, or set spec.access.public: true "+
				"if that is intended", app.Generation)
	} else {
		MarkNotReady(&app.Status.Conditions, authentikv1alpha1.ReasonAccessPending,
			"waiting for an enabled policy binding; the provider is attached once one exists, "+
				"so the application is never open to every user. Create a PolicyBinding targeting it, "+
				"or set spec.access.public: true", app.Generation)
	}
	return ctrl.Result{RequeueAfter: retryAfterFailure}
}

// fail records a failed reconcile and decides whether to retry.
func (r *ApplicationReconciler) fail(
	ctx context.Context, app *authentikv1alpha1.Application, err error,
) (ctrl.Result, error) {
	reason, retry := ResultFor(err)

	if authentik.IsTransient(err) || reason == authentikv1alpha1.ReasonAPIError {
		MarkSyncFailed(&app.Status.Conditions, reason, err.Error(), app.Generation)
	} else {
		MarkNotReady(&app.Status.Conditions, reason, err.Error(), app.Generation)
	}
	app.Status.ObservedGeneration = app.Generation

	if updateErr := r.Status().Update(ctx, app); updateErr != nil {
		return ctrl.Result{}, client.IgnoreNotFound(updateErr)
	}

	if !retry {
		// A spec authentik rejected, or an ambiguous reference, will not fix
		// itself. Waiting for the next spec change beats spinning.
		log.FromContext(ctx).Info("not retrying until the spec changes", "reason", reason, "error", err.Error())
		return ctrl.Result{}, nil
	}
	return ctrl.Result{RequeueAfter: retryAfterFailure}, nil
}

// SetupWithManager registers the controller and the provider watches.
func (r *ApplicationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(
		context.Background(), &authentikv1alpha1.Application{},
		applicationProviderIndexKey, indexApplicationProviderRefs,
	); err != nil {
		return err
	}
	if err := mgr.GetFieldIndexer().IndexField(
		context.Background(), &authentikv1alpha1.Application{}, applicationSlugIndexKey,
		func(obj client.Object) []string {
			app, ok := obj.(*authentikv1alpha1.Application)
			if !ok {
				return nil
			}
			return []string{app.Spec.Slug}
		},
	); err != nil {
		return err
	}

	// Watching the provider kinds is what turns "applied out of order" from a
	// wait into a non-event: an Application whose provider does not exist yet
	// requeues on a backoff, but the provider writing its providerID enqueues
	// the Application immediately.
	return ctrl.NewControllerManagedBy(mgr).
		For(&authentikv1alpha1.Application{}).
		Watches(
			&authentikv1alpha1.OAuth2Provider{},
			handler.EnqueueRequestsFromMapFunc(
				r.applicationsForProvider(authentikv1alpha1.ProviderKindOAuth2)),
		).
		Watches(
			&authentikv1alpha1.SAMLProvider{},
			handler.EnqueueRequestsFromMapFunc(
				r.applicationsForProvider(authentikv1alpha1.ProviderKindSAML)),
		).
		Watches(
			&authentikv1alpha1.ProxyProvider{},
			handler.EnqueueRequestsFromMapFunc(
				r.applicationsForProvider(authentikv1alpha1.ProviderKindProxy)),
		).
		// A restricted application waits for its first binding before its
		// provider is attached; a binding becoming ready is that signal.
		Watches(
			&authentikv1alpha1.PolicyBinding{},
			handler.EnqueueRequestsFromMapFunc(r.applicationsForBinding),
		).
		Named("application").
		Complete(r)
}

// indexApplicationProviderRefs returns the index keys for one Application: one
// per provider it references, primary and back-channel alike.
func indexApplicationProviderRefs(obj client.Object) []string {
	app, ok := obj.(*authentikv1alpha1.Application)
	if !ok {
		return nil
	}

	refs := app.ProviderRefs()
	keys := make([]string, 0, len(refs))
	for _, ref := range refs {
		keys = append(keys, ref.Key())
	}
	return keys
}

// applicationsForProvider builds the map function that finds the Applications
// referencing a given provider.
//
// Events are not filtered on the provider having a usable providerID: a
// provider losing its ID, or being deleted outright, is exactly when a
// dependent Application needs to re-report its reference as broken.
func (r *ApplicationReconciler) applicationsForProvider(
	kind authentikv1alpha1.ProviderKind,
) handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		ref := authentikv1alpha1.ProviderReference{Kind: kind, Name: obj.GetName()}

		var list authentikv1alpha1.ApplicationList
		err := r.List(ctx, &list,
			client.InNamespace(obj.GetNamespace()),
			client.MatchingFields{applicationProviderIndexKey: ref.Key()},
		)
		if err != nil && !apierrors.IsNotFound(err) {
			log.FromContext(ctx).Error(err, "listing applications for provider",
				"kind", kind, "provider", obj.GetName())
			return nil
		}

		requests := make([]reconcile.Request, 0, len(list.Items))
		for i := range list.Items {
			requests = append(requests, reconcile.Request{
				NamespacedName: client.ObjectKeyFromObject(&list.Items[i]),
			})
		}
		return requests
	}
}

// applicationsForBinding maps a PolicyBinding to the Application it targets:
// by resource name, or by slug for a binding that names an existing
// application, which an Application resource elsewhere may still manage.
func (r *ApplicationReconciler) applicationsForBinding(ctx context.Context, obj client.Object) []reconcile.Request {
	binding, ok := obj.(*authentikv1alpha1.PolicyBinding)
	if !ok {
		return nil
	}
	target := binding.Spec.Target.Application
	if target.Name != "" {
		return []reconcile.Request{{NamespacedName: client.ObjectKey{
			Namespace: binding.Namespace, Name: target.Name,
		}}}
	}

	var list authentikv1alpha1.ApplicationList
	if err := r.List(ctx, &list, client.MatchingFields{applicationSlugIndexKey: target.ExistingSlug}); err != nil {
		log.FromContext(ctx).Error(err, "listing applications for policy binding", "binding", binding.Name)
		return nil
	}
	requests := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
	}
	return requests
}
