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

package export

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"sigs.k8s.io/yaml"
)

const header = `# Exported from authentik by authentik-operator's export command.
#
# Every resource has managementPolicy: Observe, so applying this writes
# nothing to authentik. Each reports any difference from authentik in its
# DriftDetected condition. Review those, then switch resources to Manage one
# at a time. Deleting a resource leaves its authentik object in place.
`

// Write renders a result as one multi-document YAML stream.
func Write(w io.Writer, res *Result) error {
	var b strings.Builder
	b.WriteString(header)
	if len(res.Notes) > 0 {
		b.WriteString("#\n# Notes:\n")
		for _, n := range res.Notes {
			b.WriteString("#   - " + n + "\n")
		}
	}
	for _, obj := range res.Objects {
		doc, err := render(obj)
		if err != nil {
			return err
		}
		b.WriteString("---\n")
		b.Write(doc)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// render drops what a manifest should not carry: an empty status and a null
// creation timestamp.
func render(obj any) ([]byte, error) {
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("encoding %T: %w", obj, err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	delete(m, "status")
	if meta, ok := m["metadata"].(map[string]any); ok {
		delete(meta, "creationTimestamp")
	}
	return yaml.Marshal(m)
}
