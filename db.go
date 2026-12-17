package main

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

//go:embed esquema.sql
var esquema string

// maxConexoes fica bem abaixo do max_connections do banco/pg (100, para todos os apps juntos).
const maxConexoes = 10

// esperaConexao é quanto o início insiste na primeira conexão: nos primeiros segundos de um pod
// a rede dele ainda não tem rota ("no route to host"), e falhar ali só faria o pod reiniciar.
var esperaConexao = 30 * time.Second

// Chaves das travas consultivas (pg_advisory_lock) do pad. Valem para o banco inteiro: são
// do pad porque o banco é só dele.
const (
	travaServidor = 0x7061640001 // "pad" 1: o servidor no ar
	travaEsquema  = 0x7061640002 // "pad" 2: criação do esquema, para dois processos não criarem juntos
)

// abrirBanco conecta ao Postgres de databaseURL e cria o que faltar do esquema.
func abrirBanco(databaseURL string) (*sql.DB, error) {
	if databaseURL == "" {
		return nil, errors.New("DATABASE_URL vazia: o pad guarda tudo no PostgreSQL")
	}
	cfg, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("DATABASE_URL: %w", err) // o pgx tira a senha da mensagem
	}
	// nenhuma consulta presa segura uma conexão para sempre (a URL pode trocar o valor)
	if _, ok := cfg.RuntimeParams["statement_timeout"]; !ok {
		cfg.RuntimeParams["statement_timeout"] = "60s"
	}
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(maxConexoes)
	db.SetConnMaxIdleTime(5 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := pingar(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("conectando ao PostgreSQL: %w", err)
	}
	// sem argumentos o pgx manda tudo de uma vez numa transação implícita, que segura a trava até o fim
	if _, err := db.ExecContext(ctx, fmt.Sprintf("SELECT pg_advisory_xact_lock(%d);\n%s", travaEsquema, esquema)); err != nil {
		db.Close()
		return nil, fmt.Errorf("criando o esquema: %w", err)
	}
	return db, nil
}

func pingar(ctx context.Context, db *sql.DB) error {
	prazo := time.Now().Add(esperaConexao)
	for {
		err := db.PingContext(ctx)
		if err == nil || time.Now().After(prazo) || ctx.Err() != nil {
			return err
		}
		time.Sleep(time.Second)
	}
}

// trava é a trava consultiva do servidor, segura numa conexão só dela enquanto o processo roda.
// Ela faz o papel do antigo pad.lock: um servidor novo espera o anterior sair, e o apagar-tudo
// recusa enquanto um servidor estiver no ar.
type trava struct{ conn *sql.Conn }

// novaGeracao marca no banco que este processo é o servidor da vez e devolve o número dele. Cada gravação de
// texto confere esse número (geracaoOK): se a conexão da trava cair e outro servidor entrar, ele sobe o número,
// e as gravações deste, que ainda tem documentos na memória, passam a ser recusadas em vez de cobrir texto novo.
func novaGeracao(ctx context.Context, db *sql.DB) (int64, error) {
	var g int64
	err := db.QueryRowContext(ctx, `INSERT INTO servidor (id, geracao) VALUES (1, 1)
		ON CONFLICT (id) DO UPDATE SET geracao = servidor.geracao + 1 RETURNING geracao`).Scan(&g)
	return g, err
}

// geracaoOK é a condição SQL das gravações de texto, com a geração do processo no parâmetro $n. Geração 0 é o
// processo que não é servidor (CLI e testes): ele não confere.
func geracaoOK(n int) string {
	return fmt.Sprintf("($%[1]d = 0 OR EXISTS (SELECT 1 FROM servidor WHERE id = 1 AND geracao = $%[1]d))", n)
}

// errOutroServidor é a gravação recusada porque outro servidor assumiu o banco.
var errOutroServidor = errors.New("outro servidor do pad assumiu o banco: gravação recusada")

// errNoAr é a trava ocupada: outro servidor do pad está usando o banco.
var errNoAr = errors.New("outro pad segura o banco")

// travar pega a trava do servidor. Com espera, tenta até ctx acabar (o servidor novo aguarda o
// anterior); sem espera, devolve errNoAr na hora.
func travar(ctx context.Context, db *sql.DB, espera bool) (*trava, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	// Antes da trava, para uma falha aqui não deixar a trava presa numa conexão de volta ao pool. Se o pod
	// morrer sem fechar a conexão (nó caído), o Postgres só derruba a sessão, e solta a trava, quando ela fica
	// parada além deste prazo: o vigiar a pinga bem antes disso enquanto o processo vive.
	if _, err := conn.ExecContext(ctx, `SET idle_session_timeout = '90s'`); err != nil {
		conn.Close()
		return nil, err
	}
	avisou := false
	for {
		var ok bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, travaServidor).Scan(&ok); err != nil {
			conn.Close()
			return nil, err
		}
		if ok {
			return &trava{conn: conn}, nil
		}
		if !espera {
			conn.ExecContext(context.Background(), `RESET idle_session_timeout`)
			conn.Close()
			return nil, errNoAr
		}
		if !avisou {
			log.Print("outro pad segura o banco: esperando ele sair")
			avisou = true
		}
		select {
		case <-ctx.Done():
			conn.Close()
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// vigiar pinga a conexão da trava a cada intervalo (abaixo do idle_session_timeout) e avisa em perdeu
// quando ela cai: a trava foi junto, e outro processo pode ter entrado. Para quando ctx acaba.
func (t *trava) vigiar(ctx context.Context, cada time.Duration, perdeu chan<- error) {
	tk := time.NewTicker(cada)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
		// com prazo: uma conexão isolada em silêncio não pode segurar o ping para sempre
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := t.conn.PingContext(pctx)
		cancel()
		if err != nil && ctx.Err() == nil {
			perdeu <- fmt.Errorf("a conexão da trava do banco caiu: %w", err)
			return
		}
	}
}

// soltar devolve a conexão ao pool sem a trava; fechar a sessão também a solta.
func (t *trava) soltar() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := t.conn.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, travaServidor); err != nil {
		log.Print(err)
	}
	if _, err := t.conn.ExecContext(ctx, `RESET idle_session_timeout`); err != nil {
		log.Print(err)
	}
	t.conn.Close()
}

// likePrefixo é o padrão LIKE de tudo o que fica abaixo de pasta ("ana" casa "ana/x", não "anaX"
// nem "ana"). O _ do nome é curinga no LIKE e vai escapado.
func likePrefixo(pasta string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(pasta) + "/%"
}
