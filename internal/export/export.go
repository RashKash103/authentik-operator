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

// Package export reads an authentik instance and produces the custom
// resources that describe it, for importing an existing installation.
//
// Every resource is written with managementPolicy Observe and adoptionPolicy
// AdoptExisting, and without a deletionPolicy. Applied as they are, they write
// nothing to authentik, report any difference from it in DriftDetected, and
// leave authentik untouched when deleted. Switching one to Manage is the
// reviewed step that hands it to the operator.
//
// No secret value is ever exported. An OAuth2 provider's client secret stays
// in authentik; its client ID, which is not secret, is exported.
package export

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	api "goauthentik.io/api/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authentikv1alpha1 "rka.sh/authentik-operator/api/v1alpha1"
	"rka.sh/authentik-operator/internal/authentik"
)

// Options says where the exported resources go.
type Options struct {
	// Namespace every resource is written into. References between them
	// resolve within it.
	Namespace string
	// Connection is the name of the AuthentikConnection the resources use.
	Connection string
	// Applications limits the export to these application slugs, with their
	// providers, outposts and bindings. Empty exports every application.
	Applications []string
}

// Result is what an export produced.
type Result struct {
	// Objects in dependency order: referenced kinds before referring ones.
	Objects []client.Object
	// Notes are things a reader of the export should know, such as a
	// provider of a kind the operator does not manage.
	Notes []string
}

const embeddedOutpostManaged = "goauthentik.io/outposts/embedded"

// Export reads authentik and returns the resources describing it.
func Export(ctx context.Context, c authentik.Client, opts Options) (*Result, error) {
	if opts.Namespace == "" || opts.Connection == "" {
		return nil, fmt.Errorf("a namespace and a connection name are required")
	}
	snap, err := read(ctx, c.API())
	if err != nil {
		return nil, err
	}
	e := &exporter{opts: opts, snap: snap, names: map[string]map[string]bool{},
		flows: map[string]string{}, mappings: map[string]string{}, keyPairs: map[string]string{},
		outposts: map[string]string{}, providers: map[int32]providerRef{}}
	return e.run()
}

// snapshot is everything read from authentik, before any mapping.
type snapshot struct {
	applications []api.Application
	oauth2       []api.OAuth2Provider
	proxy        []api.ProxyProvider
	saml         []api.SAMLProvider
	outposts     []api.Outpost
	bindings     []api.PolicyBinding
	flows        map[string]api.Flow               // by pk
	mappings     map[string]string                 // pk to name
	keyPairs     map[string]api.CertificateKeyPair // by pk
}

type providerRef struct {
	kind authentikv1alpha1.ProviderKind
	name string // resource name
}

type exporter struct {
	opts Options
	snap *snapshot
	out  Result

	names map[string]map[string]bool // kind to used resource names

	// authentik identifiers to the resource names they were exported as.
	flows     map[string]string
	mappings  map[string]string
	keyPairs  map[string]string
	outposts  map[string]string
	providers map[int32]providerRef

	refObjects []client.Object // Flow, PropertyMapping, CertificateKeyPair, Outpost
}

