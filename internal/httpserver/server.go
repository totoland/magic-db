package httpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/totoland/sqlmcp/internal/chat"
	"github.com/totoland/sqlmcp/internal/engine"
	"github.com/totoland/sqlmcp/internal/mcpserver"
	"github.com/totoland/sqlmcp/internal/procstats"
	"github.com/totoland/sqlmcp/internal/store"
)

type Server struct {
	Store   *store.Store
	Web     fs.FS
	Timeout time.Duration
	MaxRows int
	// DataDir and DefaultDataDir let the MCP settings page tell users when the
	// MCP process must be started with an explicit -data flag to share app.db.
	DataDir        string
	DefaultDataDir string
	stats          *procstats.Sampler
	// One assistant turn per thread: two kiro-cli processes resuming the same Kiro
	// session compete and can hang each other.
	turnMu    sync.Mutex
	turnsBusy map[int64]bool
}

func New(st *store.Store, web fs.FS) *Server {
	return &Server{
		Store:   st,
		Web:     web,
		Timeout: 30 * time.Second,
		MaxRows: 500,
		stats:   procstats.NewSampler(),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("GET /api/stats", s.procStats)
	mux.HandleFunc("GET /api/mcp", s.mcpInfo)
	mux.HandleFunc("POST /api/test-connection", s.testUnsavedConnection)
	mux.HandleFunc("GET /api/connections", s.listConnections)
	mux.HandleFunc("POST /api/connections", s.saveConnection)
	mux.HandleFunc("GET /api/connections/{id}", s.getConnection)
	mux.HandleFunc("DELETE /api/connections/{id}", s.deleteConnection)
	mux.HandleFunc("POST /api/connections/{id}/test", s.testConnection)
	mux.HandleFunc("GET /api/connections/{id}/tables", s.listTables)
	mux.HandleFunc("GET /api/connections/{id}/schema", s.listSchema)
	mux.HandleFunc("GET /api/connections/{id}/tables/{table}", s.describeTable)
	mux.HandleFunc("GET /api/connections/{id}/tables/{table}/indexes", s.listIndexes)
	mux.HandleFunc("POST /api/connections/{id}/tables/{table}/rows", s.browseRows)
	mux.HandleFunc("POST /api/connections/{id}/query", s.runQuery)
	mux.HandleFunc("GET /api/history", s.history)
	mux.HandleFunc("POST /api/snippets", s.createSnippet)
	mux.HandleFunc("GET /api/snippets/{sid}", s.getSnippet)
	mux.HandleFunc("GET /api/settings", s.getSettings)
	mux.HandleFunc("PUT /api/settings", s.putSettings)
	mux.HandleFunc("GET /api/connections/{id}/migrations", s.listMigrations)
	mux.HandleFunc("POST /api/connections/{id}/migrations", s.addMigration)
	mux.HandleFunc("GET /api/connections/{id}/migrations/export", s.exportMigrations)
	mux.HandleFunc("POST /api/connections/{id}/migrations/apply", s.applyMigrations)
	mux.HandleFunc("PUT /api/migrations/{mid}", s.updateMigration)
	mux.HandleFunc("DELETE /api/migrations/{mid}", s.deleteMigration)
	mux.HandleFunc("GET /api/chat/status", s.chatStatus)
	mux.HandleFunc("GET /api/chat/threads", s.listChatThreads)
	mux.HandleFunc("POST /api/chat/threads", s.createChatThread)
	mux.HandleFunc("DELETE /api/chat/threads/{tid}", s.deleteChatThread)
	mux.HandleFunc("GET /api/chat/threads/{tid}/messages", s.listChatMessages)
	mux.HandleFunc("POST /api/chat/threads/{tid}/send", s.chatSend)
	mux.HandleFunc("GET /api/queries", s.listQueries)
	mux.HandleFunc("POST /api/queries", s.saveQuery)
	mux.HandleFunc("DELETE /api/queries/{id}", s.deleteQuery)
	// MCP over Streamable HTTP, so agents can connect to the running app instead of
	// spawning a second process. Guarded separately from the wildcard-CORS /api routes.
	mcpHandler := s.guardMCP(mcpserver.NewStreamableHandler(s.Store))
	mux.Handle(mcpserver.HTTPEndpoint, mcpHandler)
	mux.Handle(mcpserver.HTTPEndpoint+"/", mcpHandler)

	if s.Web != nil {
		// Embedded files carry no modification time, so browsers cannot revalidate them.
		// Force revalidation so a rebuilt binary is picked up on a normal reload.
		files := http.FileServer(http.FS(s.Web))
		mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			files.ServeHTTP(w, r)
		}))
	}
	return cors(mux)
}

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The MCP endpoint does its own (stricter) checks; never give it wildcard CORS.
		if r.URL.Path == mcpserver.HTTPEndpoint || strings.HasPrefix(r.URL.Path, mcpserver.HTTPEndpoint+"/") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.Header().Set("Access-Control-Allow-Methods", "GET,POST,DELETE,OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{"ok": true, "app": "sqlmcp"})
}

