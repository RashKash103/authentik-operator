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
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
	"rka.sh/authentik-operator/internal/authentik"
)

// observingAdapter is a fakeAdapter that can also report drift.
type observingAdapter struct {
	fakeAdapter
	drift    []FieldDrift
	driftErr error
	compared int
}

func (a *observingAdapter) Drift(context.Context, string) ([]FieldDrift, error) {
	a.compared++
	return a.drift, a.driftErr
}

func observedFake(remoteID string) *fakeManaged {
	obj := newFake(remoteID)
	obj.management = authentikv1alpha1.ManagementPolicyObserve
	return obj
}

func assertNoWrites(t *testing.T, ad *observingAdapter) {
	t.Helper()
	if ad.created+ad.updated+ad.deleted != 0 {
		t.Errorf("Observe wrote to authentik: created=%d updated=%d deleted=%d",
			ad.created, ad.updated, ad.deleted)
	}
}

func TestObserveComparesARecordedObjectWithoutWriting(t *testing.T) {
	obj := observedFake("7")
	drift := []FieldDrift{{Field: "meta_launch_url", Desired: `"a"`, Observed: `"b"`}}
	ad := &observingAdapter{fakeAdapter: fakeAdapter{existsResult: true}, drift: drift}

	out, err := Sync(context.Background(), SyncRequest{Object: obj, Adapter: ad})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	assertNoWrites(t, ad)
	if ad.compared != 1 {
		t.Errorf("Drift called %d times, want 1", ad.compared)
	}
	if out.RemoteID != "7" || out.Updated || len(out.Drift) != 1 {
		t.Errorf("got %+v, want RemoteID 7, not updated, one drifted field", out)
	}
}

// Observing writes nothing, so reading an object that already exists takes
// nothing over and must not need adoptionPolicy: AdoptExisting.
func TestObserveReadsAPreExistingObjectWithoutAdoptionPolicy(t *testing.T) {
	obj := observedFake("")
	ad := &observingAdapter{fakeAdapter: fakeAdapter{findID: "99"}}

	out, err := Sync(context.Background(), SyncRequest{Object: obj, Adapter: ad})
	if err != nil {
		t.Fatalf("Sync: %v (FailOnConflict must not apply to Observe)", err)
	}
	assertNoWrites(t, ad)
	if out.RemoteID != "99" || !out.Adopted {
		t.Errorf("got %+v, want RemoteID 99 recorded as adopted", out)
	}
}

func TestObserveNeverCreates(t *testing.T) {
	for name, remoteID := range map[string]string{
		"never existed":         "",
		"recorded but now gone": "7",
	} {
		t.Run(name, func(t *testing.T) {
			obj := observedFake(remoteID)
			ad := &observingAdapter{fakeAdapter: fakeAdapter{existsResult: false, findErr: notFound()}}

			_, err := Sync(context.Background(), SyncRequest{Object: obj, Adapter: ad})
			assertNoWrites(t, ad)
			var missing *ObservedMissingError
			if !errors.As(err, &missing) {
				t.Fatalf("got %v, want ObservedMissingError", err)
			}
			reason, requeue := ResultFor(err)
			if reason != authentikv1alpha1.ReasonObservedObjectMissing || !requeue {
				t.Errorf("ResultFor = %q, requeue %v; want ObservedObjectMissing and a requeue, "+
					"since the object may be created in authentik later", reason, requeue)
			}
		})
	}
}

func TestObserveRefusesAnAdapterThatCannotCompare(t *testing.T) {
	obj := observedFake("7")
	ad := &fakeAdapter{existsResult: true}

	_, err := Sync(context.Background(), SyncRequest{Object: obj, Adapter: ad})
	if !authentik.IsValidation(err) {
		t.Fatalf("got %v, want a validation error", err)
	}
	if ad.updated != 0 {
		t.Error("fell back to Update for an adapter without Drift")
	}
}

func TestManageStillCorrectsDrift(t *testing.T) {
	obj := newFake("7")
	ad := &observingAdapter{fakeAdapter: fakeAdapter{existsResult: true, updateChange: true}}

	out, err := Sync(context.Background(), SyncRequest{Object: obj, Adapter: ad})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if ad.updated != 1 || ad.compared != 0 || !out.Updated {
		t.Errorf("updated=%d compared=%d outcome %+v; want one Update and no comparison",
			ad.updated, ad.compared, out)
	}
}

func setManagement(t *testing.T, obj ManagedObject, policy authentikv1alpha1.ManagementPolicy) {
	t.Helper()
	switch o := obj.(type) {
	case *authentikv1alpha1.Application:
		o.Spec.Management = policy
	case *authentikv1alpha1.OAuth2Provider:
		o.Spec.Management = policy
	case *authentikv1alpha1.SAMLProvider:
		o.Spec.Management = policy
	case *authentikv1alpha1.ProxyProvider:
		o.Spec.Management = policy
	case *authentikv1alpha1.Outpost:
		o.Spec.Management = policy
	case *authentikv1alpha1.KubernetesServiceConnection:
		o.Spec.Management = policy
	case *authentikv1alpha1.DockerServiceConnection:
		o.Spec.Management = policy
	case *authentikv1alpha1.PolicyBinding:
		o.Spec.Management = policy
	default:
		t.Fatalf("setManagement does not know %T", obj)
	}
}

