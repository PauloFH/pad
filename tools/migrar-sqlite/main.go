// Comando migrar-sqlite copia os dados do pad do SQLite e da pasta docs/ para o PostgreSQL de DATABASE_URL,
// com os mesmos ids, hashes de senha, sessões, chaves de máquina e a chave dos visitantes:
//
//	DATABASE_URL=postgres://... migrar-sqlite /copia/dos/dados /caminho/do/esquema.sql
//
// A pasta é uma CÓPIA dos dados (/srv/pad) feita com o pad parado: pad.db com o -wal e o -shm, e docs/.
// Os dados recentes estão no -wal, e o SQLite pode gravar na cópia ao abri-la para lê-los.
//
// O destino recebe o esquema do pad (esquema.sql, o mesmo arquivo que o pad roda ao iniciar) e precisa
// estar vazio. A origem é lida num retrato único; no destino, a cópia e a conferência rodam numa transação
// só, então uma falha não deixa nada para trás e o comando pode rodar de novo. Nunca imprime valores das
// linhas nem o texto dos documentos.
//
// Fica num módulo à parte para o pad não depender do SQLite.
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // driver "pgx"
	_ "modernc.org/sqlite"             // driver "sqlite", sem CGo
)

// travaEsquema é a mesma trava do pad (db.go): os dois nunca criam o esquema ao mesmo tempo.
const travaEsquema = 0x7061640002

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "uso: DATABASE_URL=postgres://... migrar-sqlite /copia/dos/dados /caminho/do/esquema.sql")
		os.Exit(2)
	}
	esquema, err := os.ReadFile(os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, "erro:", err)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	if err := migrar(ctx, os.Args[1], string(esquema), os.Getenv("DATABASE_URL"), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "erro:", err)
		os.Exit(1)
	}
}

// documento é um arquivo de docs/ que vira linha de textos.
type documento struct {
	nome       string
	corpo      []byte
	atualizado int64
}

// relatorio conta o que ficou de fora da pasta docs/, sem nomes.
type relatorio struct {
	foraDoPadrao int // não é <nome>.txt com nome válido (temporários .tmp-*, por exemplo)
	semLinha     int // fora de /publico e sem linha em docs: o pad não mostraria esse texto a ninguém
	semTexto     int // linha em docs sem arquivo: abre vazio, como antes
	publicos     int
}

