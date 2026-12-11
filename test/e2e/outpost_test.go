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

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
	"rka.sh/authentik-operator/test/utils"
)

// outpostProviders reads an outpost's provider list from authentik.
func outpostProviders(t *testing.T, ctx context.Context, raw utils.RawAPI, path string) []int {
	t.Helper()
	list, _ := raw.Do(t, ctx, http.MethodGet, path, nil)["providers"].([]any)
	out := make([]int, 0, len(list))
	for _, pk := range list {
		f, _ := pk.(float64)
		out = append(out, int(f))
	}
	slices.Sort(out)
	return out
}

func waitForOutpostProviders(t *testing.T, ctx context.Context, raw utils.RawAPI, path string, want []int) {
	t.Helper()
	slices.Sort(want)
	deadline := time.Now().Add(readyTimeout)
	var got []int
	for time.Now().Before(deadline) {
		if got = outpostProviders(t, ctx, raw, path); slices.Equal(got, want) {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("outpost providers = %v, want %v", got, want)
}

// A standalone outpost, deployed by hand with no service connection, is
// referenced rather than owned: the operator adds and removes only the
// providers it manages, never touches the outpost's type, configuration or
// connection, and never deletes it.
func TestReferencedStandaloneOutpostOnlyChangesMembership(t *testing.T) {
	cfg, c := setup(t)
	ctx := context.Background()
	ns := newConnection(t, ctx, c, cfg)
	raw := utils.RawAPI{BaseURL: cfg.AuthentikURL, Token: cfg.AuthentikToken}
	fx := lookupFixtures(t, ctx, raw)

	// A provider attached by hand, which the operator must leave attached.
	handMade := raw.Do(t, ctx, http.MethodPost, "providers/proxy/", map[string]any{
		"name":               utils.UniqueName(ns, "hand-attached"),
		"authorization_flow": fx.authorizationFlow,
		"invalidation_flow":  fx.invalidationFlow,
		"external_host":      "https://hand.example.com",
		"mode":               "forward_single",
	})
	handMadePath := fmt.Sprintf("providers/proxy/%v/", handMade["pk"])
	t.Cleanup(func() { raw.DeleteIfPresent(t, context.Background(), handMadePath) })
	handMadePK := int(handMade["pk"].(float64))

	name := utils.UniqueName(ns, "standalone-outpost")
	created := raw.Do(t, ctx, http.MethodPost, "outposts/instances/", map[string]any{
		"name":      name,
		"type":      "proxy",
		"providers": []any{handMadePK},
		"config": map[string]any{
			"authentik_host": "https://auth.example.com",
			"log_level":      "debug",
		},
	})
	path := fmt.Sprintf("outposts/instances/%v/", created["pk"])
	t.Cleanup(func() { raw.DeleteIfPresent(t, context.Background(), path) })
	before := raw.Do(t, ctx, http.MethodGet, path, nil)
	if sc := before["service_connection"]; sc != nil {
		t.Fatalf("fixture outpost has service connection %v; it must be standalone", sc)
	}

	outpost := &authentikv1alpha1.Outpost{
		ObjectMeta: metav1.ObjectMeta{Name: "standalone", Namespace: ns},
		Spec: authentikv1alpha1.OutpostSpec{
			ConnectionRef:       authentikv1alpha1.ConnectionReference{Name: "primary"},
			ExistingOutpostName: name,
		},
	}
	if err := c.Create(ctx, outpost); err != nil {
		t.Fatalf("creating outpost: %v", err)
	}
	provider := &authentikv1alpha1.ProxyProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "served", Namespace: ns},
		Spec: authentikv1alpha1.ProxyProviderSpec{
			ProviderCommonSpec: authentikv1alpha1.ProviderCommonSpec{
				ConnectionRef:     authentikv1alpha1.ConnectionReference{Name: "primary"},
				Name:              utils.UniqueName(ns, "served"),
				AuthorizationFlow: authentikv1alpha1.FlowReference{Name: flowAuthorization},
				InvalidationFlow:  authentikv1alpha1.FlowReference{Name: flowInvalidation},
				OutpostRefs:       []authentikv1alpha1.OutpostReference{{Name: "standalone"}},
			},
			ExternalHost: "https://served.example.com",
			Mode:         "forward_single",
		},
	}
	if err := c.Create(ctx, provider); err != nil {
		t.Fatalf("creating proxy provider: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, provider, authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)
	utils.WaitForCondition(t, ctx, c, outpost, authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)
	servedPK := int(*provider.Status.ProviderID)

	// Attaching adds the managed provider beside the hand-attached one.
	waitForOutpostProviders(t, ctx, raw, path, []int{handMadePK, servedPK})
	utils.AssertFieldsUnchanged(t, "outpost (after attaching)", before, raw.Do(t, ctx, http.MethodGet, path, nil),
		"name", "type", "config", "service_connection")

	// Detaching removes only the managed provider.
	if err := c.Get(ctx, client.ObjectKeyFromObject(provider), provider); err != nil {
		t.Fatal(err)
	}
	provider.Spec.OutpostRefs = nil
	if err := c.Update(ctx, provider); err != nil {
		t.Fatalf("detaching provider: %v", err)
	}
	waitForOutpostProviders(t, ctx, raw, path, []int{handMadePK})

	// Deleting the resource leaves the outpost, whatever deletionPolicy says.
	if err := c.Get(ctx, client.ObjectKeyFromObject(outpost), outpost); err != nil {
		t.Fatal(err)
	}
	outpost.Spec.Deletion = authentikv1alpha1.DeletionPolicyDelete
	if err := c.Update(ctx, outpost); err != nil {
		t.Fatalf("setting deletionPolicy: %v", err)
	}
	if err := c.Delete(ctx, outpost); err != nil {
		t.Fatalf("deleting outpost resource: %v", err)
	}
	utils.WaitUntilGone(t, ctx, c, &authentikv1alpha1.Outpost{}, client.ObjectKeyFromObject(outpost), readyTimeout)
	after := raw.Do(t, ctx, http.MethodGet, path, nil) // fails the test on a 404
	utils.AssertFieldsUnchanged(t, "outpost (after deleting its resource)", before, after,
		"name", "type", "config", "service_connection", "providers")
}
