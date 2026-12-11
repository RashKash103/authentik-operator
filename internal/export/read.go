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
	"context"
	"net/http"

	api "goauthentik.io/api/v3"

	"rka.sh/authentik-operator/internal/authentik"
)

const pageSize = 100

// paginated is the shape every generated list response shares.
type paginated[T any] interface {
	GetResults() []T
	GetPagination() api.Pagination
}

// all reads every page of a list endpoint.
func all[T any, P paginated[T]](op string, fetch func(page int32) (P, *http.Response, error)) ([]T, error) {
	var out []T
	for page := int32(1); ; page++ {
		list, resp, err := fetch(page)
		if err != nil {
			return nil, authentik.MapResponseError(op, resp, err)
		}
		out = append(out, list.GetResults()...)
		if list.GetPagination().Next == 0 {
			return out, nil
		}
	}
}

// read takes everything an export needs from authentik. It only reads.
func read(ctx context.Context, c *api.APIClient) (*snapshot, error) {
	s := &snapshot{}
	var (
		flows    []api.Flow
		mappings []api.PropertyMapping
		keyPairs []api.CertificateKeyPair
	)
	steps := []func() error{
		func() (err error) {
			s.applications, err = all[api.Application]("list applications",
				func(p int32) (*api.PaginatedApplicationList, *http.Response, error) {
					return c.CoreAPI.CoreApplicationsList(ctx).Page(p).PageSize(pageSize).Execute()
				})
			return err
		},
		func() (err error) {
			s.oauth2, err = all[api.OAuth2Provider]("list oauth2 providers",
				func(p int32) (*api.PaginatedOAuth2ProviderList, *http.Response, error) {
					return c.ProvidersAPI.ProvidersOauth2List(ctx).Page(p).PageSize(pageSize).Execute()
				})
			return err
		},
		func() (err error) {
			s.proxy, err = all[api.ProxyProvider]("list proxy providers",
				func(p int32) (*api.PaginatedProxyProviderList, *http.Response, error) {
					return c.ProvidersAPI.ProvidersProxyList(ctx).Page(p).PageSize(pageSize).Execute()
				})
			return err
		},
		func() (err error) {
			s.saml, err = all[api.SAMLProvider]("list saml providers",
				func(p int32) (*api.PaginatedSAMLProviderList, *http.Response, error) {
					return c.ProvidersAPI.ProvidersSamlList(ctx).Page(p).PageSize(pageSize).Execute()
				})
			return err
		},
		func() (err error) {
			s.outposts, err = all[api.Outpost]("list outposts",
				func(p int32) (*api.PaginatedOutpostList, *http.Response, error) {
					return c.OutpostsAPI.OutpostsInstancesList(ctx).Page(p).PageSize(pageSize).Execute()
				})
			return err
		},
		func() (err error) {
			s.bindings, err = all[api.PolicyBinding]("list policy bindings",
				func(p int32) (*api.PaginatedPolicyBindingList, *http.Response, error) {
					return c.PoliciesAPI.PoliciesBindingsList(ctx).Page(p).PageSize(pageSize).Execute()
				})
			return err
		},
		func() (err error) {
			flows, err = all[api.Flow]("list flows",
				func(p int32) (*api.PaginatedFlowList, *http.Response, error) {
					return c.FlowsAPI.FlowsInstancesList(ctx).Page(p).PageSize(pageSize).Execute()
				})
			return err
		},
		func() (err error) {
			mappings, err = all[api.PropertyMapping]("list property mappings",
				func(p int32) (*api.PaginatedPropertyMappingList, *http.Response, error) {
					return c.PropertymappingsAPI.PropertymappingsAllList(ctx).Page(p).PageSize(pageSize).Execute()
				})
			return err
		},
		func() (err error) {
			keyPairs, err = all[api.CertificateKeyPair]("list certificates",
				func(p int32) (*api.PaginatedCertificateKeyPairList, *http.Response, error) {
					return c.CryptoAPI.CryptoCertificatekeypairsList(ctx).Page(p).PageSize(pageSize).Execute()
				})
			return err
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return nil, err
		}
	}

	s.flows = make(map[string]api.Flow, len(flows))
	for _, f := range flows {
		s.flows[f.Pk] = f
	}
	s.mappings = make(map[string]string, len(mappings))
	for _, m := range mappings {
		s.mappings[m.Pk] = m.Name
	}
	s.keyPairs = make(map[string]api.CertificateKeyPair, len(keyPairs))
	for _, kp := range keyPairs {
		s.keyPairs[kp.Pk] = kp
	}
	return s, nil
}
