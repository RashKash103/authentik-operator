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

// These tests hold the import path for an existing installation against a
// live authentik: export it, apply the export in Observe, see no drift on an
// unchanged instance, see a hand edit named, and switch to Manage to correct
// only that.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
	"rka.sh/authentik-operator/internal/authentik"
	"rka.sh/authentik-operator/internal/export"
	"rka.sh/authentik-operator/test/utils"
)

// importFixture is a small installation made by hand: a restricted OAuth2
// application with a group binding, a public proxy application served by a
// standalone outpost, and a public SAML application.
type importFixture struct {
	oauth2Slug, proxySlug, samlSlug string
	paths                           map[string]string // kind to authentik API path
}

func newImportFixture(t *testing.T, ctx context.Context, raw utils.RawAPI, ns string) importFixture {
	t.Helper()
	fx := lookupFixtures(t, ctx, raw)
	out := importFixture{
		oauth2Slug: utils.UniqueName(ns, "import-oidc"),
		proxySlug:  utils.UniqueName(ns, "import-proxy"),
		samlSlug:   utils.UniqueName(ns, "import-saml"),
		paths:      map[string]string{},
	}
	track := func(kind, path string) {
		out.paths[kind] = path
		t.Cleanup(func() { raw.DeleteIfPresent(t, context.Background(), path) })
	}

	group := raw.Do(t, ctx, http.MethodPost, "core/groups/", map[string]any{"name": utils.UniqueName(ns, "import-group")})
	track("group", fmt.Sprintf("core/groups/%v/", group["pk"]))

	oauth2 := raw.Do(t, ctx, http.MethodPost, "providers/oauth2/", map[string]any{
		"name":               utils.UniqueName(ns, "import-oidc-provider"),
		"authorization_flow": fx.authorizationFlow,
		"invalidation_flow":  fx.invalidationFlow,
		"redirect_uris": []map[string]any{
			{"matching_mode": "strict", "url": "https://import.example.com/callback"},
			{"matching_mode": "regex", "url": "https://.*\\.import\\.example\\.com/callback"},
		},
		"client_type":       "confidential",
		"grant_types":       []string{"authorization_code", "refresh_token"},
		"signing_key":       fx.certificate,
		"property_mappings": []string{fx.scopeMapping},
		"sub_mode":          "user_email",
	})
	track("oauth2", fmt.Sprintf("providers/oauth2/%v/", oauth2["pk"]))

	proxy := raw.Do(t, ctx, http.MethodPost, "providers/proxy/", map[string]any{
		"name":               utils.UniqueName(ns, "import-proxy-provider"),
		"authorization_flow": fx.authorizationFlow,
		"invalidation_flow":  fx.invalidationFlow,
		"external_host":      "https://proxied.import.example.com",
		"mode":               "forward_single",
		"skip_path_regex":    "^/healthz$\n^/api/",
	})
	track("proxy", fmt.Sprintf("providers/proxy/%v/", proxy["pk"]))

	outpost := raw.Do(t, ctx, http.MethodPost, "outposts/instances/", map[string]any{
		"name":      utils.UniqueName(ns, "import-outpost"),
		"type":      "proxy",
		"providers": []any{proxy["pk"]},
		"config":    map[string]any{"authentik_host": "https://auth.example.com", "log_level": "info"},
	})
	track("outpost", fmt.Sprintf("outposts/instances/%v/", outpost["pk"]))

	oauth2App := raw.Do(t, ctx, http.MethodPost, "core/applications/", map[string]any{
		"name":             "Imported OIDC example",
		"slug":             out.oauth2Slug,
		"provider":         oauth2["pk"],
		"meta_launch_url":  "https://import.example.com",
		"meta_description": "Made by hand before the operator",
		"open_in_new_tab":  true,
	})
	track("oauth2-app", "core/applications/"+out.oauth2Slug+"/")

	raw.Do(t, ctx, http.MethodPost, "core/applications/", map[string]any{
		"name":     "Imported proxy example",
		"slug":     out.proxySlug,
		"provider": proxy["pk"],
	})
	track("proxy-app", "core/applications/"+out.proxySlug+"/")

	saml := raw.Do(t, ctx, http.MethodPost, "providers/saml/", map[string]any{
		"name":                utils.UniqueName(ns, "import-saml-provider"),
		"authorization_flow":  fx.authorizationFlow,
		"invalidation_flow":   fx.invalidationFlow,
		"acs_url":             "https://saml.import.example.com/acs",
		"audience":            "https://saml.import.example.com",
		"signing_kp":          fx.certificate,
		"sign_assertion":      true,
		"sp_binding":          "post",
		"digest_algorithm":    "http://www.w3.org/2001/04/xmlenc#sha256",
		"default_relay_state": "https://saml.import.example.com/home",
	})
	track("saml", fmt.Sprintf("providers/saml/%v/", saml["pk"]))
	raw.Do(t, ctx, http.MethodPost, "core/applications/", map[string]any{
		"name":     "Imported SAML example",
		"slug":     out.samlSlug,
		"provider": saml["pk"],
	})
	track("saml-app", "core/applications/"+out.samlSlug+"/")

	binding := raw.Do(t, ctx, http.MethodPost, "policies/bindings/", map[string]any{
		"target": oauth2App["pbm_uuid"],
		"group":  group["pk"],
		"order":  3,
	})
	track("binding", fmt.Sprintf("policies/bindings/%v/", binding["pk"]))
	return out
}