func migrar(ctx context.Context, pasta, esquema, databaseURL string, saida io.Writer) error {
	if databaseURL == "" {
		return errors.New("DATABASE_URL é obrigatória")
	}
	banco := filepath.Join(pasta, "pad.db")
	if _, err := os.Stat(banco); err != nil {
		return err
	}
	origem, err := sql.Open("sqlite", "file:"+banco+"?_pragma=query_only(1)")
	if err != nil {
		return err
	}
	defer origem.Close()
	origem.SetMaxOpenConns(1)
	// tudo da origem numa transação só: um retrato único
	fonte, err := origem.BeginTx(ctx, nil) // query_only acima: só leitura
	if err != nil {
		return err
	}
	defer fonte.Rollback()
	if err := conferirOrigem(ctx, fonte); err != nil {
		return fmt.Errorf("origem: %w", err)
	}
	docs, rel, err := lerDocumentos(ctx, fonte, filepath.Join(pasta, "docs"))
	if err != nil {
		return fmt.Errorf("origem: %w", err)
	}

	destino, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return err
	}
	defer destino.Close()
	if _, err := destino.ExecContext(ctx, fmt.Sprintf("SELECT pg_advisory_xact_lock(%d);\n%s", travaEsquema, esquema)); err != nil {
		return fmt.Errorf("criando o esquema no destino: %w", err)
	}
	tx, err := destino.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := conferirVazio(ctx, tx); err != nil {
		return fmt.Errorf("destino: %w", err)
	}
	copiadas := map[string]int{}
	for _, t := range tabelas {
		n, err := copiarTabela(ctx, fonte, tx, t)
		if err != nil {
			return fmt.Errorf("copiando %s: %w", t.nome, err)
		}
		copiadas[t.nome] = n
	}
	for _, d := range docs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO textos (nome, corpo, atualizado) VALUES ($1, $2, $3)`,
			d.nome, d.corpo, d.atualizado); err != nil {
			return fmt.Errorf("copiando os textos: %w", err)
		}
	}
	for _, t := range tabelas {
		if t.identity {
			// o próximo id gerado vem depois do maior copiado
			q := `SELECT setval(pg_get_serial_sequence('` + t.nome + `', 'id'), COALESCE(MAX(id), 0) + 1, false) FROM ` + t.nome
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return fmt.Errorf("acertando a sequência de %s: %w", t.nome, err)
			}
		}
	}
	// a conferência roda dentro da mesma transação: se falhar, nada fica no destino
	for _, t := range tabelas {
		a, err := impressao(ctx, fonte, t, false)
		if err != nil {
			return err
		}
		b, err := impressao(ctx, tx, t, true)
		if err != nil {
			return err
		}
		if a != b {
			return fmt.Errorf("conferência de %s: as linhas no destino diferem da origem", t.nome)
		}
	}
	if err := conferirTextos(ctx, tx, docs); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	for _, t := range tabelas {
		fmt.Fprintf(saida, "%-14s %d linhas\n", t.nome, copiadas[t.nome])
	}
	fmt.Fprintf(saida, "%-14s %d documentos, %d deles em /publico\n", "textos", len(docs), rel.publicos)
	fmt.Fprintf(saida, "fora da cópia: %d arquivos fora do padrão, %d textos sem linha em docs; %d documentos sem texto (abrem vazios)\n",
		rel.foraDoPadrao, rel.semLinha, rel.semTexto)
	if err := maisRecentes(ctx, destino, saida); err != nil {
		return err
	}
	fmt.Fprintln(saida, "cópia conferida: as mesmas linhas nas duas pontas e cada texto igual ao arquivo")
	return nil
}

// consulta é o que se lê de um banco: *sql.Tx da origem ou do destino.
type consulta interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// conferirOrigem recusa um SQLite que não seja exatamente o esquema de tabelas.go, para nenhuma tabela ou
// coluna ficar para trás em silêncio, nem valor de tipo inesperado.
func conferirOrigem(ctx context.Context, db consulta) error {
	var ok string
	if err := db.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&ok); err != nil {
		return err
	}
	if ok != "ok" {
		return errors.New("o SQLite não passou no quick_check")
	}
	nomes, err := lerNomes(ctx, db, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return err
	}
	var esperadas []string
	for _, t := range tabelas {
		esperadas = append(esperadas, t.nome)
	}
	if err := mesmoConjunto("tabelas", nomes, esperadas); err != nil {
		return err
	}
	for _, t := range tabelas {
		cols, err := lerNomes(ctx, db, `SELECT name FROM pragma_table_info(?)`, t.nome)
		if err != nil {
			return err
		}
		var quer []string
		for _, c := range t.colunas {
			quer = append(quer, c.nome)
		}
		if err := mesmoConjunto("colunas de "+t.nome, cols, quer); err != nil {
			return err
		}
		for _, c := range t.colunas {
			ruim := map[tipo]string{
				inteiro:  `typeof(%s) <> 'integer'`,
				booleano: `typeof(%s) <> 'integer' OR %[1]s NOT IN (0, 1)`,
				texto:    `typeof(%s) <> 'text'`,
				binario:  `typeof(%s) NOT IN ('blob', 'text')`,
			}[c.tipo]
			var n int
			q := `SELECT COUNT(*) FROM ` + t.nome + ` WHERE ` + fmt.Sprintf(ruim, c.nome)
			if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return fmt.Errorf("%s.%s: %d valores de tipo inesperado", t.nome, c.nome, n)
			}
		}
	}
	return nil
}

// lerDocumentos lê os textos de raiz (a pasta docs/ do pad): <nome>.txt, de dono com linha em docs ou de /publico.
func lerDocumentos(ctx context.Context, db consulta, raiz string) ([]documento, relatorio, error) {
	var rel relatorio
	nomes, err := lerNomes(ctx, db, `SELECT name FROM docs`)
	if err != nil {
		return nil, rel, err
	}
	temLinha := map[string]bool{}
	for _, n := range nomes {
		temLinha[n] = true
	}
	if info, err := os.Stat(raiz); err != nil || !info.IsDir() {
		return nil, rel, fmt.Errorf("pasta de documentos %s: %v", raiz, err)
	}
	var docs []documento
	achados := map[string]bool{}
	err = filepath.WalkDir(raiz, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		r, err := filepath.Rel(raiz, p)
		if err != nil {
			return err
		}
		nome, ok := strings.CutSuffix(filepath.ToSlash(r), ".txt")
		if !d.Type().IsRegular() || !ok || checkDocName(nome) != nil {
			rel.foraDoPadrao++
			return nil
		}
		if !isPublico(nome) && !temLinha[nome] {
			rel.semLinha++
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		corpo, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if isPublico(nome) {
			rel.publicos++
		}
		achados[nome] = true
		docs = append(docs, documento{nome, corpo, info.ModTime().Unix()})
		return nil
	})
	if err != nil {
		return nil, rel, err
	}
	for _, n := range nomes {
		if !achados[n] {
			rel.semTexto++
		}
	}
	return docs, rel, nil
}

// conferirVazio exige o destino vazio. A chave dos visitantes que um pad já tenha criado sai: vale a do SQLite.
func conferirVazio(ctx context.Context, tx *sql.Tx) error {
	for _, t := range append(slices.Clone(tabelas), tabela{nome: "textos"}) {
		q := `SELECT COUNT(*) FROM ` + t.nome
		if t.nome == "secrets" {
			q += ` WHERE k <> 'visitor'`
		}
		var n int
		if err := tx.QueryRowContext(ctx, q).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%s já tem %d linhas: o destino precisa estar vazio", t.nome, n)
		}
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM secrets`)
	return err
}

