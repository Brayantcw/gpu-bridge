package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// GPUDatasetSpec identifies an uploaded archive stored at /<sha256>.npz.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="register a new version instead of changing the dataset"
type GPUDatasetSpec struct {
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,199}$`
	FileName string `json:"fileName,omitempty"`
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]{0,62}$`
	Volume string `json:"volume"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	SHA256 string `json:"sha256"`
}

// +kubebuilder:object:root=true
// +kubebuilder:printcolumn:name="Volume",type=string,JSONPath=".spec.volume"
// +kubebuilder:printcolumn:name="SHA256",type=string,JSONPath=".spec.sha256"
type GPUDataset struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`
	Spec              GPUDatasetSpec `json:"spec"`
}

// +kubebuilder:object:root=true
type GPUDatasetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []GPUDataset `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &GPUDataset{}, &GPUDatasetList{})
		return nil
	})
}
