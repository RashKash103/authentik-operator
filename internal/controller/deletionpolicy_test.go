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

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
)

// managedKinds builds one of every managed kind with the given declared
// deletion policy and adoption history. Every kind is listed so that one which
// forgets to resolve its policy fails here rather than in production, where it
// would delete an adopted object.
func managedKinds(declared authentikv1alpha1.DeletionPolicy, adopted bool) map[string]ManagedObject {
	app := &authentikv1alpha1.Application{}
	app.Spec.Deletion = declared
	app.Status.Adopted = adopted

	oauth2 := &authentikv1alpha1.OAuth2Provider{}
	oauth2.Spec.Deletion = declared
	oauth2.Status.Adopted = adopted

	saml := &authentikv1alpha1.SAMLProvider{}
	saml.Spec.Deletion = declared
	saml.Status.Adopted = adopted

	proxy := &authentikv1alpha1.ProxyProvider{}
	proxy.Spec.Deletion = declared
	proxy.Status.Adopted = adopted

	outpost := &authentikv1alpha1.Outpost{}
	outpost.Spec.Deletion = declared
	outpost.Status.Adopted = adopted

	k8s := &authentikv1alpha1.KubernetesServiceConnection{}
	k8s.Spec.Deletion = declared
	k8s.Status.Adopted = adopted

	docker := &authentikv1alpha1.DockerServiceConnection{}
	docker.Spec.Deletion = declared
	docker.Status.Adopted = adopted

	binding := &authentikv1alpha1.PolicyBinding{}
	binding.Spec.Deletion = declared
	binding.Status.Adopted = adopted

	return map[string]ManagedObject{
		"PolicyBinding":               binding,
		"Application":                 app,
		"OAuth2Provider":              oauth2,
		"SAMLProvider":                saml,
		"ProxyProvider":               proxy,
		"Outpost":                     outpost,
		"KubernetesServiceConnection": k8s,
		"DockerServiceConnection":     docker,
	}
}

func TestEffectiveDeletionPolicy(t *testing.T) {
	cases := []struct {
		name     string
		declared authentikv1alpha1.DeletionPolicy
		adopted  bool
		want     authentikv1alpha1.DeletionPolicy
	}{
		{name: "unset and created is deleted", declared: "", adopted: false,
			want: authentikv1alpha1.DeletionPolicyDelete},
		{name: "unset and adopted is orphaned", declared: "", adopted: true,
			want: authentikv1alpha1.DeletionPolicyOrphan},
		{name: "explicit Delete wins over adoption", declared: authentikv1alpha1.DeletionPolicyDelete, adopted: true,
			want: authentikv1alpha1.DeletionPolicyDelete},
		{name: "explicit Orphan wins for a created object", declared: authentikv1alpha1.DeletionPolicyOrphan,
			adopted: false, want: authentikv1alpha1.DeletionPolicyOrphan},
	}

	for _, tc := range cases {
		for kind, obj := range managedKinds(tc.declared, tc.adopted) {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				if got := obj.DeletionPolicy(); got != tc.want {
					t.Errorf("DeletionPolicy() = %q, want %q", got, tc.want)
				}
			})
		}
	}
}

// An outpost the operator only references is never deleted, whatever is
// declared. The adoption default must not weaken that.
func TestEffectiveDeletionPolicyNeverDeletesReferencedOutpost(t *testing.T) {
	outpost := &authentikv1alpha1.Outpost{}
	outpost.Spec.ExistingOutpostName = "example-outpost"
	outpost.Spec.Deletion = authentikv1alpha1.DeletionPolicyDelete

	if got := outpost.DeletionPolicy(); got != authentikv1alpha1.DeletionPolicyOrphan {
		t.Errorf("DeletionPolicy() = %q for a referenced outpost, want Orphan", got)
	}
}

// Finalize must act on the resolved policy: an adopted object with no declared
// policy is left in authentik.
func TestFinalizeLeavesAdoptedObjectWhenPolicyUnset(t *testing.T) {
	app := &authentikv1alpha1.Application{}
	app.Name = "adopted"
	app.Namespace = "default"
	app.Status.RemoteID = "example-app"
	app.Status.Adopted = true

	adapter := &fakeAdapter{}
	done, err := Finalize(t.Context(), SyncRequest{Object: app, Adapter: adapter})
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if !done {
		t.Fatal("expected the finalizer to be released")
	}
	if adapter.deleted != 0 {
		t.Errorf("deleted %q from authentik; an adopted object with no deletionPolicy must be orphaned",
			adapter.deletedID)
	}
}
