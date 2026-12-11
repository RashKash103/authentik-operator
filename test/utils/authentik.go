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

package utils

import (
	"context"
	"testing"
	"time"

	api "goauthentik.io/api/v3"

	"rka.sh/authentik-operator/internal/authentik"
)

// NewAuthentikClient builds a client for mutating authentik directly.
//
// The end-to-end suite uses this to change or remove objects behind the
// operator's back, which is the only way to prove drift correction and
// recreation actually work against a real instance.
func NewAuthentikClient(t *testing.T, baseURL, token string) authentik.Client {
	t.Helper()

	c, err := authentik.New(authentik.Config{
		BaseURL: baseURL,
		Token:   token,
		Timeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("building authentik client: %v", err)
	}
	return c
}

// SetOAuth2SubMode changes a provider's sub mode directly in authentik.
func SetOAuth2SubMode(t *testing.T, ctx context.Context, c authentik.Client, pk int32, mode string) {
	t.Helper()

	patch := api.NewPatchedOAuth2ProviderRequest()
	patch.SetSubMode(api.SubModeEnum(mode))

	_, resp, err := c.API().ProvidersAPI.ProvidersOauth2PartialUpdate(ctx, pk).
		PatchedOAuth2ProviderRequest(*patch).Execute()
	if err != nil {
		t.Fatalf("patching provider %d out of band: %v",
			pk, authentik.MapResponseError("patch provider", resp, err))
	}
}

// DeleteOAuth2Provider removes a provider directly in authentik.
func DeleteOAuth2Provider(t *testing.T, ctx context.Context, c authentik.Client, pk int32) {
	t.Helper()

	resp, err := c.API().ProvidersAPI.ProvidersOauth2Destroy(ctx, pk).Execute()
	if err != nil {
		t.Fatalf("deleting provider %d out of band: %v",
			pk, authentik.MapResponseError("delete provider", resp, err))
	}
}

// WaitForOAuth2SubMode polls authentik until a provider reports the wanted sub
// mode, reporting what it actually saw on timeout.
func WaitForOAuth2SubMode(
	t *testing.T, ctx context.Context, c authentik.Client, pk int32, want string, timeout time.Duration,
) {
	t.Helper()

	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		provider, _, err := c.API().ProvidersAPI.ProvidersOauth2Retrieve(ctx, pk).Execute()
		if err == nil {
			last = string(provider.GetSubMode())
			if last == want {
				return
			}
		}
		time.Sleep(2 * time.Second)
	}

	t.Fatalf("timed out after %s waiting for provider %d to report subMode %q; last saw %q",
		timeout, pk, want, last)
}

// CreateProxyProvider creates a proxy provider directly in authentik, as an
// administrator would in the UI, so a test can adopt something the operator
// never created.
func CreateProxyProvider(
	t *testing.T, ctx context.Context, c authentik.Client,
	name, authorizationFlow, invalidationFlow, externalHost string, mode api.ProxyMode,
) int32 {
	t.Helper()

	authz, err := c.ResolveFlow(ctx, authorizationFlow)
	if err != nil {
		t.Fatalf("resolving flow %q: %v", authorizationFlow, err)
	}
	invalidation, err := c.ResolveFlow(ctx, invalidationFlow)
	if err != nil {
		t.Fatalf("resolving flow %q: %v", invalidationFlow, err)
	}

	req := api.NewProxyProviderRequest(name, authz, invalidation, externalHost)
	req.SetMode(mode)

	created, resp, err := c.API().ProvidersAPI.ProvidersProxyCreate(ctx).
		ProxyProviderRequest(*req).Execute()
	if err != nil {
		t.Fatalf("creating proxy provider %q out of band: %v",
			name, authentik.MapResponseError("create proxy provider", resp, err))
	}
	return created.Pk
}

// GetProxyProvider reads a proxy provider directly from authentik.
func GetProxyProvider(t *testing.T, ctx context.Context, c authentik.Client, pk int32) *api.ProxyProvider {
	t.Helper()

	provider, resp, err := c.API().ProvidersAPI.ProvidersProxyRetrieve(ctx, pk).Execute()
	if err != nil {
		t.Fatalf("reading proxy provider %d: %v",
			pk, authentik.MapResponseError("read proxy provider", resp, err))
	}
	return provider
}

// DeleteProxyProviderIfPresent removes a proxy provider directly in authentik,
// tolerating one that is already gone. Tests register it as cleanup so an
// object created out of band never outlives the run.
func DeleteProxyProviderIfPresent(t *testing.T, ctx context.Context, c authentik.Client, pk int32) {
	t.Helper()

	resp, err := c.API().ProvidersAPI.ProvidersProxyDestroy(ctx, pk).Execute()
	if err != nil && !authentik.IsNotFound(authentik.MapResponseError("delete proxy provider", resp, err)) {
		t.Logf("deleting proxy provider %d: %v", pk, authentik.MapResponseError("delete proxy provider", resp, err))
	}
}

// CreateApplication creates an application directly in authentik, as an
// administrator would in the UI, so a test can adopt something the operator
// never created.
func CreateApplication(t *testing.T, ctx context.Context, c authentik.Client, name, slug string) {
	t.Helper()

	_, resp, err := c.API().CoreAPI.CoreApplicationsCreate(ctx).
		ApplicationRequest(*api.NewApplicationRequest(name, slug)).Execute()
	if err != nil {
		t.Fatalf("creating application %q out of band: %v",
			slug, authentik.MapResponseError("create application", resp, err))
	}
}

// ApplicationExists reports whether an application with this slug exists in
// authentik.
func ApplicationExists(t *testing.T, ctx context.Context, c authentik.Client, slug string) bool {
	t.Helper()

	_, resp, err := c.API().CoreAPI.CoreApplicationsRetrieve(ctx, slug).Execute()
	if err == nil {
		return true
	}
	mapped := authentik.MapResponseError("read application", resp, err)
	if authentik.IsNotFound(mapped) {
		return false
	}
	t.Fatalf("reading application %q: %v", slug, mapped)
	return false
}

// DeleteApplicationIfPresent removes an application directly in authentik,
// tolerating one that is already gone. Tests register it as cleanup so an
// object created out of band never outlives the run.
func DeleteApplicationIfPresent(t *testing.T, ctx context.Context, c authentik.Client, slug string) {
	t.Helper()

	resp, err := c.API().CoreAPI.CoreApplicationsDestroy(ctx, slug).Execute()
	if err != nil {
		if mapped := authentik.MapResponseError("delete application", resp, err); !authentik.IsNotFound(mapped) {
			t.Logf("deleting application %q: %v", slug, mapped)
		}
	}
}
