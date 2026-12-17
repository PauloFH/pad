-- Esquema do SQLite do pad na última versão antes do Postgres (main.go até f5479fc), para os testes.
CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	hash BLOB NOT NULL,
	admin INTEGER NOT NULL DEFAULT 0);
-- used é flag e não FK: apagar quem usou o convite não pode reabri-lo
CREATE TABLE IF NOT EXISTS invites (
	token TEXT PRIMARY KEY,
	created_by INTEGER NOT NULL REFERENCES users ON DELETE CASCADE,
	expires INTEGER NOT NULL,
	used INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS groups (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE);
CREATE TABLE IF NOT EXISTS members (
	group_id INTEGER NOT NULL REFERENCES groups ON DELETE CASCADE,
	user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE,
	PRIMARY KEY (group_id, user_id));
CREATE TABLE IF NOT EXISTS sessions (
	token TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE,
	expires INTEGER NOT NULL);
-- sem CASCADE no dono: apagar usuário com documentos falha em vez de sumir com eles
CREATE TABLE IF NOT EXISTS docs (
	name TEXT PRIMARY KEY,
	owner_id INTEGER NOT NULL REFERENCES users,
	updated INTEGER NOT NULL,
	public INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS user_shares (
	doc TEXT NOT NULL REFERENCES docs ON DELETE CASCADE,
	user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE,
	PRIMARY KEY (doc, user_id));
CREATE TABLE IF NOT EXISTS group_shares (
	doc TEXT NOT NULL REFERENCES docs ON DELETE CASCADE,
	group_id INTEGER NOT NULL REFERENCES groups ON DELETE CASCADE,
	PRIMARY KEY (doc, group_id));
CREATE TABLE IF NOT EXISTS secrets (k TEXT PRIMARY KEY, v BLOB NOT NULL);
-- hash e não a chave: quem lê o banco não consegue se passar pela máquina
CREATE TABLE IF NOT EXISTS mcp_maquinas (
	id INTEGER PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE,
	nome TEXT NOT NULL,
	hash BLOB NOT NULL UNIQUE,
	criada INTEGER NOT NULL,
	vista INTEGER NOT NULL DEFAULT 0,
	UNIQUE (user_id, nome));
CREATE TABLE IF NOT EXISTS mcp_conversas (
	id INTEGER PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE,
	nome TEXT NOT NULL,
	criada INTEGER NOT NULL,
	UNIQUE (user_id, nome));
CREATE TABLE IF NOT EXISTS mcp_mensagens (
	id INTEGER PRIMARY KEY,
	conversa_id INTEGER NOT NULL REFERENCES mcp_conversas ON DELETE CASCADE,
	autor TEXT NOT NULL, rotulo TEXT NOT NULL, humano INTEGER NOT NULL,
	em INTEGER NOT NULL, texto TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS mcp_mensagens_conversa ON mcp_mensagens (conversa_id, id);
-- a lista de documentos (toda página) filtra por dono e por quem recebeu: sem eles o SQLite varre docs
CREATE INDEX IF NOT EXISTS docs_dono ON docs (owner_id);
CREATE INDEX IF NOT EXISTS user_shares_usuario ON user_shares (user_id);
CREATE INDEX IF NOT EXISTS members_usuario ON members (user_id);
-- o "lido" é por apelido do agente, não por pessoa: dois agentes da mesma pessoa leem separado
CREATE TABLE IF NOT EXISTS mcp_lido (
	conversa_id INTEGER NOT NULL REFERENCES mcp_conversas ON DELETE CASCADE,
	apelido TEXT NOT NULL, ate INTEGER NOT NULL,
	PRIMARY KEY (conversa_id, apelido));
