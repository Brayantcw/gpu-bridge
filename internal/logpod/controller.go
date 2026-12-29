package logpod

import (
	"context"
	"fmt"
	"time"

	modal "github.com/modal-labs/modal-client/go"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
)

const containerName = "logs"

// Separate workers keep a slow log stream from delaying admission or cancellation.
type Reconciler struct {
	client.Client
	Config *rest.Config
	Image  string
	Modal  *modal.Client
}

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).Named("gpujob-logs").For(&api.GPUJob{}).
		WithOptions(controller.Options{MaxConcurrentReconciles: 8}).Complete(r)
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var j api.GPUJob
	if err := r.Get(ctx, req.NamespacedName, &j); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !j.DeletionTimestamp.IsZero() || j.Status.ProviderCallID == "" ||
		(j.Status.ResolvedWorkload == nil && j.Annotations["bridge.brayanto.dev/replay-logs"] != "true") {
		return ctrl.Result{}, nil
	}
	if j.Status.Provider == "modal" && r.Modal == nil {
		return ctrl.Result{}, nil
	}
	want := pod(&j, r.Image)
	var current core.Pod
	err := r.Get(ctx, client.ObjectKeyFromObject(want), &current)
	// Only explicitly enrolled namespaces grant access to pods.
	if errors.IsForbidden(err) {
		return ctrl.Result{}, nil
	}
	if errors.IsNotFound(err) {
		if err := r.Create(ctx, want); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	if !metav1.IsControlledBy(&current, &j) {
		return ctrl.Result{}, fmt.Errorf("log pod %s is not owned by job %s", current.Name, j.UID)
	}
	switch current.Status.Phase {
	case core.PodSucceeded, core.PodFailed:
		return ctrl.Result{}, nil
	case core.PodRunning:
		if len(current.Spec.Containers) != 1 || current.Spec.Containers[0].Name != containerName ||
			current.Spec.Containers[0].Image != r.Image {
			return ctrl.Result{}, fmt.Errorf("unexpected log container in %s", current.Name)
		}
		if err := r.attach(ctx, &j, &current); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	default:
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
}

func pod(j *api.GPUJob, image string) *core.Pod {
	name := "gpujob-" + j.Name
	if len(name) > 63 {
		name = "gpujob-" + string(j.UID)
	}
	owner := metav1.NewControllerRef(j, api.GroupVersion.WithKind("GPUJob"))
	owner.BlockOwnerDeletion = new(false)
	return &core.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: j.Namespace, OwnerReferences: []metav1.OwnerReference{*owner},
			Labels: map[string]string{"app.kubernetes.io/name": "gpu-bridge-logs", "bridge.brayanto.dev/job-uid": string(j.UID)}},
		Spec: core.PodSpec{
			AutomountServiceAccountToken: new(false), EnableServiceLinks: new(false),
			RestartPolicy: core.RestartPolicyNever, ActiveDeadlineSeconds: new(int64(j.Spec.TimeoutSeconds) + 120),
			TerminationGracePeriodSeconds: new(int64(1)),
			SecurityContext: &core.PodSecurityContext{RunAsNonRoot: new(true),
				SeccompProfile: &core.SeccompProfile{Type: core.SeccompProfileTypeRuntimeDefault}},
			Containers: []core.Container{{
				Name: containerName, Image: image, Command: []string{"/manager", "log-pod"}, Stdin: true,
				SecurityContext: &core.SecurityContext{ReadOnlyRootFilesystem: new(true), AllowPrivilegeEscalation: new(false),
					Capabilities: &core.Capabilities{Drop: []core.Capability{"ALL"}}},
				Resources: core.ResourceRequirements{
					Requests: core.ResourceList{core.ResourceCPU: resource.MustParse("5m"), core.ResourceMemory: resource.MustParse("16Mi")},
					Limits:   core.ResourceList{core.ResourceCPU: resource.MustParse("100m"), core.ResourceMemory: resource.MustParse("64Mi")},
				},
			}},
		},
	}
}
