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

// bindingTargetIndexKey indexes PolicyBindings by the Application resource
// they target, so an Application becoming ready enqueues only its bindings.
const bindingTargetIndexKey = ".spec.target.application.name"

// PolicyBindingReconciler reconciles a PolicyBinding.
type PolicyBindingReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder recorder.EventRecorder
	Resolver *ConnectionResolver
}

// +kubebuilder:rbac:groups=authentik.k8s.rka.sh,resources=policybindings,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=authentik.k8s.rka.sh,resources=policybindings/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=authentik.k8s.rka.sh,resources=policybindings/finalizers,verbs=update
// +kubebuilder:rbac:groups=authentik.k8s.rka.sh,resources=applications,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile brings one PolicyBinding in line with authentik.
func (r *PolicyBindingReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var binding authentikv1alpha1.PolicyBinding
	if err := r.Get(ctx, req.NamespacedName, &binding); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	akClient, connErr := r.Resolver.Resolve(ctx, binding.Spec.ConnectionRef, binding.Namespace)

	if !binding.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, &binding, akClient, connErr)
	}
	if connErr != nil {
		return r.fail(ctx, &binding, connErr)
	}

	if controllerutil.AddFinalizer(&binding, Finalizer) {
		// Persist the finalizer before creating anything remotely.
		if err := r.Update(ctx, &binding); err != nil {
			return ctrl.Result{}, err
		}
	}

	adapter := &policyBindingAdapter{client: akClient, binding: &binding}
	if err := r.resolveTarget(ctx, &binding, akClient, adapter); err != nil {
		return r.fail(ctx, &binding, err)
	}
	subject, err := resolveBindingSubject(ctx, akClient, &binding)
	if err != nil {
		return r.fail(ctx, &binding, err)
	}
	adapter.subject = subject

	outcome, err := Sync(ctx, SyncRequest{
		Object: &binding, Adapter: adapter, Recorder: r.Recorder, Scheme: r.Scheme,
		Cluster: akClient.Cluster(),
	})
	if err != nil {
		return r.fail(ctx, &binding, err)
	}

	status := binding.ManagedStatus()
	status.RemoteID = outcome.RemoteID
	status.RemoteName = adapter.DesiredName()
	status.AuthentikURL = akClient.BaseURL()
	status.Adopted = status.Adopted || outcome.Adopted
	status.EffectiveDeletionPolicy = binding.DeletionPolicy()
	now := metav1.Now()
	status.LastSyncedTime = &now
	binding.Status.TargetSlug = adapter.targetSlug

	result := MarkOutcome(&binding.Status.Conditions, &binding, outcome)
	if err := r.Status().Update(ctx, &binding); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	log.FromContext(ctx).V(1).Info("reconciled policy binding",
		"binding", adapter.DesiredName(), "created", outcome.Created,
		"adopted", outcome.Adopted, "updated", outcome.Updated)
	return result, nil
}

// resolveTarget finds the application the binding attaches to and records its
// slug and policy-binding-model UUID on the adapter.
func (r *PolicyBindingReconciler) resolveTarget(
	ctx context.Context, binding *authentikv1alpha1.PolicyBinding,
	ak authentik.Client, adapter *policyBindingAdapter,
) error {
	target := binding.Spec.Target.Application
	slug := target.ExistingSlug

	if target.Name != "" {
		var app authentikv1alpha1.Application
		key := client.ObjectKey{Namespace: binding.Namespace, Name: target.Name}
		if err := r.Get(ctx, key, &app); err != nil {
			if apierrors.IsNotFound(err) {
				return authentik.NotFound("resolve binding target", "Application resource", target.Name)
			}
			return err
		}
		if app.Status.RemoteID == "" {
			// The Application has not been created in authentik yet. Its own
			// reconcile will write the ID and enqueue this binding.
			return authentik.NotFound("resolve binding target", "application", app.Spec.Slug)
		}
		// Binding to an application in a different authentik than the one
		// this binding talks to would attach access control to whatever
		// happens to share the slug there.
		if app.Status.AuthentikURL != "" && app.Status.AuthentikURL != ak.BaseURL() {
			return fmt.Errorf("%w: spec.target.application.name: Application %q lives in %s, "+
				"but this binding's connection is %s", authentik.ErrValidation,
				target.Name, app.Status.AuthentikURL, ak.BaseURL())
		}
		slug = app.Status.RemoteID
	}

	found, resp, err := ak.API().CoreAPI.CoreApplicationsRetrieve(ctx, slug).Execute()
	if err != nil {
		return authentik.MapResponseError("resolve binding target", resp, err)
	}
	adapter.targetSlug = found.Slug
	adapter.targetUUID = found.PbmUuid
	return nil
}

