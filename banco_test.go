package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// urlTeste é o PostgreSQL dos testes (TEST_DATABASE_URL). Sem ela os testes que usam banco pulam; no CI
// (CI definida) eles falham, para nunca passarem vazios.
func urlTeste(t testing.TB) string {
	t.Helper()
	u := os.Getenv("TEST_DATABASE_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL é obrigatória no CI")
		}
		t.Skip("sem TEST_DATABASE_URL; veja Desenvolvimento no README")
	}
	return u
}

// bancoTeste cria um schema vazio, apagado no fim do teste, e devolve uma URL cujas conexões usam só ele:
// os testes nunca dividem tabelas. Duas aberturas da mesma URL veem o mesmo banco.
func bancoTeste(t testing.TB) string {
	t.Helper()
	base := urlTeste(t)
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 6)
	rand.Read(b)
	schema := "t_" + hex.EncodeToString(b)
	if _, err := admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		admin.Close()
		t.Fatalf("criando o schema do teste: %v", err)
	}
	t.Cleanup(func() {
		admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
		admin.Close()
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("TEST_DATABASE_URL precisa ser uma URL postgres://: %v", err)
	}
	q := u.Query()
	q.Set("search_path", schema) // o pgx manda parâmetros desconhecidos como configuração da sessão
	u.RawQuery = q.Encode()
	return u.String()
}

// abrirApp é o openApp dos testes: fecha o banco no fim, antes de o schema ser apagado.
func abrirApp(t testing.TB, databaseURL string) (*app, error) {
	t.Helper()
	a, err := openApp(databaseURL)
	if err == nil {
		t.Cleanup(func() { a.db.Close() })
	}
	return a, err
}

