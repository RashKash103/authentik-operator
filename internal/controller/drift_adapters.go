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
	"fmt"
)

// Each adapter reports drift by building the request it would send under
// Manage and comparing it with what it read. Using the same builder is what
// keeps Observe honest: it reports exactly the change Manage would make.
//
// Every caller reaches Drift after Exists or FindByName succeeded, which
// record the observed object; the nil checks guard against a future caller
// that does not.

func errNotRead(kind string) error {
	return fmt.Errorf("%s was not read before comparing it with the spec", kind)
}

func (a *applicationAdapter) Drift(ctx context.Context, _ string) ([]FieldDrift, error) {
	if a.observed == nil {
		return nil, errNotRead(a.Kind())
	}
	// Whether the provider is withheld depends on the binding count, as it
	// does in Update.
	n, err := countEnabledBindings(ctx, a.client, a.observed.PbmUuid)
	if err != nil {
		return nil, err
	}
	a.enabledBindings = n
	return diffRequest(a.buildRequest(), a.observed)
}

func (a *oauth2Adapter) Drift(ctx context.Context, _ string) ([]FieldDrift, error) {
	if a.observed == nil {
		return nil, errNotRead(a.Kind())
	}
	req, err := a.buildRequest(ctx)
	if err != nil {
		return nil, err
	}
	return diffRequest(req, a.observed)
}

func (a *proxyAdapter) Drift(ctx context.Context, _ string) ([]FieldDrift, error) {
	if a.observed == nil {
		return nil, errNotRead(a.Kind())
	}
	req, err := a.buildRequest(ctx)
	if err != nil {
		return nil, err
	}
	return diffRequest(req, a.observed)
}

func (a *samlAdapter) Drift(ctx context.Context, _ string) ([]FieldDrift, error) {
	if a.observed == nil {
		return nil, errNotRead(a.Kind())
	}
	req, err := a.buildRequest(ctx)
	if err != nil {
		return nil, err
	}
	return diffRequest(req, a.observed)
}

func (a *outpostAdapter) Drift(_ context.Context, _ string) ([]FieldDrift, error) {
	if a.observed == nil {
		return nil, errNotRead(a.Kind())
	}
	req, err := a.buildRequest()
	if err != nil {
		return nil, err
	}
	return diffRequest(req, a.observed)
}

func (a *kubernetesServiceConnectionAdapter) Drift(_ context.Context, _ string) ([]FieldDrift, error) {
	if a.observed == nil {
		return nil, errNotRead(a.Kind())
	}
	return diffRequest(a.buildRequest(), a.observed)
}

func (a *dockerServiceConnectionAdapter) Drift(ctx context.Context, _ string) ([]FieldDrift, error) {
	if a.observed == nil {
		return nil, errNotRead(a.Kind())
	}
	req, err := a.buildRequest(ctx)
	if err != nil {
		return nil, err
	}
	return diffRequest(req, a.observed)
}

func (a *policyBindingAdapter) Drift(_ context.Context, _ string) ([]FieldDrift, error) {
	if a.observed == nil {
		return nil, errNotRead(a.Kind())
	}
	return diffRequest(a.buildRequest(), a.observed)
}

// Every adapter must support Observe; this fails the build when one does not.
var (
	_ driftReader = (*applicationAdapter)(nil)
	_ driftReader = (*oauth2Adapter)(nil)
	_ driftReader = (*proxyAdapter)(nil)
	_ driftReader = (*samlAdapter)(nil)
	_ driftReader = (*outpostAdapter)(nil)
	_ driftReader = (*kubernetesServiceConnectionAdapter)(nil)
	_ driftReader = (*dockerServiceConnectionAdapter)(nil)
	_ driftReader = (*policyBindingAdapter)(nil)
)
