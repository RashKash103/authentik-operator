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

package v1alpha1

import (
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// OutpostType selects which authentik outpost implementation to register.
// +kubebuilder:validation:Enum=proxy;ldap;radius;rac
type OutpostType string

const (
	// OutpostTypeProxy is a forward-auth / reverse proxy outpost.
	OutpostTypeProxy OutpostType = "proxy"
	// OutpostTypeLDAP is an LDAP outpost.
	OutpostTypeLDAP OutpostType = "ldap"
	// OutpostTypeRadius is a RADIUS outpost.
	OutpostTypeRadius OutpostType = "radius"
	// OutpostTypeRAC is a Remote Access Control outpost.
	OutpostTypeRAC OutpostType = "rac"
)

// OutpostTokenSecretRef says where to write the outpost's connection token.
type OutpostTokenSecretRef struct {
	// Name of the Secret to create in this resource's namespace.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// TokenKey is the Secret key holding the outpost API token, which a
	// self-hosted outpost passes as AUTHENTIK_TOKEN.
	// +kubebuilder:default=token
	// +optional
	TokenKey string `json:"tokenKey,omitempty"`

	// HostKey is the Secret key holding the authentik base URL, which a
	// self-hosted outpost passes as AUTHENTIK_HOST.
	// +kubebuilder:default=authentik-host
	// +optional
	HostKey string `json:"hostKey,omitempty"`
}

// OutpostSpec defines an authentik outpost.
//
// An Outpost either describes an outpost for the operator to manage, in which
// case type is required, or points at one that already exists in authentik and
// is maintained elsewhere. The second is what the embedded outpost needs:
// authentik creates it, it is present in essentially every deployment, and it
// is the usual attachment point for proxy providers.
//
// +kubebuilder:validation:XValidation:rule="(has(self.type) ? 1 : 0) + (has(self.existingOutpostName) ? 1 : 0) + ((has(self.embedded) && self.embedded) ? 1 : 0) == 1",message="set exactly one of type (to manage an outpost), existingOutpostName, or embedded"
// +kubebuilder:validation:XValidation:rule="has(self.type) || (!has(self.serviceConnectionRef) && !has(self.name))",message="name and serviceConnectionRef describe an outpost this operator manages, so they cannot be set when referencing an existing one"
type OutpostSpec struct {
	// ConnectionRef selects the authentik instance this outpost is registered
	// with.
	ConnectionRef ConnectionReference `json:"connectionRef"`

	// Name is the outpost's name in authentik. Defaults to the resource name.
	// +optional
	Name string `json:"name,omitempty"`

	// Type selects which outpost implementation authentik registers. Required
	// when this resource manages the outpost; omitted when it references one
	// that already exists, whose type is not this operator's to change.
	// +optional
	Type OutpostType `json:"type,omitempty"`

	// ExistingOutpostName names an outpost that already exists in authentik and
	// is maintained outside the operator. The operator manages which providers
	// it serves and nothing else about it.
	// +kubebuilder:validation:MaxLength=255
	// +optional
	ExistingOutpostName string `json:"existingOutpostName,omitempty"`

	// Embedded selects authentik's built-in embedded outpost, which exists in
	// every deployment and serves proxy providers without anything being
	// deployed.
	//
	// It is found by the marker authentik stamps on it rather than by its
	// display name, which is editable and translated.
	// +optional
	Embedded bool `json:"embedded,omitempty"`

	// ServiceConnectionRef selects the service connection authentik uses to
	// deploy this outpost. Leave unset when you deploy the outpost yourself.
	// +optional
	ServiceConnectionRef *ServiceConnectionReference `json:"serviceConnectionRef,omitempty"`

	// Config is passed to authentik verbatim as the outpost's configuration.
	// The schema differs per outpost type and per authentik version, so it is
	// deliberately not modelled here.
	//
	// Well-known keys include: "log_level", "authentik_host",
	// "authentik_host_browser", "authentik_host_insecure",
	// "object_naming_template", "refresh_interval", "kubernetes_replicas",
	// "kubernetes_namespace", "kubernetes_service_type",
	// "kubernetes_ingress_class_name", "kubernetes_ingress_annotations",
	// "kubernetes_ingress_secret_name", "kubernetes_image_pull_secrets",
	// "kubernetes_json_patches", "kubernetes_disabled_components",
	// "docker_network", "docker_map_ports", "docker_labels" and "docker_image".
	// Consult the authentik documentation for the set your version accepts.
	//
	// Not accepted when referencing an existing outpost, whose configuration is
	// not this operator's to change. That is rejected by the controller rather
	// than by a validation rule: the field preserves unknown fields, which puts
	// it outside what CEL can see.
	// +kubebuilder:pruning:PreserveUnknownFields
	// +optional
	Config map[string]apiextensionsv1.JSON `json:"config,omitempty"`

	// WriteTokenTo creates a Secret holding the outpost's API token and the
	// authentik base URL, which is what a self-hosted outpost needs in order to
	// connect back. Leave unset when authentik deploys the outpost itself.
	// +optional
	WriteTokenTo *OutpostTokenSecretRef `json:"writeTokenTo,omitempty"`

	// AdoptionPolicy controls what happens when an outpost with this name
	// already exists in authentik.
	// +kubebuilder:default=FailOnConflict
	// +optional
	Adoption AdoptionPolicy `json:"adoptionPolicy,omitempty"`

	// ManagementPolicy says whether the operator writes to authentik. Manage,
	// the default when unset, creates and updates the object to match this
	// spec. Observe never writes: the object must already exist, it is only
	// recorded, differences from this spec are reported in the DriftDetected
	// condition, and deleting this resource always leaves it in place.
	// Switching from Observe to Manage applies the spec.
	// +optional
	Management ManagementPolicy `json:"managementPolicy,omitempty"`

	// DeletionPolicy controls what happens to the authentik outpost when this
	// resource is deleted.
	//
	// Left unset, the effective policy depends on how the object was acquired:
	// one this resource created is deleted, and one it adopted is left in
	// place. status.effectiveDeletionPolicy shows which applies. Set it
	// explicitly to choose either for any object.
	// +optional
	Deletion DeletionPolicy `json:"deletionPolicy,omitempty"`
}

// OutpostStatus reports the outpost's state in authentik.
type OutpostStatus struct {
	ManagedResourceStatus `json:",inline"`

	// OutpostID is authentik's UUID for this outpost.
	// +optional
	OutpostID string `json:"outpostID,omitempty"`

	// ProviderIDs are the authentik primary keys of every provider currently
	// attached to this outpost, including any attached outside the operator.
	// +optional
	ProviderIDs []int32 `json:"providerIDs,omitempty"`

	// ManagedProviderIDs are the providers this operator attached.
	//
	// Membership is additive, and the difference between "someone attached this
	// by hand" and "the operator attached it and the reference is now gone"
	// cannot be read from the spec -- the two demand opposite actions. This is
	// the record that tells them apart, so detaching only ever removes what the
	// operator put there.
	// +optional
	ManagedProviderIDs []int32 `json:"managedProviderIDs,omitempty"`

	// ServiceConnectionID is the UUID serviceConnectionRef resolved to.
	// +optional
	ServiceConnectionID string `json:"serviceConnectionID,omitempty"`

	// TokenIdentifier names the authentik token this outpost authenticates
	// with. It is an identifier, not the token itself, which is never placed
	// in status.
	// +optional
	TokenIdentifier string `json:"tokenIdentifier,omitempty"`

	// TokenSecretName is the Secret the outpost token was written to.
	// +optional
	TokenSecretName string `json:"tokenSecretName,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=akoutpost
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Outpost",type=string,JSONPath=`.status.outpostID`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Outpost manages an authentik outpost and the set of providers it serves.
type Outpost struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   OutpostSpec   `json:"spec,omitempty"`
	Status OutpostStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// OutpostList contains a list of Outpost.
type OutpostList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Outpost `json:"items"`
}

// ConnectionRef implements controller.ManagedObject.
func (o *Outpost) ConnectionRef() ConnectionReference { return o.Spec.ConnectionRef }

// DeletionPolicy implements controller.ManagedObject.
//
// An outpost the operator did not create is never deleted, whatever the spec
// says. Removing the resource that references the embedded outpost must not
// remove the embedded outpost, and that mistake is not recoverable by
// reapplying the manifest.
func (o *Outpost) DeletionPolicy() DeletionPolicy {
	if o.ReferencesExisting() {
		return DeletionPolicyOrphan
	}
	return EffectiveDeletionPolicy(o.Spec.Deletion, o.Spec.Management, o.ManagedStatus())
}

// ReferencesExisting reports whether this resource points at an outpost that
// already exists in authentik rather than describing one to manage.
func (o *Outpost) ReferencesExisting() bool {
	return o.Spec.Embedded || o.Spec.ExistingOutpostName != ""
}

// AdoptionPolicy implements controller.ManagedObject.
//
// Referencing an existing outpost *is* the intent to use one the operator did
// not create, so the adoption question is already answered. Leaving the default
// FailOnConflict to apply would refuse every reference as a conflict with the
// very object it was asked to find.
func (o *Outpost) AdoptionPolicy() AdoptionPolicy {
	if o.ReferencesExisting() {
		return AdoptionPolicyAdoptExisting
	}
	return o.Spec.Adoption
}

// ManagementPolicy implements the managed-object contract. Unset means Manage.
func (o *Outpost) ManagementPolicy() ManagementPolicy {
	if o.Spec.Management == "" {
		return ManagementPolicyManage
	}
	return o.Spec.Management
}

// ManagedStatus implements controller.ManagedObject.
func (o *Outpost) ManagedStatus() *ManagedResourceStatus { return &o.Status.ManagedResourceStatus }

// OutpostName is the name the outpost carries in authentik, defaulting to the
// resource name when the spec does not override it.
//
// For a referenced outpost this is the name to find it by, and it is used
// verbatim: cluster scoping applies to objects this operator creates, and this
// one belongs to somebody else.
func (o *Outpost) OutpostName() string {
	if o.Spec.ExistingOutpostName != "" {
		return o.Spec.ExistingOutpostName
	}
	if o.Spec.Name != "" {
		return o.Spec.Name
	}
	return o.Name
}

func init() {
	registerTypes(&Outpost{}, &OutpostList{})
}
