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

package e2e

// The tests in this file adopt an object that already exists in authentik,
// with every optional field set to something other than its default, using a
// manifest that declares only what is required. After two reconciles, every
// field the manifest does not set must be exactly as it was.
//
// Updates are full PUTs, so this is the property that decides whether adopting
// an existing configuration is safe: anything the operator sends for a field
// the manifest leaves out - a schema default, an empty list, an explicit null -
// silently overwrites what an administrator configured.

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
	"rka.sh/authentik-operator/test/utils"
)

// liveFixtures are the instance-wide objects the preserved fields point at.
type liveFixtures struct {
	authorizationFlow string
	invalidationFlow  string
	certificate       string
	scopeMapping      string
}

func lookupFixtures(t *testing.T, ctx context.Context, raw utils.RawAPI) liveFixtures {
	t.Helper()
	return liveFixtures{
		authorizationFlow: raw.FirstPK(t, ctx, "flows/instances/?slug="+defaultAuthorizationFlow),
		invalidationFlow:  raw.FirstPK(t, ctx, "flows/instances/?slug="+defaultInvalidationFlow),
		certificate:       raw.FirstPK(t, ctx, "crypto/certificatekeypairs/?has_key=true"),
		scopeMapping:      raw.FirstPK(t, ctx, "propertymappings/provider/scope/"),
	}
}

func TestAdoptionPreservesUnmanagedApplicationFields(t *testing.T) {
	cfg, c := setup(t)
	ctx := context.Background()
	ns := newConnection(t, ctx, c, cfg)
	raw := utils.RawAPI{BaseURL: cfg.AuthentikURL, Token: cfg.AuthentikToken}

	fx := lookupFixtures(t, ctx, raw)

	// The application's provider is attached in authentik and not mentioned in
	// the manifest. Detaching it would leave the application unable to
	// authenticate anyone.
	provider := raw.Do(t, ctx, http.MethodPost, "providers/proxy/", map[string]any{
		"name":               utils.UniqueName(ns, "preserved-app-provider"),
		"authorization_flow": fx.authorizationFlow,
		"invalidation_flow":  fx.invalidationFlow,
		"external_host":      "https://preserved-app.example.com",
		"mode":               "forward_single",
	})
	providerPath := fmt.Sprintf("providers/proxy/%v/", provider["pk"])
	t.Cleanup(func() { raw.DeleteIfPresent(t, context.Background(), providerPath) })

	slug := utils.UniqueName(ns, "preserved-app")
	path := "core/applications/" + slug + "/"
	raw.Do(t, ctx, http.MethodPost, "core/applications/", map[string]any{
		"name":               "Preserved example",
		"slug":               slug,
		"provider":           provider["pk"],
		"meta_launch_url":    "https://launch.example.com",
		"meta_description":   "Set by hand in authentik",
		"meta_publisher":     "Example publisher",
		"group":              "Example group",
		"open_in_new_tab":    true,
		"meta_hide":          true,
		"policy_engine_mode": "all",
	})
	t.Cleanup(func() { raw.DeleteIfPresent(t, context.Background(), path) })
	before := raw.Do(t, ctx, http.MethodGet, path, nil)

	app := &authentikv1alpha1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "preserved-app", Namespace: ns},
		Spec: authentikv1alpha1.ApplicationSpec{
			// Access control is not what this test is about.
			Access:        publicAccess(),
			ConnectionRef: authentikv1alpha1.ConnectionReference{Name: "primary"},
			Slug:          slug,
			Name:          "Preserved example",
			Adoption:      authentikv1alpha1.AdoptionPolicyAdoptExisting,
			Deletion:      authentikv1alpha1.DeletionPolicyOrphan,
		},
	}
	if err := c.Create(ctx, app); err != nil {
		t.Fatalf("creating application: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, app,
		authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)
	utils.ForceReconcile(t, ctx, c, app, app.ManagedStatus, readyTimeout)

	after := raw.Do(t, ctx, http.MethodGet, path, nil)
	utils.AssertFieldsUnchanged(t, "application", before, after,
		"meta_launch_url", "meta_description", "meta_publisher", "group",
		"open_in_new_tab", "meta_hide", "policy_engine_mode",
		"provider", "backchannel_providers")
}

