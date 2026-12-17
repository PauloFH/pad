package main

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

const maxMensagem = 64 << 10

type mensagem struct {
	ID            int64
	Autor, Rotulo string // Autor (apelido ou login) é a chave do "outro autor"; Rotulo é o que aparece
	Humano        bool
	Em            time.Time
	Texto         string
}

type conversaRow struct {
	Nome, UltimoRotulo string
	UltimaEm           time.Time
	NaoLidas           int
}

var (
	errConversaExiste = falha("já existe uma conversa com esse nome")
	errSemConversa    = falha("conversa não encontrada")
	errMsgGrande      = falha("mensagem passa de " + tamanho(maxMensagem))
	errMsgVazia       = falha("mensagem vazia")
	errMsgNul         = falha("mensagem com caractere nulo")
	errNomeInvalido   = falha("nome inválido (use minúsculas, números, - e _)")
)

type consulta interface {
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
	Exec(query string, args ...any) (sql.Result, error)
}

// Travas da conversa, para conversaID numa transação. Os ids das mensagens saem de uma sequência e, entre
// transações, podem confirmar fora de ordem: sem trava, uma mensagem de id menor confirmada depois de outra
// ficaria atrás de um lido que já passou dela, e o agente nunca a receberia. Quem grava e quem lê e marca o
// lido pegam a conversa FOR UPDATE: nenhuma gravação confirma entre a leitura e o lido, cada mensagem nova tem
// id maior que todas as já confirmadas na conversa, e duas leituras juntas do mesmo apelido não recebem as
// mesmas mensagens (no SQLite, a transação de escritor único fazia isso).
const (
	semTrava   = ""
	paraLer    = " FOR UPDATE"
	paraGravar = " FOR UPDATE"
)

// conversaID normaliza o nome e acha a conversa do usuário, com a trava pedida (semTrava fora de transação).
func conversaID(q consulta, uid int64, nome, trava string) (int64, error) {
	nome, ok := curto(nome)
	if !ok {
		return 0, errNomeInvalido
	}
	var id int64
	err := q.QueryRow(`SELECT id FROM mcp_conversas WHERE user_id = $1 AND nome = $2`+trava, uid, nome).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errSemConversa
	}
	return id, err
}

func validarMensagem(m mensagem) error {
	if strings.TrimSpace(m.Texto) == "" {
		return errMsgVazia
	}
	if len(m.Texto) > maxMensagem {
		return errMsgGrande
	}
	if strings.ContainsRune(m.Texto, 0) { // o TEXT do PostgreSQL não guarda NUL
		return errMsgNul
	}
	return nil
}

