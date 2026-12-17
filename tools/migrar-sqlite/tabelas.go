package main

import (
	"fmt"
	"regexp"
	"strings"
)

// tipo é como uma coluna do SQLite antigo vira coluna do Postgres.
type tipo int

const (
	inteiro  tipo = iota // INTEGER -> BIGINT
	booleano             // INTEGER 0/1 -> BOOLEAN
	texto                // TEXT -> TEXT
	binario              // BLOB -> BYTEA
)

type coluna struct {
	nome string
	tipo tipo
}

type tabela struct {
	nome     string
	colunas  []coluna
	identity bool // id gerado pelo banco: a sequência anda até o maior id copiado
}

// tabelas é o esquema do SQLite da última versão do pad antes do Postgres, na ordem em que as chaves
// estrangeiras deixam copiar. Os nomes e as colunas são os mesmos no esquema.sql do pad.
var tabelas = []tabela{
	{"users", cols("id", inteiro, "name", texto, "hash", binario, "admin", booleano), true},
	{"groups", cols("id", inteiro, "name", texto), true},
	{"members", cols("group_id", inteiro, "user_id", inteiro), false},
	{"invites", cols("token", texto, "created_by", inteiro, "expires", inteiro, "used", booleano), false},
	{"sessions", cols("token", texto, "user_id", inteiro, "expires", inteiro), false},
	{"docs", cols("name", texto, "owner_id", inteiro, "updated", inteiro, "public", booleano), false},
	{"user_shares", cols("doc", texto, "user_id", inteiro), false},
	{"group_shares", cols("doc", texto, "group_id", inteiro), false},
	{"secrets", cols("k", texto, "v", binario), false},
	{"mcp_maquinas", cols("id", inteiro, "user_id", inteiro, "nome", texto, "hash", binario, "criada", inteiro, "vista", inteiro), true},
	{"mcp_conversas", cols("id", inteiro, "user_id", inteiro, "nome", texto, "criada", inteiro), true},
	{"mcp_mensagens", cols("id", inteiro, "conversa_id", inteiro, "autor", texto, "rotulo", texto, "humano", booleano,
		"em", inteiro, "texto", texto), true},
	{"mcp_lido", cols("conversa_id", inteiro, "apelido", texto, "ate", inteiro), false},
}

func cols(pares ...any) []coluna {
	var cs []coluna
	for i := 0; i < len(pares); i += 2 {
		cs = append(cs, coluna{pares[i].(string), pares[i+1].(tipo)})
	}
	return cs
}

func (t tabela) lista() string {
	nomes := make([]string, len(t.colunas))
	for i, c := range t.colunas {
		nomes[i] = c.nome
	}
	return strings.Join(nomes, ", ")
}

// As regras de nome de documento do pad (checkDocName e isPublico, em main.go): um arquivo fora delas
// não é documento, e fica de fora da cópia.
var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*(/[A-Za-z0-9_-]+)*$`)

const (
	maxDepth = 5
	publico  = "publico"
)

func checkDocName(name string) error {
	if len(name) > 200 || !validName.MatchString(name) || strings.Count(name, "/") > maxDepth {
		return fmt.Errorf("nome de documento inválido")
	}
	return nil
}

func isPublico(name string) bool { return name == publico || strings.HasPrefix(name, publico+"/") }
