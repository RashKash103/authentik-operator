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

// These tests hold the access-control guarantees of restricted applications
// against a live authentik:
//
//   - only the bound subjects can use a restricted application;
//   - an application recreated through an orphaning delete keeps its bindings;
//   - a new restricted application is never usable by everyone, not even in
//     the moments before its first binding exists;
//   - bindings made in authentik by hand survive the operator's reconciles.

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
	"rka.sh/authentik-operator/test/utils"
)

// accessFixture is a group with one member, and one user outside it, created
// directly in authentik: the operator only ever references these.
type accessFixture struct {
	group     string
	groupPK   string
	member    string
	memberPK  string
	outsider  string
	outsidePK string
}

func newAccessFixture(t *testing.T, ctx context.Context, raw utils.RawAPI, ns string) accessFixture {
	t.Helper()

	fx := accessFixture{
		group:    utils.UniqueName(ns, "example-group"),
		member:   utils.UniqueName(ns, "example-member"),
		outsider: utils.UniqueName(ns, "example-outsider"),
	}

	group := raw.Do(t, ctx, http.MethodPost, "core/groups/", map[string]any{"name": fx.group})
	fx.groupPK = fmt.Sprint(group["pk"])
	t.Cleanup(func() { raw.DeleteIfPresent(t, context.Background(), "core/groups/"+fx.groupPK+"/") })

	for _, u := range []struct{ name, pk *string }{{&fx.member, &fx.memberPK}, {&fx.outsider, &fx.outsidePK}} {
		user := raw.Do(t, ctx, http.MethodPost, "core/users/", map[string]any{"username": *u.name, "name": *u.name})
		*u.pk = fmt.Sprint(user["pk"])
		pk := *u.pk
		t.Cleanup(func() { raw.DeleteIfPresent(t, context.Background(), "core/users/"+pk+"/") })
	}

	raw.Do(t, ctx, http.MethodPost, "core/groups/"+fx.groupPK+"/add_user/", map[string]any{"pk": toInt(t, fx.memberPK)})
	return fx
}

func toInt(t *testing.T, s string) int {
	t.Helper()
	var n int
	if _, err := fmt.Sscan(s, &n); err != nil {
		t.Fatalf("not an integer primary key: %q", s)
	}
	return n
}

// canAccess asks authentik's policy engine whether a user may use an
// application. It is the same decision the login path makes.
func canAccess(t *testing.T, ctx context.Context, raw utils.RawAPI, slug, userPK string) bool {
	t.Helper()
	result := raw.Do(t, ctx, http.MethodGet,
		"core/applications/"+slug+"/check_access/?for_user="+userPK, nil)
	passing, _ := result["passing"].(bool)
	return passing
}

func groupBinding(ns, name, appName, group string) *authentikv1alpha1.PolicyBinding {
	return &authentikv1alpha1.PolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: authentikv1alpha1.PolicyBindingSpec{
			ConnectionRef: authentikv1alpha1.ConnectionReference{Name: "primary"},
			Target: authentikv1alpha1.BindingTarget{
				Application: authentikv1alpha1.BindingApplicationTarget{Name: appName},
			},
			Group: &authentikv1alpha1.ExistingGroupReference{ExistingName: group},
		},
	}
}

func restrictedApplication(ns, name, slug string) *authentikv1alpha1.Application {
	return &authentikv1alpha1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: authentikv1alpha1.ApplicationSpec{
			ConnectionRef: authentikv1alpha1.ConnectionReference{Name: "primary"},
			Slug:          slug,
			Name:          "Example restricted application",
		},
	}
}

