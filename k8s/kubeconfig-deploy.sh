#!/bin/sh
# Roda uma vez na vpsarm, como o usuário do deploy (com sudo):
# gera ~/.kube/pad-deploy.yaml com o token da conta pad-deploy (infra-k3s/apps/pad/deploy-rbac.yaml).
set -eu
K="sudo k3s kubectl"
destino=${1:-$HOME/.kube/pad-deploy.yaml}
servidor=$($K config view --raw -o jsonpath='{.clusters[0].cluster.server}')
# o Kubernetes preenche o Secret do token logo depois de criá-lo: espera em vez de gravar vazio
for _ in $(seq 15); do
	ca=$($K -n pad get secret pad-deploy-token -o jsonpath='{.data.ca\.crt}')
	token=$($K -n pad get secret pad-deploy-token -o jsonpath='{.data.token}' | base64 -d)
	[ -n "$ca" ] && [ -n "$token" ] && break
	sleep 2
done
[ -n "$servidor" ] && [ -n "$ca" ] && [ -n "$token" ] || {
	echo "o Secret pad-deploy-token ainda não tem token e CA: confira o infra-k3s/apps/pad/deploy-rbac.yaml no cluster e tente de novo" >&2
	exit 1
}
umask 077
mkdir -p "$(dirname "$destino")"
# arquivo novo com 0600 e troca no fim: um destino antigo com outra permissão não vaza o token
tmp=$(mktemp "$(dirname "$destino")/.pad-deploy.XXXXXX")
trap 'rm -f "$tmp"' EXIT
cat >"$tmp" <<EOF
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
chmod 600 "$tmp"
mv -f "$tmp" "$destino"
trap - EXIT
echo "gravado em $destino"