func copiarTabela(ctx context.Context, fonte consulta, tx *sql.Tx, t tabela) (int, error) {
	rows, err := fonte.QueryContext(ctx, `SELECT `+t.lista()+` FROM `+t.nome)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	marcas := make([]string, len(t.colunas))
	for i := range marcas {
		marcas[i] = fmt.Sprintf("$%d", i+1)
	}
	ins, err := tx.PrepareContext(ctx, `INSERT INTO `+t.nome+` (`+t.lista()+`) VALUES (`+strings.Join(marcas, ", ")+`)`)
	if err != nil {
		return 0, err
	}
	defer ins.Close()
	n := 0
	for rows.Next() {
		vals, err := escanear(rows, len(t.colunas))
		if err != nil {
			return 0, err
		}
		for i, c := range t.colunas {
			if vals[i], err = paraPostgres(vals[i], c); err != nil {
				return 0, err
			}
		}
		if _, err := ins.ExecContext(ctx, vals...); err != nil {
			return 0, err
		}
		n++
	}
	return n, rows.Err()
}

func escanear(rows *sql.Rows, n int) ([]any, error) {
	vals := make([]any, n)
	ptrs := make([]any, n)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	return vals, rows.Scan(ptrs...)
}

// paraPostgres converte um valor do SQLite, já conferido por conferirOrigem, para a coluna c do Postgres.
func paraPostgres(v any, c coluna) (any, error) {
	switch c.tipo {
	case inteiro:
		if n, ok := v.(int64); ok {
			return n, nil
		}
	case booleano:
		if n, ok := v.(int64); ok && (n == 0 || n == 1) {
			return n == 1, nil
		}
	case texto:
		if s, ok := v.(string); ok {
			return s, nil
		}
	case binario:
		switch b := v.(type) {
		case []byte:
			return b, nil
		case string:
			return []byte(b), nil
		}
	}
	return nil, fmt.Errorf("coluna %s: valor de tipo %T", c.nome, v)
}