func (e *exporter) run() (*Result, error) {
	apps := e.selectedApplications()

	// Providers in use by a selected application, primary or backchannel.
	used := map[int32]bool{}
	for _, app := range apps {
		if app.Provider.IsSet() && app.Provider.Get() != nil {
			used[*app.Provider.Get()] = true
		}
		for _, pk := range app.BackchannelProviders {
			used[pk] = true
		}
	}
	exportAll := len(e.opts.Applications) == 0

	// authentik's proxy provider is a kind of OAuth2 provider, and its OAuth2
	// list includes every proxy provider too. Each is exported once, as what
	// it is.
	proxies := map[int32]bool{}
	for _, p := range e.snap.proxy {
		proxies[p.Pk] = true
	}

	var providers []client.Object
	for i := range e.snap.oauth2 {
		p := &e.snap.oauth2[i]
		if proxies[p.Pk] {
			continue
		}
		if exportAll || used[p.Pk] {
			providers = append(providers, e.oauth2(p))
		}
	}
	for i := range e.snap.proxy {
		p := &e.snap.proxy[i]
		if exportAll || used[p.Pk] {
			providers = append(providers, e.proxy(p))
		}
	}
	for i := range e.snap.saml {
		p := &e.snap.saml[i]
		if exportAll || used[p.Pk] {
			providers = append(providers, e.samlProvider(p))
		}
	}

	applications := make([]client.Object, 0, len(apps))
	appNames := map[string]string{} // pbm uuid to resource name
	for i := range apps {
		obj := e.application(&apps[i])
		applications = append(applications, obj)
		appNames[apps[i].PbmUuid] = obj.Name
	}

	var bindings []client.Object
	for i := range e.snap.bindings {
		b := &e.snap.bindings[i]
		appName, ok := appNames[b.Target]
		if !ok {
			// Bound to a flow, stage, source or an application not exported.
			continue
		}
		if obj := e.binding(b, appName); obj != nil {
			bindings = append(bindings, obj)
		}
	}

	e.out.Objects = append(e.out.Objects, e.refObjects...)
	e.out.Objects = append(e.out.Objects, providers...)
	e.out.Objects = append(e.out.Objects, applications...)
	e.out.Objects = append(e.out.Objects, bindings...)
	return &e.out, nil
}

func (e *exporter) selectedApplications() []api.Application {
	if len(e.opts.Applications) == 0 {
		return e.snap.applications
	}
	want := map[string]bool{}
	for _, s := range e.opts.Applications {
		want[s] = true
	}
	var out []api.Application
	for _, app := range e.snap.applications {
		if want[app.Slug] {
			out = append(out, app)
			delete(want, app.Slug)
		}
	}
	for slug := range want {
		e.note("no application with slug %q exists in authentik", slug)
	}
	return out
}

func (e *exporter) note(format string, args ...any) {
	e.out.Notes = append(e.out.Notes, fmt.Sprintf(format, args...))
}

// meta returns object metadata with a resource name derived from an
// authentik name, unique within its kind.
func (e *exporter) meta(kind, source string) metav1.ObjectMeta {
	used := e.names[kind]
	if used == nil {
		used = map[string]bool{}
		e.names[kind] = used
	}
	base := resourceName(source)
	name := base
	for i := 2; used[name]; i++ {
		suffix := fmt.Sprintf("-%d", i)
		name = strings.TrimRight(truncate(base, 253-len(suffix)), "-.") + suffix
	}
	used[name] = true
	return metav1.ObjectMeta{Name: name, Namespace: e.opts.Namespace}
}

func typeMeta(kind string) metav1.TypeMeta {
	return metav1.TypeMeta{APIVersion: authentikv1alpha1.GroupVersion.String(), Kind: kind}
}

func (e *exporter) connection() authentikv1alpha1.ConnectionReference {
	return authentikv1alpha1.ConnectionReference{Name: e.opts.Connection}
}

var invalidNameChars = regexp.MustCompile(`[^a-z0-9.-]+`)

