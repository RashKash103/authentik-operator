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
	"testing"

	api "goauthentik.io/api/v3"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
)

// authentik requires redirect URIs on every update and replaces the list whole.
// A provider adopted without declaring them must keep its own, or login breaks
// for every client using it.
func TestOAuth2RedirectURIsKeepWhatAuthentikHoldsWhenNoneDeclared(t *testing.T) {
	logout := api.REDIRECTURITYPEENUM_LOGOUT
	observed := &api.OAuth2Provider{RedirectUris: []api.RedirectURI{
		{MatchingMode: api.MATCHINGMODEENUM_STRICT, Url: "https://app.example.com/callback"},
		{MatchingMode: api.MATCHINGMODEENUM_REGEX, Url: "https://.*\\.example\\.com/logout", RedirectUriType: &logout},
	}}

	adapter := &oauth2Adapter{provider: &authentikv1alpha1.OAuth2Provider{}, observed: observed}
	got := adapter.redirectURIs()

	if len(got) != 2 {
		t.Fatalf("sent %d redirect URIs, want the 2 authentik holds", len(got))
	}
	if got[0].Url != "https://app.example.com/callback" || got[0].MatchingMode != api.MATCHINGMODEENUM_STRICT {
		t.Errorf("first URI = %+v, want it unchanged", got[0])
	}
	if got[1].RedirectUriType == nil || *got[1].RedirectUriType != logout {
		t.Errorf("second URI lost its logout type: %+v", got[1])
	}
}

// Declared URIs replace what authentik holds, and a new provider with none
// declared is created with none.
func TestOAuth2RedirectURIsUseTheSpecWhenDeclared(t *testing.T) {
	provider := &authentikv1alpha1.OAuth2Provider{}
	provider.Spec.RedirectURIs = []authentikv1alpha1.RedirectURI{{URL: "https://new.example.com/callback"}}
	observed := &api.OAuth2Provider{RedirectUris: []api.RedirectURI{
		{MatchingMode: api.MATCHINGMODEENUM_STRICT, Url: "https://old.example.com/callback"},
	}}

	got := (&oauth2Adapter{provider: provider, observed: observed}).redirectURIs()
	if len(got) != 1 || got[0].Url != "https://new.example.com/callback" {
		t.Errorf("sent %+v, want only the declared URI", got)
	}

	fresh := (&oauth2Adapter{provider: &authentikv1alpha1.OAuth2Provider{}}).redirectURIs()
	if len(fresh) != 0 {
		t.Errorf("a new provider with none declared sent %+v", fresh)
	}
}