func (s *Server) procStats(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, s.stats.Snapshot())
}

// mcpInfo powers Settings > MCP: where the binary is, which data dir it must use, and the tool list.
// mcpLaunch describes how an external agent must start this binary as an MCP server.
func (s *Server) mcpLaunch() (exe string, args []string, tempBuild, customData bool) {
	exe, err := os.Executable()
	if err == nil {
		if real, err2 := filepath.EvalSymlinks(exe); err2 == nil {
			exe = real
		}
	}
	// `go run` places the binary in a go-buildNNNN temp dir (or the go-build cache); IDE debuggers use __debug_bin.
	tempBuild = strings.Contains(exe, "go-build") || strings.Contains(exe, "__debug_bin")
	customData = s.DataDir != "" && s.DefaultDataDir != "" && filepath.Clean(s.DataDir) != filepath.Clean(s.DefaultDataDir)
	args = []string{"--mcp"}
	if customData {
		args = append(args, "-data", s.DataDir)
	}
	return exe, args, tempBuild, customData
}

func (s *Server) mcpInfo(w http.ResponseWriter, _ *http.Request) {
	exe, _, tempBuild, customData := s.mcpLaunch()
	writeJSON(w, 200, map[string]any{
		"executable":     exe,
		"tempBuild":      tempBuild,
		"dataDir":        s.DataDir,
		"defaultDataDir": s.DefaultDataDir,
		"customDataDir":  customData,
		"version":        mcpserver.Version,
		"transport":      "stdio",
		"httpEndpoint":   mcpserver.HTTPEndpoint,
		"httpTokenSet":   strings.TrimSpace(s.Store.GetSetting(KeyMCPToken, "")) != "",
		"tools":          mcpserver.Tools(),
	})
}