// novoApp abre o pad em databaseURL (de bancoTeste) e falha o teste se não der.
func novoApp(t testing.TB, databaseURL string) *app {
	t.Helper()
	a, err := abrirApp(t, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// textoGravado é o texto que o banco guarda para name, e se há algum.
func textoGravado(t testing.TB, a *app, name string) (string, bool) {
	t.Helper()
	var b []byte
	err := a.db.QueryRow(`SELECT corpo FROM textos WHERE nome = $1`, name).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b), true
}

// envelhecer muda a data da última gravação de name, como o Chtimes mudava a do arquivo.
func envelhecer(t testing.TB, a *app, name string, em time.Time) {
	t.Helper()
	if _, err := a.db.Exec(`UPDATE textos SET atualizado = $1 WHERE nome = $2`, em.Unix(), name); err != nil {
		t.Fatal(err)
	}
}

// contarPublico mede /publico do zero, sem os totais da memória: documentos mais pastas, e os bytes.
func contarPublico(t testing.TB, a *app) (int, int64) {
	t.Helper()
	b := &app{db: a.db}
	if err := b.medirPublico(); err != nil {
		t.Fatal(err)
	}
	return b.pubItens, b.pubBytes
}

// temPasta diz se a pasta tem algum documento, que é o que a faz existir.
func temPasta(t testing.TB, a *app, pasta string) bool {
	t.Helper()
	tem, err := a.temDocEm(pasta)
	if err != nil {
		t.Fatal(err)
	}
	return tem
}

func TestLikePrefixo(t *testing.T) {
	for in, quer := range map[string]string{"ana": "ana/%", "a_b": `a\_b/%`, "publico/x_y": `publico/x\_y/%`} {
		if got := likePrefixo(in); got != quer {
			t.Errorf("likePrefixo(%q) = %q, quer %q", in, got, quer)
		}
	}
}

// O _ do nome não pode casar outra conta: apagar a_b não leva os textos de aXb.
func TestApagarTudoNaoPegaVizinho(t *testing.T) {
	a := novoApp(t, bancoTeste(t))
	for _, n := range []string{"a_b", "axb"} {
		if err := runCLI(a, []string{"useradd", n}, strings.NewReader("senha-forte\n")); err != nil {
			t.Fatal(err)
		}
		var uid int64
		a.db.QueryRow(`SELECT id FROM users WHERE name = $1`, n).Scan(&uid)
		if err := a.criarDoc(n+"/x", uid); err != nil {
			t.Fatal(err)
		}
		if err := a.persistir(n+"/x", []byte("texto de "+n)); err != nil {
			t.Fatal(err)
		}
	}
	var uid int64
	a.db.QueryRow(`SELECT id FROM users WHERE name = 'a_b'`).Scan(&uid)
	if _, err := a.apagarTudo(uid, "a_b"); err != nil {
		t.Fatal(err)
	}
	if _, ok := textoGravado(t, a, "a_b/x"); ok {
		t.Error("o texto de a_b ficou")
	}
	if s, ok := textoGravado(t, a, "axb/x"); !ok || s != "texto de axb" {
		t.Errorf("o texto de axb mudou: %q %v", s, ok)
	}
}

// O texto vai como chegou: TEXT recusaria NUL e UTF-8 inválido, que o POST aceita.
func TestTextoGuardaBytes(t *testing.T) {
	a := novoApp(t, bancoTeste(t))
	corpo := "a\x00b\xffc"
	if err := a.gravarPublico("publico/bytes", []byte(corpo)); err != nil {
		t.Fatal(err)
	}
	if s, err := a.readDoc("publico/bytes"); err != nil || s != corpo {
		t.Fatalf("readDoc = %q %v", s, err)
	}
}

// Um servidor segura a trava; outro espera, e o apagar-tudo recusa na hora.
func TestTravaDoServidor(t *testing.T) {
	a := novoApp(t, bancoTeste(t))
	um, err := travar(t.Context(), a.db, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := travar(t.Context(), a.db, false); !errors.Is(err, errNoAr) {
		t.Fatalf("segunda trava sem espera: %v, quer errNoAr", err)
	}
	pegou := make(chan error, 1)
	go func() {
		dois, err := travar(t.Context(), a.db, true)
		if err == nil {
			dois.soltar()
		}
		pegou <- err
	}()
	select {
	case err := <-pegou:
		t.Fatalf("o segundo servidor entrou com o primeiro no ar: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}
	um.soltar()
	select {
	case err := <-pegou:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("o segundo servidor não entrou depois que o primeiro saiu")
	}
}

// Um servidor novo sobe a geração: o antigo, que ainda tem documentos na memória, não grava mais texto.
func TestGeracaoRecusaServidorAntigo(t *testing.T) {
	banco := bancoTeste(t)
	velho, novo := novoApp(t, banco), novoApp(t, banco)
	var err error
	if velho.geracao, err = novaGeracao(t.Context(), velho.db); err != nil {
		t.Fatal(err)
	}
	if err := runCLI(velho, []string{"useradd", "ana"}, strings.NewReader("senha-forte\n")); err != nil {
		t.Fatal(err)
	}
	var uid int64
	velho.db.QueryRow(`SELECT id FROM users WHERE name = 'ana'`).Scan(&uid)
	if err := velho.criarDoc("ana/x", uid); err != nil {
		t.Fatal(err)
	}
	if err := velho.persistir("ana/x", []byte("do velho")); err != nil {
		t.Fatal(err)
	}
	if novo.geracao, err = novaGeracao(t.Context(), novo.db); err != nil || novo.geracao <= velho.geracao {
		t.Fatalf("geração nova %d (velha %d): %v", novo.geracao, velho.geracao, err)
	}
	if err := novo.persistir("ana/x", []byte("do novo")); err != nil {
		t.Fatal(err)
	}
	if err := velho.persistir("ana/x", []byte("velho de novo")); !errors.Is(err, errOutroServidor) {
		t.Errorf("persistir do velho: %v, quer errOutroServidor", err)
	}
	if err := velho.gravarPublico("publico/x", []byte("velho")); !errors.Is(err, errOutroServidor) {
		t.Errorf("gravarPublico do velho: %v, quer errOutroServidor", err)
	}
	if s, _ := textoGravado(t, novo, "ana/x"); s != "do novo" {
		t.Errorf("ana/x = %q, quer o texto do servidor novo", s)
	}
	if _, ok := textoGravado(t, novo, "publico/x"); ok {
		t.Error("o servidor velho gravou em /publico")
	}
}

// O TEXT do PostgreSQL não guarda NUL: a mensagem é recusada com um erro legível, não com erro interno.
func TestMensagemComNul(t *testing.T) {
	a := novoApp(t, bancoTeste(t))
	if err := runCLI(a, []string{"useradd", "ana"}, strings.NewReader("senha-forte\n")); err != nil {
		t.Fatal(err)
	}
	var uid int64
	a.db.QueryRow(`SELECT id FROM users WHERE name = 'ana'`).Scan(&uid)
	if err := a.criarConversa(uid, "c", msg("pai", "pai", "a\x00b")); !errors.Is(err, errMsgNul) {
		t.Errorf("criarConversa: %v, quer errMsgNul", err)
	}
}

// Duas leituras juntas do mesmo apelido não recebem as mesmas mensagens.
func TestLeiturasJuntasNaoRepetem(t *testing.T) {
	a := novoApp(t, bancoTeste(t))
	if err := runCLI(a, []string{"useradd", "ana"}, strings.NewReader("senha-forte\n")); err != nil {
		t.Fatal(err)
	}
	var uid int64
	a.db.QueryRow(`SELECT id FROM users WHERE name = 'ana'`).Scan(&uid)
	if err := a.criarConversa(uid, "c", msg("pai", "pai", "m0")); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < 20; i++ {
		if _, err := a.enviarMensagem(uid, "c", msg("pai", "pai", "m"+string(rune('a'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	for rodada := range 5 {
		apelido := "filho" + string(rune('0'+rodada))
		var wg sync.WaitGroup
		var mu sync.Mutex
		total := 0
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ms, err := a.lerConversa(context.Background(), uid, "c", apelido, false)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				total += len(ms)
				mu.Unlock()
			}()
		}
		wg.Wait()
		if total != 20 {
			t.Errorf("%s: %d mensagens entre as quatro leituras, quer 20 (cada uma uma vez)", apelido, total)
		}
	}
}
