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
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
	"rka.sh/authentik-operator/test/utils"
)

// TestAdoptedApplicationIsOrphanedByDefault deletes the resource managing an
// adopted application that declares no deletionPolicy, and checks the
// application is still in authentik.
//
// With GitOps pruning, renaming or removing a manifest deletes its resource.
// Deleting an adopted application would also delete the policy bindings the
// operator does not manage, and an application with no bindings is open to
// every authenticated user.
func TestAdoptedApplicationIsOrphanedByDefault(t *testing.T) {
	cfg, c := setup(t)
	ctx := context.Background()
	ns := newConnection(t, ctx, c, cfg)
	akClient := utils.NewAuthentikClient(t, cfg.AuthentikURL, cfg.AuthentikToken)

	slug := utils.UniqueName(ns, "adopted-app")
	utils.CreateApplication(t, ctx, akClient, "Adopted example", slug)
	t.Cleanup(func() { utils.DeleteApplicationIfPresent(t, context.Background(), akClient, slug) })

	app := &authentikv1alpha1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "adopted-app", Namespace: ns},
		Spec: authentikv1alpha1.ApplicationSpec{
			// Access control is not what this test is about.
			Access:        publicAccess(),
			ConnectionRef: authentikv1alpha1.ConnectionReference{Name: "primary"},
			Slug:          slug,
			Name:          "Adopted example",
			Adoption:      authentikv1alpha1.AdoptionPolicyAdoptExisting,
		},
	}
	if err := c.Create(ctx, app); err != nil {
		t.Fatalf("creating application: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, app,
		authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)

	if !app.Status.Adopted {
		t.Fatal("expected status.adopted for an application that already existed")
	}
	if got := app.Status.EffectiveDeletionPolicy; got != authentikv1alpha1.DeletionPolicyOrphan {
		t.Fatalf("status.effectiveDeletionPolicy = %q, want Orphan", got)
	}

	if err := c.Delete(ctx, app); err != nil {
		t.Fatalf("deleting application resource: %v", err)
	}
	utils.WaitUntilGone(t, ctx, c, app, client.ObjectKeyFromObject(app), readyTimeout)

	if !utils.ApplicationExists(t, ctx, akClient, slug) {
		t.Fatal("deleting the resource deleted the adopted application from authentik")
	}
}

// TestCreatedApplicationIsDeletedByDefault is the other half: an application
// the operator created, with no deletionPolicy declared, is removed along with
// its resource, as before.
func TestCreatedApplicationIsDeletedByDefault(t *testing.T) {
	cfg, c := setup(t)
	ctx := context.Background()
	ns := newConnection(t, ctx, c, cfg)
	akClient := utils.NewAuthentikClient(t, cfg.AuthentikURL, cfg.AuthentikToken)

	slug := utils.UniqueName(ns, "created-app")
	t.Cleanup(func() { utils.DeleteApplicationIfPresent(t, context.Background(), akClient, slug) })

	app := &authentikv1alpha1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "created-app", Namespace: ns},
		Spec: authentikv1alpha1.ApplicationSpec{
			// Access control is not what this test is about.
			Access:        publicAccess(),
			ConnectionRef: authentikv1alpha1.ConnectionReference{Name: "primary"},
			Slug:          slug,
			Name:          "Created example",
		},
	}
	if err := c.Create(ctx, app); err != nil {
		t.Fatalf("creating application: %v", err)
	}
	utils.WaitForCondition(t, ctx, c, app,
		authentikv1alpha1.ConditionReady, metav1.ConditionTrue, readyTimeout)

	if app.Status.Adopted {
		t.Fatal("status.adopted is set for an application this resource created")
	}
	if got := app.Status.EffectiveDeletionPolicy; got != authentikv1alpha1.DeletionPolicyDelete {
		t.Fatalf("status.effectiveDeletionPolicy = %q, want Delete", got)
	}
	if !utils.ApplicationExists(t, ctx, akClient, slug) {
		t.Fatal("the application is not in authentik although the resource is Ready")
	}

	if err := c.Delete(ctx, app); err != nil {
		t.Fatalf("deleting application resource: %v", err)
	}
	utils.WaitUntilGone(t, ctx, c, app, client.ObjectKeyFromObject(app), readyTimeout)

	if utils.ApplicationExists(t, ctx, akClient, slug) {
		t.Fatal("the created application is still in authentik after its resource was deleted")
	}
}
