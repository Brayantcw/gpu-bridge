package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="job spec is immutable"
type GPUJobSpec struct {
	// +kubebuilder:validation:MinLength=1
	WorkloadRef string `json:"workloadRef"`
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=360
	TimeoutSeconds int32         `json:"timeoutSeconds"`
	Training       *TrainingSpec `json:"training,omitempty"`
}

type TrainingSpec struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9.-]*$`
	DatasetRef string `json:"datasetRef"`
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=5
	Epochs int32 `json:"epochs"`
}

type TrainingResult struct {
	Device  string `json:"device"`
	Correct int32  `json:"correct"`
	Samples int32  `json:"samples"`
	Epochs  int32  `json:"epochs"`
	SHA256  string `json:"sha256"`
}

type GPUJobStatus struct {
	// ResolvedWorkload is frozen at admission, even if the catalog entry is removed.
	ResolvedWorkload *GPUWorkloadSpec `json:"resolvedWorkload,omitempty"`
	Phase            string           `json:"phase,omitempty"`
	Reason           string           `json:"reason,omitempty"`
	Provider         string           `json:"provider,omitempty"`
	ProviderCallID   string           `json:"providerCallID,omitempty"`
	SubmittedAt      *metav1.Time     `json:"submittedAt,omitempty"`
	ReservedUSDCents int64            `json:"reservedUSDCents,omitempty"`
	Result           *BenchmarkResult `json:"result,omitempty"`
	DatasetSHA256    string           `json:"datasetSHA256,omitempty"`
	ArtifactVolume   string           `json:"artifactVolume,omitempty"`
	ArtifactPath     string           `json:"artifactPath,omitempty"`
	TrainingResult   *TrainingResult  `json:"trainingResult,omitempty"`
	StartedAt        *metav1.Time     `json:"startedAt,omitempty"`
	FinishedAt       *metav1.Time     `json:"finishedAt,omitempty"`
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

type BenchmarkResult struct {
	Device        string `json:"device"`
	ComputeMicros int64  `json:"computeMicros"`
	Correct       bool   `json:"correct"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Workload",type=string,JSONPath=".spec.workloadRef"
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=".status.reason"
// +kubebuilder:printcolumn:name="Provider",type=string,JSONPath=".status.provider"
type GPUJob struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`
	Spec              GPUJobSpec   `json:"spec"`
	Status            GPUJobStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true
type GPUJobList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []GPUJob `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &GPUJob{}, &GPUJobList{})
		return nil
	})
}