// guardMCP protects the Streamable HTTP endpoint. The MCP spec asks local servers to
// validate Origin (DNS-rebinding defence); on top of that an optional bearer token can be
// required, which is what remote/shared setups should use.
func (s *Server) guardMCP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && !isLocalOrigin(origin) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		if want := strings.TrimSpace(s.Store.GetSetting(KeyMCPToken, "")); want != "" {
			got := strings.TrimPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="sqlmcp"`)
				http.Error(w, "missing or invalid bearer token", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// KeyMCPToken is the settings key holding the optional bearer token for /mcp.
const KeyMCPToken = "mcp.httpToken"

func isLocalOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1", "[::1]":
		return true
	}
	return false
}

// ---- snippets ----
//
// OpenSearch Dashboards' Dev Tools console can preload a request, but only from an
// http(s) URL (its loader rejects data: URIs). So the UI parks the query here and hands
// Dashboards a link back to this server; the browser fetches it cross-origin, which the
// wildcard CORS header allows. Snippets are stored in app.db so links survive a restart.

const snippetMaxLen = 128 * 1024

func (s *Server) createSnippet(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err)
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		writeErr(w, 400, fmt.Errorf("text is empty"))
		return
	}
	if len(in.Text) > snippetMaxLen {
		in.Text = in.Text[:snippetMaxLen]
	}
	buf := make([]byte, 9)
	if _, err := rand.Read(buf); err != nil {
		writeErr(w, 500, err)
		return
	}
	id := base64.RawURLEncoding.EncodeToString(buf)
	if err := s.Store.AddSnippet(id, in.Text); err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"id": id, "path": "/api/snippets/" + id})
}

func (s *Server) getSnippet(w http.ResponseWriter, r *http.Request) {
	text, err := s.Store.GetSnippet(r.PathValue("sid"))
	if err != nil {
		http.Error(w, "snippet not found", 404)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(text))
}

// ---- settings ----

// Keys whose values are secrets: the API reports only whether they are set.
var secretSettings = map[string]bool{
	chat.KeyAPIKey:       true,
	chat.KeyOpenAIKey:    true,
	chat.KeyAnthropicKey: true,
	KeyMCPToken:          true,
}

func (s *Server) getSettings(w http.ResponseWriter, _ *http.Request) {
	all, err := s.Store.AllSettings()
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	out := map[string]any{}
	for k, v := range all {
		if secretSettings[k] {
			out[k+"Set"] = v != ""
			continue
		}
		out[k] = v
	}
	if _, ok := out["migrations.capture"]; !ok {
		out["migrations.capture"] = "1"
	}
	writeJSON(w, 200, out)
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var in map[string]string
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err)
		return
	}
	for k, v := range in {
		if !strings.HasPrefix(k, "chat.") && !strings.HasPrefix(k, "migrations.") && !strings.HasPrefix(k, "mcp.") {
			writeErr(w, 400, fmt.Errorf("unknown setting %q", k))
			return
		}
		if err := s.Store.SetSetting(k, strings.TrimSpace(v)); err != nil {
			writeErr(w, 500, err)
			return
		}
	}
	s.getSettings(w, r)
}

func (s *Server) captureEnabled() bool { return s.Store.GetSetting("migrations.capture", "1") != "0" }

// captureDDL records a successful schema change into the connection's migration log.
func (s *Server) captureDDL(c store.Connection, sqlText, source string) {
	if !s.captureEnabled() {
		return
	}
	k := engine.KindOf(c.Driver)
	if k != engine.KindSQL && k != engine.KindOBKV {
		return
	}
	if !engine.IsDDL(sqlText) {
		return
	}
	_, _ = s.Store.AddMigration(store.Migration{ConnectionID: c.ID, Description: engine.DDLDescription(sqlText), SQL: sqlText, Driver: c.Driver, Source: source})
}

// ---- migrations ----

func (s *Server) listMigrations(w http.ResponseWriter, r *http.Request) {
	items, err := s.Store.ListMigrations(r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, items)
}

func (s *Server) addMigration(w http.ResponseWriter, r *http.Request) {
	c, err := s.Store.GetConnection(r.PathValue("id"))
	if err != nil {
		writeErr(w, 404, err)
		return
	}
	var in struct {
		Description string `json:"description"`
		SQL         string `json:"sql"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err)
		return
	}
	if in.Description == "" {
		in.Description = engine.DDLDescription(in.SQL)
	}
	m, err := s.Store.AddMigration(store.Migration{ConnectionID: c.ID, Description: in.Description, SQL: in.SQL, Driver: c.Driver, Source: "manual"})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, m)
}