// resourceName turns an authentik name into a valid Kubernetes resource
// name. The authentik name itself is kept in the spec where the kind has one.
func resourceName(source string) string {
	name := invalidNameChars.ReplaceAllString(strings.ToLower(source), "-")
	name = strings.Trim(truncate(name, 253), "-.")
	if name == "" {
		return "unnamed"
	}
	return name
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// flowRef exports the Flow an identifier names, once, and refers to it.
func (e *exporter) flowRef(pk string) *authentikv1alpha1.FlowReference {
	if pk == "" {
		return nil
	}
	if name, ok := e.flows[pk]; ok {
		return &authentikv1alpha1.FlowReference{Name: name}
	}
	flow, ok := e.snap.flows[pk]
	if !ok {
		e.note("flow %s is referenced but could not be read", pk)
		return nil
	}
	obj := &authentikv1alpha1.Flow{
		TypeMeta:   typeMeta("Flow"),
		ObjectMeta: e.meta("Flow", flow.Slug),
		Spec:       authentikv1alpha1.FlowSpec{ConnectionRef: e.connection(), ExistingSlug: flow.Slug},
	}
	e.refObjects = append(e.refObjects, obj)
	e.flows[pk] = obj.Name
	return &authentikv1alpha1.FlowReference{Name: obj.Name}
}

func (e *exporter) mappingRef(pk string) *authentikv1alpha1.PropertyMappingReference {
	if pk == "" {
		return nil
	}
	if name, ok := e.mappings[pk]; ok {
		return &authentikv1alpha1.PropertyMappingReference{Name: name}
	}
	source, ok := e.snap.mappings[pk]
	if !ok {
		e.note("property mapping %s is referenced but could not be read", pk)
		return nil
	}
	obj := &authentikv1alpha1.PropertyMapping{
		TypeMeta:   typeMeta("PropertyMapping"),
		ObjectMeta: e.meta("PropertyMapping", source),
		Spec:       authentikv1alpha1.PropertyMappingSpec{ConnectionRef: e.connection(), ExistingName: source},
	}
	e.refObjects = append(e.refObjects, obj)
	e.mappings[pk] = obj.Name
	return &authentikv1alpha1.PropertyMappingReference{Name: obj.Name}
}

func (e *exporter) mappingRefs(pks []string) []authentikv1alpha1.PropertyMappingReference {
	var out []authentikv1alpha1.PropertyMappingReference
	for _, pk := range pks {
		if ref := e.mappingRef(pk); ref != nil {
			out = append(out, *ref)
		}
	}
	return out
}

func (e *exporter) keyPairRef(pk *string) *authentikv1alpha1.CertificateKeyPairReference {
	if pk == nil || *pk == "" {
		return nil
	}
	if name, ok := e.keyPairs[*pk]; ok {
		return &authentikv1alpha1.CertificateKeyPairReference{Name: name}
	}
	kp, ok := e.snap.keyPairs[*pk]
	if !ok {
		e.note("certificate %s is referenced but could not be read", *pk)
		return nil
	}
	obj := &authentikv1alpha1.CertificateKeyPair{
		TypeMeta:   typeMeta("CertificateKeyPair"),
		ObjectMeta: e.meta("CertificateKeyPair", kp.Name),
		Spec:       authentikv1alpha1.CertificateKeyPairSpec{ConnectionRef: e.connection(), ExistingName: kp.Name},
	}
	e.refObjects = append(e.refObjects, obj)
	e.keyPairs[*pk] = obj.Name
	return &authentikv1alpha1.CertificateKeyPairReference{Name: obj.Name}
}

// outpostRefs exports, once each, the outposts a provider belongs to.
//
// They are exported as references to existing outposts (or the embedded
// one), never as outposts the operator would own: an outpost's deployment and
// configuration are left to whoever set it up, and only its provider list is
// ever touched.
func (e *exporter) outpostRefs(providerPK int32) []authentikv1alpha1.OutpostReference {
	var out []authentikv1alpha1.OutpostReference
	for i := range e.snap.outposts {
		op := &e.snap.outposts[i]
		if !containsInt32(op.Providers, providerPK) {
			continue
		}
		name, ok := e.outposts[op.Pk]
		if !ok {
			embedded := op.Managed.IsSet() && op.Managed.Get() != nil && *op.Managed.Get() == embeddedOutpostManaged
			obj := &authentikv1alpha1.Outpost{
				TypeMeta:   typeMeta("Outpost"),
				ObjectMeta: e.meta("Outpost", op.Name),
				Spec: authentikv1alpha1.OutpostSpec{
					ConnectionRef: e.connection(),
					Adoption:      authentikv1alpha1.AdoptionPolicyAdoptExisting,
					Management:    authentikv1alpha1.ManagementPolicyObserve,
				},
			}
			if embedded {
				obj.Spec.Embedded = true
			} else {
				obj.Spec.ExistingOutpostName = op.Name
			}
			e.refObjects = append(e.refObjects, obj)
			name = obj.Name
			e.outposts[op.Pk] = name
		}
		out = append(out, authentikv1alpha1.OutpostReference{Name: name})
	}
	return out
}

func containsInt32(list []int32, v int32) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (e *exporter) common(name, authz, invalidation string, authn api.NullableString,
	mappings []string, pk int32) authentikv1alpha1.ProviderCommonSpec {
	spec := authentikv1alpha1.ProviderCommonSpec{
		ConnectionRef:    e.connection(),
		Name:             name,
		PropertyMappings: e.mappingRefs(mappings),
		OutpostRefs:      e.outpostRefs(pk),
		Adoption:         authentikv1alpha1.AdoptionPolicyAdoptExisting,
		Management:       authentikv1alpha1.ManagementPolicyObserve,
	}
	if ref := e.flowRef(authz); ref != nil {
		spec.AuthorizationFlow = *ref
	}
	if ref := e.flowRef(invalidation); ref != nil {
		spec.InvalidationFlow = *ref
	}
	if authn.IsSet() && authn.Get() != nil {
		spec.AuthenticationFlow = e.flowRef(*authn.Get())
	}
	return spec
}

func (e *exporter) oauth2(p *api.OAuth2Provider) client.Object {
	obj := &authentikv1alpha1.OAuth2Provider{
		TypeMeta:   typeMeta("OAuth2Provider"),
		ObjectMeta: e.meta("OAuth2Provider", p.Name),
	}
	s := &obj.Spec
	s.ProviderCommonSpec = e.common(p.Name, p.AuthorizationFlow, p.InvalidationFlow, p.AuthenticationFlow,
		p.PropertyMappings, p.Pk)
	if p.ClientType != nil {
		s.ClientType = string(*p.ClientType)
	}
	for _, g := range p.GrantTypes {
		s.GrantTypes = append(s.GrantTypes, authentikv1alpha1.OAuth2GrantType(g))
	}
	s.ClientID = deref(p.ClientId)
	for _, u := range p.RedirectUris {
		s.RedirectURIs = append(s.RedirectURIs, authentikv1alpha1.RedirectURI{
			MatchingMode: authentikv1alpha1.RedirectURIMatchingMode(u.MatchingMode),
			URL:          u.Url,
		})
	}
	s.AccessCodeValidity = deref(p.AccessCodeValidity)
	s.AccessTokenValidity = deref(p.AccessTokenValidity)
	s.RefreshTokenValidity = deref(p.RefreshTokenValidity)
	s.IncludeClaimsInIDToken = p.IncludeClaimsInIdToken
	s.SigningKeyPair = e.keyPairRef(nullable(p.SigningKey))
	s.EncryptionKeyPair = e.keyPairRef(nullable(p.EncryptionKey))
	if p.SubMode != nil {
		s.SubMode = string(*p.SubMode)
	}
	if p.IssuerMode != nil {
		s.IssuerMode = string(*p.IssuerMode)
	}
	s.LogoutURI = deref(p.LogoutUri)
	if p.LogoutMethod != nil {
		s.LogoutMethod = string(*p.LogoutMethod)
	}
	e.providers[p.Pk] = providerRef{kind: authentikv1alpha1.ProviderKindOAuth2, name: obj.Name}
	return obj
}

func (e *exporter) proxy(p *api.ProxyProvider) client.Object {
	obj := &authentikv1alpha1.ProxyProvider{
		TypeMeta:   typeMeta("ProxyProvider"),
		ObjectMeta: e.meta("ProxyProvider", p.Name),
	}
	s := &obj.Spec
	s.ProviderCommonSpec = e.common(p.Name, p.AuthorizationFlow, p.InvalidationFlow, p.AuthenticationFlow,
		p.PropertyMappings, p.Pk)
	s.ExternalHost = p.ExternalHost
	if p.Mode != nil {
		s.Mode = authentikv1alpha1.ProxyMode(*p.Mode)
	}
	// authentik keeps an internal host it no longer uses after a switch to a
	// forwarding mode; the CRD refuses the combination.
	if s.Mode != authentikv1alpha1.ProxyModeForwardSingle && s.Mode != authentikv1alpha1.ProxyModeForwardDomain {
		s.InternalHost = deref(p.InternalHost)
		s.InternalHostSSLValidation = p.InternalHostSslValidation
	}
	s.Certificate = e.keyPairRef(nullable(p.Certificate))
	s.SkipPathRegex = deref(p.SkipPathRegex)
	s.BasicAuthEnabled = p.BasicAuthEnabled
	s.BasicAuthUserAttribute = deref(p.BasicAuthUserAttribute)
	s.BasicAuthPasswordAttribute = deref(p.BasicAuthPasswordAttribute)
	s.InterceptHeaderAuth = p.InterceptHeaderAuth
	s.CookieDomain = deref(p.CookieDomain)
	s.AccessTokenValidity = deref(p.AccessTokenValidity)
	s.RefreshTokenValidity = deref(p.RefreshTokenValidity)
	e.providers[p.Pk] = providerRef{kind: authentikv1alpha1.ProviderKindProxy, name: obj.Name}
	return obj
}

func (e *exporter) samlProvider(p *api.SAMLProvider) client.Object {
	obj := &authentikv1alpha1.SAMLProvider{
		TypeMeta:   typeMeta("SAMLProvider"),
		ObjectMeta: e.meta("SAMLProvider", p.Name),
	}
	s := &obj.Spec
	s.ProviderCommonSpec = e.common(p.Name, p.AuthorizationFlow, p.InvalidationFlow, p.AuthenticationFlow,
		p.PropertyMappings, p.Pk)
	s.ACSURL = p.AcsUrl
	s.SLSURL = deref(p.SlsUrl)
	s.Audience = deref(p.Audience)
	s.IssuerOverride = deref(p.IssuerOverride)
	s.AssertionValidNotBefore = deref(p.AssertionValidNotBefore)
	s.AssertionValidNotOnOrAfter = deref(p.AssertionValidNotOnOrAfter)
	s.SessionValidNotOnOrAfter = deref(p.SessionValidNotOnOrAfter)
	s.NameIDMapping = e.mappingRef(derefNullable(p.NameIdMapping))
	s.AuthnContextClassRefMapping = e.mappingRef(derefNullable(p.AuthnContextClassRefMapping))
	if p.DigestAlgorithm != nil {
		s.DigestAlgorithm = authentikv1alpha1.SAMLDigestAlgorithm(*p.DigestAlgorithm)
	}
	if p.SignatureAlgorithm != nil {
		s.SignatureAlgorithm = authentikv1alpha1.SAMLSignatureAlgorithm(*p.SignatureAlgorithm)
	}
	s.SigningKeyPair = e.keyPairRef(nullable(p.SigningKp))
	s.VerificationKeyPair = e.keyPairRef(nullable(p.VerificationKp))
	s.EncryptionKeyPair = e.keyPairRef(nullable(p.EncryptionKp))
	s.SignAssertion = p.SignAssertion
	s.SignResponse = p.SignResponse
	s.SignLogoutRequest = p.SignLogoutRequest
	s.SignLogoutResponse = p.SignLogoutResponse
	if p.SpBinding != nil {
		s.SPBinding = authentikv1alpha1.SAMLBinding(*p.SpBinding)
	}
	if p.SlsBinding != nil {
		s.SLSBinding = authentikv1alpha1.SAMLBinding(*p.SlsBinding)
	}
	if p.LogoutMethod != nil {
		s.LogoutMethod = authentikv1alpha1.SAMLLogoutMethod(*p.LogoutMethod)
	}
	s.DefaultRelayState = deref(p.DefaultRelayState)
	if p.DefaultNameIdPolicy != nil {
		s.DefaultNameIDPolicy = authentikv1alpha1.SAMLNameIDPolicy(*p.DefaultNameIdPolicy)
	}
	e.providers[p.Pk] = providerRef{kind: authentikv1alpha1.ProviderKindSAML, name: obj.Name}
	return obj
}

func (e *exporter) providerRef(pk int32, obj *api.Provider) authentikv1alpha1.ProviderReference {
	if ref, ok := e.providers[pk]; ok {
		return authentikv1alpha1.ProviderReference{Kind: ref.kind, Name: ref.name}
	}
	name := fmt.Sprintf("%d", pk)
	if obj != nil {
		name = obj.Name
		e.note("provider %q is a %s, which the operator does not manage; "+
			"it is referenced by name and left as it is", obj.Name, obj.VerboseName)
	}
	return authentikv1alpha1.ProviderReference{ExistingProviderName: name}
}

func (e *exporter) application(app *api.Application) *authentikv1alpha1.Application {
	obj := &authentikv1alpha1.Application{
		TypeMeta:   typeMeta("Application"),
		ObjectMeta: e.meta("Application", app.Slug),
	}
	s := &obj.Spec
	s.ConnectionRef = e.connection()
	s.Name = app.Name
	s.Slug = app.Slug
	s.Adoption = authentikv1alpha1.AdoptionPolicyAdoptExisting
	s.Management = authentikv1alpha1.ManagementPolicyObserve

	if app.Provider.IsSet() && app.Provider.Get() != nil {
		var po *api.Provider
		if app.ProviderObj.IsSet() {
			po = app.ProviderObj.Get()
		}
		ref := e.providerRef(*app.Provider.Get(), po)
		s.ProviderRef = &ref
	}
	for i, pk := range app.BackchannelProviders {
		var po *api.Provider
		if i < len(app.BackchannelProvidersObj) {
			po = &app.BackchannelProvidersObj[i]
		}
		s.BackchannelProviderRefs = append(s.BackchannelProviderRefs, e.providerRef(pk, po))
	}

	s.OpenInNewTab = app.OpenInNewTab
	s.MetaLaunchURL = deref(app.MetaLaunchUrl)
	s.MetaIcon = deref(app.MetaIcon)
	s.MetaDescription = deref(app.MetaDescription)
	s.MetaPublisher = deref(app.MetaPublisher)
	s.MetaHide = app.MetaHide
	s.Group = deref(app.Group)
	if app.PolicyEngineMode != nil {
		s.PolicyEngineMode = authentikv1alpha1.ApplicationPolicyEngineMode(*app.PolicyEngineMode)
	}

	// Access states the application as it is today. One with no enabled
	// binding admits every user, so it is exported as public rather than
	// quietly becoming restricted, which would detach its provider on the
	// switch to Manage.
	restricted := false
	for _, b := range e.snap.bindings {
		if b.Target == app.PbmUuid && (b.Enabled == nil || *b.Enabled) {
			restricted = true
			break
		}
	}
	if restricted {
		s.Access = &authentikv1alpha1.ApplicationAccess{Restricted: ptr(true)}
	} else {
		s.Access = &authentikv1alpha1.ApplicationAccess{Public: ptr(true)}
		e.note("application %q has no enabled policy binding, so every user can use it; "+
			"it is exported with access.public: true to match", app.Slug)
	}
	return obj
}

func (e *exporter) binding(b *api.PolicyBinding, appName string) client.Object {
	obj := &authentikv1alpha1.PolicyBinding{TypeMeta: typeMeta("PolicyBinding")}
	s := &obj.Spec
	s.ConnectionRef = e.connection()
	s.Target.Application.Name = appName
	s.Adoption = authentikv1alpha1.AdoptionPolicyAdoptExisting
	s.Management = authentikv1alpha1.ManagementPolicyObserve

	var subject string
	switch {
	case b.GroupObj.IsSet() && b.GroupObj.Get() != nil:
		name := b.GroupObj.Get().Name
		s.Group = &authentikv1alpha1.ExistingGroupReference{ExistingName: name}
		subject = "group-" + name
	case b.UserObj.IsSet() && b.UserObj.Get() != nil:
		username := b.UserObj.Get().Username
		s.User = &authentikv1alpha1.ExistingUserReference{ExistingUsername: username}
		subject = "user-" + username
	case b.PolicyObj.IsSet() && b.PolicyObj.Get() != nil:
		name := b.PolicyObj.Get().Name
		s.Policy = &authentikv1alpha1.ExistingPolicyReference{ExistingName: name}
		subject = "policy-" + name
	default:
		e.note("binding %s on application resource %q has no readable subject and was skipped", b.Pk, appName)
		return nil
	}
	obj.ObjectMeta = e.meta("PolicyBinding", appName+"-"+subject)

	order := b.Order
	s.Order = &order
	s.Negate = b.Negate
	s.Enabled = b.Enabled
	s.Timeout = b.Timeout
	s.FailureResult = b.FailureResult
	return obj
}

func deref[T ~string](p *T) string {
	if p == nil {
		return ""
	}
	return string(*p)
}

func nullable(n api.NullableString) *string {
	if !n.IsSet() {
		return nil
	}
	return n.Get()
}

func derefNullable(n api.NullableString) string {
	if p := nullable(n); p != nil {
		return *p
	}
	return ""
}

func ptr[T any](v T) *T { return &v }
