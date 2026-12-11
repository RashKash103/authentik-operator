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
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
)

// observeResync is how often an observed resource is compared with authentik
// again. Nothing else would notice a change made in authentik: an observed
// resource is never written, so it is never re-read as a side effect.
const observeResync = 5 * time.Minute

// FieldDrift is one field where authentik differs from what the spec would
// send. Values are compact JSON; a sensitive field's values are redacted.
type FieldDrift struct {
	Field    string
	Desired  string
	Observed string
}

// driftReader is implemented by every adapter: it reports how the object
// differs from the spec without writing anything.
type driftReader interface {
	Drift(ctx context.Context, id string) ([]FieldDrift, error)
}

// ObservedMissingError reports that a resource with managementPolicy Observe
// found nothing to observe. Observe never creates, so this waits rather than
// acting.
type ObservedMissingError struct {
	Kind string
	Name string
}

func (e *ObservedMissingError) Error() string {
	return fmt.Sprintf("%s %q does not exist in authentik, and managementPolicy is Observe, "+
		"so it is not created; create it in authentik, or set managementPolicy to Manage",
		e.Kind, e.Name)
}

// sensitiveFields are request keys whose values never appear in a condition:
// status is readable more widely than the Secrets these come from.
var sensitiveFields = map[string]bool{
	"client_secret": true,
	"kubeconfig":    true,
	"password":      true,
	"token":         true,
	"key":           true,
	"key_data":      true,
}

// diffRequest reports where observed differs from the request desired.
//
// Only fields the request carries are compared: a field the spec leaves out
// is not sent, and so is not the spec's to disagree with. A field authentik
// does not return, such as a write-only secret, cannot be compared and is
// skipped. Lists of plain values are compared as sets, because authentik does
// not promise an order for them. Nested objects are compared key by key, so
// drift in one outpost config key is reported as that key.
func diffRequest(desired, observed any) ([]FieldDrift, error) {
	want, err := toJSONMap(desired)
	if err != nil {
		return nil, fmt.Errorf("encoding the desired state: %w", err)
	}
	have, err := toJSONMap(observed)
	if err != nil {
		return nil, fmt.Errorf("encoding the observed state: %w", err)
	}
	var out []FieldDrift
	diffMaps("", want, have, false, &out)
	sort.Slice(out, func(i, j int) bool { return out[i].Field < out[j].Field })
	return out, nil
}

func diffMaps(prefix string, want, have map[string]any, sensitive bool, out *[]FieldDrift) {
	for key, w := range want {
		h, present := have[key]
		if !present {
			continue
		}
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		secret := sensitive || sensitiveFields[key]

		wm, wIsMap := w.(map[string]any)
		hm, hIsMap := h.(map[string]any)
		if wIsMap && hIsMap {
			diffMaps(path, wm, hm, secret, out)
			continue
		}
		if !equivalentJSON(w, h) {
			d := FieldDrift{Field: path, Desired: compactJSON(w), Observed: compactJSON(h)}
			if secret {
				d.Desired, d.Observed = "(redacted)", "(redacted)"
			}
			*out = append(*out, d)
		}
	}
}

// equivalentJSON compares two decoded JSON values. Objects compare on the
// desired side's keys, for the same reason top-level fields do; lists of
// plain values compare as sets.
func equivalentJSON(want, have any) bool {
	switch w := want.(type) {
	case map[string]any:
		h, ok := have.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range w {
			hv, present := h[k]
			if present && !equivalentJSON(v, hv) {
				return false
			}
		}
		return true
	case []any:
		h, ok := have.([]any)
		if !ok {
			return len(w) == 0 && have == nil
		}
		if len(w) != len(h) {
			return false
		}
		if allScalars(w) && allScalars(h) {
			return slices.Equal(sortedJSON(w), sortedJSON(h))
		}
		for i := range w {
			if !equivalentJSON(w[i], h[i]) {
				return false
			}
		}
		return true
	case nil:
		if h, ok := have.([]any); ok {
			return len(h) == 0
		}
		return have == nil
	default:
		return compactJSON(want) == compactJSON(have)
	}
}

func allScalars(list []any) bool {
	for _, v := range list {
		switch v.(type) {
		case map[string]any, []any:
			return false
		}
	}
	return true
}

func sortedJSON(list []any) []string {
	out := make([]string, 0, len(list))
	for _, v := range list {
		out = append(out, compactJSON(v))
	}
	sort.Strings(out)
	return out
}

func compactJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	const limit = 120
	if len(raw) > limit {
		return string(raw[:limit]) + "..."
	}
	return string(raw)
}

func toJSONMap(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// describeDrift renders drift for a condition message.
func describeDrift(drift []FieldDrift) string {
	parts := make([]string, 0, len(drift))
	for _, d := range drift {
		parts = append(parts, fmt.Sprintf("%s: spec %s, authentik %s", d.Field, d.Desired, d.Observed))
	}
	noun := "fields differ"
	if len(drift) == 1 {
		noun = "field differs"
	}
	return fmt.Sprintf("%d %s from the spec (authentik field names): %s",
		len(drift), noun, strings.Join(parts, "; "))
}

// MarkOutcome sets Ready, Synced and DriftDetected after a successful sync,
// and returns when to reconcile again.
//
// Under Manage there is no drift to report: the sync corrected it. Under
// Observe, drift means the object does not match the spec, so Ready is false
// with the same field list; Synced stays true, because the API was reached
// and answered.
func MarkOutcome(conditions *[]metav1.Condition, obj ManagedObject, outcome SyncOutcome) ctrl.Result {
	generation := obj.GetGeneration()

	if obj.ManagementPolicy() != authentikv1alpha1.ManagementPolicyObserve {
		meta.RemoveStatusCondition(conditions, authentikv1alpha1.ConditionDriftDetected)
		MarkReady(conditions, generation)
		return ctrl.Result{}
	}

	if len(outcome.Drift) == 0 {
		SetCondition(conditions, authentikv1alpha1.ConditionDriftDetected, metav1.ConditionFalse,
			authentikv1alpha1.ReasonInSync,
			"authentik matches the spec; nothing is written while managementPolicy is Observe", generation)
		MarkReady(conditions, generation)
		return ctrl.Result{RequeueAfter: observeResync}
	}

	message := describeDrift(outcome.Drift)
	SetCondition(conditions, authentikv1alpha1.ConditionDriftDetected, metav1.ConditionTrue,
		authentikv1alpha1.ReasonDrifted, message, generation)
	SetCondition(conditions, authentikv1alpha1.ConditionSynced, metav1.ConditionTrue,
		authentikv1alpha1.ReasonSucceeded, "Last reconcile reached the authentik API", generation)
	MarkNotReady(conditions, authentikv1alpha1.ReasonDrifted,
		message+". Nothing is written while managementPolicy is Observe", generation)
	return ctrl.Result{RequeueAfter: observeResync}
}
