#!/bin/sh
# Comando forçado da chave de deploy na VPS (restrict,command="..." no authorized_keys).
# Instalado em ~/pad-deploy-ssh.sh, fora de ~/pad: um push não troca este arquivo.
# A chave só escolhe entre as ações abaixo e não manda código nem manifest para a VPS: quem a
# roubar só consegue esperar uma versão e conferir se o pad responde (e repetir o deploy antigo).
#
#   esperar <digest>  o deploy pelo Flux: espera o pod do pad rodar essa imagem, o rollout terminar
#                     e o endereço público responder. Só lê (get/list/watch da conta pad-deploy).
#   conferir          o endereço público responde 200.
#   deploy <commit>   o deploy antigo (deploy.sh da main e kubectl set image). Fica só para a
#                     transição: a main sem deploy.sh (depois do merge do GitOps) é recusada antes de
#                     extrair qualquer arquivo, e um deploy.sh velho em ~/pad nunca roda.
set -eu

REPO=$HOME/pad-repo
ORIGEM=https://github.com/PauloFH/pad.git
ESPERA=${PAD_ESPERA:-300} # segundos que o esperar aguarda a versão entrar

k() { kubectl --kubeconfig "$HOME/.kube/pad-deploy.yaml" -n pad "$@"; }

# pelo caminho de quem usa: o DNS público e a entrada única do cluster, com o certificado conferido
responde() {
	for _ in 1 2 3 4 5 6 7 8 9 10; do
		code=$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' https://pad.pauloholanda.com.br/_login) || code=000
		[ "$code" = 200 ] && return 0
		sleep 3
	done
	echo "status $code"
	# a conta do deploy não lê logs (podem ter dados dos usuários): o estado dos pods basta para o diagnóstico
	k get pods -l app=pad -o wide
	return 1
}

# A versão entrou quando: o Deployment, se fixa um digest, fixa este; o rollout dele terminou; e todo
# pod do pad roda este digest (o imageID do pod é o digest do índice multi-arquitetura que o nó baixou).
entrou() {
	imagem=$(k get deploy pad -o jsonpath='{.spec.template.spec.containers[0].image}') || return 1
	case "$imagem" in
	*@*) [ "${imagem##*@}" = "$1" ] || return 1 ;;
	esac
	k rollout status deploy/pad --timeout=5s >/dev/null 2>&1 || return 1
	# nome=imageID por pod: um pod que ainda não baixou a imagem fica "nome=" e não passa
	pods=$(k get pods -l app=pad -o jsonpath='{range .items[*]}{.metadata.name}={.status.containerStatuses[0].imageID}{"\n"}{end}') || return 1
	[ -n "$pods" ] || return 1
	for p in $pods; do
		case "$p" in
		*"@$1") ;;
		*) return 1 ;;
		esac
	done
}

case "${SSH_ORIGINAL_COMMAND:-}" in
"esperar "*)
	digest=${SSH_ORIGINAL_COMMAND#esperar }
	# só um digest sha256: o argumento é comparado com o cluster, nunca executado
	hex=${digest#sha256:}
	case "$digest" in sha256:*) ;; *) hex=x ;; esac
	case "$hex" in *[!0-9a-f]*) hex=x ;; esac
	if [ "${#hex}" -ne 64 ]; then
		echo "comando não permitido" >&2
		exit 2
	fi
	fim=$(($(date +%s) + ESPERA))
	until entrou "$digest"; do
		if [ "$(date +%s)" -ge "$fim" ]; then
			echo "a versão $digest não entrou em ${ESPERA}s: veja a Kustomization pad/pad no cluster" >&2
			k get deploy pad -o jsonpath='{.spec.template.spec.containers[0].image}{"\n"}' || true
			k get pods -l app=pad -o wide || true
			exit 1
		fi
		sleep 5
	done
	echo "no ar: $digest"
	responde
	;;
conferir)
	responde
	;;
"deploy "*)
	sha=${SSH_ORIGINAL_COMMAND#deploy }
	# antes de mexer em ~/pad; arquivo próprio, porque o deploy.sh tem a trava dele
	exec 8>"$HOME/.pad-deploy-ssh.lock"
	flock -n 8 || {
		echo "outro deploy em curso" >&2
		exit 1
	}
	# init repetido é inofensivo e recupera um repositório interrompido no meio
	git init -q --bare "$REPO"
	git -C "$REPO" fetch -q "$ORIGEM" +refs/heads/main:refs/heads/main
	# só a ponta da main: o commit aprovado é o que sobe, e o argumento nunca escolhe outro código
	if [ "$sha" != "$(git -C "$REPO" rev-parse refs/heads/main)" ]; then
		echo "a main andou: aprove o deploy mais novo" >&2
		exit 3
	fi
	# o tar não apaga o que já está em ~/pad: sem esta conferência, o deploy.sh antigo rodaria
	git -C "$REPO" cat-file -e "$sha:deploy.sh" 2>/dev/null || {
		echo "a main não tem mais o deploy.sh: o deploy é pelo Flux (README, Deploy)" >&2
		exit 4
	}
	mkdir -p "$HOME/pad"
	git -C "$REPO" archive "$sha" | tar x -C "$HOME/pad"
	cd "$HOME/pad"
	# em arquivo: o deploy continua mesmo se o ssh cair
	rc=0
	sh deploy.sh >"$HOME/pad-deploy.log" 2>&1 || rc=$?
	tail -n 40 "$HOME/pad-deploy.log"
	exit "$rc"
	;;
*)
	echo "comando não permitido" >&2
	exit 2
	;;
esac