func TestAdoptionPreservesUnmanagedOAuth2ProviderFields(t *testing.T) {
	cfg, c := setup(t)
	ctx := context.Background()
	ns := newConnection(t, ctx, c, cfg)
	raw := utils.RawAPI{BaseURL: cfg.AuthentikURL, Token: cfg.AuthentikToken}
	fx := lookupFixtures(t, ctx, raw)

	name := utils.UniqueName(ns, "preserved-oauth2")
	created := raw.Do(t, ctx, http.MethodPost, "providers/oauth2/", map[string]any{
		"name":               name,
		"authorization_flow": fx.authorizationFlow,
		"invalidation_flow":  fx.invalidationFlow,
		"redirect_uris": []map[string]any{
			{"matching_mode": "strict", "url": "https://app.example.com/callback"},
			{"matching_mode": "regex", "url": "https://.*\\.example\\.com/callback"},
		},
		"client_type":                "public",
		"client_id":                  "preserved-" + name,
		"access_code_validity":       "minutes=5",
		"access_token_validity":      "minutes=30",
		"refresh_token_validity":     "days=14",
		"include_claims_in_id_token": false,
		"signing_key":                fx.certificate,
		"property_mappings":          []string{fx.scopeMapping},
		"sub_mode":                   "user_email",
		"issuer_mode":                "global",
		"logout_uri":                 "https://app.example.com/logout",
		"logout_method":              "frontchannel",
	})
	path := fmt.Sprintf("providers/oauth2/%v/", created["pk"])
	t.Cleanup(func() { raw.DeleteIfPresent(t, context.Background(), path) })
	before := raw.Do(t, ctx, http.MethodGet, path, nil)

	spec := newProviderSpec()
	spec.RedirectURIs = nil // left to authentik, like every other optional field here
	spec.Name = name
	spec.Adoption = authentikv1alpha1.AdoptionPolicyAdoptExisting
	spec.Deletion = authentikv1alpha1.DeletionPolicyOrphan
	provider := &authentikv1alpha1.OAuth2Provider{
		ObjectMeta: metav1.ObjectMeta{Name: "preserved-oauth2", Namespace: ns},
		Spec:       spec,
	}
	if err := c.Create(ctx, provider); err != nil {
		t.Fatalf("creating provider: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, provider,
		authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)
	utils.ForceReconcile(t, ctx, c, provider, provider.ManagedStatus, readyTimeout)

	after := raw.Do(t, ctx, http.MethodGet, path, nil)
	utils.AssertFieldsUnchanged(t, "oauth2 provider", before, after,
		"client_type", "client_id", "client_secret", "redirect_uris",
		"access_code_validity", "access_token_validity", "refresh_token_validity",
		"include_claims_in_id_token", "signing_key", "encryption_key", "property_mappings",
		"sub_mode", "issuer_mode", "logout_uri", "logout_method", "grant_types")
}

func TestAdoptionPreservesUnmanagedProxyProviderFields(t *testing.T) {
	cfg, c := setup(t)
	ctx := context.Background()
	ns := newConnection(t, ctx, c, cfg)
	raw := utils.RawAPI{BaseURL: cfg.AuthentikURL, Token: cfg.AuthentikToken}
	fx := lookupFixtures(t, ctx, raw)

	name := utils.UniqueName(ns, "preserved-proxy")
	created := raw.Do(t, ctx, http.MethodPost, "providers/proxy/", map[string]any{
		"name":                          name,
		"authorization_flow":            fx.authorizationFlow,
		"invalidation_flow":             fx.invalidationFlow,
		"external_host":                 "https://preserved.example.com",
		"mode":                          "forward_single",
		"skip_path_regex":               "^/health$\n^/metrics$",
		"cookie_domain":                 "example.com",
		"intercept_header_auth":         false,
		"basic_auth_enabled":            true,
		"basic_auth_user_attribute":     "example_user",
		"basic_auth_password_attribute": "example_password",
		"certificate":                   fx.certificate,
		"property_mappings":             []string{fx.scopeMapping},
		"access_token_validity":         "hours=2",
		"refresh_token_validity":        "days=7",
		"internal_host_ssl_validation":  false,
	})
	path := fmt.Sprintf("providers/proxy/%v/", created["pk"])
	t.Cleanup(func() { raw.DeleteIfPresent(t, context.Background(), path) })
	before := raw.Do(t, ctx, http.MethodGet, path, nil)

	provider := &authentikv1alpha1.ProxyProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "preserved-proxy", Namespace: ns},
		Spec: authentikv1alpha1.ProxyProviderSpec{
			ProviderCommonSpec: authentikv1alpha1.ProviderCommonSpec{
				ConnectionRef:     authentikv1alpha1.ConnectionReference{Name: "primary"},
				Name:              name,
				AuthorizationFlow: authentikv1alpha1.FlowReference{Name: flowAuthorization},
				InvalidationFlow:  authentikv1alpha1.FlowReference{Name: flowInvalidation},
				Adoption:          authentikv1alpha1.AdoptionPolicyAdoptExisting,
				Deletion:          authentikv1alpha1.DeletionPolicyOrphan,
			},
			ExternalHost: "https://preserved.example.com",
			Mode:         authentikv1alpha1.ProxyModeForwardSingle,
		},
	}
	if err := c.Create(ctx, provider); err != nil {
		t.Fatalf("creating provider: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, provider,
		authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)
	utils.ForceReconcile(t, ctx, c, provider, provider.ManagedStatus, readyTimeout)

	after := raw.Do(t, ctx, http.MethodGet, path, nil)
	utils.AssertFieldsUnchanged(t, "proxy provider", before, after,
		"mode", "skip_path_regex", "cookie_domain", "intercept_header_auth",
		"basic_auth_enabled", "basic_auth_user_attribute", "basic_auth_password_attribute",
		"certificate", "property_mappings", "access_token_validity", "refresh_token_validity",
		"internal_host_ssl_validation", "client_id")
}

