package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// bancoTeste cria um schema vazio no PostgreSQL de TEST_DATABASE_URL, apagado no fim, e devolve uma URL que só o
// enxerga. Sem a variável o teste pula; no CI (CI definida), falha.
func bancoTeste(t *testing.T) string {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL é obrigatória no CI")
		}
		t.Skip("sem TEST_DATABASE_URL")
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 6)
	rand.Read(b)
	schema := "t_" + hex.EncodeToString(b)
	if _, err := admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
		admin.Close()
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

func esquemaPad(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../esquema.sql")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func abrir(t *testing.T, driver, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func exec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

func grava(t *testing.T, caminho, corpo string, em time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(caminho), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caminho, []byte(corpo), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(caminho, em, em); err != nil {
		t.Fatal(err)
	}
}

// bytesEstranhos é um texto que o POST aceitava e um TEXT do Postgres recusaria: NUL e UTF-8 inválido.
const bytesEstranhos = "a\x00b\xffc"

var quando = time.Date(2026, 12, 17, 13, 29, 0, 0, time.UTC)

// montarOrigem monta em dir a pasta de dados de um pad antigo e devolve uma cópia dela tirada com o banco ainda
// aberto: como em produção, onde o pad nunca fecha o banco, as linhas recentes estão só no pad.db-wal.
func montarOrigem(t *testing.T, ajuste string) string {
	t.Helper()
	dir := t.TempDir()
	esq, err := os.ReadFile("testdata/esquema-sqlite.sql")
	if err != nil {
		t.Fatal(err)
	}
	db := abrir(t, "sqlite", "file:"+filepath.Join(dir, "pad.db")+"?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)")
	db.SetMaxOpenConns(1)
	exec(t, db, string(esq))
	exec(t, db, `INSERT INTO users (id, name, hash, admin) VALUES (1, 'ana', x'2432612431302461', 1), (5, 'bia', 'hash-texto', 0);
		INSERT INTO groups (id, name) VALUES (3, 'time');
		INSERT INTO members VALUES (3, 5);
		INSERT INTO invites VALUES ('CONVITE', 1, 1800000000, 1), ('OUTRO', 1, 1700000000, 0);
		INSERT INTO sessions VALUES ('SESSAO-ANA', 1, 1790000000), ('SESSAO-BIA', 5, 1790000001);
		INSERT INTO docs VALUES ('ana/notas', 1, 1765000000, 1), ('ana/p/q', 1, 1765000001, 0), ('ana/vazio', 1, 1765000002, 0),
			('bia/x', 5, 1765000003, 0);
		INSERT INTO user_shares VALUES ('ana/notas', 5);
		INSERT INTO group_shares VALUES ('ana/p/q', 3);
		INSERT INTO secrets VALUES ('visitor', x'00ff10');
		INSERT INTO mcp_maquinas VALUES (7, 1, 'notebook', x'abcdef', 1765000000, 1765000100);
		INSERT INTO mcp_conversas VALUES (2, 1, 'busca', 1765000000), (9, 1, 'vazia', 1765000000);
		INSERT INTO mcp_mensagens VALUES (10, 2, 'pai', 'pai', 0, 1765000000, 'olá, ção'), (12, 2, 'ana', 'Ana', 1, 1765000001, 'oi');
		INSERT INTO mcp_lido VALUES (2, 'pai', 12);`)
	if ajuste != "" {
		exec(t, db, ajuste)
	}
	docs := filepath.Join(dir, "docs")
	grava(t, filepath.Join(docs, "ana", "notas.txt"), "notas da ana", quando)
	grava(t, filepath.Join(docs, "ana", "p", "q.txt"), "fundo", quando.Add(-time.Hour))
	grava(t, filepath.Join(docs, "bia", "x.txt"), "texto de bia", quando)
	grava(t, filepath.Join(docs, "publico.txt"), "raiz", quando)
	grava(t, filepath.Join(docs, "publico", "a", "b.txt"), bytesEstranhos, quando.Add(-48*time.Hour))
	grava(t, filepath.Join(docs, "ana", "orfao.txt"), "sem linha em docs", quando)           // fica de fora
	grava(t, filepath.Join(docs, "ana", ".tmp-123"), "gravação interrompida", quando)        // fica de fora
	grava(t, filepath.Join(docs, "publico", "x y.txt"), "nome que o pad não aceita", quando) // fica de fora

	// a cópia com o banco aberto: pad.db, -wal e -shm juntos, como o cp com o pad parado à força
	copia := t.TempDir()
	for _, n := range []string{"pad.db", "pad.db-wal", "pad.db-shm"} {
		copiar(t, filepath.Join(dir, n), filepath.Join(copia, n))
	}
	if info, err := os.Stat(filepath.Join(copia, "pad.db-wal")); err != nil || info.Size() == 0 {
		t.Fatalf("o teste quer as linhas no -wal: %v", err)
	}
	if err := os.CopyFS(filepath.Join(copia, "docs"), os.DirFS(docs)); err != nil {
		t.Fatal(err)
	}
	// o CopyFS não leva a data dos arquivos: a da cópia tem de ser a do original
	filepath.WalkDir(docs, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			info, _ := d.Info()
			r, _ := filepath.Rel(docs, p)
			os.Chtimes(filepath.Join(copia, "docs", r), info.ModTime(), info.ModTime())
		}
		return err
	})
	return copia
}

