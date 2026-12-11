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

package authentik

import (
	"encoding/json"
	"testing"

	api "goauthentik.io/api/v3"
)

// These tests pin down how the generated client decodes what a newer authentik
// patch might send. The released-patch drift check (hack/check-api-drift.py
// --released-patches) encodes exactly these rules, so if a client bump changes
// them, this fails and the checker's rules need revisiting.

func applicationJSON(t *testing.T, mutate func(map[string]any)) []byte {
	t.Helper()
	app := api.NewApplication("pk", "pbm", "Example", "example-app",
		*api.NewNullableProvider(nil), nil,
		*api.NewNullableString(nil), *api.NewNullableString(nil),
		*api.NewNullableThemedUrls(nil))
	app.SetPolicyEngineMode(api.POLICYENGINEMODE_ANY)
	raw, err := json.Marshal(app)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	fields := map[string]any{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	mutate(fields)
	out, _ := json.Marshal(fields)
	return out
}

func TestGeneratedClientToleratesUnknownFields(t *testing.T) {
	body := applicationJSON(t, func(f map[string]any) { f["field_from_a_newer_patch"] = "x" })
	var app api.Application
	if err := json.Unmarshal(body, &app); err != nil {
		t.Fatalf("an unknown field broke decoding: %v", err)
	}
}

func TestGeneratedClientRejectsUnknownEnumValues(t *testing.T) {
	body := applicationJSON(t, func(f map[string]any) { f["policy_engine_mode"] = "value_from_a_newer_patch" })
	var app api.Application
	if err := json.Unmarshal(body, &app); err == nil {
		t.Fatal("an unknown enum value decoded without error; the drift checker's " +
			"enum-addition rule may no longer be needed")
	}
}

func TestGeneratedClientRejectsMissingRequiredFields(t *testing.T) {
	body := applicationJSON(t, func(f map[string]any) { delete(f, "slug") })
	var app api.Application
	if err := json.Unmarshal(body, &app); err == nil {
		t.Fatal("a response missing a required field decoded without error; the drift " +
			"checker's required-field rule may no longer be needed")
	}
}
