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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// RawAPI talks to authentik's REST API as plain JSON, without the generated
// client.
//
// The preservation tests use it on purpose. They create objects with fields
// the operator does not model and compare them field by field afterwards; the
// generated models would drop anything they do not know about, which is
// exactly what those tests need to see.
type RawAPI struct {
	BaseURL string
	Token   string
}

// Do sends one request and decodes a JSON object response. It fails the test
// on a transport error or a status outside 2xx.
func (r RawAPI) Do(t *testing.T, ctx context.Context, method, path string, body any) map[string]any {
	t.Helper()

	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encoding %s %s: %v", method, path, err)
		}
		reader = bytes.NewReader(raw)
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	url := strings.TrimSuffix(r.BaseURL, "/") + "/api/v3/" + strings.TrimPrefix(path, "/")
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		t.Fatalf("building %s %s: %v", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+r.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	payload, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		t.Fatalf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, truncate(payload, 500))
	}
	if len(payload) == 0 {
		return nil
	}
	out := map[string]any{}
	if err := json.Unmarshal(payload, &out); err != nil {
		t.Fatalf("%s %s: decoding response: %v", method, path, err)
	}
	return out
}

// DeleteIfPresent removes an object, tolerating one that is already gone.
func (r RawAPI) DeleteIfPresent(t *testing.T, ctx context.Context, path string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	url := strings.TrimSuffix(r.BaseURL, "/") + "/api/v3/" + strings.TrimPrefix(path, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		t.Logf("building DELETE %s: %v", path, err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+r.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Logf("DELETE %s: %v", path, err)
		return
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound && (resp.StatusCode < 200 || resp.StatusCode > 299) {
		t.Logf("DELETE %s: HTTP %d", path, resp.StatusCode)
	}
}

// FirstPK returns the primary key of the first object a list endpoint
// returns, failing the test when there is none.
func (r RawAPI) FirstPK(t *testing.T, ctx context.Context, path string) string {
	t.Helper()

	list := r.Do(t, ctx, http.MethodGet, path, nil)
	results, _ := list["results"].([]any)
	if len(results) == 0 {
		t.Fatalf("GET %s returned no objects", path)
	}
	first, _ := results[0].(map[string]any)
	return fmt.Sprint(first["pk"])
}

// AssertFieldsUnchanged compares the named fields of two snapshots of one
// object and reports every field that differs.
func AssertFieldsUnchanged(t *testing.T, kind string, before, after map[string]any, fields ...string) {
	t.Helper()

	for _, field := range fields {
		want, _ := json.Marshal(before[field])
		got, _ := json.Marshal(after[field])
		if !bytes.Equal(want, got) {
			t.Errorf("%s: %s changed from %s to %s; the manifest does not set it, so adopting "+
				"must leave it alone", kind, field, want, got)
		}
	}
}

func truncate(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "..."
}