// waitForReadyReason waits until Ready carries a specific reason for the
// current generation.
func waitForReadyReason(t *testing.T, ctx context.Context, c client.Client, app *authentikv1alpha1.Application, reason string) {
	t.Helper()
	deadline := time.Now().Add(readyTimeout)
	for time.Now().Before(deadline) {
		if err := c.Get(ctx, client.ObjectKeyFromObject(app), app); err != nil {
			t.Fatalf("getting application: %v", err)
		}
		cond := meta.FindStatusCondition(app.Status.Conditions, authentikv1alpha1.ConditionReady)
		if cond != nil && cond.Reason == reason && cond.ObservedGeneration == app.Generation {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("application never reported Ready reason %s; conditions: %s",
		reason, utils.FormatConditions(app.Status.Conditions))
}

func TestRestrictedApplicationAdmitsOnlyTheBoundGroup(t *testing.T) {
	cfg, c := setup(t)
	ctx := context.Background()
	ns := newConnection(t, ctx, c, cfg)
	raw := utils.RawAPI{BaseURL: cfg.AuthentikURL, Token: cfg.AuthentikToken}
	fx := newAccessFixture(t, ctx, raw, ns)

	slug := utils.UniqueName(ns, "restricted-app")
	app := restrictedApplication(ns, "restricted", slug)
	if err := c.Create(ctx, app); err != nil {
		t.Fatalf("creating application: %v", err)
	}
	waitForReadyReason(t, ctx, c, app, authentikv1alpha1.ReasonAccessPending)

	binding := groupBinding(ns, "members", "restricted", fx.group)
	if err := c.Create(ctx, binding); err != nil {
		t.Fatalf("creating binding: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, binding, authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)
	utils.WaitForCondition(t, ctx, c, app, authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)

	if !canAccess(t, ctx, raw, slug, fx.memberPK) {
		t.Error("a member of the bound group was denied")
	}
	if canAccess(t, ctx, raw, slug, fx.outsidePK) {
		t.Error("a user outside the bound group was admitted")
	}
}

// Deleting an Application with deletionPolicy Orphan and applying it again is
// how a resource is moved or recovered. authentik deletes an application's
// bindings with it, so this only keeps access control intact because the
// application itself is kept.
func TestOrphanedApplicationKeepsItsBindingsWhenRecreated(t *testing.T) {
	cfg, c := setup(t)
	ctx := context.Background()
	ns := newConnection(t, ctx, c, cfg)
	raw := utils.RawAPI{BaseURL: cfg.AuthentikURL, Token: cfg.AuthentikToken}
	fx := newAccessFixture(t, ctx, raw, ns)

	slug := utils.UniqueName(ns, "recreated-app")
	t.Cleanup(func() { raw.DeleteIfPresent(t, context.Background(), "core/applications/"+slug+"/") })

	app := restrictedApplication(ns, "recreated", slug)
	app.Spec.Deletion = authentikv1alpha1.DeletionPolicyOrphan
	if err := c.Create(ctx, app); err != nil {
		t.Fatalf("creating application: %v", err)
	}
	binding := groupBinding(ns, "members", "recreated", fx.group)
	binding.Spec.Deletion = authentikv1alpha1.DeletionPolicyOrphan
	if err := c.Create(ctx, binding); err != nil {
		t.Fatalf("creating binding: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, app, authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)
	bindingID := binding.Status.RemoteID
	if bindingID == "" {
		if err := c.Get(ctx, client.ObjectKeyFromObject(binding), binding); err != nil {
			t.Fatalf("getting binding: %v", err)
		}
		bindingID = binding.Status.RemoteID
	}

	if err := c.Delete(ctx, app); err != nil {
		t.Fatalf("deleting application: %v", err)
	}
	utils.WaitUntilGone(t, ctx, c, &authentikv1alpha1.Application{}, client.ObjectKeyFromObject(app), readyTimeout)

	again := restrictedApplication(ns, "recreated", slug)
	again.Spec.Adoption = authentikv1alpha1.AdoptionPolicyAdoptExisting
	again.Spec.Deletion = authentikv1alpha1.DeletionPolicyOrphan
	if err := c.Create(ctx, again); err != nil {
		t.Fatalf("recreating application: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, again, authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)

	raw.Do(t, ctx, http.MethodGet, "policies/bindings/"+bindingID+"/", nil)
	if canAccess(t, ctx, raw, slug, fx.outsidePK) {
		t.Error("after the recreate, a user outside the bound group was admitted")
	}
	if !canAccess(t, ctx, raw, slug, fx.memberPK) {
		t.Error("after the recreate, a member of the bound group was denied")
	}
}

// The window this closes is short, which is exactly why it is tested by
// watching rather than by reasoning: an application created with its provider
// and bound a moment later would be open to every user for that moment.
//
// An unauthenticated authorize request tells the two states apart. While no
// application has the provider, authentik refuses it outright; once one does,
// it redirects to the login flow - the first step of signing anyone in. The
// test polls throughout and requires that no redirect is ever seen before the
// first binding exists.
func TestNewRestrictedApplicationIsNeverOpen(t *testing.T) {
	cfg, c := setup(t)
	ctx := context.Background()
	ns := newConnection(t, ctx, c, cfg)
	raw := utils.RawAPI{BaseURL: cfg.AuthentikURL, Token: cfg.AuthentikToken}
	fx := newAccessFixture(t, ctx, raw, ns)

	clientID := utils.UniqueName(ns, "never-open")
	spec := newProviderSpec()
	spec.Name = clientID
	spec.ClientID = clientID
	spec.GrantTypes = []authentikv1alpha1.OAuth2GrantType{"authorization_code"}
	provider := &authentikv1alpha1.OAuth2Provider{
		ObjectMeta: metav1.ObjectMeta{Name: "never-open", Namespace: ns},
		Spec:       spec,
	}
	if err := c.Create(ctx, provider); err != nil {
		t.Fatalf("creating provider: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, provider, authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)

	authorize := strings.TrimSuffix(cfg.AuthentikURL, "/") + "/application/o/authorize/?" + url.Values{
		"client_id":     {clientID},
		"response_type": {"code"},
		"redirect_uri":  {"https://app.example.com/callback"},
		"scope":         {"openid"},
		"state":         {"e2e"},
		"nonce":         {"e2e"},
	}.Encode()

	var (
		mu         sync.Mutex
		bound      bool
		openEarly  int
		openLater  int
		polls      int
		pollCtx, s = context.WithCancel(ctx)
	)
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for pollCtx.Err() == nil {
			req, _ := http.NewRequestWithContext(pollCtx, http.MethodGet, authorize, nil)
			resp, err := noRedirect.Do(req)
			if err == nil {
				open := resp.StatusCode == http.StatusFound &&
					strings.Contains(resp.Header.Get("Location"), "/if/flow/")
				_ = resp.Body.Close()
				mu.Lock()
				polls++
				switch {
				case open && !bound:
					openEarly++
				case open:
					openLater++
				}
				mu.Unlock()
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	defer func() { s(); <-done }()

	slug := utils.UniqueName(ns, "never-open-app")
	app := restrictedApplication(ns, "never-open", slug)
	app.Spec.ProviderRef = &authentikv1alpha1.ProviderReference{Name: "never-open"}
	if err := c.Create(ctx, app); err != nil {
		t.Fatalf("creating application: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, app, authentikv1alpha1.ConditionSynced, metav1.ConditionTrue, readyTimeout)

	// Several reconciles pass with no binding; none may attach the provider.
	// These are reported rather than fatal, so the poller's own verdict below
	// is always reached and the two checks corroborate each other.
	utils.ForceReconcile(t, ctx, c, app, app.ManagedStatus, readyTimeout)
	if app.Status.ProviderID != nil {
		t.Errorf("status reports provider %d attached before any binding exists", *app.Status.ProviderID)
	}
	if cond := meta.FindStatusCondition(app.Status.Conditions, authentikv1alpha1.ConditionReady); cond == nil ||
		cond.Reason != authentikv1alpha1.ReasonAccessPending {
		t.Errorf("before any binding, Ready = %+v, want reason %s", cond, authentikv1alpha1.ReasonAccessPending)
	}

	// Every poll until now ran with no binding in existence, so any open state
	// seen so far was a sign-in path open to everyone.
	mu.Lock()
	bound = true
	mu.Unlock()
	binding := groupBinding(ns, "members", "never-open", fx.group)
	if err := c.Create(ctx, binding); err != nil {
		t.Fatalf("creating binding: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, app, authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)

	// Give the poller a moment to see the attached state.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		seen := openLater
		mu.Unlock()
		if seen > 0 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	t.Logf("polled the authorize endpoint %d times", polls)
	if openEarly > 0 {
		t.Errorf("the application accepted sign-ins %d times before its first binding existed", openEarly)
	}
	if openLater == 0 {
		t.Error("the application never accepted sign-ins after being bound; the probe cannot tell the states apart")
	}
	if polls < 20 {
		t.Errorf("only %d polls ran; too few to have watched the window", polls)
	}
}

// Bindings are additive. A binding made in authentik by hand is not the
// operator's, and neither a reconcile nor deleting a PolicyBinding resource
// may touch it.
func TestHandMadeBindingsSurviveReconciles(t *testing.T) {
	cfg, c := setup(t)
	ctx := context.Background()
	ns := newConnection(t, ctx, c, cfg)
	raw := utils.RawAPI{BaseURL: cfg.AuthentikURL, Token: cfg.AuthentikToken}
	fx := newAccessFixture(t, ctx, raw, ns)

	slug := utils.UniqueName(ns, "hand-bound-app")
	app := restrictedApplication(ns, "hand-bound", slug)
	if err := c.Create(ctx, app); err != nil {
		t.Fatalf("creating application: %v", err)
	}
	binding := groupBinding(ns, "members", "hand-bound", fx.group)
	if err := c.Create(ctx, binding); err != nil {
		t.Fatalf("creating binding: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, app, authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)

	pbm := fmt.Sprint(raw.Do(t, ctx, http.MethodGet, "core/applications/"+slug+"/", nil)["pbm_uuid"])
	byHand := raw.Do(t, ctx, http.MethodPost, "policies/bindings/", map[string]any{
		"target": pbm, "user": toInt(t, fx.outsidePK), "order": 10,
	})
	handPath := fmt.Sprintf("policies/bindings/%v/", byHand["pk"])
	before := raw.Do(t, ctx, http.MethodGet, handPath, nil)

	utils.ForceReconcile(t, ctx, c, app, app.ManagedStatus, readyTimeout)
	utils.ForceReconcile(t, ctx, c, binding, binding.ManagedStatus, readyTimeout)

	after := raw.Do(t, ctx, http.MethodGet, handPath, nil)
	utils.AssertFieldsUnchanged(t, "hand-made binding", before, after,
		"target", "user", "group", "policy", "order", "enabled", "negate")

	if err := c.Delete(ctx, binding); err != nil {
		t.Fatalf("deleting binding resource: %v", err)
	}
	utils.WaitUntilGone(t, ctx, c, &authentikv1alpha1.PolicyBinding{}, client.ObjectKeyFromObject(binding), readyTimeout)

	raw.Do(t, ctx, http.MethodGet, handPath, nil)
	if !canAccess(t, ctx, raw, slug, fx.outsidePK) {
		t.Error("the hand-made binding stopped admitting its user")
	}
	if canAccess(t, ctx, raw, slug, fx.memberPK) {
		t.Error("the deleted resource's group binding still admits its member")
	}
}
