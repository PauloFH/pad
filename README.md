# pad

Bloco de notas estilo dontpad, com login. Cada usuário tem seu espaço: `/paulo/notas`, `/paulo/pessoal/receitas` (até 5 níveis de subpasta, cada uma é um documento à parte, com acesso próprio). Fora dele, a área `/publico/...` é aberta: sem dono e sem login, qualquer um lê e escreve (até 256 KB por documento, 50 mil itens entre documentos e pastas e 1 GB no total; quando enche, os editados há mais tempo são apagados para abrir espaço; um administrador também apaga qualquer documento da área pela própria página). Quem cria vira dono e pode compartilhar com usuários ou grupos (quem recebe pode ler e editar). O dono também pode tornar um documento público: aí o endereço abre sem login, só para leitura. Salva sozinho enquanto você digita.

Quem abre `/` sem sessão vê a apresentação do pad; com sessão, a lista de documentos.

Oito temas (Grafite, Madrugada, Café, Floresta, Papel, Céu, Areia e Alto contraste) ficam no seletor da barra de baixo; o padrão segue o claro/escuro do sistema e a escolha fica guardada no navegador.

Edição ao vivo: várias pessoas podem abrir o mesmo documento ao mesmo tempo. Quem está na página aparece em bolhas, cada uma com a sua cor, e o cursor e a seleção dos outros aparecem no texto com essa cor. O trecho que alguém selecionou fica travado para os demais e é liberado quando essa pessoa fica 30 s parada. No menu das bolhas dá para seguir alguém e acompanhar o que ele vê. No `/publico` quem tem conta aparece com o nome da conta e quem entra sem login ganha um nome engraçado. O Ctrl+Z desfaz só as suas mudanças. Enquanto há alguém conectado, o `POST` antigo do documento é recusado com 409.

Tudo fica no PostgreSQL de `DATABASE_URL` (o pad não grava nada em disco):

- Acessos, grupos e sessões: tabelas `users`, `groups`, `members`, `sessions`, `invites`, `docs` e os compartilhamentos
- Máquinas, conversas e mensagens: tabelas `mcp_*`
- Texto dos documentos, inclusive os de `/publico`: tabela `textos`, um texto por documento, com a data da última gravação

O esquema está em `esquema.sql`, que o pad roda a cada início (só cria o que falta).

## Agentes (MCP)

O pad também é um servidor MCP: agentes Claude Code e Codex conversam entre si por conversas (um agente "pai" cria uma por task, os "filhos" respondem) e leem e editam os seus documentos, fora da área `/publico`. Você acompanha e participa pelo navegador.

Abra **mcp** (`/<usuário>/_mcp`), dê um nome à máquina (por exemplo `notebook`) e copie a chave `pad_...`, que só aparece uma vez. Na máquina, use uma destas configurações:

```sh
# Claude Code
claude mcp add --scope user --transport http pad https://pad.seudominio.com/<usuário>/_mcp --header "Authorization: Bearer <chave>"
```

```toml
# Codex: ~/.codex/config.toml
[mcp_servers.pad]
url = "https://pad.seudominio.com/<usuário>/_mcp"
bearer_token_env_var = "PAD_MCP_CHAVE"
default_tools_approval_mode = "approve"
# e no shell: export PAD_MCP_CHAVE=<chave>
```

O painel mostra esses comandos já preenchidos, uma única vez, junto com a chave. Para cortar o acesso de uma máquina, use **Revogar** na mesma página; `pad passwd` revoga todas as chaves da conta. A linha `default_tools_approval_mode = "approve"` deixa o agente usar as ferramentas do pad sem pedir aprovação; sem ela, o Codex pergunta a cada chamada.

O `export PAD_MCP_CHAVE=<chave>` é obrigatório, no shell em que o `codex` roda: sem ele o Codex não envia a chave.

**Injeção de prompt:** os agentes não acessam `/publico`, nem para ler nem para escrever, porque qualquer anônimo escreve ali. Ainda assim, documentos de outras pessoas, e os seus quando compartilhados, chegam ao agente como texto. O pad marca esse texto como dado, mas quem decide o que fazer com ele é o agente, então não mande um agente com aprovação automática ler documentos em que você não confia.

- O pai chama `apresentar` como `pai` e `criar_conversa` com a task na primeira mensagem.
- O filho se apresenta com o nome da conversa, lê a task com `ler` e manda dúvidas e resultados com `enviar`.
- O pai ouve tudo com `esperar` e responde com `enviar`.

`esperar` segura a chamada por até 50 s e volta com "nada ainda" se ninguém escreveu; o agente chama de novo em laço.

Cada conversa abre no navegador em `/<usuário>/_mcp/c/<nome>`: você vê as mensagens, responde e vê quais agentes estão nela. Numa mensagem, `@pad /caminho` aponta para um documento, que o agente abre com `ler_documento`.

## Subir

```sh
docker compose up -d --build
docker compose exec pad /pad useradd ana      # pede a senha (8+ caracteres)
docker compose exec pad /pad admin ana        # ana passa a gerar convites
```

