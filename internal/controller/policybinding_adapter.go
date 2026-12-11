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

	api "goauthentik.io/api/v3"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
	"rka.sh/authentik-operator/internal/authentik"
)

// bindingPageSize bounds one page of a target's bindings. Applications rarely
// have more than a handful; the lister still follows further pages.
const bindingPageSize = 100

// bindingSubject is the group, user or policy a binding attaches, resolved to
// authentik's keys. Exactly one field is set.
type bindingSubject struct {
	group  *string
	user   *int32
	policy *string
}

// matches reports whether an authentik binding attaches this subject.
func (s bindingSubject) matches(b *api.PolicyBinding) bool {
	switch {
	case s.group != nil:
		return b.Group.Get() != nil && *b.Group.Get() == *s.group
	case s.user != nil:
		return b.User.Get() != nil && *b.User.Get() == *s.user
	case s.policy != nil:
		return b.Policy.Get() != nil && *b.Policy.Get() == *s.policy
	}
	return false
}

// policyBindingAdapter implements RemoteAdapter for an authentik policy
// binding.
//
// Bindings have no name. A binding's identity is its target together with
// the group, user or policy it attaches, so that pair is what adoption matches
// on. Once created or adopted, the binding is tracked by its UUID in
// status.remoteID like every other kind.
type policyBindingAdapter struct {
	client  authentik.Client
	binding *authentikv1alpha1.PolicyBinding

	// targetUUID is the application's policy-binding-model UUID and
	// targetSlug its slug; the controller resolves both before syncing.
	targetUUID string
	targetSlug string
	subject    bindingSubject

	observed *api.PolicyBinding
}

func (a *policyBindingAdapter) Kind() string { return "PolicyBinding" }

// DesiredName describes the binding for messages and events. It is never sent
// to authentik.
func (a *policyBindingAdapter) DesiredName() string {
	spec := a.binding.Spec
	var subject string
	switch {
	case spec.Group != nil:
		subject = fmt.Sprintf("group %q", spec.Group.ExistingName)
	case spec.User != nil:
		subject = fmt.Sprintf("user %q", spec.User.ExistingUsername)
	case spec.Policy != nil:
		subject = fmt.Sprintf("policy %q", spec.Policy.ExistingName)
	}
	return fmt.Sprintf("%s on application %q", subject, a.targetSlug)
}

// NameIgnoresCluster reports that a binding's identity is not scoped by the
// cluster identity: a target and subject mean the same thing to every operator
// sharing the instance.
func (a *policyBindingAdapter) NameIgnoresCluster() bool { return true }

func (a *policyBindingAdapter) Exists(ctx context.Context, id string) (bool, error) {
	const op = "retrieve policy binding"

	found, resp, err := a.client.API().PoliciesAPI.PoliciesBindingsRetrieve(ctx, id).Execute()
	if err != nil {
		mapped := authentik.MapResponseError(op, resp, err)
		if authentik.IsNotFound(mapped) {
			return false, nil
		}
		return false, mapped
	}
	a.observed = found
	return true, nil
}

// FindByName looks for a binding on the target that attaches the same
// subject. More than one is ambiguous: authentik allows duplicates, and
// adopting either would leave the other deciding access unmanaged.
func (a *policyBindingAdapter) FindByName(ctx context.Context) (string, error) {
	const op = "list policy bindings"

	bindings, err := listBindings(ctx, a.client, a.targetUUID)
	if err != nil {
		return "", err
	}

	var matches []api.PolicyBinding
	for i := range bindings {
		if a.subject.matches(&bindings[i]) {
			matches = append(matches, bindings[i])
		}
	}

	switch len(matches) {
	case 0:
		return "", authentik.NotFound(op, "policy binding", a.DesiredName())
	case 1:
		a.observed = &matches[0]
		return matches[0].Pk, nil
	default:
		return "", authentik.Ambiguous(op, "policy binding", a.DesiredName(), len(matches))
	}
}

func (a *policyBindingAdapter) Create(ctx context.Context) (string, error) {
	const op = "create policy binding"

	created, resp, err := a.client.API().PoliciesAPI.PoliciesBindingsCreate(ctx).
		PolicyBindingRequest(a.buildRequest()).Execute()
	if err != nil {
		return "", authentik.MapResponseError(op, resp, err)
	}
	a.observed = created
	return created.Pk, nil
}

