#!/usr/bin/env bash
# Run against a fresh, already deployed kind cluster, never the interactive demo.
set -euo pipefail
case "$(kubectl config current-context)" in
  kind-gpu-bridge-check|kind-gpu-bridge-test-e2e) ;;
  *) echo "Expected an isolated GPUBridge test cluster" >&2; exit 1 ;;
esac
ns=team-research
k() { kubectl -n "$ns" "$@"; }
kubectl create namespace "$ns"
k apply -k config/tenants
k apply -f config/logs/access.yaml
kubectl apply -f config/samples/bridge_v1alpha1_gpuworkload.yaml
kubectl apply -f examples/quota.yaml
submitter=(--as=scientist --as-group=gpu-bridge:team-research:submitters)
test "$(k auth can-i create gpujobs "${submitter[@]}")" = yes
test "$(k auth can-i patch gpuquotas "${submitter[@]}")" = no
test "$(k auth can-i update gpujobs --subresource=status "${submitter[@]}")" = no
test "$(kubectl -n default auth can-i get gpujobs "${submitter[@]}")" = no
test "$(k auth can-i create pods --as=system:serviceaccount:gpu-bridge-system:gpu-bridge-controller-manager)" = no
test "$(k auth can-i create pods --as=system:serviceaccount:gpu-bridge-system:gpu-bridge-log-controller)" = yes
k create -f examples/job.yaml "${submitter[@]}"
k wait --for=jsonpath='{.status.phase}'=Running gpujob/matmul-smoke --timeout=45s
sed 's/matmul-smoke/matmul-wait/' examples/job.yaml | k create -f -
k wait --for=jsonpath='{.status.phase}'=Pending gpujob/matmul-wait --timeout=15s
k wait --for=create pod/gpujob-matmul-smoke --timeout=25s
k wait --for=condition=Ready pod/gpujob-matmul-smoke --timeout=25s
for _ in {1..15}; do
  if k logs gpujob-matmul-smoke | grep -q 'ExecutionStarted'; then break; fi
  sleep 1
done
k logs gpujob-matmul-smoke | grep 'ExecutionStarted'
k delete gpujob matmul-smoke --wait=false
k wait --for=jsonpath='{.status.phase}'=Cancelling gpujob/matmul-smoke --timeout=10s
test "$(k get gpujob matmul-wait -o jsonpath='{.status.phase}')" = Pending
k wait --for=jsonpath='{.status.phase}'=Running gpujob/matmul-wait --timeout=20s
k delete gpujob matmul-wait --timeout=20s
k wait --for=delete pod/gpujob-matmul-smoke --timeout=30s
