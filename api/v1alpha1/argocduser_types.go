/*
Copyright 2022.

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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!
// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// ArgocdUserSpec defines the desired state of ArgocdUser.
type ArgocdUserSpec struct {
	// INSERT ADDITIONAL STATUS FIELD - define observed state of cluster
	// Important: Run "make" to regenerate code after modifying this file
	Admin ArgocdCIAdmin `json:"admin,omitempty"`
	View  ArgocdCIView  `json:"view,omitempty"`
	Sync  ArgocdCISync  `json:"sync,omitempty"`

	// ClusterResourceWhitelist lists the cluster-scoped resources the team's
	// AppProject may deploy. When it is set, the operator makes it the
	// AppProject's clusterResourceWhitelist and removes the default
	// clusterResourceBlacklist (*/*). When it is empty, the operator leaves the
	// AppProject's cluster resource rules as they are. It has no effect for a
	// team in CLUSTER_ADMIN_TEAMS, which may already deploy every cluster
	// resource.
	// +optional
	ClusterResourceWhitelist []ClusterResource `json:"clusterResourceWhitelist,omitempty"`
}

// ClusterResource selects cluster-scoped resources by API group, kind and,
// optionally, name.
type ClusterResource struct {
	// Group is the API group, "" for the core group.
	Group string `json:"group"`
	// Kind is the resource kind, for example CustomResourceDefinition.
	// +kubebuilder:validation:MinLength=1
	Kind string `json:"kind"`
	// Name is a glob (Go filepath.Match syntax) on the resource name, for
	// example "*.example.io". Empty matches every name. Argo CD honors it from
	// v3.3; older Argo CD ignores it and matches every name.
	// +optional
	Name string `json:"name,omitempty"`
}

// ArgocdCIAdmin grants admin access to the team's Argo CD project.
type ArgocdCIAdmin struct {
	// INSERT ADDITIONAL STATUS FIELD - define observed state of cluster
	// Important: Run "make" to regenerate code after modifying this file
	CIPass string `json:"ciPass,omitempty"`
	// ArgocdToken string `json:"argocdToken,omitempty"`
	Users []string `json:"users,omitempty"`
}

// ArgocdCIView grants read-only access to the team's Argo CD project.
type ArgocdCIView struct {
	// INSERT ADDITIONAL STATUS FIELD - define observed state of cluster
	// Important: Run "make" to regenerate code after modifying this file
	CIPass string `json:"ciPass,omitempty"`
	// ArgocdToken string `json:"argocdToken,omitempty"`
	Users []string `json:"users,omitempty"`
}

// ArgocdCISync grants view access plus the ability to trigger application
// syncs (view + applications,sync), without the repo/exec rights of admin.
type ArgocdCISync struct {
	// INSERT ADDITIONAL STATUS FIELD - define observed state of cluster
	// Important: Run "make" to regenerate code after modifying this file
	CIPass string `json:"ciPass,omitempty"`
	// ArgocdToken string `json:"argocdToken,omitempty"`
	Users []string `json:"users,omitempty"`
}

//+kubebuilder:object:root=true
//+kubebuilder:subresource:status
//+kubebuilder:resource:scope=Cluster

// ArgocdUser is the Schema for the ArgocdUsers API.
type ArgocdUser struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec ArgocdUserSpec `json:"spec,omitempty"`
}

//+kubebuilder:object:root=true

// ArgocdUserList contains a list of ArgocdUser.
type ArgocdUserList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []ArgocdUser `json:"items"`
}

//nolint:gochecknoinits // Kubebuilder scaffolding: registers the API types with SchemeBuilder
func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		scheme.AddKnownTypes(GroupVersion, &ArgocdUser{}, &ArgocdUserList{})

		return nil
	})
}