// An observed object was never the resource's to delete, whatever
// deletionPolicy says, and even if this resource created it before being
// switched to Observe.
func TestObserveNeverDeletes(t *testing.T) {
	for kind, obj := range managedKinds(authentikv1alpha1.DeletionPolicyDelete, false) {
		t.Run(kind, func(t *testing.T) {
			if got := obj.ManagementPolicy(); got != authentikv1alpha1.ManagementPolicyManage {
				t.Errorf("unset ManagementPolicy() = %q, want Manage", got)
			}
			setManagement(t, obj, authentikv1alpha1.ManagementPolicyObserve)
			if got := obj.DeletionPolicy(); got != authentikv1alpha1.DeletionPolicyOrphan {
				t.Errorf("DeletionPolicy() = %q under Observe with Delete declared, want Orphan", got)
			}
		})
	}
}

func TestDiffRequest(t *testing.T) {
	type obj = map[string]any
	cases := []struct {
		name     string
		desired  obj
		observed obj
		want     []string
	}{
		{name: "equal", desired: obj{"name": "a"}, observed: obj{"name": "a", "pk": 3}},
		{name: "a changed scalar", desired: obj{"name": "a"}, observed: obj{"name": "b"},
			want: []string{`name: spec "a", authentik "b"`}},
		{name: "a field the spec does not send is not compared",
			desired: obj{"name": "a"}, observed: obj{"name": "a", "meta_launch_url": "x"}},
		{name: "a field authentik does not return is not compared",
			desired: obj{"name": "a", "client_secret": "s"}, observed: obj{"name": "a"}},
		{name: "lists of values compare as sets",
			desired: obj{"grant_types": []any{"a", "b"}}, observed: obj{"grant_types": []any{"b", "a"}}},
		{name: "a list with a different member",
			desired: obj{"grant_types": []any{"a"}}, observed: obj{"grant_types": []any{"b"}},
			want: []string{`grant_types: spec ["a"], authentik ["b"]`}},
		{name: "null and an empty list are the same",
			desired: obj{"providers": nil}, observed: obj{"providers": []any{}}},
		{name: "nested objects report the differing key",
			desired:  obj{"config": obj{"log_level": "info", "x": 1}},
			observed: obj{"config": obj{"log_level": "debug", "x": 1, "y": 2}},
			want:     []string{`config.log_level: spec "info", authentik "debug"`}},
		{name: "secrets are never shown",
			desired: obj{"client_secret": "one"}, observed: obj{"client_secret": "two"},
			want: []string{"client_secret: spec (redacted), authentik (redacted)"}},
		{name: "keys under a secret are never shown",
			desired: obj{"token": obj{"v": "one"}}, observed: obj{"token": obj{"v": "two"}},
			want: []string{"token.v: spec (redacted), authentik (redacted)"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			drift, err := diffRequest(tc.desired, tc.observed)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, d := range drift {
				got = append(got, d.Field+": spec "+d.Desired+", authentik "+d.Observed)
			}
			if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Errorf("drift:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

func condition(conds []metav1.Condition, kind string) *metav1.Condition {
	return meta.FindStatusCondition(conds, kind)
}

func TestMarkOutcomeUnderManageClearsDrift(t *testing.T) {
	obj := newFake("7")
	conds := []metav1.Condition{{Type: authentikv1alpha1.ConditionDriftDetected,
		Status: metav1.ConditionTrue, Reason: authentikv1alpha1.ReasonDrifted}}
	res := MarkOutcome(&conds, obj, SyncOutcome{})
	if condition(conds, authentikv1alpha1.ConditionDriftDetected) != nil {
		t.Error("DriftDetected left behind after switching to Manage")
	}
	if c := condition(conds, authentikv1alpha1.ConditionReady); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("Ready = %+v, want True", c)
	}
	if res.RequeueAfter != 0 {
		t.Errorf("Manage requeued after %v", res.RequeueAfter)
	}
}

func TestMarkOutcomeObservedInSync(t *testing.T) {
	obj := observedFake("7")
	var conds []metav1.Condition
	res := MarkOutcome(&conds, obj, SyncOutcome{})
	if c := condition(conds, authentikv1alpha1.ConditionDriftDetected); c == nil ||
		c.Status != metav1.ConditionFalse || c.Reason != authentikv1alpha1.ReasonInSync {
		t.Errorf("DriftDetected = %+v, want False/InSync", c)
	}
	if c := condition(conds, authentikv1alpha1.ConditionReady); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("Ready = %+v, want True", c)
	}
	if res.RequeueAfter != observeResync {
		t.Errorf("requeue after %v, want %v: nothing else would notice a later change", res.RequeueAfter, observeResync)
	}
}

func TestMarkOutcomeObservedWithDrift(t *testing.T) {
	drift := []FieldDrift{{Field: "name", Desired: `"a"`, Observed: `"b"`}}
	obj := observedFake("7")
	var conds []metav1.Condition
	res := MarkOutcome(&conds, obj, SyncOutcome{Drift: drift})
	d := condition(conds, authentikv1alpha1.ConditionDriftDetected)
	if d == nil || d.Status != metav1.ConditionTrue || d.Reason != authentikv1alpha1.ReasonDrifted ||
		!strings.Contains(d.Message, `name: spec "a", authentik "b"`) {
		t.Errorf("DriftDetected = %+v, want True/Drifted naming the field and both values", d)
	}
	if c := condition(conds, authentikv1alpha1.ConditionReady); c == nil ||
		c.Status != metav1.ConditionFalse || c.Reason != authentikv1alpha1.ReasonDrifted {
		t.Errorf("Ready = %+v, want False/Drifted", c)
	}
	if c := condition(conds, authentikv1alpha1.ConditionSynced); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("Synced = %+v, want True: the API was reached", c)
	}
	if res.RequeueAfter != observeResync {
		t.Errorf("requeue after %v, want %v", res.RequeueAfter, observeResync)
	}
}
