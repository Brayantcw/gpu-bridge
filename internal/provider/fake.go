package provider

import (
	"context"
	"time"

	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
)

type Execution struct {
	ID       string
	Started  time.Time
	Phase    string
	Reason   string
	Result   *api.BenchmarkResult
	Training *api.TrainingResult
}

// Fake stores one execution per UID independently of the controller's status writes.
type Fake struct {
	Client    client.Client
	Namespace string
	Now       func() time.Time
}

func (f Fake) Submit(ctx context.Context, uid string) (Execution, error) {
	id := "fake-" + uid
	record := &core.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: f.Namespace},
		Data:       map[string]string{"started": f.Now().UTC().Format(time.RFC3339Nano)},
	}
	if err := f.Client.Create(ctx, record); err != nil && !errors.IsAlreadyExists(err) {
		return Execution{}, err
	}
	return f.Inspect(ctx, id)
}

func (f Fake) Lookup(ctx context.Context, uid string) (Execution, error) {
	return f.Inspect(ctx, "fake-"+uid)
}

func (f Fake) Inspect(ctx context.Context, id string) (Execution, error) {
	var record core.ConfigMap
	if err := f.Client.Get(ctx, client.ObjectKey{Namespace: f.Namespace, Name: id}, &record); err != nil {
		return Execution{}, err
	}
	start, err := time.Parse(time.RFC3339Nano, record.Data["started"])
	if err != nil {
		return Execution{}, err
	}
	ex := Execution{ID: id, Started: start, Phase: "Running"}
	end := start.Add(time.Minute)
	if value := record.Data["stop"]; value != "" {
		stop, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return Execution{}, err
		}
		if stop.Before(end) && !f.Now().Before(stop) {
			ex.Phase = "Cancelled"
			return ex, nil
		}
	}
	if !f.Now().Before(end) {
		ex.Phase = "Succeeded"
	}
	return ex, nil
}

func (f Fake) Cancel(ctx context.Context, id string) error {
	var record core.ConfigMap
	if err := f.Client.Get(ctx, client.ObjectKey{Namespace: f.Namespace, Name: id}, &record); err != nil {
		return err
	}
	if record.Data["stop"] != "" {
		return nil
	}
	record.Data["stop"] = f.Now().Add(5 * time.Second).UTC().Format(time.RFC3339Nano)
	return f.Client.Update(ctx, &record)
}

func (f Fake) Forget(ctx context.Context, id string) error {
	return client.IgnoreNotFound(f.Client.Delete(ctx, &core.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: f.Namespace, Name: id},
	}))
}
