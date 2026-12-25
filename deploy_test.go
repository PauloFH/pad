package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// o comando forçado da chave de deploy: só as ações conhecidas, com o código vindo do repositório.
func TestDeploySSH(t *testing.T) {
	const ponta = "aaaabbbbccccdddd"
	falsos := map[string]string{
		"git": `#!/bin/sh
echo "git $*" >>"$LOG"
case "$*" in
*fetch*) [ -z "${FALHA_FETCH:-}" ] || exit 1 ;;
*rev-parse*) echo aaaabbbbccccdddd ;;
*cat-file*) [ -z "${SEM_DEPLOY_SH:-}" ] ;;
*archive*) tar cf - -C "$FONTE" . ;;
esac
`,
		"curl": `#!/bin/sh
n=$(cat "$HOME/curl-n" 2>/dev/null || echo 0)
echo $((n + 1)) >"$HOME/curl-n"
[ "$n" -gt 0 ] || [ -z "${CURL_ERRO_1:-}" ] || exit 7
[ -z "${CURL_FORA:-}" ] || { echo 503; exit 0; }
echo 200
`,
		// o cluster visto pela conta pad-deploy: imagem do Deployment, rollout e os pods (nome=imageID).
		// PODS_ANTES é o que os pods mostram nas primeiras TROCA_EM leituras (o Flux ainda não aplicou).
		"kubectl": `#!/bin/sh
echo "kubectl $*" >>"$LOG"
case "$*" in
*"get deploy pad"*) echo "${IMAGEM_DEPLOY:-ghcr.io/paulofh/pad:abc}" ;;
*"rollout status"*) [ -z "${ROLLOUT_PENDENTE:-}" ] ;;
*"get pods"*"jsonpath"*)
	n=$(cat "$HOME/pods-n" 2>/dev/null || echo 0)
	echo $((n + 1)) >"$HOME/pods-n"
	if [ "$n" -lt "${TROCA_EM:-0}" ]; then printf '%s\n' $PODS_ANTES; else printf '%s\n' $PODS; fi
	;;
*"get pods"*) echo "pad-1 Running" ;;
*) exit 1 ;; # trocar imagem, aplicar, escalar ou apagar não são do deploy-ssh.sh
esac
`,
		// o laço do esperar não precisa esperar de verdade no teste
		"sleep": "#!/bin/sh\nexit 0\n",
	}
	rodar := func(t *testing.T, comando string, env ...string) (saida, log string, err error) {
		t.Helper()
		dir := t.TempDir()
		fonte := filepath.Join(dir, "fonte")
		if err := os.Mkdir(fonte, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fonte, "deploy.sh"), []byte("echo rodou-deploy; echo \"$PWD\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for nome, corpo := range falsos {
			if err := os.WriteFile(filepath.Join(dir, nome), []byte(corpo), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		logPath := filepath.Join(dir, "log")
		cmd := exec.Command("sh", "deploy-ssh.sh")
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "HOME="+dir, "LOG="+logPath, "FONTE="+fonte, "SSH_ORIGINAL_COMMAND="+comando)
		cmd.Env = append(cmd.Env, env...)
		b, err := cmd.CombinedOutput()
		l, _ := os.ReadFile(logPath)
		return string(b), string(l), err
	}
	digest := "sha256:" + strings.Repeat("ab", 32)
	velho := "sha256:" + strings.Repeat("cd", 32)
	for _, c := range []string{"", "id", "deploy", "deploy; id", "conferir && id", "conferir x", "sh -c deploy",
		"esperar", "esperar ", "esperar sha256:", "esperar " + digest[:70], "esperar " + digest + "0",
		"esperar " + digest + "; id", "esperar " + digest + "\nid", "esperar $(id)", "esperar " + strings.ToUpper(digest),
		"esperar sha512:" + strings.Repeat("ab", 32), "esperar  " + digest} {
		saida, log, err := rodar(t, c)
		if err == nil || log != "" || !strings.Contains(saida, "não permitido") {
			t.Errorf("comando %q: err %v, saída %q, log %q", c, err, saida, log)
		}
	}
	// o argumento só é comparado com a ponta da main: nada diferente sobe, nem como injeção
	for _, c := range []string{"deploy outro", "deploy " + ponta + "; id", "deploy $(id)"} {
		saida, log, err := rodar(t, c)
		if err == nil || strings.Contains(saida, "rodou-deploy") || strings.Contains(log, "archive") {
			t.Errorf("comando %q: err %v, saída %q, log %q", c, err, saida, log)
		}
	}
	saida, log, err := rodar(t, "deploy "+ponta)
	if err != nil || !strings.Contains(saida, "rodou-deploy") || !strings.Contains(saida, "/pad") {
		t.Fatalf("deploy: %v, %q", err, saida)
	}
	for _, p := range []string{"init", "fetch", "archive " + ponta} {
		if !strings.Contains(log, p) {
			t.Errorf("faltou git %s em:\n%s", p, log)
		}
	}
	if saida, _, err := rodar(t, "deploy "+ponta, "FALHA_FETCH=1"); err == nil || strings.Contains(saida, "rodou-deploy") {
		t.Errorf("deploy rodou com o fetch falhando: %v, %q", err, saida)
	}
	// depois do merge do GitOps a main não tem deploy.sh: o deploy antigo para antes de extrair
	// (o tar não apagaria um deploy.sh velho em ~/pad)
	if saida, log, err := rodar(t, "deploy "+ponta, "SEM_DEPLOY_SH=1"); err == nil || strings.Contains(saida, "rodou-deploy") || strings.Contains(log, "archive") || !strings.Contains(saida, "Flux") {
		t.Errorf("deploy antigo rodou com a main sem deploy.sh: %v, %q, %q", err, saida, log)
	}
	if saida, _, err := rodar(t, "conferir"); err != nil {
		t.Fatalf("conferir: %v, %q", err, saida)
	}
	if saida, _, err := rodar(t, "conferir", "CURL_ERRO_1=1"); err != nil {
		t.Fatalf("conferir desistiu no primeiro erro do curl: %v, %q", err, saida)
	}

	// esperar: o deploy pelo Flux. O CI só sabe que a versão entrou quando o pod roda o digest aprovado.
	noAr := "PODS=pad-1=ghcr.io/paulofh/pad@" + digest
	somenteLeitura := func(t *testing.T, log string) {
		t.Helper()
		for _, l := range strings.Split(strings.TrimSpace(log), "\n") {
			if strings.HasPrefix(l, "kubectl ") && !strings.Contains(l, " get ") && !strings.Contains(l, " rollout status ") {
				t.Errorf("o esperar só lê o cluster, mas rodou: %s", l)
			}
		}
	}
	t.Run("esperar: já no ar, pela tag ou fixado por digest", func(t *testing.T) {
		for _, imagem := range []string{"ghcr.io/paulofh/pad:abc", "ghcr.io/paulofh/pad:abc@" + digest} {
			saida, log, err := rodar(t, "esperar "+digest, noAr, "IMAGEM_DEPLOY="+imagem)
			if err != nil || !strings.Contains(saida, "no ar: "+digest) {
				t.Fatalf("%s: %v, %q", imagem, err, saida)
			}
			if !strings.Contains(log, "rollout status deploy/pad") {
				t.Errorf("não esperou o rollout:\n%s", log)
			}
			somenteLeitura(t, log)
		}
	})
	t.Run("esperar: o Flux aplica depois de algumas voltas", func(t *testing.T) {
		saida, log, err := rodar(t, "esperar "+digest, noAr, "TROCA_EM=3", "PODS_ANTES=pad-1=ghcr.io/paulofh/pad@"+velho)
		if err != nil || !strings.Contains(saida, "no ar: ") {
			t.Fatalf("%v, %q", err, saida)
		}
		if n := strings.Count(log, "jsonpath={range"); n != 4 {
			t.Errorf("leu os pods %d vezes, esperava 4:\n%s", n, log)
		}
		somenteLeitura(t, log)
	})
	// PAD_ESPERA=0: uma volta só, para o teste não esperar os 5 minutos
	for nome, env := range map[string][]string{
		"o Deployment fixa outro digest":  {noAr, "IMAGEM_DEPLOY=ghcr.io/paulofh/pad:abc@" + velho},
		"o rollout não terminou":          {noAr, "ROLLOUT_PENDENTE=1"},
		"o pod ainda roda a versão velha": {"PODS=pad-1=ghcr.io/paulofh/pad@" + velho},
		"o pod ainda não baixou a imagem": {"PODS=pad-1="},
		"um dos pods é da versão velha":   {"PODS=pad-1=ghcr.io/paulofh/pad@" + digest + " pad-2=ghcr.io/paulofh/pad@" + velho},
		"nenhum pod":                      {"PODS="},
	} {
		t.Run("esperar: "+nome, func(t *testing.T) {
			saida, log, err := rodar(t, "esperar "+digest, append(env, "PAD_ESPERA=0")...)
			if err == nil || !strings.Contains(saida, "não entrou") || strings.Contains(saida, "no ar") {
				t.Fatalf("devia desistir sem conferir: %v, %q", err, saida)
			}
			somenteLeitura(t, log)
		})
	}
	t.Run("esperar: entrou mas não responde", func(t *testing.T) {
		saida, _, err := rodar(t, "esperar "+digest, noAr, "CURL_FORA=1")
		if err == nil || !strings.Contains(saida, "status 503") {
			t.Fatalf("devia falhar: %v, %q", err, saida)
		}
	})
}

// o instalador de ponta a ponta: ssh e gh falsos, ssh-keygen e authorized_keys de verdade.
func TestInstalarChaveDeploy(t *testing.T) {
	const falsoSSH = `#!/bin/sh
echo "ssh $*" >>"$LOG"
case "$1" in
-F) # a chave do CI, pelo endereço público
	for ultimo; do :; done
	if [ "$ultimo" = conferir ]; then [ -z "${CONFERIR_FALHA:-}" ]; exit; fi
	[ -z "${SEM_RESTRICAO:-}" ] || exit 0
	echo "comando não permitido" >&2
	exit 2
	;;
-G) echo "identityfile ~/nada"; exit 0 ;;
esac
shift
case "$*" in
*ssh_host_*) [ -z "${SEM_CHAVES_HOST:-}" ] || exit 0; echo "ssh-ed25519 CHAVEDOHOST root@vps"; exit 0 ;;
esac
exec sh -c "$*"
`
	const falsoGH = "#!/bin/sh\ncat >/dev/null\necho \"gh $*\" >>\"$LOG\"\n"
	const falsoGit = "#!/bin/sh\nexit 0\n"

	rodar := func(t *testing.T, semQuebraNoFim bool, env ...string) (saida, chaves, log string, err error) {
		t.Helper()
		dir := t.TempDir()
		for nome, corpo := range map[string]string{"ssh": falsoSSH, "gh": falsoGH, "git": falsoGit} {
			if err := os.WriteFile(filepath.Join(dir, nome), []byte(corpo), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		home := filepath.Join(dir, "home")
		if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, "minha")).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		pub, err := os.ReadFile(filepath.Join(dir, "minha.pub"))
		if err != nil {
			t.Fatal(err)
		}
		// sem comentário: é o caso em que emendar na linha inutilizaria a chave
		campos := strings.Fields(string(pub))
		minha := campos[0] + " " + campos[1]
		conteudo := minha + "\n"
		if semQuebraNoFim {
			conteudo = minha
		}
		ak := filepath.Join(home, ".ssh", "authorized_keys")
		if err := os.WriteFile(ak, []byte(conteudo), 0o600); err != nil {
			t.Fatal(err)
		}
		logPath := filepath.Join(dir, "log")
		cmd := exec.Command("sh", "instalar-chave-deploy.sh", "vps", "exemplo.invalid")
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "HOME="+home, "LOG="+logPath)
		cmd.Env = append(cmd.Env, env...)
		b, err := cmd.CombinedOutput()
		k, _ := os.ReadFile(ak)
		l, _ := os.ReadFile(logPath)
		if !strings.HasPrefix(string(k), minha+"\n") && !(string(k) == minha) {
			t.Fatalf("a chave existente mudou:\n%s", k)
		}
		return string(b), string(k), string(l), err
	}

	for _, semQuebra := range []bool{false, true} {
		t.Run(fmt.Sprintf("caminho normal, sem quebra no fim: %v", semQuebra), func(t *testing.T) {
			saida, chaves, log, err := rodar(t, semQuebra)
			if err != nil {
				t.Fatal(err, saida)
			}
			linhas := strings.Split(strings.TrimSpace(chaves), "\n")
			if len(linhas) != 2 || !strings.HasPrefix(linhas[1], `restrict,command="`) || !strings.Contains(linhas[1], `/pad-deploy-ssh.sh" ssh-ed25519 `) {
				t.Fatalf("authorized_keys:\n%s", chaves)
			}
			for _, s := range []string{"VPS_SSH_KEY", "VPS_KNOWN_HOSTS", "VPS_HOST", "VPS_USER"} {
				if !strings.Contains(log, "gh secret set "+s+" -R PauloFH/pad -e production") {
					t.Errorf("faltou gravar %s:\n%s", s, log)
				}
			}
			if !strings.Contains(log, "@exemplo.invalid") {
				t.Errorf("não testou pelo endereço público:\n%s", log)
			}
		})
	}
	// sem provar a chave, nenhum segredo é gravado
	for nome, env := range map[string]string{
		"chave nova não conecta": "CONFERIR_FALHA=1",
		"chave sem restrição":    "SEM_RESTRICAO=1",
		"sem chaves de host":     "SEM_CHAVES_HOST=1",
	} {
		t.Run(nome, func(t *testing.T) {
			saida, _, log, err := rodar(t, false, env)
			if err == nil {
				t.Fatal("devia falhar:", saida)
			}
			if strings.Contains(log, "gh secret") {
				t.Fatalf("gravou segredo sem provar a chave:\n%s", log)
			}
		})
	}
}
