package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Connection struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Driver   string `json:"driver"`
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	User     string `json:"user,omitempty"`
	Password string `json:"password,omitempty"`
	Database string `json:"database,omitempty"`
	DSN      string `json:"dsn,omitempty"`
	ReadOnly bool   `json:"readOnly"`
	Color    string `json:"color,omitempty"`
	// Tags label a connection for humans and for the AI assistant, e.g. ["QRGW","UAT"].
	Tags []string `json:"tags"`
	// DashboardURL is the OpenSearch Dashboards base URL used to build "open this query" links.
	DashboardURL string    `json:"dashboardUrl,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

type HistoryEntry struct {
	ID           int64     `json:"id"`
	ConnectionID string    `json:"connectionId"`
	SQL          string    `json:"sql"`
	OK           bool      `json:"ok"`
	Error        string    `json:"error,omitempty"`
	RowCount     int       `json:"rowCount"`
	DurationMS   int64     `json:"durationMs"`
	Source       string    `json:"source"`
	CreatedAt    time.Time `json:"createdAt"`
}

type SavedQuery struct {
	ID           int64     `json:"id"`
	ConnectionID string    `json:"connectionId,omitempty"`
	Name         string    `json:"name"`
	SQL          string    `json:"sql"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// Migration is one captured schema change (Flyway-style), versioned per connection.
type Migration struct {
	ID           int64     `json:"id"`
	ConnectionID string    `json:"connectionId"`
	Version      int       `json:"version"`
	Description  string    `json:"description"`
	SQL          string    `json:"sql"`
	Driver       string    `json:"driver"`
	Checksum     string    `json:"checksum"`
	Source       string    `json:"source"` // ui | mcp | manual | applied:<fromConnectionId>
	CreatedAt    time.Time `json:"createdAt"`
}

// ChatThread is one AI conversation; KiroSessionID lets follow-up turns resume the CLI session.
type ChatThread struct {
	ID            int64  `json:"id"`
	Title         string `json:"title"`
	ConnectionID  string `json:"connectionId,omitempty"`
	KiroSessionID string `json:"kiroSessionId,omitempty"`
	// QHistory is the Kiro/Q conversation history for the direct transport (JSON array).
	QHistory  string    `json:"-"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type ChatMessage struct {
	ID        int64     `json:"id"`
	ThreadID  int64     `json:"threadId"`
	Role      string    `json:"role"` // user | assistant
	Content   string    `json:"content"`
	Events    string    `json:"events,omitempty"` // JSON array of tool events for assistant turns
	CreatedAt time.Time `json:"createdAt"`
}

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS connections (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  driver TEXT NOT NULL,
  host TEXT,
  port INTEGER,
  user TEXT,
  password TEXT,
  database_name TEXT,
  dsn TEXT,
  read_only INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS query_history (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  connection_id TEXT NOT NULL,
  sql_text TEXT NOT NULL,
  ok INTEGER NOT NULL,
  error TEXT,
  row_count INTEGER NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  source TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_history_created ON query_history(created_at DESC);
CREATE TABLE IF NOT EXISTS settings (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS migrations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  connection_id TEXT NOT NULL,
  version INTEGER NOT NULL,
  description TEXT NOT NULL,
  sql_text TEXT NOT NULL,
  driver TEXT NOT NULL,
  checksum TEXT NOT NULL,
  source TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE(connection_id, version)
);
CREATE TABLE IF NOT EXISTS chat_threads (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  title TEXT NOT NULL,
  connection_id TEXT,
  kiro_session_id TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS chat_messages (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  thread_id INTEGER NOT NULL REFERENCES chat_threads(id) ON DELETE CASCADE,
  role TEXT NOT NULL,
  content TEXT NOT NULL,
  events TEXT,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_chat_messages_thread ON chat_messages(thread_id, id);
CREATE TABLE IF NOT EXISTS snippets (
  id TEXT PRIMARY KEY,
  text TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS saved_queries (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  connection_id TEXT,
  name TEXT NOT NULL,
  sql_text TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
`)
	if err != nil {
		return err
	}
	if err := s.addColumnIfMissing("connections", "color", "TEXT"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("connections", "tags", "TEXT"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("connections", "dashboard_url", "TEXT"); err != nil {
		return err
	}
	return s.addColumnIfMissing("chat_threads", "q_history", "TEXT")
}

// addColumnIfMissing is the only migration mechanism: schema changes must be additive.
func (s *Store) addColumnIfMissing(table, column, typ string) error {
	rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if strings.EqualFold(name, column) {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = s.db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, column, typ))
	return err
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "cnn_" + hex.EncodeToString(b)
}