func copiar(t *testing.T, de, para string) {
	t.Helper()
	f, err := os.Open(de)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	g, err := os.Create(para)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if _, err := io.Copy(g, f); err != nil {
		t.Fatal(err)
	}
}

func TestMigraTudo(t *testing.T) {
	origem := montarOrigem(t, "")
	destino := bancoTeste(t)
	pg := abrir(t, "pgx", destino)
	// um pad que já subiu nesse banco criou o esquema e uma chave de visitante própria: a do SQLite vale
	exec(t, pg, esquemaPad(t))
	exec(t, pg, `INSERT INTO secrets VALUES ('visitor', '\x01'::bytea)`)

	var saida bytes.Buffer
	if err := migrar(context.Background(), origem, esquemaPad(t), destino, &saida); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"users          2 linhas", "mcp_mensagens  2 linhas", "textos         5 documentos, 2 deles em /publico",
		"2 arquivos fora do padrão, 1 textos sem linha em docs; 1 documentos sem texto", "documento editado  2026-12-17 13:29 UTC"} {
		if !strings.Contains(saida.String(), s) {
			t.Errorf("a saída não tem %q:\n%s", s, saida.String())
		}
	}
	for _, segredo := range []string{"SESSAO-ANA", "notas da ana", "olá", "CONVITE"} {
		if strings.Contains(saida.String(), segredo) {
			t.Errorf("a saída mostrou um valor (%q)", segredo)
		}
	}

	um := func(q string, args ...any) string {
		t.Helper()
		var s string
		if err := pg.QueryRow(q, args...).Scan(&s); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
		return s
	}
	confere := func(q, quer string) {
		t.Helper()
		if got := um(q); got != quer {
			t.Errorf("%s\n= %q, queria %q", q, got, quer)
		}
	}
	// ids, hashes, booleanos e sessões como estavam
	confere(`SELECT string_agg(id || ':' || name || ':' || encode(hash, 'hex') || ':' || admin, ' ' ORDER BY id) FROM users`,
		"1:ana:2432612431302461:true 5:bia:686173682d746578746f:false")
	confere(`SELECT string_agg(token || ':' || user_id || ':' || expires, ' ' ORDER BY token) FROM sessions`,
		"SESSAO-ANA:1:1790000000 SESSAO-BIA:5:1790000001")
	confere(`SELECT string_agg(token || ':' || used, ' ' ORDER BY token) FROM invites`, "CONVITE:true OUTRO:false")
	confere(`SELECT string_agg(name || ':' || public, ' ' ORDER BY name) FROM docs`,
		"ana/notas:true ana/p/q:false ana/vazio:false bia/x:false")
	confere(`SELECT encode(v, 'hex') FROM secrets WHERE k = 'visitor'`, "00ff10")
	confere(`SELECT string_agg(id || ':' || humano || ':' || texto, ' ' ORDER BY id) FROM mcp_mensagens`, "10:false:olá, ção 12:true:oi")
	confere(`SELECT ate::text FROM mcp_lido`, "12")
	// os ids novos continuam depois dos copiados
	confere(`INSERT INTO users (name, hash) VALUES ('caio', 'x') RETURNING id::text`, "6")
	confere(`INSERT INTO mcp_mensagens (conversa_id, autor, rotulo, humano, em, texto) VALUES (9, 'a', 'a', false, 0, 'x') RETURNING id::text`, "13")
	confere(`INSERT INTO groups (name) VALUES ('outro') RETURNING id::text`, "4")
	// os textos, byte a byte e com a data do arquivo; órfão, temporário e nome inválido ficaram de fora
	confere(`SELECT string_agg(nome || ':' || atualizado, ' ' ORDER BY nome) FROM textos`,
		"ana/notas:1797514140 ana/p/q:1797510540 bia/x:1797514140 publico:1797514140 publico/a/b:1797341340")
	var corpo []byte
	if err := pg.QueryRow(`SELECT corpo FROM textos WHERE nome = 'publico/a/b'`).Scan(&corpo); err != nil || string(corpo) != bytesEstranhos {
		t.Errorf("publico/a/b = %q, %v", corpo, err)
	}

	// a pasta recebida fica como veio: o -wal continua lá
	if _, err := os.Stat(filepath.Join(origem, "pad.db-wal")); err != nil {
		t.Errorf("a migração mexeu na cópia recebida: %v", err)
	}
	// de novo no mesmo destino: recusa, e nada muda
	if err := migrar(context.Background(), origem, esquemaPad(t), destino, io.Discard); err == nil || !strings.Contains(err.Error(), "vazio") {
		t.Fatalf("segunda migração: %v", err)
	}
	confere(`SELECT count(*)::text FROM users`, "3")
}

