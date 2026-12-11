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
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "goauthentik.io/api/v3"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
)

func observedApplication(provider *int32, backchannel []int32) *api.Application {
	app := api.NewApplication("pk", "pbm-uuid", "Example", "example-app",
		*api.NewNullableProvider(nil), nil,
		*api.NewNullableString(nil), *api.NewNullableString(nil),
		*api.NewNullableThemedUrls(nil))
	app.Provider.Set(provider)
	app.SetBackchannelProviders(backchannel)
	return app
}

func publicAccess() *authentikv1alpha1.ApplicationAccess {
	return &authentikv1alpha1.ApplicationAccess{Public: ptrBool(true)}
}

// A restricted application must never be reachable by everyone, even for the
// moments between being created and being bound. authentik lets every user
// through an application with no bindings, so the providers - the only way
// in - are withheld until a binding exists. Once attached they are never
// detached by a reconcile.
func TestRestrictedApplicationWithholdsProvidersUntilBound(t *testing.T) {
	tests := []struct {
		name         string
		access       *authentikv1alpha1.ApplicationAccess
		observed     *api.Application
		bindings     int32
		wantProvider string
		wantBackchan string
		wantWithheld bool
	}{
		{
			name:         "a new restricted application is created without providers",
			wantProvider: "",
			wantBackchan: "",
			wantWithheld: true,
		},
		{
			name:         "an unbound restricted application stays without providers",
			observed:     observedApplication(nil, nil),
			wantProvider: "",
			wantBackchan: "",
			wantWithheld: true,
		},
		{
			name:         "a bound restricted application gets its providers",
			observed:     observedApplication(nil, nil),
			bindings:     1,
			wantProvider: `"provider":7`,
			wantBackchan: `"backchannel_providers":[9]`,
		},
		{
			name:         "an application already attached is not detached while unbound",
			observed:     observedApplication(ptr32(5), nil),
			wantProvider: `"provider":7`,
			wantBackchan: `"backchannel_providers":[9]`,
		},
		{
			name:         "a back-channel provider alone counts as attached",
			observed:     observedApplication(nil, []int32{3}),
			wantProvider: `"provider":7`,
			wantBackchan: `"backchannel_providers":[9]`,
		},
		{
			name:         "a public application gets its providers without bindings",
			access:       publicAccess(),
			wantProvider: `"provider":7`,
			wantBackchan: `"backchannel_providers":[9]`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			app := &authentikv1alpha1.Application{}
			app.Spec.Slug = "example-app"
			app.Spec.Access = tc.access
			app.Spec.ProviderRef = &authentikv1alpha1.ProviderReference{Name: "example-provider"}
			app.Spec.BackchannelProviderRefs = []authentikv1alpha1.ProviderReference{{Name: "example-ldap"}}

			adapter := &applicationAdapter{
				app: app, providerID: ptr32(7), backchannelProviderIDs: []int32{9},
				observed: tc.observed, enabledBindings: tc.bindings,
			}
			raw, err := json.Marshal(adapter.buildRequest())
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			body := string(raw)

			assertField(t, body, "provider", tc.wantProvider)
			assertField(t, body, "backchannel_providers", tc.wantBackchan)
			if adapter.providerWithheld != tc.wantWithheld {
				t.Errorf("providerWithheld = %v, want %v", adapter.providerWithheld, tc.wantWithheld)
			}
		})
	}
}