// impressao resume as linhas de t numa soma de verificação que não depende da ordem: o hash de cada linha,
// normalizada pelo tipo da coluna, e depois o hash da lista ordenada. Origem e destino têm de dar o mesmo.
func impressao(ctx context.Context, db consulta, t tabela, postgres bool) (string, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+t.lista()+` FROM `+t.nome)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var linhas []string
	for rows.Next() {
		vals, err := escanear(rows, len(t.colunas))
		if err != nil {
			return "", err
		}
		h := sha256.New()
		for i, c := range t.colunas {
			v := vals[i]
			if !postgres {
				if v, err = paraPostgres(v, c); err != nil {
					return "", err
				}
			}
			var campo []byte
			switch x := v.(type) {
			case int64:
				campo = fmt.Appendf(nil, "i%d", x)
			case bool:
				campo = fmt.Appendf(nil, "b%t", x)
			case string:
				campo = append([]byte("s"), x...)
			case []byte:
				campo = append([]byte("x"), x...)
			default:
				return "", fmt.Errorf("%s.%s: valor de tipo %T", t.nome, c.nome, v)
			}
			h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(campo))))
			h.Write(campo)
		}
		linhas = append(linhas, hex.EncodeToString(h.Sum(nil)))
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	slices.Sort(linhas)
	soma := sha256.Sum256([]byte(strings.Join(linhas, "\n")))
	return fmt.Sprintf("%d:%x", len(linhas), soma), nil
}

// conferirTextos relê cada texto gravado e compara o hash e a data com os do arquivo.
func conferirTextos(ctx context.Context, tx *sql.Tx, docs []documento) error {
	quer := map[string]documento{}
	for _, d := range docs {
		quer[d.nome] = d
	}
	rows, err := tx.QueryContext(ctx, `SELECT nome, sha256(corpo), atualizado FROM textos`)
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var nome string
		var hash []byte
		var em int64
		if err := rows.Scan(&nome, &hash, &em); err != nil {
			return err
		}
		d, ok := quer[nome]
		h := sha256.Sum256(d.corpo)
		if !ok || string(hash) != string(h[:]) || em != d.atualizado {
			return errors.New("conferência dos textos: um texto no destino difere do arquivo")
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if n != len(docs) {
		return fmt.Errorf("conferência dos textos: %d no destino, %d arquivos", n, len(docs))
	}
	return nil
}

// maisRecentes mostra quando foi a última atividade copiada: se a cópia perdeu o -wal, as datas ficam antigas.
func maisRecentes(ctx context.Context, db *sql.DB, saida io.Writer) error {
	for _, q := range [][2]string{
		{"documento editado", `SELECT MAX(atualizado) FROM textos`},
		{"mensagem", `SELECT MAX(em) FROM mcp_mensagens`},
		{"sessão vence", `SELECT MAX(expires) FROM sessions`},
	} {
		var em sql.NullInt64
		if err := db.QueryRowContext(ctx, q[1]).Scan(&em); err != nil {
			return err
		}
		quando := "nenhum"
		if em.Valid {
			quando = time.Unix(em.Int64, 0).UTC().Format("2006-01-02 15:04 UTC")
		}
		fmt.Fprintf(saida, "mais recente: %-18s %s\n", q[0], quando)
	}
	return nil
}

func lerNomes(ctx context.Context, db consulta, query string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func mesmoConjunto(o string, tem, quer []string) error {
	tem, quer = slices.Clone(tem), slices.Clone(quer)
	slices.Sort(tem)
	slices.Sort(quer)
	if !slices.Equal(tem, quer) {
		return fmt.Errorf("%s inesperadas: %v (este comando conhece %v)", o, tem, quer)
	}
	return nil
}