// inserirMensagem grava m em cid, que quem chama já travou paraGravar (ou acabou de criar, na mesma transação).
func inserirMensagem(q consulta, cid int64, m mensagem) (int64, error) {
	var id int64
	err := q.QueryRow(`INSERT INTO mcp_mensagens (conversa_id, autor, rotulo, humano, em, texto)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, cid, m.Autor, m.Rotulo, m.Humano, time.Now().Unix(), m.Texto).Scan(&id)
	return id, err
}

func (a *app) criarConversa(uid int64, nome string, autor mensagem) error {
	nome, ok := curto(nome)
	if !ok {
		return errNomeInvalido
	}
	if err := validarMensagem(autor); err != nil {
		return err
	}
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cid int64
	err = tx.QueryRow(`INSERT INTO mcp_conversas (user_id, nome, criada) VALUES ($1, $2, $3)
		ON CONFLICT (user_id, nome) DO NOTHING RETURNING id`, uid, nome, time.Now().Unix()).Scan(&cid)
	if errors.Is(err, sql.ErrNoRows) {
		return errConversaExiste
	}
	if err != nil {
		return err
	}
	if _, err := inserirMensagem(tx, cid, autor); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	a.mcp.avisar()
	return nil
}

func (a *app) enviarMensagem(uid int64, conversa string, m mensagem) (int64, error) {
	if err := validarMensagem(m); err != nil {
		return 0, err
	}
	tx, err := a.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	cid, err := conversaID(tx, uid, conversa, paraGravar)
	if err != nil {
		return 0, err
	}
	id, err := inserirMensagem(tx, cid, m)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	a.mcp.avisar()
	return id, nil
}

// lerMensagens devolve as mensagens com id > depois, e só as de outros autores se outrosDe não for vazio.
func lerMensagens(q consulta, cid, depois int64, outrosDe string) ([]mensagem, error) {
	return escanear(q.Query(`SELECT id, autor, rotulo, humano, em, texto FROM mcp_mensagens
		WHERE conversa_id = $1 AND id > $2 AND autor <> $3 ORDER BY id`, cid, depois, outrosDe))
}

// mensagensAntes devolve as n mensagens anteriores a antes (0: as mais recentes), em ordem, e se há outras mais antigas.
// É a página do chat no navegador: uma conversa longa não chega inteira de uma vez.
func (a *app) mensagensAntes(uid int64, conversa string, antes int64, n int) ([]mensagem, bool, error) {
	cid, err := conversaID(a.db, uid, conversa, semTrava)
	if err != nil {
		return nil, false, err
	}
	if antes <= 0 {
		antes = math.MaxInt64
	}
	ms, err := escanear(a.db.Query(`SELECT id, autor, rotulo, humano, em, texto FROM mcp_mensagens
		WHERE conversa_id = $1 AND id < $2 ORDER BY id DESC LIMIT $3`, cid, antes, n+1))
	mais := len(ms) > n
	if mais {
		ms = ms[:n]
	}
	slices.Reverse(ms)
	return ms, mais, err
}

func escanear(rows *sql.Rows, err error) ([]mensagem, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ms []mensagem
	for rows.Next() {
		var m mensagem
		var em int64
		if err := rows.Scan(&m.ID, &m.Autor, &m.Rotulo, &m.Humano, &em, &m.Texto); err != nil {
			return nil, err
		}
		m.Em = time.Unix(em, 0)
		ms = append(ms, m)
	}
	return ms, rows.Err()
}

// mensagens é para o navegador e só lê; o lido da pessoa o chatMsgs grava à parte, com lidoPor.
func (a *app) mensagens(uid int64, conversa string, depois int64) ([]mensagem, error) {
	cid, err := conversaID(a.db, uid, conversa, semTrava)
	if err != nil {
		return nil, err
	}
	return lerMensagens(a.db, cid, depois, "")
}

// lidoPor põe em dia o lido de quem leu pelo navegador até ate, a última mensagem que ele recebeu: uma que
// chegou depois continua não lida. É pelo login, que o apresentar nunca dá a um agente.
func (a *app) lidoPor(uid int64, conversa, login string, ate int64) error {
	cid, err := conversaID(a.db, uid, conversa, semTrava)
	if err != nil {
		return err
	}
	_, err = a.db.Exec(`INSERT INTO mcp_lido (conversa_id, apelido, ate) VALUES ($1, $2, $3)
		ON CONFLICT (conversa_id, apelido) DO UPDATE SET ate = GREATEST(mcp_lido.ate, excluded.ate)`, cid, login, ate)
	return err
}

// marcarLido leva o lido do apelido até a última mensagem confirmada; nunca volta atrás. Quem chama segura a
// conversa paraLer: nenhuma mensagem confirma entre a leitura e esta marca.
func marcarLido(q consulta, cid int64, apelido string) error {
	_, err := q.Exec(`INSERT INTO mcp_lido (conversa_id, apelido, ate)
		VALUES ($1, $2, (SELECT COALESCE(MAX(id), 0) FROM mcp_mensagens WHERE conversa_id = $1))
		ON CONFLICT (conversa_id, apelido) DO UPDATE SET ate = GREATEST(mcp_lido.ate, excluded.ate)`, cid, apelido)
	return err
}

// desde é o ponto a partir do qual há novidade para o apelido ($1): o que ele já leu
// ou, se nunca leu, a última fala dele (quem acabou de entrar não recebe o histórico).
const desdeSQL = `COALESCE(
	(SELECT ate FROM mcp_lido WHERE conversa_id = c.id AND apelido = $1),
	(SELECT MAX(id) FROM mcp_mensagens WHERE conversa_id = c.id AND autor = $1), 0)`

// lerConversa e novidades amarram a transação ao ctx: numa chamada cancelada o Commit recusa e o lido não é gravado.
func (a *app) lerConversa(ctx context.Context, uid int64, conversa, apelido string, tudo bool) ([]mensagem, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	cid, err := conversaID(tx, uid, conversa, paraLer)
	if err != nil {
		return nil, err
	}
	var ate int64
	err = tx.QueryRow(`SELECT ate FROM mcp_lido WHERE conversa_id = $1 AND apelido = $2`, cid, apelido).Scan(&ate)
	if errors.Is(err, sql.ErrNoRows) {
		tudo = true
	} else if err != nil {
		return nil, err
	}
	var ms []mensagem
	if tudo {
		ms, err = lerMensagens(tx, cid, 0, "")
	} else {
		ms, err = lerMensagens(tx, cid, ate, apelido)
	}
	if err != nil {
		return nil, err
	}
	if err := marcarLido(tx, cid, apelido); err != nil {
		return nil, err
	}
	return ms, tx.Commit()
}

func (a *app) novidades(ctx context.Context, uid int64, conversas []string, apelido string) (map[string][]mensagem, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	ids := map[string]int64{} // nome -> id
	if len(conversas) == 0 {
		rows, err := tx.Query(`SELECT nome, id FROM mcp_conversas WHERE user_id = $1`, uid)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var nome string
			var id int64
			if err := rows.Scan(&nome, &id); err != nil {
				rows.Close()
				return nil, err
			}
			ids[nome] = id
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	for _, nome := range conversas {
		id, err := conversaID(tx, uid, nome, semTrava)
		if err != nil {
			return nil, err
		}
		nome, _ = curto(nome)
		ids[nome] = id
	}
	// em ordem de id: duas chamadas juntas do mesmo apelido pegam as linhas do lido na mesma ordem, sem impasse
	nomes := slices.SortedFunc(maps.Keys(ids), func(x, y string) int { return cmp.Compare(ids[x], ids[y]) })
	out := map[string][]mensagem{}
	for _, nome := range nomes {
		cid := ids[nome]
		var desde int64
		// a trava também confirma que a conversa ainda existe; apagada no meio, sai da resposta
		err := tx.QueryRow(`SELECT `+desdeSQL+` FROM mcp_conversas c WHERE c.id = $2`+paraLer, apelido, cid).Scan(&desde)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		ms, err := lerMensagens(tx, cid, desde, apelido)
		if err != nil {
			return nil, err
		}
		if len(ms) == 0 {
			continue
		}
		if err := marcarLido(tx, cid, apelido); err != nil {
			return nil, err
		}
		out[nome] = ms
	}
	return out, tx.Commit()
}

func (a *app) listarConversas(uid int64, apelido string) ([]conversaRow, error) {
	rows, err := a.db.Query(`SELECT c.nome, u.rotulo, u.em,
		(SELECT COUNT(*) FROM mcp_mensagens WHERE conversa_id = c.id AND autor <> $1 AND id > `+desdeSQL+`)
		FROM mcp_conversas c
		JOIN mcp_mensagens u ON u.id = (SELECT MAX(id) FROM mcp_mensagens WHERE conversa_id = c.id)
		WHERE c.user_id = $2 ORDER BY u.id DESC`, apelido, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cs []conversaRow
	for rows.Next() {
		var c conversaRow
		var em int64
		if err := rows.Scan(&c.Nome, &c.UltimoRotulo, &em, &c.NaoLidas); err != nil {
			return nil, err
		}
		c.UltimaEm = time.Unix(em, 0)
		cs = append(cs, c)
	}
	return cs, rows.Err()
}

func (a *app) apagarConversa(uid int64, nome string) error {
	nome, ok := curto(nome)
	if !ok {
		return errNomeInvalido
	}
	res, err := a.db.Exec(`DELETE FROM mcp_conversas WHERE user_id = $1 AND nome = $2`, uid, nome)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errSemConversa
	}
	return nil
}