func (s *Server) updateMigration(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("mid"), 10, 64)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	var in struct {
		Description string `json:"description"`
		SQL         string `json:"sql"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err)
		return
	}
	m, err := s.Store.UpdateMigration(id, in.Description, in.SQL)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, m)
}

func (s *Server) deleteMigration(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("mid"), 10, 64)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	if err := s.Store.DeleteMigration(id); err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// FlywayFileName follows Flyway's V<version>__<description>.sql convention.
func FlywayFileName(m store.Migration) string {
	return fmt.Sprintf("V%03d__%s.sql", m.Version, m.Description)
}

func migrationHeader(m store.Migration, c store.Connection) string {
	return fmt.Sprintf("-- %s\n-- source: %s (%s) · captured %s · checksum %s\n", FlywayFileName(m), c.Name, m.Driver, m.CreatedAt.Format(time.RFC3339), m.Checksum)
}

// exportMigrations streams either a zip of Flyway files (format=flyway) or one combined
// SQL script (format=sql). ?ids=1,2,3 limits the export.
func (s *Server) exportMigrations(w http.ResponseWriter, r *http.Request) {
	c, err := s.Store.GetConnection(r.PathValue("id"))
	if err != nil {
		writeErr(w, 404, err)
		return
	}
	items, err := s.Store.ListMigrations(c.ID)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	items = filterMigrationIDs(items, r.URL.Query().Get("ids"))
	base := store.SafeFileName(c.Name)
	if r.URL.Query().Get("format") == "flyway" {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for _, m := range items {
			f, err := zw.Create(base + "/" + FlywayFileName(m))
			if err != nil {
				writeErr(w, 500, err)
				return
			}
			_, _ = f.Write([]byte(migrationHeader(m, c) + strings.TrimSpace(m.SQL) + "\n"))
		}
		readme, _ := zw.Create(base + "/README.md")
		fmt.Fprintf(readme, "# %s migrations\n\n%d scripts captured by sqlmcp from connection **%s** (%s).\n\nFiles follow Flyway naming (`V<version>__<description>.sql`). Point Flyway's `locations` at this folder, or run them in order with your own tooling.\n", c.Name, len(items), c.Name, c.Driver)
		if err := zw.Close(); err != nil {
			writeErr(w, 500, err)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-migrations.zip"`, base))
		_, _ = w.Write(buf.Bytes())
		return
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "-- sqlmcp migration export · connection %s (%s) · %d scripts · %s\n\n", c.Name, c.Driver, len(items), time.Now().UTC().Format(time.RFC3339))
	for _, m := range items {
		sb.WriteString(migrationHeader(m, c))
		body := strings.TrimSpace(m.SQL)
		sb.WriteString(body)
		if !strings.HasSuffix(body, ";") {
			sb.WriteString(";")
		}
		sb.WriteString("\n\n")
	}
	w.Header().Set("Content-Type", "application/sql; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-migrations.sql"`, base))
	_, _ = w.Write([]byte(sb.String()))
}

func filterMigrationIDs(items []store.Migration, ids string) []store.Migration {
	if strings.TrimSpace(ids) == "" {
		return items
	}
	want := map[int64]bool{}
	for _, p := range strings.Split(ids, ",") {
		if n, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64); err == nil {
			want[n] = true
		}
	}
	out := items[:0:0]
	for _, m := range items {
		if want[m.ID] {
			out = append(out, m)
		}
	}
	return out
}

// applyMigrations replays selected scripts on another connection, in version order, stopping
// at the first failure. Applied scripts are appended to the target's own migration log.
func (s *Server) applyMigrations(w http.ResponseWriter, r *http.Request) {
	src, err := s.Store.GetConnection(r.PathValue("id"))
	if err != nil {
		writeErr(w, 404, err)
		return
	}
	var in struct {
		TargetConnectionID string  `json:"targetConnectionId"`
		IDs                []int64 `json:"ids"`
		DryRun             bool    `json:"dryRun"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err)
		return
	}
	target, err := s.Store.GetConnection(in.TargetConnectionID)
	if err != nil {
		writeErr(w, 400, fmt.Errorf("target connection not found"))
		return
	}
	if target.ID == src.ID {
		writeErr(w, 400, fmt.Errorf("target must be a different connection"))
		return
	}
	if k := engine.KindOf(target.Driver); k != engine.KindSQL && k != engine.KindOBKV {
		writeErr(w, 400, fmt.Errorf("target %q is not a SQL database", target.Name))
		return
	}
	if target.ReadOnly && !in.DryRun {
		writeErr(w, 400, fmt.Errorf("target connection %q is read-only; edit it and untick Read-only first", target.Name))
		return
	}
	items, err := s.Store.ListMigrations(src.ID)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	if len(in.IDs) > 0 {
		ids := make([]string, 0, len(in.IDs))
		for _, id := range in.IDs {
			ids = append(ids, strconv.FormatInt(id, 10))
		}
		items = filterMigrationIDs(items, strings.Join(ids, ","))
	}
	// Skip scripts the target already has (same checksum).
	existing, _ := s.Store.ListMigrations(target.ID)
	have := map[string]bool{}
	for _, m := range existing {
		have[m.Checksum] = true
	}
	type result struct {
		ID          int64  `json:"id"`
		Version     int    `json:"version"`
		Description string `json:"description"`
		Status      string `json:"status"` // applied | skipped | failed | pending
		Error       string `json:"error,omitempty"`
		DurationMS  int64  `json:"durationMs,omitempty"`
	}
	results := make([]result, 0, len(items))
	if in.DryRun {
		for _, m := range items {
			st := "pending"
			if have[m.Checksum] {
				st = "skipped"
			}
			results = append(results, result{ID: m.ID, Version: m.Version, Description: m.Description, Status: st})
		}
		writeJSON(w, 200, map[string]any{"dryRun": true, "target": store.PublicConnection(target), "results": results})
		return
	}
	conn, err := engine.OpenSource(target)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	failed := false
	for _, m := range items {
		res := result{ID: m.ID, Version: m.Version, Description: m.Description}
		switch {
		case failed:
			res.Status = "pending"
		case have[m.Checksum]:
			res.Status = "skipped"
		default:
			start := time.Now()
			_, qerr := conn.Execute(ctx, m.SQL, 1, true)
			res.DurationMS = time.Since(start).Milliseconds()
			_ = s.Store.AddHistory(store.HistoryEntry{ConnectionID: target.ID, SQL: m.SQL, OK: qerr == nil, Error: errString(qerr), DurationMS: res.DurationMS, Source: "migrate"})
			if qerr != nil {
				res.Status, res.Error, failed = "failed", qerr.Error(), true
			} else {
				res.Status = "applied"
				_, _ = s.Store.AddMigration(store.Migration{ConnectionID: target.ID, Description: m.Description, SQL: m.SQL, Driver: target.Driver, Source: "applied:" + src.ID})
			}
		}
		results = append(results, res)
	}
	writeJSON(w, 200, map[string]any{"dryRun": false, "target": store.PublicConnection(target), "results": results, "ok": !failed})
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ---- chat ----

