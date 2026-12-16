#!/bin/sh
# Roda na VPS, em ~/pad, chamado pelo CI: confere a imagem, faz backup com o pad parado e sobe a versão nova no k3s.
set -eu

DADOS=${PAD_DADOS:-/srv/pad}
BACKUPS=${PAD_BACKUPS:-$HOME/pad-backups}
MANTER=7 # igual a backupsGuardados em conta.go: a política de privacidade promete esse número
# conta pad-deploy (k8s/deploy-rbac.yaml): só mexe no Deployment do pad
export KUBECONFIG=${PAD_KUBECONFIG:-$HOME/.kube/pad-deploy.yaml}
# o deploy-ssh.sh acabou de buscar a main e conferir que o commit aprovado é a ponta dela
SHA=${PAD_SHA:-$(git -C "$HOME/pad-repo" rev-parse refs/heads/main)}
IMAGEM=ghcr.io/paulofh/pad:$SHA

k() { kubectl -n pad "$@"; }

umask 077 # o backup tem os documentos privados e os hashes de senha
mkdir -p "$BACKUPS"

# um deploy que perdeu o ssh segue rodando aqui: outro junto copiaria o banco em uso
exec 9>"$BACKUPS/.deploy.lock"
flock -n 9 || {
	echo "outro deploy em curso" >&2
	exit 1
}
rm -f "$BACKUPS"/pad-*.parcial # sobra de um deploy morto à força, com dados privados

# Antes de parar o serviço: se algo aqui falhar, a versão atual segue no ar.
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
docker pull alpine:3
# a ponte do Traefik até o Service do pad; sem mudança, não reinicia nada
docker compose -p pad-ponte -f compose.ponte.yaml up -d
atual=$(k get deploy pad -o jsonpath='{.spec.template.spec.containers[0].image}')

arquivo="$BACKUPS/pad-$(date +%Y%m%d-%H%M%S).tgz"
parcial="$arquivo.parcial" # fora do padrão da retenção: um arquivo pela metade nunca conta como backup

subir() {
	k set image deploy/pad "pad=$1" && k scale deploy/pad --replicas=1 && k rollout status deploy/pad --timeout=180s
}

# Da parada até o fim, qualquer saída tenta devolver o serviço. Sem backup pronto, só a versão
# atual pode voltar; com ele, tenta a nova mais uma vez e, se não subir, volta a atual.
volta=atual
devolver() {
	status=$?
	set +e
	trap '' HUP INT TERM # um segundo sinal não pode interromper a recuperação
	rm -f "$parcial"
	if [ "$volta" = nova ]; then
		subir "$IMAGEM" || subir "$atual" || echo "SERVIÇO FORA DO AR: nem a versão nova nem a atual subiram" >&2
	else
		subir "$atual" || echo "SERVIÇO FORA DO AR: a versão atual não voltou" >&2
	fi
	exit "$status"
}
trap 'exit 1' HUP INT TERM
trap devolver EXIT

# parado (e com o pod já fora) para o SQLite não ser copiado no meio de uma escrita;
# fora o /publico, que é descartável e chega a 1 GB
k scale deploy/pad --replicas=0
# só segue com uma consulta que deu certo e não achou pod: uma falha do kubectl não conta como "parado"
parado=
for _ in $(seq 60); do
	if pods=$(k get pods -l app=pad -o name) && [ -z "$pods" ]; then
		parado=1
		break
	fi
	sleep 2
done
[ -n "$parado" ] || {
	echo "o pad não parou (ou o cluster não respondeu)" >&2
	exit 1
}
docker run --rm --network none -v "$DADOS:/data:ro" alpine:3 tar czf - -C /data --exclude=./docs/publico --exclude=./docs/publico.txt . >"$parcial"
# um caminho errado monta uma pasta vazia e o tar sai com 0: sem o banco no arquivo, não é backup
gzip -t "$parcial"
tar tzf "$parcial" | grep -q '^\./pad\.db$' || {
	echo "backup sem o banco de dados: confira $DADOS" >&2
	exit 1
}
mv "$parcial" "$arquivo"

volta=nova
subir "$IMAGEM"
trap - EXIT HUP INT TERM

# o serviço novo já está no ar: falhar aqui não pode marcar o deploy como falho
ls -1t "$BACKUPS"/pad-*.tgz | tail -n +$((MANTER + 1)) | xargs -r rm -f || echo "aviso: a limpeza dos backups antigos falhou" >&2