// Ready means usable as declared. A restricted application with no binding is
// not, and the reason says which way: nobody can use it yet, or everybody can.
// Synced stays true, because the sync itself succeeded.
func TestApplicationReadyReflectsAccess(t *testing.T) {
	tests := []struct {
		name       string
		access     *authentikv1alpha1.ApplicationAccess
		observed   *api.Application
		bindings   int32
		wantReady  metav1.ConditionStatus
		wantReason string
		wantRetry  bool
	}{
		{
			name: "restricted and bound", observed: observedApplication(ptr32(5), nil), bindings: 2,
			wantReady: metav1.ConditionTrue, wantReason: authentikv1alpha1.ReasonSucceeded,
		},
		{
			name: "restricted, unbound, no provider yet", observed: observedApplication(nil, nil),
			wantReady: metav1.ConditionFalse, wantReason: authentikv1alpha1.ReasonAccessPending, wantRetry: true,
		},
		{
			name: "restricted, unbound, already open", observed: observedApplication(ptr32(5), nil),
			wantReady: metav1.ConditionFalse, wantReason: authentikv1alpha1.ReasonAccessUnrestricted, wantRetry: true,
		},
		{
			name: "public and unbound", access: publicAccess(), observed: observedApplication(ptr32(5), nil),
			wantReady: metav1.ConditionTrue, wantReason: authentikv1alpha1.ReasonSucceeded,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			app := &authentikv1alpha1.Application{}
			app.Generation = 3
			app.Spec.Access = tc.access
			adapter := &applicationAdapter{app: app, observed: tc.observed, enabledBindings: tc.bindings}

			result := (&ApplicationReconciler{}).markAccess(app, adapter)

			ready := meta.FindStatusCondition(app.Status.Conditions, authentikv1alpha1.ConditionReady)
			if ready == nil || ready.Status != tc.wantReady || ready.Reason != tc.wantReason {
				t.Errorf("Ready = %+v, want %s/%s", ready, tc.wantReady, tc.wantReason)
			}
			synced := meta.FindStatusCondition(app.Status.Conditions, authentikv1alpha1.ConditionSynced)
			if synced == nil || synced.Status != metav1.ConditionTrue {
				t.Errorf("Synced = %+v, want True: the sync succeeded", synced)
			}
			if (result.RequeueAfter > 0) != tc.wantRetry {
				t.Errorf("requeue = %v, want %v", result.RequeueAfter, tc.wantRetry)
			}
		})
	}
}

func TestAccessRestrictedDefaultsToTrue(t *testing.T) {
	app := &authentikv1alpha1.Application{}
	if !app.AccessRestricted() {
		t.Error("an application with no spec.access must be restricted")
	}
	app.Spec.Access = &authentikv1alpha1.ApplicationAccess{Restricted: ptrBool(true)}
	if !app.AccessRestricted() {
		t.Error("restricted: true must be restricted")
	}
	app.Spec.Access = publicAccess()
	if app.AccessRestricted() {
		t.Error("public: true must lift the restriction")
	}
}

// A binding changing subject must clear the old one: authentik keeps a field
// the request omits, and rejects a binding holding two subjects.
func TestPolicyBindingRequestClearsUnusedSubjects(t *testing.T) {
	group := "group-uuid"
	binding := &authentikv1alpha1.PolicyBinding{}
	adapter := &policyBindingAdapter{
		binding: binding, targetUUID: "target-uuid", subject: bindingSubject{group: &group},
	}

	raw, err := json.Marshal(adapter.buildRequest())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	body := string(raw)
	for _, want := range []string{`"group":"group-uuid"`, `"user":null`, `"policy":null`, `"target":"target-uuid"`, `"order":0`} {
		if !strings.Contains(body, want) {
			t.Errorf("body %s does not contain %s", body, want)
		}
	}
	for _, unset := range []string{"negate", "enabled", "timeout", "failure_result"} {
		assertField(t, body, unset, "")
	}
}

// Fields the spec leaves out keep authentik's value, including the required
// order, which is sent back as observed.
func TestPolicyBindingRequestKeepsUndeclaredFields(t *testing.T) {
	user := int32(42)
	observed := api.NewPolicyBinding("binding-uuid",
		*api.NewNullablePolicy(nil), *api.NewNullablePartialGroup(nil), *api.NewNullablePartialUser(nil),
		"target-uuid", 15, *api.NewNullableTime(nil), false)

	binding := &authentikv1alpha1.PolicyBinding{}
	adapter := &policyBindingAdapter{
		binding: binding, targetUUID: "target-uuid", subject: bindingSubject{user: &user}, observed: observed,
	}
	raw, _ := json.Marshal(adapter.buildRequest())
	assertField(t, string(raw), "order", `"order":15`)

	binding.Spec.Order = ptr32(3)
	binding.Spec.Enabled = ptrBool(false)
	raw, _ = json.Marshal(adapter.buildRequest())
	assertField(t, string(raw), "order", `"order":3`)
	assertField(t, string(raw), "enabled", `"enabled":false`)
}

func TestBindingSubjectMatchesOnlyItsOwnKind(t *testing.T) {
	group, policy := "same-uuid", "same-uuid"
	b := api.PolicyBinding{}
	b.Group.Set(&group)

	if !(bindingSubject{group: &group}).matches(&b) {
		t.Error("a group subject must match a binding of that group")
	}
	if (bindingSubject{policy: &policy}).matches(&b) {
		t.Error("a policy subject must not match a group binding, even with an equal key")
	}
}
