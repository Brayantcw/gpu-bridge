package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	core "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "brayanto.dev/gpu-bridge/api/v1alpha1"
)

const trialCents int64 = 5

func trialAllowance(maxSeconds int32) int64 {
	if maxSeconds > 120 {
		return 2 * trialCents
	}
	return trialCents
}

func sameBudget(a, b *api.GPUQuota) bool {
	return a.Status.BudgetMonth == b.Status.BudgetMonth &&
		maps.Equal(a.Status.DebitsUSDCents, b.Status.DebitsUSDCents) &&
		maps.Equal(a.Status.ConfirmedUSDCents, b.Status.ConfirmedUSDCents)
}

func reserveTrial(q *api.GPUQuota, uid string, now time.Time, cents int64) bool {
	month := now.UTC().Format("2006-01")
	if q.Status.BudgetMonth != month {
		q.Status.BudgetMonth = month
		q.Status.DebitsUSDCents = nil
		q.Status.ConfirmedUSDCents = nil
	}
	if q.Status.DebitsUSDCents == nil {
		q.Status.DebitsUSDCents = make(map[string]int64)
	}
	if debit, ok := q.Status.DebitsUSDCents[uid]; ok {
		return debit == cents
	}
	remaining := q.Spec.MonthlyBudgetUSDCents
	for id, debit := range q.Status.DebitsUSDCents {
		if charge, ok := q.Status.ConfirmedUSDCents[id]; ok {
			debit = charge
		}
		if debit < 0 || debit > remaining {
			return false
		}
		remaining -= debit
	}
	if remaining < cents {
		return false
	}
	q.Status.DebitsUSDCents[uid] = cents
	return true
}

func ledgerName(namespace, month string) string { return "gpu-usage-" + namespace + "-" + month }

func (r *GPUJobReconciler) recordOutcome(ctx context.Context, j *api.GPUJob) error {
	return r.ledger(ctx, j, func(data map[string]string) error {
		uid := string(j.UID)
		data["outcome."+uid] = j.Status.Phase + ":" + j.Status.Reason
		if j.Status.Recovery != nil {
			raw, err := json.Marshal(j.Status.Recovery)
			if err != nil {
				return err
			}
			data["recovery."+uid] = string(raw)
		}
		// Only pre-invocation failures have authoritative zero usage.
		switch j.Status.Reason {
		case "FunctionLookupFailed", "InvalidTrainingSpec", "BudgetCommitFailed":
			delete(data, "estimate."+uid)
		}
		return nil
	})
}

// The platform ledger survives quota and job deletion. Import pre-upgrade
// estimates once; confirmed amounts are written only by the billing operator.
func (r *GPUJobReconciler) syncLedger(ctx context.Context, q *api.GPUQuota) error {
	if r.LedgerNamespace == "" || !r.paidNamespace(q.Namespace) {
		return nil
	}
	month := r.Now().UTC().Format("2006-01")
	key := client.ObjectKey{Namespace: r.LedgerNamespace, Name: ledgerName(q.Namespace, month)}
	var cm core.ConfigMap
	if err := r.Get(ctx, key, &cm); err != nil {
		if !kerrors.IsNotFound(err) {
			return err
		}
		cm.ObjectMeta = metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}
		cm.Data = map[string]string{"pricing": "trial-v1"}
		if q.Status.BudgetMonth == month {
			for id, n := range q.Status.DebitsUSDCents {
				cm.Data["estimate."+id] = strconv.FormatInt(n, 10)
			}
		}
		if err := r.Create(ctx, &cm); err != nil {
			return err
		}
	}
	q.Status.BudgetMonth = month
	q.Status.DebitsUSDCents = map[string]int64{}
	q.Status.ConfirmedUSDCents = map[string]int64{}
	for k, v := range cm.Data {
		field, id, _ := strings.Cut(k, ".")
		if field != "estimate" && field != "confirmed" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid ledger entry %s", k)
		}
		if field == "estimate" {
			q.Status.DebitsUSDCents[id] = n
		} else {
			q.Status.ConfirmedUSDCents[id] = n
		}
	}
	return nil
}

func (r *GPUJobReconciler) ledger(ctx context.Context, j *api.GPUJob, edit func(map[string]string) error) error {
	if r.LedgerNamespace == "" || j.Status.Provider != modalName || j.Status.SubmittedAt == nil {
		return nil
	}
	key := client.ObjectKey{Namespace: r.LedgerNamespace, Name: ledgerName(j.Namespace, j.Status.SubmittedAt.UTC().Format("2006-01"))}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cm core.ConfigMap
		if err := r.Get(ctx, key, &cm); err != nil {
			return err
		}
		before := maps.Clone(cm.Data)
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		if err := edit(cm.Data); err != nil {
			return err
		}
		if maps.Equal(before, cm.Data) {
			return nil
		}
		return r.Update(ctx, &cm)
	})
}

// Charge only after the intent is durable, and before contacting Modal.
func (r *GPUJobReconciler) charge(ctx context.Context, j *api.GPUJob) error {
	uid := string(j.UID)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var q api.GPUQuota
		if err := r.Get(ctx, client.ObjectKey{Namespace: j.Namespace, Name: "default"}, &q); err != nil {
			return err
		}
		if err := r.syncLedger(ctx, &q); err != nil {
			return err
		}
		if q.Status.Reservations[uid] != j.Name || !reserveTrial(&q, uid, j.Status.SubmittedAt.Time, j.Status.ReservedUSDCents) {
			return fmt.Errorf("reservation no longer available for %s", j.Name)
		}
		if err := r.ledger(ctx, j, func(data map[string]string) error {
			data["estimate."+uid] = strconv.FormatInt(j.Status.ReservedUSDCents, 10)
			data["job."+uid] = j.Name
			return nil
		}); err != nil {
			return err
		}
		return r.Status().Update(ctx, &q)
	})
}
