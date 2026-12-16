#!/bin/sh
# Roda uma vez na vpsarm, como o usuário do deploy (com sudo):
# gera ~/.kube/pad-deploy.yaml com o token da conta pad-deploy (k8s/deploy-rbac.yaml).
set -eu
K="sudo k3s kubectl"
destino=${1:-$HOME/.kube/pad-deploy.yaml}
servidor=$($K config view --raw -o jsonpath='{.clusters[0].cluster.server}')
ca=$($K -n pad get secret pad-deploy-token -o jsonpath='{.data.ca\.crt}')
token=$($K -n pad get secret pad-deploy-token -o jsonpath='{.data.token}' | base64 -d)
umask 077
mkdir -p "$(dirname "$destino")"
cat >"$destino" <<EOF
apiVersion: v1
kind: Config
clusters:
  - name: k3s
    cluster: {server: "$servidor", certificate-authority-data: "$ca"}
users:
  - name: pad-deploy
    user: {token: "$token"}
contexts:
  - name: pad
    context: {cluster: k3s, user: pad-deploy, namespace: pad}
current-context: pad
EOF
echo "gravado em $destino"