func (a *policyBindingAdapter) Update(ctx context.Context, id string) (bool, error) {
	const op = "update policy binding"

	updated, resp, err := a.client.API().PoliciesAPI.PoliciesBindingsUpdate(ctx, id).
		PolicyBindingRequest(a.buildRequest()).Execute()
	if err != nil {
		return false, authentik.MapResponseError(op, resp, err)
	}

	changed := a.observed == nil || !bindingEquivalent(a.observed, updated)
	a.observed = updated
	return changed, nil
}

func (a *policyBindingAdapter) Delete(ctx context.Context, id string) error {
	const op = "delete policy binding"

	resp, err := a.client.API().PoliciesAPI.PoliciesBindingsDestroy(ctx, id).Execute()
	if err != nil {
		return authentik.MapResponseError(op, resp, err)
	}
	return nil
}

// buildRequest turns the spec into an authentik request.
//
// Fields the spec leaves unset are omitted, so authentik keeps their current
// value. The subject is the exception: the two subjects not in use are sent as
// null, because authentik keeps an omitted one, and a binding left holding
// both the old subject and the new one is rejected.
func (a *policyBindingAdapter) buildRequest() api.PolicyBindingRequest {
	spec := a.binding.Spec

	// order is required on every request. A new binding gets 0, authentik's
	// own default; an existing one keeps its order unless the spec sets one.
	var order int32
	switch {
	case spec.Order != nil:
		order = *spec.Order
	case a.observed != nil:
		order = a.observed.Order
	}

	req := *api.NewPolicyBindingRequest(a.targetUUID, order)
	req.Group.Set(a.subject.group)
	req.User.Set(a.subject.user)
	req.Policy.Set(a.subject.policy)

	if spec.Negate != nil {
		req.SetNegate(*spec.Negate)
	}
	if spec.Enabled != nil {
		req.SetEnabled(*spec.Enabled)
	}
	if spec.Timeout != nil {
		req.SetTimeout(*spec.Timeout)
	}
	if spec.FailureResult != nil {
		req.SetFailureResult(*spec.FailureResult)
	}
	return req
}

// bindingEquivalent reports whether two binding states agree in every field
// the operator manages.
func bindingEquivalent(a, b *api.PolicyBinding) bool {
	return a.Target == b.Target &&
		a.Order == b.Order &&
		ptrEqual(a.Group.Get(), b.Group.Get()) &&
		ptrEqual(a.User.Get(), b.User.Get()) &&
		ptrEqual(a.Policy.Get(), b.Policy.Get()) &&
		a.GetNegate() == b.GetNegate() &&
		a.GetEnabled() == b.GetEnabled() &&
		a.GetTimeout() == b.GetTimeout() &&
		a.GetFailureResult() == b.GetFailureResult()
}

func ptrEqual[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// listBindings returns every binding attached to a target, following pages.
func listBindings(ctx context.Context, c authentik.Client, target string) ([]api.PolicyBinding, error) {
	const op = "list policy bindings"

	var all []api.PolicyBinding
	for page := int32(1); ; page++ {
		list, resp, err := c.API().PoliciesAPI.PoliciesBindingsList(ctx).
			Target(target).Page(page).PageSize(bindingPageSize).Execute()
		if err != nil {
			return nil, authentik.MapResponseError(op, resp, err)
		}
		if list == nil {
			return all, nil
		}
		for _, b := range list.Results {
			// The target filter is exact today; re-check so a future loosening
			// cannot attach another object's bindings to this one.
			if b.Target == target {
				all = append(all, b)
			}
		}
		if list.Pagination.Next == 0 {
			return all, nil
		}
	}
}

// countEnabledBindings reports how many enabled bindings authentik holds for
// a target, whoever created them.
func countEnabledBindings(ctx context.Context, c authentik.Client, target string) (int32, error) {
	bindings, err := listBindings(ctx, c, target)
	if err != nil {
		return 0, err
	}
	var n int32
	for _, b := range bindings {
		if b.GetEnabled() {
			n++
		}
	}
	return n, nil
}