func (s *Server) chatConfig() chat.Config {
	exe, args, _, _ := s.mcpLaunch()
	return chat.Config{
		Binary:    s.Store.GetSetting(chat.KeyBinary, ""),
		APIKey:    s.Store.GetSetting(chat.KeyAPIKey, ""),
		Model:     s.Store.GetSetting(chat.KeyModel, ""),
		AgentDir:  s.Store.GetSetting(chat.KeyAgentDir, ""),
		Transport: s.Store.GetSetting(chat.KeyTransport, chat.TransportCLI),
		OpenAI: chat.Provider{
			BaseURL: s.Store.GetSetting(chat.KeyOpenAIBaseURL, ""),
			APIKey:  s.Store.GetSetting(chat.KeyOpenAIKey, ""),
			Model:   s.Store.GetSetting(chat.KeyOpenAIModel, ""),
		},
		Anthropic: chat.Provider{
			BaseURL: s.Store.GetSetting(chat.KeyAnthropicBaseURL, ""),
			APIKey:  s.Store.GetSetting(chat.KeyAnthropicKey, ""),
			Model:   s.Store.GetSetting(chat.KeyAnthropicModel, ""),
		},
		MCPCommand: exe,
		MCPArgs:    args,
		WorkDir:    s.DataDir,
	}
}