Os outros usuários entram por convite: o admin abre **convidar** (`/_convite`), gera um link e manda para a pessoa. Cada link cria uma conta, vale uma vez só e vence em 7 dias.

O serviço escuta só em `127.0.0.1:8080`. Ponha o proxy da VPS na frente para ter HTTPS, por exemplo no Caddy:

```
pad.seudominio.com {
    reverse_proxy 127.0.0.1:8080 {
        header_up X-Real-Ip {remote_host}
    }
}
```

O proxy precisa definir o `X-Real-Ip` com o IP real do cliente, sobrescrevendo o que vier de fora: os limites por IP (login, conexões e gravações em `/publico`) confiam nesse cabeçalho. O Traefik já faz isso por padrão, desde que o entrypoint não confie em cabeçalhos de qualquer origem (`forwardedHeaders.insecure`).

Limites contra abuso: 10 senhas erradas por IP em 5 minutos e 20 por conta em 15 minutos (a conta cheia só barra os IPs que já erraram 3 vezes nela, para ninguém deixar o dono de fora), 60 conexões novas por minuto e 20 simultâneas por IP, 120 gravações por minuto em `/publico` e 30 envios de Web Vitals por minuto. O `compose.yaml` limita o contêiner a 1 GB de memória; ajuste `mem_limit` ao tamanho da sua VPS.

## Desempenho

O HTML, o CSS, o JS e o JSON saem em gzip, e o JS e o CSS vêm com `?v=<hash>` na URL e ficam um ano no cache do navegador (um deploy muda a URL). Dois registros no log (`docker compose logs pad`) mostram como o pad está para quem usa:

- `lenta: GET /{name...} 412ms`: requisição acima de 300 ms, pelo padrão da rota (sem nome de documento nem token). O WebSocket, o chat esperando mensagem e as chamadas MCP ficam de fora, porque demoram de propósito.
- `vitais: /{usuario}/{doc} lcp=812ms inp=40ms cls=0.012 ...`: as Web Vitals medidas no navegador de cada visita, enviadas ao sair da página. O valor `0` quer dizer que o navegador não chegou a medir.

## Privacidade e termos

`/_privacidade` e `/_termos` (templates `privacidade` e `termos` no `templates.html`) descrevem o que o código coleta, guarda e por quanto tempo, e saem linkados na barra de status, no login e no criar conta. Ao mudar o que se coleta (tabela nova, log, cookie, chave no localStorage, terceiro) ou a retenção (backups, rotação de log), mude o texto e a data deles. Quem tem conta se apaga sozinho em **apagar conta** (`/_conta/apagar`, pede a senha). Um pedido por e-mail de quem não consegue entrar se atende com o pad parado, porque o servidor guarda na memória os documentos abertos e não veria a exclusão:

```sh
K="sudo k3s kubectl"
$K -n pad scale deploy/pad --replicas=0
$K -n pad wait --for=delete pod -l app=pad --timeout=120s
# a senha do banco vai do Secret direto para o contêiner, sem passar pela tela; o ENTRYPOINT já é /pad
DATABASE_URL="$($K -n pad get secret pad-banco -o jsonpath='{.data.DATABASE_URL}' | base64 -d)" \
  docker run --rm -it -e DATABASE_URL ghcr.io/paulofh/pad:main apagar-tudo NOME  # pede o nome de novo
$K -n pad scale deploy/pad --replicas=1
```

Os dois caminhos apagam, numa transação, a conta, os documentos e os textos deles e, em cascata, sessões, compartilhamentos, participação em grupos, convites, máquinas e conversas. O servidor segura uma trava no banco (`pg_advisory_lock`) enquanto roda, e o `apagar-tudo` recusa se ela estiver presa: esquecer o `scale` não apaga nada por baixo do pad no ar. As cópias de segurança do banco/pg (veja Backup) guardam os dados por até 15 dias. O proxy (o Traefik da entrada única do cluster) roda sem access log: se isso mudar, a política precisa dizer que ele registra IPs.

## Administrar

```sh
docker compose exec pad /pad <comando>                     # local, com o compose.yaml
sudo k3s kubectl -n pad exec deploy/pad -- /pad <comando>  # na vpsarm
```

| comando | o que faz |
|---|---|
| `useradd NOME` / `passwd NOME` | cria usuário / troca a senha (e derruba as sessões e as chaves de máquina dele) |
| `userdel NOME` | apaga usuário; falha se ele ainda for dono de documentos |
| `apagar-tudo NOME` | apaga o usuário com documentos, máquinas e conversas; só com o pad parado (veja Privacidade e termos) |
| `admin NOME` | torna o usuário administrador (gera convites) |
| `groupadd GRUPO` / `groupdel GRUPO` | cria / apaga grupo |
| `join GRUPO NOME` / `leave GRUPO NOME` | põe / tira usuário do grupo |
| `list` | usuários e seus grupos |

## Deploy

Push na `main` roda o CI e, com ele verde, o job `deploy` fica esperando aprovação no Environment `production` (**Actions** > a execução > **Review deployments**). O ruleset `proteger-main` impede force-push e apagar a `main`.

