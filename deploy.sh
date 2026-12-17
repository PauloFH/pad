#!/bin/sh
# Roda na VPS, em ~/pad, chamado pelo CI: confere a imagem e troca a do pad no k3s.
# Os dados ficam no banco/pg, que tem backup contínuo e diário no Garage (infra-k3s): o deploy não copia nada.
set -eu

# conta pad-deploy (k8s/deploy-rbac.yaml): só troca a imagem do Deployment do pad
export KUBECONFIG=${PAD_KUBECONFIG:-$HOME/.kube/pad-deploy.yaml}
# o deploy-ssh.sh acabou de buscar a main e conferir que o commit aprovado é a ponta dela
SHA=${PAD_SHA:-$(git -C "$HOME/pad-repo" rev-parse refs/heads/main)}
IMAGEM=ghcr.io/paulofh/pad:$SHA

k() { kubectl -n pad "$@"; }

# um deploy que perdeu o ssh segue rodando aqui: outro junto trocaria a imagem no meio deste
exec 9>"${PAD_TRAVA:-$HOME/.pad-deploy.lock}"
flock -n 9 || {
	echo "outro deploy em curso" >&2
	exit 1
}

# Antes de mexer no serviço: se algo aqui falhar, a versão atual segue no ar.
# O job "imagem" do CI publica o commit para amd64 e arm64: o pod sobe em qualquer nó.
manifesto=$(docker manifest inspect "$IMAGEM") || {
	echo "imagem $IMAGEM não encontrada: o job imagem do CI terminou?" >&2
	exit 1
}
for arq in amd64 arm64; do
	printf '%s\n' "$manifesto" | grep -q "\"architecture\": \"$arq\"" || {
		echo "a imagem $IMAGEM não tem $arq" >&2
		exit 1
	}
done
atual=$(k get deploy pad -o jsonpath='{.spec.template.spec.containers[0].image}')

subir() {
	k set image deploy/pad "pad=$1" && k rollout status deploy/pad --timeout=180s
}

# O Deployment é Recreate (uma réplica, com a edição ao vivo na memória): o pod atual sai antes de o novo
# entrar. Da troca até o fim, qualquer saída devolve a versão atual se a nova não ficou pronta.
devolver() {
	status=$?
	set +e
	trap '' HUP INT TERM # um segundo sinal não pode interromper a recuperação
	subir "$atual" || echo "SERVIÇO FORA DO AR: a versão atual não voltou" >&2
	exit "$status"
}
trap 'exit 1' HUP INT TERM
trap devolver EXIT

subir "$IMAGEM"
trap - EXIT HUP INT TERM