func (s *Server) chatStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.chatConfig()
	_, _, tempBuild, _ := s.mcpLaunch()
	var writeErr error
	if r.URL.Query().Get("writeAgent") == "1" {
		_, writeErr = chat.EnsureAgent(cfg) // write first so the status below reflects the new file
	}
	// Only the CLI transport depends on kiro-cli being installed and logged in; the others
	// must not be reported as broken because of it.
	var st chat.Status
	switch {
	case cfg.UseCLI():
		st = chat.CheckStatus(r.Context(), cfg)
	case cfg.UseDirect():
		st = chat.Status{Binary: "runtime.kiro.dev", Found: true}
		ok, detail := chat.DirectStatus(r.Context())
		st.Ready, st.LoggedIn, st.Identity = ok, ok, detail
		if !ok {
			st.Problem = detail
		}
	default:
		st = chat.ProviderStatus(cfg)
	}
	if writeErr != nil {
		st.Problem = "could not write agent file: " + writeErr.Error()
		st.Ready = false
	}
	model := cfg.Model
	if !cfg.UseCLI() {
		model = st.Version // the provider transports report their model here
	}
	writeJSON(w, 200, map[string]any{"status": st, "tempBuild": tempBuild, "mcpCommand": cfg.MCPCommand, "mcpArgs": cfg.MCPArgs, "model": model, "transport": cfg.Transport})
}

func (s *Server) listChatThreads(w http.ResponseWriter, _ *http.Request) {
	items, err := s.Store.ListChatThreads()
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, items)
}

func (s *Server) createChatThread(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title        string `json:"title"`
		ConnectionID string `json:"connectionId"`
	}
	_ = readJSON(r, &in)
	t, err := s.Store.CreateChatThread(in.Title, in.ConnectionID)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, t)
}

func (s *Server) deleteChatThread(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("tid"), 10, 64)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	if err := s.Store.DeleteChatThread(id); err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) listChatMessages(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("tid"), 10, 64)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	items, err := s.Store.ListChatMessages(id)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, items)
}