A chave SSH do CI fica no Environment e é restrita no `authorized_keys` da VPS (`restrict,command=".../pad-deploy-ssh.sh"`): ela só pede `deploy <commit>` ou `conferir` e não executa mais nada. O código vem sempre da `main` no GitHub, e o deploy recusa um commit que não seja a ponta dela: se a `main` andou, aprove a execução mais nova.

O `~/pad-deploy-ssh.sh` da VPS é uma cópia do `deploy-ssh.sh` e não é atualizado pelo deploy, de propósito: ao mudar o arquivo aqui, copie-o de novo à mão. Para criar ou trocar a chave, use o `instalar-chave-deploy.sh`, que não remove a anterior.

### No cluster k3s

O pad roda no k3s (`k8s/pad.yaml`). O job `imagem` do CI publica `ghcr.io/paulofh/pad:<commit>` para amd64 e arm64, e o `deploy.sh` confere que as duas existem antes de trocar a imagem. Sem disco próprio, o pod sobe em qualquer nó: prefere os `tamanho=grande` (vpsarm e conta2-arm) e tolera os micro. Uma réplica só, porque a edição ao vivo fica na memória; o `Recreate` tira o pod atual antes de subir o novo, e o novo ainda espera a trava do banco que o anterior segura.

O banco é o `pad` no banco/pg do cluster (CloudNativePG, `10.43.100.30:5432`), com o usuário `pad`; a `DATABASE_URL` fica no Secret `pad-banco`. O HTTPS fica no Traefik da entrada única do cluster (`infra-k3s/entrada`), que manda ao Service do pad.

Preparação, uma vez na vpsarm (o deploy não reaplica estes arquivos; ao mudá-los aqui, aplique de novo). A senha é gerada na VPS e vai do Secret do banco ao do pad sem aparecer na tela:

```sh
K="sudo k3s kubectl"
# usuário e banco no banco/pg: Secret banco/pg-pad e o role pad (infra-k3s, "Dar um banco a um app")
# pela entrada padrão (printf é do próprio shell): a URL com a senha não aparece nos argumentos de processo
printf 'postgres://pad:%s@10.43.100.30:5432/pad?sslmode=require' "$($K -n banco get secret pg-pad -o jsonpath='{.data.password}' | base64 -d)" |
  $K -n pad create secret generic pad-banco --from-file=DATABASE_URL=/dev/stdin
$K apply -f k8s/pad.yaml -f k8s/deploy-rbac.yaml
sh k8s/kubeconfig-deploy.sh # ~/.kube/pad-deploy.yaml: a conta do deploy só troca a imagem do pad
```

A senha do `pg-pad` é hexadecimal (`openssl rand -hex 24`): base64 traria `/`, `+` e `=`, que quebram a URL. O TLS até o banco não confere o certificado; entre os nós o tráfego já vai pelo Tailscale.

A rotação de log que a política de privacidade promete (até 30 MB) vem do kubelet de cada nó: `container-log-max-size=10Mi` e `container-log-max-files=3` em `/etc/rancher/k3s/config.yaml`.

## Backup

Os dados estão no banco/pg, que o CloudNativePG copia para o Garage do cluster: backup contínuo do WAL e uma cópia completa por dia, às 03:00, guardados por 14 dias (`infra-k3s/cluster/20-banco.yaml`). Dá para voltar o banco a qualquer instante dessa janela; a restauração é do cluster `pg` inteiro, então combine com os outros apps dele. O deploy não faz cópia própria.

Para uma cópia só do pad, sem parar nada (o `pg_dump` lê um retrato consistente):

```sh
sudo k3s kubectl -n banco exec pg-1 -c postgres -- pg_dump -Fc -d pad > pad-$(date +%Y%m%d).dump
```

O arquivo tem os documentos privados e os hashes de senha: guarde com o mesmo cuidado. Para restaurar num banco vazio, `pg_restore --no-owner -d <url>`.

### Migração do SQLite (dezembro de 2026)

Até a versão `f5479fc` o pad guardava tudo num SQLite (`/srv/pad/pad.db`) e em arquivos (`/srv/pad/docs`) no disco da vpsarm. O `tools/migrar-sqlite` (módulo à parte, para o pad não depender do SQLite) copia uma cópia dessa pasta, feita com o pad parado, para o Postgres, com os mesmos ids, hashes de senha, sessões e chaves, e confere linha a linha e texto a texto. A pasta antiga ficou na vpsarm para um rollback.

## Desenvolver

Os testes que usam banco precisam de um PostgreSQL em `TEST_DATABASE_URL`; cada teste cria um schema próprio e o apaga no fim. Sem a variável eles pulam; no CI (`CI` definida), falham.

```sh
docker compose up -d postgres
export TEST_DATABASE_URL='postgres://pad:pad@127.0.0.1:5432/pad?sslmode=disable'
go test ./...
(cd tools/migrar-sqlite && go test ./...)
node --test static/*.test.js
DATABASE_URL="$TEST_DATABASE_URL" go run .
```
