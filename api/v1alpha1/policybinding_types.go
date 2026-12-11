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

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// BindingApplicationTarget selects the application a binding controls access
// to: an Application resource in this namespace, or an application that
// already exists in authentik.
// +kubebuilder:validation:XValidation:rule="has(self.name) != has(self.existingSlug)",message="set exactly one of name or existingSlug"
type BindingApplicationTarget struct {
	// Name of an Application resource in this namespace.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Name string `json:"name,omitempty"`

	// ExistingSlug is the slug of an application that already exists in
	// authentik and is not managed by an Application resource here.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=50
	// +optional
	ExistingSlug string `json:"existingSlug,omitempty"`
}

// BindingTarget is the object a binding controls access to.
type BindingTarget struct {
	// Application the binding applies to.
	Application BindingApplicationTarget `json:"application"`
}

// ExistingGroupReference names a group that already exists in authentik. The
// operator never creates or changes groups.
type ExistingGroupReference struct {
	// ExistingName is the group's name in authentik.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=150
	ExistingName string `json:"existingName"`
}

// ExistingUserReference names a user that already exists in authentik. The
// operator never creates or changes users.
type ExistingUserReference struct {
	// ExistingUsername is the user's username in authentik.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=150
	ExistingUsername string `json:"existingUsername"`
}

// ExistingPolicyReference names a policy that already exists in authentik.
// The operator never creates or changes policies.
type ExistingPolicyReference struct {
	// ExistingName is the policy's name in authentik.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	ExistingName string `json:"existingName"`
}

// PolicyBindingSpec defines a binding in authentik: a group, a user or a
// policy attached to an application, deciding who may use it.
// +kubebuilder:validation:XValidation:rule="[has(self.group), has(self.user), has(self.policy)].filter(x, x).size() == 1",message="set exactly one of group, user or policy"
type PolicyBindingSpec struct {
	// ConnectionRef selects the authentik instance this binding lives in.
	ConnectionRef ConnectionReference `json:"connectionRef"`

	// Target is the object the binding controls access to.
	Target BindingTarget `json:"target"`

	// Group grants access to members of an existing group.
	// +optional
	Group *ExistingGroupReference `json:"group,omitempty"`

	// User grants access to one existing user.
	// +optional
	User *ExistingUserReference `json:"user,omitempty"`

	// Policy attaches an existing policy, which decides access by its own
	// rules.
	// +optional
	Policy *ExistingPolicyReference `json:"policy,omitempty"`

	// Order positions this binding among the target's bindings; lower runs
	// first. Left unset, a new binding gets 0 and an adopted one keeps its
	// order.
	// +optional
	Order *int32 `json:"order,omitempty"`

	// Negate inverts the binding's result. Left unset, authentik's value is
	// kept; new bindings are not negated.
	// +optional
	Negate *bool `json:"negate,omitempty"`

	// Enabled switches the binding on or off without deleting it. Left unset,
	// authentik's value is kept; new bindings are enabled.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// Timeout is how many seconds a policy may run before it is stopped. Only
	// meaningful for a policy binding. Left unset, authentik's value is kept.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Timeout *int32 `json:"timeout,omitempty"`

	// FailureResult is the result used when the policy fails to run: true
	// grants access, false denies it. Left unset, authentik's value is kept;
	// new bindings deny.
	// +optional
	FailureResult *bool `json:"failureResult,omitempty"`

	// AdoptionPolicy controls what happens when the target already has a
	// binding for the same group, user or policy that this resource did not
	// create.
	// +kubebuilder:validation:Enum=FailOnConflict;AdoptExisting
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

	// DeletionPolicy controls whether deleting this resource deletes the
	// binding in authentik. Left unset, a binding this resource created is
	// deleted with it, and an adopted one is left in place; see
	// status.effectiveDeletionPolicy.
	// +kubebuilder:validation:Enum=Delete;Orphan
	// +optional
	Deletion DeletionPolicy `json:"deletionPolicy,omitempty"`
}

// PolicyBindingStatus defines the observed state of PolicyBinding.
type PolicyBindingStatus struct {
	ManagedResourceStatus `json:",inline"`

	// TargetSlug is the slug of the application the binding is attached to.
	// +optional
	TargetSlug string `json:"targetSlug,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=akpb
// +kubebuilder:printcolumn:name="Application",type=string,JSONPath=`.status.targetSlug`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Binding",type=string,JSONPath=`.status.remoteID`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// PolicyBinding attaches a group, a user or a policy to an application in
// authentik, deciding who may use it. Groups, users and policies are
// referenced, never created or changed.
type PolicyBinding struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PolicyBindingSpec   `json:"spec,omitempty"`
	Status PolicyBindingStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// PolicyBindingList contains a list of PolicyBinding.
type PolicyBindingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PolicyBinding `json:"items"`
}

// ConnectionRef implements the managed-object contract.
func (b *PolicyBinding) ConnectionRef() ConnectionReference { return b.Spec.ConnectionRef }

// DeletionPolicy implements the managed-object contract.
func (b *PolicyBinding) DeletionPolicy() DeletionPolicy {
	return EffectiveDeletionPolicy(b.Spec.Deletion, b.Spec.Management, b.ManagedStatus())
}

// AdoptionPolicy implements the managed-object contract.
func (b *PolicyBinding) AdoptionPolicy() AdoptionPolicy { return b.Spec.Adoption }

// ManagementPolicy implements the managed-object contract. Unset means Manage.
func (b *PolicyBinding) ManagementPolicy() ManagementPolicy {
	if b.Spec.Management == "" {
		return ManagementPolicyManage
	}
	return b.Spec.Management
}

// ManagedStatus implements the managed-object contract.
func (b *PolicyBinding) ManagedStatus() *ManagedResourceStatus {
	return &b.Status.ManagedResourceStatus
}

func init() {
	registerTypes(&PolicyBinding{}, &PolicyBindingList{})
}