// An operator-managed outpost (not one referenced by name) is updated from
// its spec, and authentik replaces its whole config on every update. Adopting
// one with no config declared must not erase what it has.
func TestAdoptionPreservesUnmanagedOutpostConfig(t *testing.T) {
	cfg, c := setup(t)
	ctx := context.Background()
	ns := newConnection(t, ctx, c, cfg)
	raw := utils.RawAPI{BaseURL: cfg.AuthentikURL, Token: cfg.AuthentikToken}
	fx := lookupFixtures(t, ctx, raw)

	// authentik refuses an outpost with no providers.
	member := raw.Do(t, ctx, http.MethodPost, "providers/proxy/", map[string]any{
		"name":               utils.UniqueName(ns, "outpost-member"),
		"authorization_flow": fx.authorizationFlow,
		"invalidation_flow":  fx.invalidationFlow,
		"external_host":      "https://member.example.com",
		"mode":               "forward_single",
	})
	memberPath := fmt.Sprintf("providers/proxy/%v/", member["pk"])
	t.Cleanup(func() { raw.DeleteIfPresent(t, context.Background(), memberPath) })

	name := utils.UniqueName(ns, "preserved-outpost")
	created := raw.Do(t, ctx, http.MethodPost, "outposts/instances/", map[string]any{
		"name":      name,
		"type":      "proxy",
		"providers": []any{member["pk"]},
		"config": map[string]any{
			"authentik_host":          "https://auth.example.com",
			"authentik_host_insecure": true,
			"log_level":               "debug",
			"docker_labels":           map[string]any{"example": "label"},
			"refresh_interval":        "minutes=7",
		},
	})
	path := fmt.Sprintf("outposts/instances/%v/", created["pk"])
	t.Cleanup(func() { raw.DeleteIfPresent(t, context.Background(), path) })
	before := raw.Do(t, ctx, http.MethodGet, path, nil)

	outpost := &authentikv1alpha1.Outpost{
		ObjectMeta: metav1.ObjectMeta{Name: "preserved-outpost", Namespace: ns},
		Spec: authentikv1alpha1.OutpostSpec{
			ConnectionRef: authentikv1alpha1.ConnectionReference{Name: "primary"},
			Name:          name,
			Type:          authentikv1alpha1.OutpostTypeProxy,
			Adoption:      authentikv1alpha1.AdoptionPolicyAdoptExisting,
			Deletion:      authentikv1alpha1.DeletionPolicyOrphan,
		},
	}
	if err := c.Create(ctx, outpost); err != nil {
		t.Fatalf("creating outpost: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, outpost,
		authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)
	utils.ForceReconcile(t, ctx, c, outpost, outpost.ManagedStatus, readyTimeout)

	after := raw.Do(t, ctx, http.MethodGet, path, nil)
	utils.AssertFieldsUnchanged(t, "outpost", before, after,
		"config", "providers", "service_connection")
}
