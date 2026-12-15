#!/bin/sh
set -eu
umask 077

# The K3s server writes a localhost kubeconfig. Only this one-shot container
# can read it. Both clients get separate service accounts and read-only mounts.
sed 's|https://127.0.0.1:6443|https://k3s:6443|' /admin/k3s.yaml > /tmp/admin.yaml
export KUBECONFIG=/tmp/admin.yaml
kubectl wait --for=create node/openpage-local --timeout=120s
kubectl wait --for=condition=Ready node/openpage-local --timeout=180s
kubectl apply -f /init/rbac.yaml
kubectl apply -f /init/controller.yaml

write_client_config() {
    namespace=$1
    name=$2
    directory=$3
    kubectl -n "$namespace" wait --for=jsonpath='{.data.token}' "secret/$name" --timeout=60s
    token=$(kubectl -n "$namespace" get secret "$name" -o jsonpath='{.data.token}' | base64 -d)
    ca=$(kubectl -n "$namespace" get secret "$name" -o jsonpath='{.data.ca\.crt}')
    test -n "$ca" && test -n "$token" || exit 1
    cat > "$directory/kubeconfig.tmp" <<CONFIG
apiVersion: v1
kind: Config
clusters:
- name: local
  cluster:
    server: https://k3s:6443
    certificate-authority-data: $ca
users:
- name: $name
  user:
    token: $token
contexts:
- name: local
  context:
    cluster: local
    user: $name
    namespace: $namespace
current-context: local
CONFIG
    chown 65532:65532 "$directory/kubeconfig.tmp"
    mv "$directory/kubeconfig.tmp" "$directory/kubeconfig"
}

write_client_config openpage-ci ci-adapter /ci
write_client_config kube-system openpage-scheduler /scheduler
kubectl -n kube-system rollout status deployment/sealed-secrets-controller --timeout=300s
# After a restart a persisted Deployment may still look ready until the node
# reconciles the Pods. Wait for the actual certificate endpoint too.
attempt=0
until kubectl get --request-timeout=8s --raw /api/v1/namespaces/kube-system/services/http:sealed-secrets-controller:/proxy/v1/cert.pem > /public/cert.pem.tmp; do
    attempt=$((attempt + 1))
    if [ "$attempt" -ge 60 ]; then
        echo "Sealed Secrets certificate unavailable" >&2
        exit 1
    fi
    sleep 2
done
grep -q 'BEGIN CERTIFICATE' /public/cert.pem.tmp
chmod 644 /public/cert.pem.tmp
mv /public/cert.pem.tmp /public/cert.pem
kubectl -n kube-system wait --for=create deployment/traefik --timeout=300s
for deployment in traefik coredns local-path-provisioner; do
    kubectl -n kube-system rollout status "deployment/$deployment" --timeout=300s
done
echo 'OpenPage local cluster ready'
