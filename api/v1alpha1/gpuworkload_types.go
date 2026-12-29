package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="register a new version instead of changing the workload"
// +kubebuilder:validation:XValidation:rule="(self.provider == 'modal') == has(self.modal)",message="only Modal workloads require a Modal target"
// +kubebuilder:validation:XValidation:rule="self.provider != 'modal' || self.gpuType == 'T4'",message="the trial supports only T4"
type GPUWorkloadSpec struct {
	DisableLogRelay bool `json:"disableLogRelay,omitempty"`
	// +kubebuilder:validation:Enum=fake;modal
	Provider string `json:"provider"`
	// +kubebuilder:validation:Enum=A10;T4
	GPUType string `json:"gpuType"`
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=360
	MaxTimeoutSeconds int32        `json:"maxTimeoutSeconds"`
	Modal             *ModalTarget `json:"modal,omitempty"`
}

type ModalTarget struct {
	// +kubebuilder:validation:Minimum=1
	Version  int32           `json:"version,omitempty"`
	Training *TrainingPolicy `json:"training,omitempty"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	App string `json:"app"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	Function string `json:"function"`
	// +kubebuilder:validation:Enum=matmul;discard;mnist;training
	ResultFormat string `json:"resultFormat"`
}

// TrainingPolicy binds an approved package to a specific dataset and separate output volume.
type TrainingPolicy struct {
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]{0,62}$`
	DataVolume string `json:"dataVolume"`
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]{0,62}$`
	ModelVolume string `json:"modelVolume"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	DatasetSHA256 string `json:"datasetSHA256"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	PackageSHA256     string   `json:"packageSHA256"`
	AllowedParameters []string `json:"allowedParameters,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Provider",type=string,JSONPath=".spec.provider"
// +kubebuilder:printcolumn:name="GPU",type=string,JSONPath=".spec.gpuType"
// +kubebuilder:printcolumn:name="App",type=string,JSONPath=".spec.modal.app"
// +kubebuilder:printcolumn:name="Function",type=string,JSONPath=".spec.modal.function"
type GPUWorkload struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`
	Spec              GPUWorkloadSpec `json:"spec"`
}

// +kubebuilder:object:root=true
type GPUWorkloadList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []GPUWorkload `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &GPUWorkload{}, &GPUWorkloadList{})
		return nil
	})
}