func managed(obj client.Object) bool {
	_, ok := obj.(interface {
		ManagementPolicy() authentikv1alpha1.ManagementPolicy
	})
	return ok
}

// waitObservedInSync waits for a resource to be Ready, and fails at once,
// naming the fields, if it reports drift instead.
func waitObservedInSync(t *testing.T, ctx context.Context, c client.Client, obj client.Object) {
	t.Helper()
	key := client.ObjectKeyFromObject(obj)
	kind := fmt.Sprintf("%T %s", obj, key.Name)
	deadline := time.Now().Add(readyTimeout)
	for time.Now().Before(deadline) {
		if err := c.Get(ctx, key, obj); err != nil {
			t.Fatalf("getting %s: %v", kind, err)
		}
		conds, err := utils.ConditionsOf(obj)
		if err != nil {
			t.Fatal(err)
		}
		drift := meta.FindStatusCondition(conds, authentikv1alpha1.ConditionDriftDetected)
		if drift != nil && drift.Status == metav1.ConditionTrue {
			t.Errorf("%s reports drift on an unchanged instance: %s", kind, drift.Message)
			return
		}
		ready := meta.FindStatusCondition(conds, authentikv1alpha1.ConditionReady)
		if ready != nil && ready.Status == metav1.ConditionTrue {
			if managed(obj) && (drift == nil || drift.Status != metav1.ConditionFalse) {
				t.Errorf("%s is Ready without DriftDetected=False under Observe; conditions: %s",
					kind, utils.FormatConditions(conds))
			}
			return
		}
		time.Sleep(time.Second)
	}
	conds, _ := utils.ConditionsOf(obj)
	t.Errorf("%s never became Ready; conditions: %s", kind, utils.FormatConditions(conds))
}

// snapshot reads every fixture object as authentik has it.
func (fx importFixture) snapshot(t *testing.T, ctx context.Context, raw utils.RawAPI) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for kind, path := range fx.paths {
		out[kind] = raw.Do(t, ctx, http.MethodGet, path, nil)
	}
	return out
}

// assertUnchanged compares every fixture object with a snapshot, apart from
// the named fields.
func (fx importFixture) assertUnchanged(t *testing.T, ctx context.Context, raw utils.RawAPI,
	step string, before map[string]map[string]any, except ...string) {
	t.Helper()
	skip := map[string]bool{"last_used": true, "token_identifier": true}
	for _, f := range except {
		skip[f] = true
	}
	for kind, path := range fx.paths {
		after := raw.Do(t, ctx, http.MethodGet, path, nil)
		var fields []string
		for f := range before[kind] {
			if !skip[f] {
				fields = append(fields, f)
			}
		}
		utils.AssertFieldsUnchanged(t, kind+" ("+step+")", before[kind], after, fields...)
	}
}

func exportFixture(t *testing.T, ctx context.Context, cfg Config, ns string, fx importFixture) *export.Result {
	t.Helper()
	ak, err := authentik.New(authentik.Config{BaseURL: cfg.AuthentikURL, Token: cfg.AuthentikToken})
	if err != nil {
		t.Fatal(err)
	}
	res, err := export.Export(ctx, ak, export.Options{
		Namespace: ns, Connection: "primary", Applications: []string{fx.oauth2Slug, fx.proxySlug, fx.samlSlug},
	})
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	counts := map[string]int{}
	for _, obj := range res.Objects {
		counts[obj.GetObjectKind().GroupVersionKind().Kind]++
	}
	t.Logf("exported %v", counts)
	for kind, want := range map[string]int{"Application": 3, "OAuth2Provider": 1, "ProxyProvider": 1, "SAMLProvider": 1,
		"Outpost": 1, "PolicyBinding": 1} {
		if counts[kind] != want {
			t.Errorf("exported %d %s, want %d", counts[kind], kind, want)
		}
	}
	return res
}

func exportedApplication(t *testing.T, res *export.Result, slug string) *authentikv1alpha1.Application {
	t.Helper()
	for _, obj := range res.Objects {
		if a, ok := obj.(*authentikv1alpha1.Application); ok && a.Spec.Slug == slug {
			return a
		}
	}
	t.Fatalf("no exported application with slug %s", slug)
	return nil
}

