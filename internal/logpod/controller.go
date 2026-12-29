package logpod

import (
	"context"
	"fmt"
	"slices"
	"time"

	modal "github.com/modal-labs/modal-client/go"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
)

const (
	containerName = "logs"
	relayAccount  = "gpu-bridge-log-relay"
	protocol      = "bridge.brayanto.dev/log-protocol"
)

// Separate workers keep a slow log stream from delaying admission or cancellation.
type Reconciler struct {
	client.Client
	Config         *rest.Config
	Image          string
	Modal          *modal.Client
	PreviousImages []string
	Targets        map[string][]string
	completed      *cache.LRUExpireCache
}

func (r *Reconciler) allowed(j *api.GPUJob) bool {
	w := j.Status.ResolvedWorkload
	if !j.DeletionTimestamp.IsZero() || j.Status.ProviderCallID == "" || w == nil ||
		w.DisableLogRelay || w.Provider != j.Status.Provider {
		return false
	}
	switch w.Provider {
	case "fake":
		return w.Modal == nil
	case "modal":
		return r.Modal != nil && w.Modal != nil && slices.Contains(r.Targets[w.Modal.App], w.Modal.Function)
	default:
		return false
	}
}

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.completed = cache.NewLRUExpireCache(1024)
	return ctrl.NewControllerManagedBy(mgr).Named("gpujob-logs").For(&api.GPUJob{}).
		WithOptions(controller.Options{MaxConcurrentReconciles: 8}).Complete(r)
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var j api.GPUJob
	if err := r.Get(ctx, req.NamespacedName, &j); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !r.allowed(&j) {
		return ctrl.Result{}, nil
	}
	// Leave a window for short jobs that finish before the relay pod starts.
	if end := j.Status.FinishedAt; end != nil && time.Since(end.Time) > 2*time.Minute &&
		j.Annotations["bridge.brayanto.dev/replay-logs"] != "true" {
		return ctrl.Result{}, nil
	}
	want := pod(&j, r.Image)
	var current core.Pod
	err := r.Get(ctx, client.ObjectKeyFromObject(want), &current)
	// A sleeping host can outlive the relay deadline. Keep its partial logs
	// and replay the terminal result into one deterministic replacement.
	if err == nil && current.Status.Reason == "DeadlineExceeded" && j.Status.FinishedAt != nil &&
		metav1.IsControlledBy(&current, &j) {
		want.Name = "gpujob-replay-" + string(j.UID)
		current = core.Pod{}
		err = r.Get(ctx, client.ObjectKeyFromObject(want), &current)
	}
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
	if !current.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	switch current.Status.Phase {
	case core.PodSucceeded, core.PodFailed:
		return ctrl.Result{}, nil
	case core.PodRunning:
		// A queued status event can arrive before kubelet reports pod exit.
		if r.completed != nil {
			if _, done := r.completed.Get(current.UID); done {
				return ctrl.Result{}, nil
			}
		}
		if !r.trustedPod(&current, &j) {
			return ctrl.Result{}, fmt.Errorf("unexpected log container in %s", current.Name)
		}
		for _, status := range current.Status.ContainerStatuses {
			if status.Name == containerName && status.State.Terminated != nil {
				return ctrl.Result{}, nil
			}
		}
		if err := r.attach(ctx, &j, &current); err != nil {
			return ctrl.Result{}, err
		}
		if r.completed != nil {
			r.completed.Add(current.UID, true, 2*time.Minute)
		}
		return ctrl.Result{RequeueAfter: 3 * time.Second}, nil
	default:
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
}

func (r *Reconciler) trustedPod(p *core.Pod, j *api.GPUJob) bool {
	s := &p.Spec
	if !metav1.IsControlledBy(p, j) || p.Labels["bridge.brayanto.dev/job-uid"] != string(j.UID) ||
		p.Labels["app.kubernetes.io/name"] != "gpu-bridge-logs" ||
		len(s.Containers) != 1 || len(s.InitContainers)+len(s.EphemeralContainers)+len(s.Volumes) != 0 ||
		s.AutomountServiceAccountToken == nil || *s.AutomountServiceAccountToken || s.RestartPolicy != core.RestartPolicyNever {
		return false
	}
	// Pre-split pods have the same wire format but used the default account.
	v := p.Annotations[protocol]
	if (v != "v1" || s.ServiceAccountName != relayAccount) && (v != "" || s.ServiceAccountName != "default") {
		return false
	}
	c := &s.Containers[0]
	return c.Name == containerName && c.Image != "" && (c.Image == r.Image || slices.Contains(r.PreviousImages, c.Image)) &&
		slices.Equal(c.Command, []string{"/manager", "log-pod"}) && c.Stdin && !c.TTY &&
		len(c.Args)+len(c.Env)+len(c.EnvFrom)+len(c.VolumeMounts) == 0 && c.Lifecycle == nil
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
			Annotations: map[string]string{protocol: "v1"},
			Labels:      map[string]string{"app.kubernetes.io/name": "gpu-bridge-logs", "bridge.brayanto.dev/job-uid": string(j.UID)}},
		Spec: core.PodSpec{
			ServiceAccountName:           relayAccount,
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