func TestMigraRecusaOrigemDiferente(t *testing.T) {
	for nome, ajuste := range map[string]string{
		"tabela a mais":        `CREATE TABLE nova (x INTEGER)`,
		"coluna a mais":        `ALTER TABLE users ADD COLUMN email TEXT NOT NULL DEFAULT ''`,
		"booleano fora de 0/1": `UPDATE users SET admin = 2 WHERE name = 'ana'`,
		"texto onde é inteiro": `UPDATE sessions SET expires = 'amanhã' WHERE token = 'SESSAO-ANA'`,
		"NUL numa mensagem":    `UPDATE mcp_mensagens SET texto = 'a' || char(0) || 'b' WHERE id = 12`,
		"blob onde é texto":    `UPDATE mcp_mensagens SET texto = x'00' WHERE id = 12`,
	} {
		t.Run(nome, func(t *testing.T) {
			origem := montarOrigem(t, ajuste)
			destino := bancoTeste(t)
			if err := migrar(context.Background(), origem, esquemaPad(t), destino, io.Discard); err == nil {
				t.Fatal("migrou uma origem que o comando não conhece")
			}
			destinoVazio(t, destino)
		})
	}
}

func TestMigraSemDatabaseURL(t *testing.T) {
	if err := migrar(context.Background(), t.TempDir(), "", "", io.Discard); err == nil {
		t.Fatal("migrou sem DATABASE_URL")
	}
}

// destinoVazio falha se sobrou alguma linha em qualquer tabela do pad no destino (o esquema pode ter ficado).
func destinoVazio(t *testing.T, destino string) {
	t.Helper()
	pg := abrir(t, "pgx", destino)
	for _, tb := range append(tabelas, tabela{nome: "textos"}) {
		var n int
		err := pg.QueryRow(`SELECT count(*) FROM ` + tb.nome).Scan(&n)
		if err != nil && !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("%s: %v", tb.nome, err)
		}
		if n != 0 {
			t.Errorf("ficaram %d linhas em %s", n, tb.nome)
		}
	}
}

// Sem o -wal, o SQLite leria o banco do último checkpoint: a cópia incompleta é recusada.
func TestMigraRecusaCopiaSemWAL(t *testing.T) {
	origem := montarOrigem(t, "")
	if err := os.Remove(filepath.Join(origem, "pad.db-wal")); err != nil {
		t.Fatal(err)
	}
	destino := bancoTeste(t)
	if err := migrar(context.Background(), origem, esquemaPad(t), destino, io.Discard); err == nil || !strings.Contains(err.Error(), "-wal") {
		t.Fatalf("migrou sem o -wal: %v", err)
	}
	destinoVazio(t, destino)
}

// Com um pad no ar no destino (a trava do servidor presa), a migração não começa.
func TestMigraRecusaPadNoAr(t *testing.T) {
	origem := montarOrigem(t, "")
	destino := bancoTeste(t)
	pg := abrir(t, "pgx", destino)
	conn, err := pg.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), `SELECT pg_advisory_lock($1)`, travaServidor); err != nil {
		t.Fatal(err)
	}
	if err := migrar(context.Background(), origem, esquemaPad(t), destino, io.Discard); err == nil || !strings.Contains(err.Error(), "no ar") {
		t.Fatalf("migrou com o pad no ar: %v", err)
	}
	destinoVazio(t, destino)
}
