package controller

import (
	"context"
	"reflect"
	"slices"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
	"brayanto.dev/gpu-bridge/internal/mnist"
)

func (r *GPUJobReconciler) resolveTraining(ctx context.Context, j *api.GPUJob) (string, error) {
	target := j.Status.ResolvedWorkload.Modal
	training := target != nil && (target.ResultFormat == mnist.Format || target.ResultFormat == mnist.Reviewed)
	t := j.Spec.Training
	if training != (t != nil) {
		return "InvalidTrainingSpec", nil
	}
	if !training {
		return "", nil
	}
	policy := api.TrainingPolicy{DataVolume: mnist.DataVolume, ModelVolume: mnist.ModelVolume, DatasetSHA256: mnist.Digest}
	if target.ResultFormat == mnist.Reviewed {
		if target.Training == nil || target.Version < 1 || target.Training.DataVolume == target.Training.ModelVolume {
			return "UnapprovedRelease", nil
		}
		policy = *target.Training
	}
	for key, value := range t.Parameters {
		if !slices.Contains(policy.AllowedParameters, key) || len(value) > 256 {
			return "ParameterDenied", nil
		}
	}
	var d api.GPUDataset
	if err := r.Get(ctx, client.ObjectKey{Namespace: j.Namespace, Name: t.DatasetRef}, &d); err != nil {
		if kerrors.IsNotFound(err) {
			return "DatasetNotFound", nil
		}
		return "", err
	}
	if !d.DeletionTimestamp.IsZero() || d.Spec.Volume != policy.DataVolume || d.Spec.SHA256 != policy.DatasetSHA256 {
		return "DatasetMismatch", nil
	}
	j.Status.DatasetSHA256 = d.Spec.SHA256
	j.Status.DatasetFile = d.Spec.FileName
	j.Status.ArtifactVolume = policy.ModelVolume
	j.Status.ArtifactPath = "/" + string(j.UID)
	if t.ResumeFrom != "" {
		return r.resolveResume(ctx, j)
	}
	return "", nil
}

func (r *GPUJobReconciler) resolveResume(ctx context.Context, j *api.GPUJob) (string, error) {
	var prior api.GPUJob
	key := client.ObjectKey{Namespace: j.Namespace, Name: j.Spec.Training.ResumeFrom}
	if err := r.Get(ctx, key, &prior); err != nil {
		if kerrors.IsNotFound(err) {
			return "CheckpointNotFound", nil
		}
		return "", err
	}
	if prior.Status.FinishedAt == nil || prior.Status.ProviderCallID == "" || prior.UID == j.UID ||
		prior.Spec.WorkloadRef != j.Spec.WorkloadRef || prior.Status.DatasetSHA256 != j.Status.DatasetSHA256 ||
		prior.Status.ArtifactVolume != j.Status.ArtifactVolume || prior.Status.ArtifactPath != "/"+string(prior.UID) ||
		prior.Status.ResolvedWorkload == nil ||
		!reflect.DeepEqual(prior.Status.ResolvedWorkload.Modal, j.Status.ResolvedWorkload.Modal) {
		return "CheckpointMismatch", nil
	}
	j.Status.ResumeRun = string(prior.UID)
	return "", nil
}
