package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

type GPUQuotaSpec struct {
	// +kubebuilder:validation:Enum=FIFO;RoundRobin
	QueuePolicy string `json:"queuePolicy,omitempty"`
	// +kubebuilder:validation:Minimum=0
	MaxConcurrentGPUs int32    `json:"maxConcurrentGPUs"`
	AllowedWorkloads  []string `json:"allowedWorkloads"`
	// Monthly admission allowance, not a provider billing limit.
	// +kubebuilder:validation:Minimum=0
	MonthlyBudgetUSDCents int64 `json:"monthlyBudgetUSDCents,omitempty"`
}

type GPUQuotaStatus struct {
	LastWorkload string `json:"lastWorkload,omitempty"`
	// Reservations maps job UIDs to single-GPU job names.
	Reservations map[string]string `json:"reservations,omitempty"`
	BudgetMonth  string            `json:"budgetMonth,omitempty"`
	// Keep estimated debits after job deletion. A retry for the same UID costs no extra.
	DebitsUSDCents    map[string]int64 `json:"debitsUSDCents,omitempty"`
	ConfirmedUSDCents map[string]int64 `json:"confirmedUSDCents,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=gpuquotas
type GPUQuota struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`
	Spec              GPUQuotaSpec   `json:"spec"`
	Status            GPUQuotaStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true
type GPUQuotaList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []GPUQuota `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &GPUQuota{}, &GPUQuotaList{})
		return nil
	})
}