func TestExportAppliesInObserveThenManageCorrectsOnlyTheDrift(t *testing.T) {
	cfg, c := setup(t)
	ctx := context.Background()
	ns := newConnection(t, ctx, c, cfg)
	raw := utils.RawAPI{BaseURL: cfg.AuthentikURL, Token: cfg.AuthentikToken}
	fx := newImportFixture(t, ctx, raw, ns)
	res := exportFixture(t, ctx, cfg, ns, fx)

	// Applied as it is, the export reports no drift and writes nothing.
	before := fx.snapshot(t, ctx, raw)
	for _, obj := range res.Objects {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatalf("applying exported %s: %v", obj.GetName(), err)
		}
	}
	for _, obj := range res.Objects {
		waitObservedInSync(t, ctx, c, obj)
	}
	if t.Failed() {
		t.FailNow()
	}
	fx.assertUnchanged(t, ctx, raw, "after applying in Observe", before)

	// A hand edit to a field the export declares is reported, and not
	// reverted.
	app := exportedApplication(t, res, fx.oauth2Slug)
	appPath := fx.paths["oauth2-app"]
	raw.Do(t, ctx, http.MethodPatch, appPath, map[string]any{"meta_launch_url": "https://edited-by-hand.example.com"})
	utils.ForceReconcile(t, ctx, c, app, app.ManagedStatus, readyTimeout)

	drift := meta.FindStatusCondition(app.Status.Conditions, authentikv1alpha1.ConditionDriftDetected)
	if drift == nil || drift.Status != metav1.ConditionTrue || !strings.Contains(drift.Message, "meta_launch_url") ||
		!strings.Contains(drift.Message, "edited-by-hand") {
		t.Fatalf("DriftDetected after a hand edit = %+v, want True naming meta_launch_url and its value", drift)
	}
	t.Logf("DriftDetected: %s", drift.Message)
	if got := raw.Do(t, ctx, http.MethodGet, appPath, nil)["meta_launch_url"]; got != "https://edited-by-hand.example.com" {
		t.Fatalf("Observe reverted the hand edit to %v", got)
	}

	// Switching to Manage corrects the drift and leaves everything else.
	others := fx.snapshot(t, ctx, raw)
	if err := c.Get(ctx, client.ObjectKeyFromObject(app), app); err != nil {
		t.Fatal(err)
	}
	app.Spec.Management = authentikv1alpha1.ManagementPolicyManage
	if err := c.Update(ctx, app); err != nil {
		t.Fatalf("switching to Manage: %v", err)
	}
	utils.WaitForGenerationSynced(t, ctx, c, app, readyTimeout)
	if got := raw.Do(t, ctx, http.MethodGet, appPath, nil)["meta_launch_url"]; got != "https://import.example.com" {
		t.Errorf("after switching to Manage, meta_launch_url = %v, want the exported value", got)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(app), app); err != nil {
		t.Fatal(err)
	}
	if d := meta.FindStatusCondition(app.Status.Conditions, authentikv1alpha1.ConditionDriftDetected); d != nil {
		t.Errorf("DriftDetected left on a managed resource: %+v", d)
	}
	// launch_url is read-only, derived by authentik from meta_launch_url.
	fx.assertUnchanged(t, ctx, raw, "after switching to Manage", others, "meta_launch_url", "launch_url")

	// Deleting the import leaves authentik as it is: observed resources are
	// never deleted, and the one now managed was adopted, so it is orphaned.
	for i := len(res.Objects) - 1; i >= 0; i-- {
		obj := res.Objects[i]
		if err := c.Delete(ctx, obj); err != nil {
			t.Fatalf("deleting %s: %v", obj.GetName(), err)
		}
		utils.WaitUntilGone(t, ctx, c, obj.DeepCopyObject().(client.Object), client.ObjectKeyFromObject(obj), readyTimeout)
	}
	for _, path := range fx.paths {
		raw.Do(t, ctx, http.MethodGet, path, nil) // fails the test on a 404
	}
}

func TestObserveNeverCreates(t *testing.T) {
	cfg, c := setup(t)
	ctx := context.Background()
	ns := newConnection(t, ctx, c, cfg)
	raw := utils.RawAPI{BaseURL: cfg.AuthentikURL, Token: cfg.AuthentikToken}

	slug := utils.UniqueName(ns, "never-created")
	t.Cleanup(func() { raw.DeleteIfPresent(t, context.Background(), "core/applications/"+slug+"/") })
	app := &authentikv1alpha1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "never-created", Namespace: ns},
		Spec: authentikv1alpha1.ApplicationSpec{
			ConnectionRef: authentikv1alpha1.ConnectionReference{Name: "primary"},
			Slug:          slug,
			Access:        publicAccess(),
			Management:    authentikv1alpha1.ManagementPolicyObserve,
		},
	}
	if err := c.Create(ctx, app); err != nil {
		t.Fatalf("creating application: %v", err)
	}
	waitForReadyReason(t, ctx, c, app, authentikv1alpha1.ReasonObservedObjectMissing)

	list := raw.Do(t, ctx, http.MethodGet, "core/applications/?slug="+slug, nil)
	if results, _ := list["results"].([]any); len(results) != 0 {
		t.Fatalf("Observe created the application in authentik: %v", results)
	}
}
