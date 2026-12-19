/*
Copyright 2024.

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
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!
// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// BackendType selects the FerretDB image line and storage backend.
type BackendType string

const (
	// BackendSQLite runs FerretDB v1.x with the embedded SQLite handler.
	// Data is stored either in memory or on a PersistentVolumeClaim.
	BackendSQLite BackendType = "sqlite"

	// BackendPostgreSQL runs FerretDB v2.x backed by PostgreSQL with the
	// DocumentDB extension. Durability is provided by the PostgreSQL
	// backend, not by a FerretDB-local volume.
	BackendPostgreSQL BackendType = "postgresql"
)

// FerretDBSpec defines the desired state of FerretDB
// +kubebuilder:validation:XValidation:rule="!has(self.persistence.enabled) || !self.persistence.enabled || !has(self.backend.type) || self.backend.type == 'sqlite'",message="persistence is only supported with the sqlite backend"
type FerretDBSpec struct {
	// INSERT ADDITIONAL SPEC FIELDS - desired state of cluster
	// Important: Run "make" to regenerate code after modifying this file

	// Port defines the port that will be used to init the container with the image
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +kubebuilder:default=27017
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	ContainerPort int32 `json:"containerPort,omitempty"`

	// Backend selects the FerretDB image line and storage backend. When
	// unset (including on resources created before this field existed),
	// the sqlite backend is used.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +optional
	Backend BackendSpec `json:"backend,omitempty"`

	// Persistence configures durable storage for FerretDB data. When disabled
	// (the default), FerretDB runs with in-memory storage and all data is lost
	// when the pod restarts.
	//
	// Only supported with the sqlite backend; the postgresql backend stores
	// data in PostgreSQL, not in a FerretDB-local volume.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +optional
	Persistence PersistenceSpec `json:"persistence,omitempty"`
}

// BackendSpec configures which FerretDB image line runs and where data lives.
// +kubebuilder:validation:XValidation:rule="self.type != 'postgresql' || has(self.postgresql)",message="backend.postgresql is required when backend.type is postgresql"
// +kubebuilder:validation:XValidation:rule="!has(self.postgresql) || self.type == 'postgresql'",message="backend.type must be postgresql when backend.postgresql is set"
type BackendSpec struct {
	// Type selects the backend: "sqlite" runs FerretDB v1.x with the
	// embedded SQLite handler (image from FERRETDB_IMAGE), "postgresql"
	// runs FerretDB v2.x against PostgreSQL with the DocumentDB extension
	// (image from FERRETDB_POSTGRESQL_IMAGE).
	// +kubebuilder:validation:Enum=sqlite;postgresql
	// +kubebuilder:default=sqlite
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	Type BackendType `json:"type,omitempty"`

	// PostgreSQL configures the PostgreSQL backend. Required when type is
	// "postgresql".
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +optional
	PostgreSQL *PostgreSQLBackendSpec `json:"postgresql,omitempty"`
}

// PostgreSQLBackendSpec configures the PostgreSQL/DocumentDB backend used by
// FerretDB v2.x.
// +kubebuilder:validation:XValidation:rule="(has(self.url) && self.url.size() > 0) != has(self.secretRef)",message="exactly one of url or secretRef must be set"
type PostgreSQLBackendSpec struct {
	// URL is the PostgreSQL connection URL, for example
	// postgres://user:password@postgres:5432/ferretdb. Mutually exclusive
	// with secretRef.
	// +optional
	URL string `json:"url,omitempty"`

	// SecretRef selects a key of a Secret in the same namespace whose value
	// is the PostgreSQL connection URL. Mutually exclusive with url.
	// +optional
	SecretRef *corev1.SecretKeySelector `json:"secretRef,omitempty"`
}

// PersistenceSpec defines the durable storage configuration for FerretDB.
type PersistenceSpec struct {
	// Enabled enables durable storage backed by a PersistentVolumeClaim.
	// When false, FerretDB runs with in-memory storage.
	// +kubebuilder:default=false
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	Enabled bool `json:"enabled,omitempty"`

	// Size is the requested size of the PersistentVolumeClaim. The claim can
	// only be grown, not shrunk.
	// +kubebuilder:default="1Gi"
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	Size resource.Quantity `json:"size,omitempty"`

	// StorageClassName is the name of the StorageClass for the
	// PersistentVolumeClaim. When unset, the cluster default StorageClass is
	// used.
	// +optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	StorageClassName *string `json:"storageClassName,omitempty"`
}

// FerretDBStatus defines the observed state of FerretDB
type FerretDBStatus struct {
	// INSERT ADDITIONAL STATUS FIELD - define observed state of cluster
	// Important: Run "make" to regenerate code after modifying this file
	// Represents the observations of a FerretDB's current state.
	// FerretDB.status.conditions.type are: "Available", "Progressing", and "Degraded"
	// FerretDB.status.conditions.status are one of True, False, Unknown.
	// FerretDB.status.conditions.reason the value should be a CamelCase string and producers of specific
	// condition types may define expected values and meanings for this field, and whether the values
	// are considered a guaranteed API.
	// FerretDB.status.conditions.Message is a human readable message indicating details about the transition.
	// For further information see: https://github.com/kubernetes/community/blob/master/contributors/devel/sig-architecture/api-conventions.md#typical-status-properties

	// Conditions store the status conditions of the FerretDB instances
	// +operator-sdk:csv:customresourcedefinitions:type=status
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type" protobuf:"bytes,1,rep,name=conditions"`
}

//+kubebuilder:object:root=true
//+kubebuilder:subresource:status

// FerretDB is the Schema for the ferretdbs API
type FerretDB struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   FerretDBSpec   `json:"spec,omitempty"`
	Status FerretDBStatus `json:"status,omitempty"`
}

//+kubebuilder:object:root=true

// FerretDBList contains a list of FerretDB
type FerretDBList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []FerretDB `json:"items"`
}

func init() {
	SchemeBuilder.Register(&FerretDB{}, &FerretDBList{})
}