func (s *Store) ListConnections() ([]Connection, error) {
	rows, err := s.db.Query(`SELECT id,name,driver,host,port,user,password,database_name,dsn,read_only,color,tags,dashboard_url,created_at,updated_at FROM connections ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Connection{}
	for rows.Next() {
		c, err := scanConn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) GetConnection(id string) (Connection, error) {
	row := s.db.QueryRow(`SELECT id,name,driver,host,port,user,password,database_name,dsn,read_only,color,tags,dashboard_url,created_at,updated_at FROM connections WHERE id=?`, id)
	return scanConn(row)
}

func (s *Store) UpsertConnection(c Connection) (Connection, error) {
	now := time.Now().UTC()
	if strings.TrimSpace(c.ID) == "" {
		c.ID = newID()
		c.CreatedAt = now
	} else if existing, err := s.GetConnection(c.ID); err == nil {
		c.CreatedAt = existing.CreatedAt
		if c.Password == "" {
			c.Password = existing.Password
		}
	} else {
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	c.Name = strings.TrimSpace(c.Name)
	c.Driver = strings.ToLower(strings.TrimSpace(c.Driver))
	if c.Name == "" {
		return Connection{}, fmt.Errorf("name is required")
	}
	if !validDriver(c.Driver) {
		return Connection{}, fmt.Errorf("unsupported driver %q", c.Driver)
	}
	c.Tags = NormalizeTags(c.Tags)
	c.DashboardURL = strings.TrimRight(strings.TrimSpace(c.DashboardURL), "/")
	if c.DashboardURL != "" && !strings.HasPrefix(c.DashboardURL, "http://") && !strings.HasPrefix(c.DashboardURL, "https://") {
		return Connection{}, fmt.Errorf("dashboard URL must start with http:// or https://")
	}
	c.Color = strings.ToLower(strings.TrimSpace(c.Color))
	if c.Color != "" && !validColor(c.Color) {
		return Connection{}, fmt.Errorf("color must be a hex value like #3b82f6")
	}
	_, err := s.db.Exec(`
INSERT INTO connections(id,name,driver,host,port,user,password,database_name,dsn,read_only,color,tags,dashboard_url,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
  name=excluded.name, driver=excluded.driver, host=excluded.host, port=excluded.port,
  user=excluded.user, password=excluded.password, database_name=excluded.database_name,
  dsn=excluded.dsn, read_only=excluded.read_only, color=excluded.color, tags=excluded.tags,
  dashboard_url=excluded.dashboard_url, updated_at=excluded.updated_at
`, c.ID, c.Name, c.Driver, c.Host, c.Port, c.User, c.Password, c.Database, c.DSN, boolToInt(c.ReadOnly), c.Color, strings.Join(c.Tags, ","), c.DashboardURL,
		c.CreatedAt.Format(time.RFC3339Nano), c.UpdatedAt.Format(time.RFC3339Nano))
	return c, err
}

func (s *Store) DeleteConnection(id string) error {
	_, err := s.db.Exec(`DELETE FROM connections WHERE id=?`, id)
	return err
}

func (s *Store) AddHistory(h HistoryEntry) error {
	if h.CreatedAt.IsZero() {
		h.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.Exec(`INSERT INTO query_history(connection_id,sql_text,ok,error,row_count,duration_ms,source,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		h.ConnectionID, h.SQL, boolToInt(h.OK), h.Error, h.RowCount, h.DurationMS, h.Source, h.CreatedAt.Format(time.RFC3339Nano))
	return err
}

func (s *Store) ListHistory(limit int) ([]HistoryEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT id,connection_id,sql_text,ok,error,row_count,duration_ms,source,created_at FROM query_history ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HistoryEntry{}
	for rows.Next() {
		var h HistoryEntry
		var created string
		var okInt int
		if err := rows.Scan(&h.ID, &h.ConnectionID, &h.SQL, &okInt, &h.Error, &h.RowCount, &h.DurationMS, &h.Source, &created); err != nil {
			return nil, err
		}
		h.OK = okInt == 1
		h.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Store) ListSavedQueries() ([]SavedQuery, error) {
	rows, err := s.db.Query(`SELECT id,connection_id,name,sql_text,created_at,updated_at FROM saved_queries ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SavedQuery{}
	for rows.Next() {
		var q SavedQuery
		var conn sql.NullString
		var created, updated string
		if err := rows.Scan(&q.ID, &conn, &q.Name, &q.SQL, &created, &updated); err != nil {
			return nil, err
		}
		q.ConnectionID = conn.String
		q.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		q.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
		out = append(out, q)
	}
	return out, rows.Err()
}

func (s *Store) SaveQuery(q SavedQuery) (SavedQuery, error) {
	q.Name = strings.TrimSpace(q.Name)
	if q.Name == "" {
		return SavedQuery{}, fmt.Errorf("name is required")
	}
	if strings.TrimSpace(q.SQL) == "" {
		return SavedQuery{}, fmt.Errorf("sql is required")
	}
	now := time.Now().UTC()
	q.UpdatedAt = now
	if q.ID == 0 {
		q.CreatedAt = now
		res, err := s.db.Exec(`INSERT INTO saved_queries(connection_id,name,sql_text,created_at,updated_at) VALUES(?,?,?,?,?)`,
			q.ConnectionID, q.Name, q.SQL, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
		if err != nil {
			return SavedQuery{}, err
		}
		q.ID, _ = res.LastInsertId()
		return q, nil
	}
	_, err := s.db.Exec(`UPDATE saved_queries SET connection_id=?, name=?, sql_text=?, updated_at=? WHERE id=?`,
		q.ConnectionID, q.Name, q.SQL, now.Format(time.RFC3339Nano), q.ID)
	return q, err
}

func (s *Store) DeleteSavedQuery(id int64) error {
	_, err := s.db.Exec(`DELETE FROM saved_queries WHERE id=?`, id)
	return err
}

// ---- settings ----

func (s *Store) GetSetting(key, def string) string {
	var v string
	if err := s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v); err != nil {
		return def
	}
	return v
}

func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (s *Store) AllSettings() (map[string]string, error) {
	rows, err := s.db.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// ---- migrations ----

func Checksum(sqlText string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(sqlText)))
	return hex.EncodeToString(sum[:8])
}

// AddMigration appends a migration with the next version for the connection.
// Consecutive identical statements (same checksum as the latest) are not duplicated.
func (s *Store) AddMigration(m Migration) (Migration, error) {
	m.SQL = strings.TrimSpace(m.SQL)
	if m.SQL == "" {
		return Migration{}, fmt.Errorf("sql is required")
	}
	m.Description = sanitizeDescription(m.Description)
	if m.Description == "" {
		m.Description = "migration"
	}
	m.Checksum = Checksum(m.SQL)
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Migration{}, err
	}
	defer tx.Rollback()
	var lastSum sql.NullString
	var lastVer sql.NullInt64
	_ = tx.QueryRow(`SELECT checksum, version FROM migrations WHERE connection_id=? ORDER BY version DESC LIMIT 1`, m.ConnectionID).Scan(&lastSum, &lastVer)
	if lastSum.Valid && lastSum.String == m.Checksum && m.Source != "manual" {
		// Re-running the same DDL (e.g. CREATE TABLE IF NOT EXISTS) should not add a new version.
		return s.GetMigrationByVersion(m.ConnectionID, int(lastVer.Int64))
	}
	m.Version = int(lastVer.Int64) + 1
	res, err := tx.Exec(`INSERT INTO migrations(connection_id,version,description,sql_text,driver,checksum,source,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		m.ConnectionID, m.Version, m.Description, m.SQL, m.Driver, m.Checksum, m.Source, m.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return Migration{}, err
	}
	m.ID, _ = res.LastInsertId()
	return m, tx.Commit()
}

func (s *Store) GetMigrationByVersion(connID string, version int) (Migration, error) {
	row := s.db.QueryRow(`SELECT id,connection_id,version,description,sql_text,driver,checksum,source,created_at FROM migrations WHERE connection_id=? AND version=?`, connID, version)
	return scanMigration(row)
}

func (s *Store) GetMigration(id int64) (Migration, error) {
	row := s.db.QueryRow(`SELECT id,connection_id,version,description,sql_text,driver,checksum,source,created_at FROM migrations WHERE id=?`, id)
	return scanMigration(row)
}

func (s *Store) ListMigrations(connID string) ([]Migration, error) {
	rows, err := s.db.Query(`SELECT id,connection_id,version,description,sql_text,driver,checksum,source,created_at FROM migrations WHERE connection_id=? ORDER BY version`, connID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Migration{}
	for rows.Next() {
		m, err := scanMigration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// UpdateMigration edits description and/or SQL; the checksum follows the SQL.
func (s *Store) UpdateMigration(id int64, description, sqlText string) (Migration, error) {
	m, err := s.GetMigration(id)
	if err != nil {
		return Migration{}, err
	}
	if d := sanitizeDescription(description); d != "" {
		m.Description = d
	}
	if t := strings.TrimSpace(sqlText); t != "" {
		m.SQL = t
		m.Checksum = Checksum(t)
	}
	_, err = s.db.Exec(`UPDATE migrations SET description=?, sql_text=?, checksum=? WHERE id=?`, m.Description, m.SQL, m.Checksum, id)
	return m, err
}

// DeleteMigration removes one entry and renumbers the connection's versions to stay contiguous.
func (s *Store) DeleteMigration(id int64) error {
	m, err := s.GetMigration(id)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM migrations WHERE id=?`, id); err != nil {
		return err
	}
	// Shift later versions down one at a time from the lowest to respect the UNIQUE constraint.
	rows, err := tx.Query(`SELECT id FROM migrations WHERE connection_id=? AND version>? ORDER BY version`, m.ConnectionID, m.Version)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var i int64
		if err := rows.Scan(&i); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, i)
	}
	rows.Close()
	for _, i := range ids {
		if _, err := tx.Exec(`UPDATE migrations SET version=version-1 WHERE id=?`, i); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SafeFileName reduces a display name to something safe in a download filename.
func SafeFileName(name string) string {
	out := sanitizeDescription(name)
	if out == "" {
		return "connection"
	}
	return out
}

func sanitizeDescription(d string) string {
	d = strings.TrimSpace(strings.ToLower(d))
	var b strings.Builder
	lastUnderscore := false
	for _, r := range d {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastUnderscore = false
		default:
			if !lastUnderscore && b.Len() > 0 {
				b.WriteByte('_')
				lastUnderscore = true
			}
		}
	}
	out := strings.Trim(b.String(), "_")
	if len(out) > 80 {
		out = strings.Trim(out[:80], "_")
	}
	return out
}

func scanMigration(sc scanner) (Migration, error) {
	var m Migration
	var created string
	if err := sc.Scan(&m.ID, &m.ConnectionID, &m.Version, &m.Description, &m.SQL, &m.Driver, &m.Checksum, &m.Source, &created); err != nil {
		return Migration{}, err
	}
	m.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	return m, nil
}

// ---- chat ----

func (s *Store) CreateChatThread(title, connID string) (ChatThread, error) {
	now := time.Now().UTC()
	title = strings.TrimSpace(title)
	if title == "" {
		title = "New chat"
	}
	res, err := s.db.Exec(`INSERT INTO chat_threads(title,connection_id,kiro_session_id,created_at,updated_at) VALUES(?,?,?,?,?)`,
		title, connID, "", now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	if err != nil {
		return ChatThread{}, err
	}
	id, _ := res.LastInsertId()
	return ChatThread{ID: id, Title: title, ConnectionID: connID, CreatedAt: now, UpdatedAt: now}, nil
}

func (s *Store) ListChatThreads() ([]ChatThread, error) {
	rows, err := s.db.Query(`SELECT id,title,connection_id,kiro_session_id,q_history,created_at,updated_at FROM chat_threads ORDER BY updated_at DESC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ChatThread{}
	for rows.Next() {
		t, err := scanThread(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) GetChatThread(id int64) (ChatThread, error) {
	return scanThread(s.db.QueryRow(`SELECT id,title,connection_id,kiro_session_id,q_history,created_at,updated_at FROM chat_threads WHERE id=?`, id))
}

func (s *Store) UpdateChatThread(id int64, title, kiroSessionID string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if title != "" && kiroSessionID != "" {
		_, err := s.db.Exec(`UPDATE chat_threads SET title=?, kiro_session_id=?, updated_at=? WHERE id=?`, title, kiroSessionID, now, id)
		return err
	}
	if title != "" {
		_, err := s.db.Exec(`UPDATE chat_threads SET title=?, updated_at=? WHERE id=?`, title, now, id)
		return err
	}
	if kiroSessionID != "" {
		_, err := s.db.Exec(`UPDATE chat_threads SET kiro_session_id=?, updated_at=? WHERE id=?`, kiroSessionID, now, id)
		return err
	}
	_, err := s.db.Exec(`UPDATE chat_threads SET updated_at=? WHERE id=?`, now, id)
	return err
}

// SetChatHistory stores the direct-transport conversation history for a thread.
func (s *Store) SetChatHistory(id int64, history string) error {
	_, err := s.db.Exec(`UPDATE chat_threads SET q_history=?, updated_at=? WHERE id=?`, history, time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

func (s *Store) DeleteChatThread(id int64) error {
	_, err := s.db.Exec(`DELETE FROM chat_threads WHERE id=?`, id)
	return err
}

func (s *Store) AddChatMessage(m ChatMessage) (ChatMessage, error) {
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	res, err := s.db.Exec(`INSERT INTO chat_messages(thread_id,role,content,events,created_at) VALUES(?,?,?,?,?)`,
		m.ThreadID, m.Role, m.Content, m.Events, m.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return ChatMessage{}, err
	}
	m.ID, _ = res.LastInsertId()
	_ = s.UpdateChatThread(m.ThreadID, "", "")
	return m, nil
}

func (s *Store) ListChatMessages(threadID int64) ([]ChatMessage, error) {
	rows, err := s.db.Query(`SELECT id,thread_id,role,content,events,created_at FROM chat_messages WHERE thread_id=? ORDER BY id`, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ChatMessage{}
	for rows.Next() {
		var m ChatMessage
		var created string
		var events sql.NullString
		if err := rows.Scan(&m.ID, &m.ThreadID, &m.Role, &m.Content, &events, &created); err != nil {
			return nil, err
		}
		m.Events = events.String
		m.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanThread(sc scanner) (ChatThread, error) {
	var t ChatThread
	var conn, sess, hist sql.NullString
	var created, updated string
	if err := sc.Scan(&t.ID, &t.Title, &conn, &sess, &hist, &created, &updated); err != nil {
		return ChatThread{}, err
	}
	t.ConnectionID, t.KiroSessionID, t.QHistory = conn.String, sess.String, hist.String
	t.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	t.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return t, nil
}

// ---- snippets ----
//
// Requests parked for OpenSearch Dashboards "load_from" links. Persisted so a link keeps
// working after the app restarts; pruned after snippetKeep.
const snippetKeep = 30 * 24 * time.Hour

func (s *Store) AddSnippet(id, text string) error {
	if _, err := s.db.Exec(`DELETE FROM snippets WHERE created_at < ?`, time.Now().UTC().Add(-snippetKeep).Format(time.RFC3339Nano)); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO snippets(id,text,created_at) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET text=excluded.text, created_at=excluded.created_at`,
		id, text, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (s *Store) GetSnippet(id string) (string, error) {
	var text string
	err := s.db.QueryRow(`SELECT text FROM snippets WHERE id=?`, id).Scan(&text)
	return text, err
}

func PublicConnection(c Connection) Connection {
	c.Password = ""
	return c
}

// NormalizeTags trims, drops empties, caps length/count and removes case-insensitive
// duplicates while keeping the casing the user typed.
func NormalizeTags(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, t := range in {
		t = strings.Join(strings.Fields(strings.TrimSpace(t)), " ")
		if t == "" {
			continue
		}
		if len(t) > 40 {
			t = t[:40]
		}
		t = strings.ReplaceAll(t, ",", "")
		key := strings.ToLower(t)
		if t == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, t)
		if len(out) >= 12 {
			break
		}
	}
	return out
}

func validColor(c string) bool {
	if len(c) != 7 || c[0] != '#' {
		return false
	}
	for _, r := range c[1:] {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

func validDriver(d string) bool {
	switch d {
	case "postgres", "mysql", "sqlite", "mssql", "redis", "opensearch", "obkv":
		return true
	default:
		return false
	}
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

type scanner interface {
	Scan(dest ...any) error
}

func scanConn(sc scanner) (Connection, error) {
	var c Connection
	var created, updated string
	var port sql.NullInt64
	var host, user, password, database, dsn, color, tags, dash sql.NullString
	var ro int
	if err := sc.Scan(&c.ID, &c.Name, &c.Driver, &host, &port, &user, &password, &database, &dsn, &ro, &color, &tags, &dash, &created, &updated); err != nil {
		return Connection{}, err
	}
	c.Host = host.String
	c.User = user.String
	c.Password = password.String
	c.Database = database.String
	c.DSN = dsn.String
	c.Color = color.String
	c.Tags = NormalizeTags(strings.Split(tags.String, ","))
	c.DashboardURL = dash.String
	if port.Valid {
		c.Port = int(port.Int64)
	}
	c.ReadOnly = ro == 1
	c.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	c.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return c, nil
}

func MustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
