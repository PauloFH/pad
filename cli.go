package main

import (
	"bufio"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

const usage = `uso:
  pad                      inicia o servidor
  pad useradd NOME         cria usuário (senha pelo stdin)
  pad passwd NOME          troca a senha (senha pelo stdin), encerra as sessões e revoga as chaves de máquina
  pad userdel NOME         apaga usuário (falha se ele ainda for dono de documentos)
  pad apagar-tudo NOME     apaga o usuário e tudo dele: documentos, máquinas e conversas (com o pad parado)
  pad admin NOME           torna o usuário administrador (pode gerar convites em /_convite)
  pad groupadd GRUPO       cria grupo
  pad groupdel GRUPO       apaga grupo
  pad join GRUPO NOME      põe o usuário no grupo
  pad leave GRUPO NOME     tira o usuário do grupo
  pad list                 lista usuários e seus grupos`

func runCLI(app *app, args []string, stdin io.Reader) error {
	db := app.db
	arity := map[string]int{"apagar-tudo": 1, "useradd": 1, "passwd": 1, "userdel": 1, "admin": 1, "groupadd": 1, "groupdel": 1, "join": 2, "leave": 2, "list": 0}
	if n, ok := arity[args[0]]; !ok || len(args)-1 != n {
		return errors.New(usage)
	}
	a := args[1:]
	switch args[0] {
	case "apagar-tudo":
		return apagarTudoCLI(app, a[0], stdin)
	case "useradd", "passwd":
		if err := checkUserName(a[0]); args[0] == "useradd" && err != nil {
			return err
		}
		hash, err := readPassword(stdin)
		if err != nil {
			return err
		}
		if args[0] == "useradd" {
			return exec1(db, `INSERT INTO users (name, hash) VALUES ($1, $2)`, a[0], hash)
		}
		if err := exec1(db, `UPDATE users SET hash = $1 WHERE name = $2`, hash, a[0]); err != nil {
			return err
		}
		// troca de senha é a resposta a uma conta invadida: quem entrou pode ter criado uma chave de máquina
		for _, q := range []string{
			`DELETE FROM sessions WHERE user_id = (SELECT id FROM users WHERE name = $1)`,
			`DELETE FROM mcp_maquinas WHERE user_id = (SELECT id FROM users WHERE name = $1)`,
		} {
			if _, err := db.Exec(q, a[0]); err != nil {
				return err
			}
		}
		return nil
	case "userdel":
		return exec1(db, `DELETE FROM users WHERE name = $1`, a[0])
	case "admin":
		return exec1(db, `UPDATE users SET admin = true WHERE name = $1`, a[0])
	case "groupadd":
		return exec1(db, `INSERT INTO groups (name) VALUES ($1)`, a[0])
	case "groupdel":
		return exec1(db, `DELETE FROM groups WHERE name = $1`, a[0])
	case "join":
		return exec1(db, `INSERT INTO members (group_id, user_id) SELECT g.id, u.id FROM groups g, users u
			WHERE g.name = $1 AND u.name = $2 ON CONFLICT DO NOTHING`, a[0], a[1])
	case "leave":
		return exec1(db, `DELETE FROM members WHERE group_id = (SELECT id FROM groups WHERE name = $1)
			AND user_id = (SELECT id FROM users WHERE name = $2)`, a[0], a[1])
	}
	lines, err := names(db, `SELECT u.name || COALESCE(': ' || string_agg(g.name, ', ' ORDER BY g.name), '') FROM users u
		LEFT JOIN members m ON m.user_id = u.id LEFT JOIN groups g ON g.id = m.group_id
		GROUP BY u.id ORDER BY u.name`)
	if err != nil {
		return err
	}
	fmt.Println(strings.Join(lines, "\n"))
	return nil
}

// exec1 exige que exatamente uma linha mude, para nome digitado errado não passar calado.
func exec1(db *sql.DB, q string, args ...any) error {
	res, err := db.Exec(q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("nada mudou: confira os nomes (ou o usuário já está no grupo)")
	}
	return nil
}

func readPassword(r io.Reader) ([]byte, error) {
	fmt.Fprint(os.Stderr, "senha: ")
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && line == "" {
		return nil, err
	}
	p := strings.TrimRight(line, "\r\n")
	if err := checkPassword(p); err != nil {
		return nil, err
	}
	return bcrypt.GenerateFromPassword([]byte(p), bcrypt.DefaultCost)
}
