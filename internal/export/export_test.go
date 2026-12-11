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

package export

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "goauthentik.io/api/v3"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
	"rka.sh/authentik-operator/internal/authentik"
)

const (
	flowAuthz        = "11111111-0000-0000-0000-000000000001"
	flowInvalidation = "11111111-0000-0000-0000-000000000002"
	mappingOpenID    = "22222222-0000-0000-0000-000000000001"
	certPK           = "33333333-0000-0000-0000-000000000001"
	secretValue      = "do-not-export-this-client-secret"
)

func page[T any](results []T) map[string]any {
	return map[string]any{"pagination": api.NewPagination(0, 0, float32(len(results)), 1, 1, 1, float32(len(results))),
		"results": results, "autocomplete": map[string]any{}}
}

func none() api.NullableString { return *api.NewNullableString(nil) }

// fakeAuthentik serves one page of fixtures per list endpoint, built from the
// generated models so the client's required-property checks pass.
func fakeAuthentik(t *testing.T) *httptest.Server {
	t.Helper()

	oauth2 := api.NewOAuth2Provider(10, "Example OIDC", flowAuthz, flowInvalidation, "", none(), none(), none(), none(),
		"OAuth2/OpenID Provider", "", "", []api.RedirectURI{*api.NewRedirectURI(api.MATCHINGMODEENUM_STRICT, "https://app.example.com/cb")})
	oauth2.PropertyMappings = []string{mappingOpenID}
	oauth2.SetClientId("example-client-id")
	oauth2.SetClientSecret(secretValue)
	oauth2.SetClientType(api.CLIENTTYPEENUM_CONFIDENTIAL)
	oauth2.SetSigningKey(certPK)

	proxy := api.NewProxyProvider(20, "Example Proxy", flowAuthz, flowInvalidation, "", none(), none(), none(), none(),
		"Proxy Provider", "", "", "client", "https://proxied.example.com", []api.RedirectURI{}, []string{})
	proxy.SetMode(api.PROXYMODE_FORWARD_SINGLE)
	proxy.SetInternalHost("http://stale.internal") // kept by authentik after a mode change
	proxy.SetSkipPathRegex("^/api/")

	// authentik lists every proxy provider among its OAuth2 providers too.
	proxyAsOAuth2 := api.NewOAuth2Provider(20, "Example Proxy", flowAuthz, flowInvalidation, "", none(), none(), none(), none(),
		"Proxy Provider", "", "", []api.RedirectURI{})

	ldapObj := api.NewProvider(30, "Example LDAP", "", none(), none(), none(), none(), "LDAP Provider", "", "")

	open := api.NewApplication("a1", "pbm-open", "Open App", "open-app", *api.NewNullableProvider(nil), []api.Provider{}, none(), none(), *api.NewNullableThemedUrls(nil))
	open.SetProvider(20)
	closed := api.NewApplication("a2", "pbm-closed", "Closed App", "closed-app", *api.NewNullableProvider(nil), []api.Provider{}, none(), none(), *api.NewNullableThemedUrls(nil))
	closed.SetProvider(10)
	closed.SetMetaLaunchUrl("https://app.example.com")
	directory := api.NewApplication("a3", "pbm-dir", "Directory", "directory", *api.NewNullableProvider(ldapObj), []api.Provider{}, none(), none(), *api.NewNullableThemedUrls(nil))
	directory.SetProvider(30)

	group := api.NewPartialGroup("g1", 1, "example-group")
	groupBinding := api.NewPolicyBinding("b1", *api.NewNullablePolicy(nil), *api.NewNullablePartialGroup(group), *api.NewNullablePartialUser(nil),
		"pbm-closed", 5, *api.NewNullableTime(nil), false)
	groupBinding.SetEnabled(true)
	flowBinding := api.NewPolicyBinding("b2", *api.NewNullablePolicy(nil), *api.NewNullablePartialGroup(group), *api.NewNullablePartialUser(nil),
		"pbm-some-flow", 0, *api.NewNullableTime(nil), false)

	embedded := api.NewOutpost("o1", "authentik Embedded Outpost", api.OUTPOSTTYPEENUM_PROXY, []int32{20}, []api.Provider{},
		*api.NewNullableServiceConnection(nil), 0, "", map[string]any{})
	embedded.SetManaged("goauthentik.io/outposts/embedded")
	standalone := api.NewOutpost("o2", "example-outpost", api.OUTPOSTTYPEENUM_PROXY, []int32{20}, []api.Provider{},
		*api.NewNullableServiceConnection(nil), 0, "", map[string]any{})

	routes := map[string]any{
		"/api/v3/core/applications/":          page([]api.Application{*open, *closed, *directory}),
		"/api/v3/providers/oauth2/":           page([]api.OAuth2Provider{*oauth2, *proxyAsOAuth2}),
		"/api/v3/providers/proxy/":            page([]api.ProxyProvider{*proxy}),
		"/api/v3/providers/saml/":             page([]api.SAMLProvider{}),
		"/api/v3/outposts/instances/":         page([]api.Outpost{*embedded, *standalone}),
		"/api/v3/policies/bindings/":          page([]api.PolicyBinding{*groupBinding, *flowBinding}),
		"/api/v3/propertymappings/all/":       page([]api.PropertyMapping{*api.NewPropertyMapping(mappingOpenID, "Example OpenID scope", "", "", "", "", "")}),
		"/api/v3/crypto/certificatekeypairs/": page([]api.CertificateKeyPair{*api.NewCertificateKeyPair(certPK, "Example Signing Key", none(), none(), *api.NewNullableTime(nil), none(), true, *api.NewNullableCertificateKeyPairKeyTypeEnum(nil), "", "", none())}),
		"/api/v3/flows/instances/": page([]api.Flow{
			*api.NewFlow(flowAuthz, "", "", "example-authz", "", api.FLOWDESIGNATIONENUM_AUTHORIZATION, "", *api.NewNullableThemedUrls(nil), []string{}, []string{}, 0, ""),
			*api.NewFlow(flowInvalidation, "", "", "example-invalidation", "", api.FLOWDESIGNATIONENUM_INVALIDATION, "", *api.NewNullableThemedUrls(nil), []string{}, []string{}, 0, ""),
		}),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("export sent %s %s; it must only read", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, ok := routes[r.URL.Path]
		if !ok {
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runExport(t *testing.T, apps ...string) (*Result, string) {
	t.Helper()
	srv := fakeAuthentik(t)
	c, err := authentik.New(authentik.Config{BaseURL: srv.URL, Token: "test"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := Export(context.Background(), c, Options{Namespace: "example", Connection: "example-connection", Applications: apps})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	var buf bytes.Buffer
	if err := Write(&buf, res); err != nil {
		t.Fatal(err)
	}
	return res, buf.String()
}

func find[T client.Object](t *testing.T, res *Result, name string) T {
	t.Helper()
	for _, obj := range res.Objects {
		if typed, ok := obj.(T); ok && obj.GetName() == name {
			return typed
		}
	}
	var zero T
	t.Fatalf("no %T named %q in export; have %v", zero, name, names(res))
	return zero
}

func names(res *Result) []string {
	out := make([]string, 0, len(res.Objects))
	for _, o := range res.Objects {
		out = append(out, o.GetObjectKind().GroupVersionKind().Kind+"/"+o.GetName())
	}
	return out
}

func TestExportNeverIncludesSecrets(t *testing.T) {
	_, yaml := runExport(t)
	if strings.Contains(yaml, secretValue) {
		t.Fatal("the export contains an OAuth2 client secret")
	}
}

func TestExportedResourcesObserveAndOrphan(t *testing.T) {
	res, yaml := runExport(t)
	if strings.Contains(yaml, "deletionPolicy") {
		t.Error("export sets deletionPolicy; it must be left unset so an adopted object is orphaned")
	}
	for _, obj := range res.Objects {
		managed, ok := obj.(interface {
			ManagementPolicy() authentikv1alpha1.ManagementPolicy
			AdoptionPolicy() authentikv1alpha1.AdoptionPolicy
			DeletionPolicy() authentikv1alpha1.DeletionPolicy
		})
		if !ok {
			continue // Flow, PropertyMapping and CertificateKeyPair only reference.
		}
		if managed.ManagementPolicy() != authentikv1alpha1.ManagementPolicyObserve ||
			managed.AdoptionPolicy() != authentikv1alpha1.AdoptionPolicyAdoptExisting ||
			managed.DeletionPolicy() != authentikv1alpha1.DeletionPolicyOrphan {
			t.Errorf("%s/%s: management %q adoption %q deletion %q; want Observe, AdoptExisting, Orphan",
				obj.GetObjectKind().GroupVersionKind().Kind, obj.GetName(),
				managed.ManagementPolicy(), managed.AdoptionPolicy(), managed.DeletionPolicy())
		}
	}
}

func TestExportMapsProvidersAndReferences(t *testing.T) {
	res, _ := runExport(t)

	o := find[*authentikv1alpha1.OAuth2Provider](t, res, "example-oidc")
	if o.Spec.Name != "Example OIDC" || o.Spec.ClientID != "example-client-id" || o.Spec.ClientType != "confidential" {
		t.Errorf("oauth2 spec = %+v", o.Spec)
	}
	if o.Spec.AuthorizationFlow.Name != "example-authz" || o.Spec.InvalidationFlow.Name != "example-invalidation" {
		t.Errorf("flows = %+v / %+v", o.Spec.AuthorizationFlow, o.Spec.InvalidationFlow)
	}
	if o.Spec.SigningKeyPair == nil || o.Spec.SigningKeyPair.Name != "example-signing-key" {
		t.Errorf("signing key = %+v", o.Spec.SigningKeyPair)
	}
	if len(o.Spec.PropertyMappings) != 1 || o.Spec.PropertyMappings[0].Name != "example-openid-scope" {
		t.Errorf("mappings = %+v", o.Spec.PropertyMappings)
	}
	if len(o.Spec.RedirectURIs) != 1 || o.Spec.RedirectURIs[0].URL != "https://app.example.com/cb" {
		t.Errorf("redirect URIs = %+v", o.Spec.RedirectURIs)
	}
	find[*authentikv1alpha1.Flow](t, res, "example-authz")
	find[*authentikv1alpha1.CertificateKeyPair](t, res, "example-signing-key")

	p := find[*authentikv1alpha1.ProxyProvider](t, res, "example-proxy")
	if p.Spec.Mode != authentikv1alpha1.ProxyModeForwardSingle || p.Spec.SkipPathRegex != "^/api/" {
		t.Errorf("proxy spec = %+v", p.Spec)
	}
	if p.Spec.InternalHost != "" {
		t.Error("exported an internal host with a forwarding mode, which the CRD refuses")
	}
	if len(p.Spec.OutpostRefs) != 2 {
		t.Fatalf("outpost refs = %+v, want the embedded and the standalone outpost", p.Spec.OutpostRefs)
	}
	emb := find[*authentikv1alpha1.Outpost](t, res, p.Spec.OutpostRefs[0].Name)
	if !emb.Spec.Embedded || emb.Spec.ExistingOutpostName != "" {
		t.Errorf("embedded outpost spec = %+v", emb.Spec)
	}
	std := find[*authentikv1alpha1.Outpost](t, res, p.Spec.OutpostRefs[1].Name)
	if std.Spec.ExistingOutpostName != "example-outpost" || std.Spec.Type != "" {
		t.Errorf("standalone outpost must be referenced, not owned: %+v", std.Spec)
	}
}

func TestExportApplicationsAndBindings(t *testing.T) {
	res, _ := runExport(t)

	closed := find[*authentikv1alpha1.Application](t, res, "closed-app")
	if closed.Spec.ProviderRef == nil || closed.Spec.ProviderRef.Kind != authentikv1alpha1.ProviderKindOAuth2 ||
		closed.Spec.ProviderRef.Name != "example-oidc" {
		t.Errorf("provider ref = %+v", closed.Spec.ProviderRef)
	}
	if !closed.AccessRestricted() {
		t.Error("an application with an enabled binding must be exported as restricted")
	}
	if closed.Spec.MetaLaunchURL != "https://app.example.com" {
		t.Errorf("launch URL = %q", closed.Spec.MetaLaunchURL)
	}

	open := find[*authentikv1alpha1.Application](t, res, "open-app")
	if open.AccessRestricted() {
		t.Error("an application with no binding admits everyone and must be exported as public, " +
			"or switching it to Manage would detach its provider")
	}

	dir := find[*authentikv1alpha1.Application](t, res, "directory")
	if dir.Spec.ProviderRef == nil || dir.Spec.ProviderRef.ExistingProviderName != "Example LDAP" {
		t.Errorf("a provider kind the operator does not manage must be referenced by name: %+v", dir.Spec.ProviderRef)
	}

	var bindings []*authentikv1alpha1.PolicyBinding
	for _, obj := range res.Objects {
		if b, ok := obj.(*authentikv1alpha1.PolicyBinding); ok {
			bindings = append(bindings, b)
		}
	}
	if len(bindings) != 1 {
		t.Fatalf("got %d bindings, want only the one on an exported application", len(bindings))
	}
	b := bindings[0]
	if b.Spec.Target.Application.Name != "closed-app" || b.Spec.Group == nil ||
		b.Spec.Group.ExistingName != "example-group" || b.Spec.Order == nil || *b.Spec.Order != 5 {
		t.Errorf("binding spec = %+v", b.Spec)
	}
}

func TestExportOnlySelectedApplications(t *testing.T) {
	res, _ := runExport(t, "open-app")
	for _, obj := range res.Objects {
		switch obj.(type) {
		case *authentikv1alpha1.OAuth2Provider:
			t.Error("exported the OAuth2 provider of an application that was not selected")
		case *authentikv1alpha1.Application:
			if obj.GetName() != "open-app" {
				t.Errorf("exported unselected application %s", obj.GetName())
			}
		}
	}
	find[*authentikv1alpha1.ProxyProvider](t, res, "example-proxy")
}

func TestResourceName(t *testing.T) {
	for in, want := range map[string]string{
		"Example Proxy":   "example-proxy",
		"--Weird__Name!!": "weird-name",
		"":                "unnamed",
		"a.b":             "a.b",
	} {
		if got := resourceName(in); got != want {
			t.Errorf("resourceName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExportDoesNotExportAProxyProviderTwice(t *testing.T) {
	res, _ := runExport(t)
	for _, obj := range res.Objects {
		if o, ok := obj.(*authentikv1alpha1.OAuth2Provider); ok && o.Spec.Name == "Example Proxy" {
			t.Error("a proxy provider was also exported as an OAuth2Provider")
		}
	}
}