// chatSend runs one assistant turn and streams events as Server-Sent Events.
func (s *Server) chatSend(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("tid"), 10, 64)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	thread, err := s.Store.GetChatThread(id)
	if err != nil {
		writeErr(w, 404, err)
		return
	}
	var in struct {
		Message      string `json:"message"`
		ConnectionID string `json:"connectionId"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err)
		return
	}
	in.Message = strings.TrimSpace(in.Message)
	if in.Message == "" {
		writeErr(w, 400, fmt.Errorf("message is empty"))
		return
	}
	if s.Store.GetSetting(chat.KeyEnabled, "1") == "0" {
		writeErr(w, 400, fmt.Errorf("AI chat is disabled in Settings > AI"))
		return
	}
	// Persist the user turn and name the thread after the first message.
	_, _ = s.Store.AddChatMessage(store.ChatMessage{ThreadID: id, Role: "user", Content: in.Message})
	if thread.Title == "New chat" {
		t := in.Message
		if len(t) > 60 {
			t = t[:60] + "…"
		}
		_ = s.Store.UpdateChatThread(id, t, "")
	}
	prompt := in.Message
	if all, err := s.Store.ListConnections(); err == nil && len(all) > 0 {
		var sb strings.Builder
		sb.WriteString("[Context: saved sqlmcp connections (id · name · driver · tags · access):\n")
		for _, c := range all {
			ro := "read-only"
			if !c.ReadOnly {
				ro = "writes allowed"
			}
			mark := ""
			if c.ID == in.ConnectionID {
				mark = "  <- currently active in the UI"
			}
			tags := "no tags"
			if len(c.Tags) > 0 {
				tags = "tags: " + strings.Join(c.Tags, ", ")
			}
			fmt.Fprintf(&sb, "- %s · %q · %s · %s · %s%s\n", c.ID, c.Name, c.Driver, tags, ro, mark)
		}
		sb.WriteString("Pick the connection whose tags or name match the user's words (e.g. \"QRCode in UAT\" -> the one tagged QRGW and UAT); fall back to the active one. If several match equally, ask which. All are reachable through the same tools.]\n\n")
		sb.WriteString(in.Message)
		prompt = sb.String()
	}

	if !s.claimTurn(id) {
		writeErr(w, 409, fmt.Errorf("this conversation is already waiting for a reply; stop it or wait for it to finish"))
		return
	}
	defer s.releaseTurn(id)

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, fmt.Errorf("streaming unsupported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	flusher.Flush()

	var answer strings.Builder
	var toolEvents []chat.Event
	var lastError string
	sessionID := thread.KiroSessionID
	send := func(e chat.Event) {
		switch e.Type {
		case "error":
			lastError = e.Text
		case "text":
			answer.WriteString(e.Text)
		case "tool_call", "tool_result":
			toolEvents = append(toolEvents, e)
		case "session":
			if e.SessionID != "" {
				sessionID = e.SessionID
			}
		}
		b, _ := json.Marshal(e)
		fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
	}
	// Not tied to r.Context(): if the browser goes away mid-turn we still want to finish
	// (or fail) cleanly and persist what we have, so a reload does not lose the answer.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	go func() { // stop the turn if the client disconnects
		select {
		case <-r.Context().Done():
			cancel()
		case <-ctx.Done():
		}
	}()

	cfg := s.chatConfig()
	var turnErr string
	fail := func(err error) {
		turnErr = err.Error()
		if ctx.Err() == nil {
			send(chat.Event{Type: "error", Text: turnErr})
		}
	}
	if cfg.UseCLI() {
		if err := chat.Turn(ctx, cfg, thread.KiroSessionID, prompt, send); err != nil {
			fail(err)
		}
	} else {
		// Every other transport runs the tool loop in this process and keeps its own
		// conversation history, in that provider's wire format.
		next, err := chat.ModelTurn(ctx, cfg, mcpserver.New(s.Store), thread.QHistory, prompt, send)
		if err != nil {
			fail(err)
		}
		if next != "" && next != thread.QHistory {
			_ = s.Store.SetChatHistory(id, next)
		}
	}
	if sessionID != thread.KiroSessionID && sessionID != "" {
		_ = s.Store.UpdateChatThread(id, "", sessionID)
	}
	// Always record the turn. A reply that produced nothing used to vanish on reload,
	// leaving a question with no answer and no explanation.
	content := answer.String()
	if strings.TrimSpace(content) == "" {
		switch {
		case lastError != "":
			content = "⚠️ " + lastError
		case ctx.Err() != nil:
			content = "⚠️ Stopped before the assistant answered."
		case turnErr != "":
			content = "⚠️ " + turnErr
		default:
			content = "⚠️ The assistant returned no answer."
		}
	}
	ev, _ := json.Marshal(toolEvents)
	_, _ = s.Store.AddChatMessage(store.ChatMessage{ThreadID: id, Role: "assistant", Content: content, Events: string(ev)})
}

func (s *Server) claimTurn(id int64) bool {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.turnsBusy == nil {
		s.turnsBusy = map[int64]bool{}
	}
	if s.turnsBusy[id] {
		return false
	}
	s.turnsBusy[id] = true
	return true
}

func (s *Server) releaseTurn(id int64) {
	s.turnMu.Lock()
	delete(s.turnsBusy, id)
	s.turnMu.Unlock()
}

func (s *Server) listConnections(w http.ResponseWriter, _ *http.Request) {
	items, err := s.Store.ListConnections()
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	pub := make([]store.Connection, 0, len(items))
	for _, c := range items {
		pub = append(pub, store.PublicConnection(c))
	}
	writeJSON(w, 200, pub)
}

func (s *Server) getConnection(w http.ResponseWriter, r *http.Request) {
	c, err := s.Store.GetConnection(r.PathValue("id"))
	if err != nil {
		writeErr(w, 404, err)
		return
	}
	writeJSON(w, 200, store.PublicConnection(c))
}

func (s *Server) saveConnection(w http.ResponseWriter, r *http.Request) {
	var c store.Connection
	if err := readJSON(r, &c); err != nil {
		writeErr(w, 400, err)
		return
	}
	saved, err := s.Store.UpsertConnection(c)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, store.PublicConnection(saved))
}

func (s *Server) deleteConnection(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DeleteConnection(r.PathValue("id")); err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) testConnection(w http.ResponseWriter, r *http.Request) {
	_, src, err := s.open(r.PathValue("id"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	_ = src.Close()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) testUnsavedConnection(w http.ResponseWriter, r *http.Request) {
	var c store.Connection
	if err := readJSON(r, &c); err != nil {
		writeErr(w, 400, err)
		return
	}
	c.Driver = strings.ToLower(strings.TrimSpace(c.Driver))
	if c.Driver == "" {
		writeErr(w, 400, fmt.Errorf("driver is required"))
		return
	}
	src, err := engine.OpenSource(c)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	_ = src.Close()
	writeJSON(w, 200, map[string]any{"ok": true, "driver": c.Driver, "kind": engine.KindOf(c.Driver)})
}

func (s *Server) listTables(w http.ResponseWriter, r *http.Request) {
	_, src, err := s.open(r.PathValue("id"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	defer src.Close()
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	defer cancel()
	tables, err := src.ListTables(ctx)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, tables)
}

func (s *Server) listSchema(w http.ResponseWriter, r *http.Request) {
	_, src, err := s.open(r.PathValue("id"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	defer src.Close()
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	defer cancel()
	cols, err := src.ListSchemaColumns(ctx)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, cols)
}

func (s *Server) describeTable(w http.ResponseWriter, r *http.Request) {
	_, src, err := s.open(r.PathValue("id"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	defer src.Close()
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	defer cancel()
	cols, err := src.DescribeTable(ctx, r.URL.Query().Get("schema"), r.PathValue("table"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, cols)
}

func (s *Server) listIndexes(w http.ResponseWriter, r *http.Request) {
	_, src, err := s.open(r.PathValue("id"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	defer src.Close()
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	defer cancel()
	idx, err := src.ListIndexes(ctx, r.URL.Query().Get("schema"), r.PathValue("table"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, idx)
}

// browseRows serves the table data browser: filtered, sorted, paginated rows plus a total count.
// Column identifiers in filters/sort are validated against DescribeTable before use.
func (s *Server) browseRows(w http.ResponseWriter, r *http.Request) {
	_, src, err := s.open(r.PathValue("id"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	defer src.Close()
	var req engine.RowsRequest
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	req.Table = r.PathValue("table")
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	defer cancel()
	res, err := src.FetchRows(ctx, req)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) listQueries(w http.ResponseWriter, _ *http.Request) {
	items, err := s.Store.ListSavedQueries()
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, items)
}

func (s *Server) saveQuery(w http.ResponseWriter, r *http.Request) {
	var q store.SavedQuery
	if err := readJSON(r, &q); err != nil {
		writeErr(w, 400, err)
		return
	}
	saved, err := s.Store.SaveQuery(q)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, saved)
}

func (s *Server) deleteQuery(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	if err := s.Store.DeleteSavedQuery(id); err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

type queryReq struct {
	SQL        string `json:"sql"`
	AllowWrite bool   `json:"allowWrite"`
	MaxRows    int    `json:"maxRows"`
}

func (s *Server) runQuery(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c, src, err := s.open(id)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	defer src.Close()
	var req queryReq
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	allow := req.AllowWrite && !c.ReadOnly
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	defer cancel()
	start := time.Now()
	res, qerr := src.Execute(ctx, req.SQL, firstPositive(req.MaxRows, s.MaxRows), allow)
	hist := store.HistoryEntry{
		ConnectionID: id,
		SQL:          req.SQL,
		OK:           qerr == nil,
		DurationMS:   time.Since(start).Milliseconds(),
		Source:       "ui",
	}
	if qerr != nil {
		hist.Error = qerr.Error()
	} else if res.Mutating {
		hist.RowCount = int(res.RowsAffected)
	} else {
		hist.RowCount = res.RowCount
	}
	_ = s.Store.AddHistory(hist)
	if qerr != nil {
		writeErr(w, 400, qerr)
		return
	}
	if res.Mutating {
		s.captureDDL(c, req.SQL, "ui")
	}
	writeJSON(w, 200, res)
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	items, err := s.Store.ListHistory(100)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, items)
}

func (s *Server) open(id string) (store.Connection, engine.Source, error) {
	c, err := s.Store.GetConnection(id)
	if err != nil {
		return store.Connection{}, nil, err
	}
	src, err := engine.OpenSource(c)
	return c, src, err
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"error": err.Error()})
}

func readJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func firstPositive(v, fallback int) int {
	if v > 0 {
		return v
	}
	return fallback
}
