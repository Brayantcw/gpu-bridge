package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/pflag"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
)

const jobUsage = `kubectl gpu status JOB [-n NAMESPACE]
kubectl gpu wait JOB [--timeout 8m] [-n NAMESPACE]
kubectl gpu recover JOB --uid UID --reason TEXT (--call-id fc-... | --confirmed-stopped)
kubectl gpu reconcile-cost UID --month YYYY-MM --cents N --reason REFERENCE [-n NAMESPACE]`

type jobOptions struct {
	uid, reason, id, month, platform string
	stopped                          bool
	cents                            int64
}

func jobCommand(ctx context.Context, args []string) error {
	flags := pflag.NewFlagSet("kubectl gpu "+args[0], pflag.ContinueOnError)
	ns := flags.StringP("namespace", "n", "", "Kubernetes namespace")
	kctx := flags.String("context", "", "kubeconfig context")
	timeout := flags.Duration("timeout", 8*time.Minute, "maximum wait")
	var o jobOptions
	flags.StringVar(&o.uid, "uid", "", "expected immutable job UID")
	flags.StringVar(&o.reason, "reason", "", "audit note or billing reference")
	flags.StringVar(&o.id, "call-id", "", "independently verified Modal execution ID")
	flags.BoolVar(&o.stopped, "confirmed-stopped", false, "attest that no execution is active")
	flags.StringVar(&o.month, "month", "", "UTC ledger month YYYY-MM")
	flags.StringVar(&o.platform, "operator-namespace", "gpu-bridge-system", "ledger namespace")
	flags.Int64Var(&o.cents, "cents", -1, "confirmed total USD cents")
	flags.Usage = func() { fmt.Fprintln(os.Stderr, jobUsage); flags.PrintDefaults() }
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return nil
		}
		return err
	}
	name := flags.Arg(0)
	if flags.NArg() != 1 || len(validation.IsDNS1123Subdomain(name)) != 0 {
		return errors.New(jobUsage)
	}
	c, namespace, err := kubeClient(*kctx, *ns)
	if err != nil {
		return err
	}
	if args[0] == "reconcile-cost" {
		return o.bill(ctx, c, namespace, name)
	}
	key := client.ObjectKey{Namespace: namespace, Name: name}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	var uid string
	for {
		var j api.GPUJob
		if err := c.Get(ctx, key, &j); err != nil {
			return err
		}
		if uid != "" && uid != string(j.UID) {
			return errors.New("job was replaced while waiting")
		}
		uid = string(j.UID)
		switch args[0] {
		case "status":
			return json.NewEncoder(os.Stdout).Encode(j.Status)
		case "recover":
			return o.recover(ctx, c, &j)
		}
		if j.Status.FinishedAt != nil {
			if j.Status.Phase != "Succeeded" {
				return fmt.Errorf("%s: %s (%s)", key, j.Status.Phase, j.Status.Reason)
			}
			fmt.Println(key, "Succeeded")
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %s (%s): %w", key, j.Status.Phase, j.Status.Reason, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

func (o jobOptions) recover(ctx context.Context, c client.Client, j *api.GPUJob) error {
	if o.uid == "" || o.uid != string(j.UID) || j.Status.Phase != "Unknown" || j.Status.Provider != "modal" {
		return errors.New("recovery requires an Unknown Modal job and its current --uid")
	}
	if strings.TrimSpace(o.reason) == "" || o.stopped == (o.id != "") ||
		(o.id != "" && (!regexp.MustCompile(`^fc-[A-Za-z0-9_-]+$`).MatchString(o.id) || j.Status.ProviderCallID != "")) {
		return errors.New(jobUsage)
	}
	j.Status.Recovery = &api.JobRecovery{
		CallID: o.id, ConfirmedStopped: o.stopped, Reason: o.reason, RecordedAt: metav1.Now(),
	}
	return c.Status().Update(ctx, j)
}

func (o jobOptions) bill(ctx context.Context, c client.Client, ns, uid string) error {
	if _, err := time.Parse("2006-01", o.month); err != nil || o.cents < 0 ||
		strings.TrimSpace(o.reason) == "" || len(o.reason) > 256 {
		return errors.New(jobUsage)
	}
	key := client.ObjectKey{Namespace: o.platform, Name: "gpu-usage-" + ns + "-" + o.month}
	var cm core.ConfigMap
	if err := c.Get(ctx, key, &cm); err != nil {
		return err
	}
	if cm.Data["estimate."+uid] == "" {
		return errors.New("no estimate for this namespace, UID and month")
	}
	amount := strconv.FormatInt(o.cents, 10)
	if prior := cm.Data["confirmed."+uid]; prior != "" && prior != amount {
		return errors.New("conflicting charge already recorded")
	}
	cm.Data["confirmed."+uid] = amount
	cm.Data["reference."+uid] = o.reason
	if err := c.Update(ctx, &cm); err != nil {
		return err
	}
	var q api.GPUQuota
	if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "default"}, &q); err != nil {
		return client.IgnoreNotFound(err)
	}
	if q.Status.BudgetMonth != o.month {
		return nil
	}
	if q.Status.ConfirmedUSDCents == nil {
		q.Status.ConfirmedUSDCents = map[string]int64{}
	}
	q.Status.ConfirmedUSDCents[uid] = o.cents
	return c.Status().Update(ctx, &q)
}