// resolveBindingSubject resolves the group, user or policy to authentik's key.
func resolveBindingSubject(
	ctx context.Context, ak authentik.Client, binding *authentikv1alpha1.PolicyBinding,
) (bindingSubject, error) {
	spec := binding.Spec
	switch {
	case spec.Group != nil:
		pk, err := ak.ResolveGroup(ctx, spec.Group.ExistingName)
		if err != nil {
			return bindingSubject{}, fmt.Errorf("spec.group: %w", err)
		}
		return bindingSubject{group: &pk}, nil
	case spec.User != nil:
		pk, err := ak.ResolveUser(ctx, spec.User.ExistingUsername)
		if err != nil {
			return bindingSubject{}, fmt.Errorf("spec.user: %w", err)
		}
		return bindingSubject{user: &pk}, nil
	case spec.Policy != nil:
		pk, err := ak.ResolvePolicy(ctx, spec.Policy.ExistingName)
		if err != nil {
			return bindingSubject{}, fmt.Errorf("spec.policy: %w", err)
		}
		return bindingSubject{policy: &pk}, nil
	}
	// The CRD requires exactly one; this is reachable only past validation.
	return bindingSubject{}, fmt.Errorf("%w: set exactly one of spec.group, spec.user or spec.policy",
		authentik.ErrValidation)
}

// reconcileDelete removes the binding from authentik and releases the
// finalizer. The target is not resolved: deleting needs only the binding's
// own ID, and requiring the application would wedge deletion whenever it was
// removed first.
func (r *PolicyBindingReconciler) reconcileDelete(
	ctx context.Context, binding *authentikv1alpha1.PolicyBinding,
	akClient authentik.Client, connErr error,
) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(binding, Finalizer) {
		return ctrl.Result{}, nil
	}
	if connErr != nil {
		MarkNotReady(&binding.Status.Conditions, ConnectionProblemReason(connErr),
			"cannot delete the authentik policy binding: "+connErr.Error(), binding.Generation)
		if err := r.Status().Update(ctx, binding); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		return ctrl.Result{RequeueAfter: retryAfterFailure}, nil
	}

	adapter := &policyBindingAdapter{client: akClient, binding: binding, targetSlug: binding.Status.TargetSlug}
	done, err := Finalize(ctx, SyncRequest{Object: binding, Adapter: adapter, Recorder: r.Recorder})
	if err != nil {
		return ctrl.Result{RequeueAfter: retryAfterFailure}, nil //nolint:nilerr // reported via condition
	}
	if !done {
		return ctrl.Result{RequeueAfter: retryAfterFailure}, nil
	}

	controllerutil.RemoveFinalizer(binding, Finalizer)
	return ctrl.Result{}, client.IgnoreNotFound(r.Update(ctx, binding))
}

// fail records a failed reconcile and decides whether to retry.
func (r *PolicyBindingReconciler) fail(
	ctx context.Context, binding *authentikv1alpha1.PolicyBinding, err error,
) (ctrl.Result, error) {
	reason, retry := ResultFor(err)

	if authentik.IsTransient(err) || reason == authentikv1alpha1.ReasonAPIError {
		MarkSyncFailed(&binding.Status.Conditions, reason, err.Error(), binding.Generation)
	} else {
		MarkNotReady(&binding.Status.Conditions, reason, err.Error(), binding.Generation)
	}
	binding.Status.ObservedGeneration = binding.Generation

	if updateErr := r.Status().Update(ctx, binding); updateErr != nil {
		return ctrl.Result{}, client.IgnoreNotFound(updateErr)
	}
	if !retry {
		log.FromContext(ctx).Info("not retrying until the spec changes", "reason", reason, "error", err.Error())
		return ctrl.Result{}, nil
	}
	return ctrl.Result{RequeueAfter: retryAfterFailure}, nil
}

// SetupWithManager registers the controller and the Application watch.
func (r *PolicyBindingReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(
		context.Background(), &authentikv1alpha1.PolicyBinding{}, bindingTargetIndexKey,
		func(obj client.Object) []string {
			b, ok := obj.(*authentikv1alpha1.PolicyBinding)
			if !ok || b.Spec.Target.Application.Name == "" {
				return nil
			}
			return []string{b.Spec.Target.Application.Name}
		},
	); err != nil {
		return err
	}

	// A binding applied with its Application waits for the Application to be
	// created in authentik. Watching Applications turns that wait into an
	// immediate reconcile once the Application records its ID.
	return ctrl.NewControllerManagedBy(mgr).
		For(&authentikv1alpha1.PolicyBinding{}).
		Watches(&authentikv1alpha1.Application{}, handler.EnqueueRequestsFromMapFunc(r.bindingsForApplication)).
		Named("policybinding").
		Complete(r)
}

func (r *PolicyBindingReconciler) bindingsForApplication(ctx context.Context, obj client.Object) []reconcile.Request {
	var list authentikv1alpha1.PolicyBindingList
	if err := r.List(ctx, &list,
		client.InNamespace(obj.GetNamespace()),
		client.MatchingFields{bindingTargetIndexKey: obj.GetName()},
	); err != nil {
		log.FromContext(ctx).Error(err, "listing policy bindings for application", "application", obj.GetName())
		return nil
	}
	requests := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
	}
	return requests
}
