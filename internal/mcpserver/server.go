package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/totoland/sqlmcp/internal/engine"
	"github.com/totoland/sqlmcp/internal/store"
)

// ToolDoc describes one MCP tool; the same text is used for registration and for the UI's MCP settings page.
type ToolDoc struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

var toolDocs = []ToolDoc{
	{"list_connections", "List saved data sources (passwords omitted). Each has a name, driver and tags such as QRGW, UAT or PROD. Call this first and pick the connection whose tags/name match the words in the user's request (e.g. \"QRCode record in UAT\" -> the connection tagged QRGW + UAT); ask only if two or more match equally well."},
	{"list_tables", "List tables/views for a connection (Redis: key namespaces per db; OpenSearch: indices and aliases)."},
	{"describe_table", "Describe columns of a table (OpenSearch: mapping fields; Redis: the fixed key/type/ttl/length/value columns)."},
	{"execute_sql", "Execute a query. SQL for SQL databases; Redis commands (one per line) for Redis; a REST request (GET /_cat/indices, POST /idx/_search {json}) or SQL for OpenSearch. Read-only by default. Writes require allow_write=true AND a non-readOnly connection."},
	{"query_history", "Recent SQL history from UI and MCP."},
	{"list_migrations", "Schema-change (DDL) scripts captured for a connection, Flyway-style, in version order."},
}

// Tools returns the documented tool list in registration order.
func Tools() []ToolDoc { return append([]ToolDoc(nil), toolDocs...) }

func desc(name string) string {
	for _, t := range toolDocs {
		if t.Name == name {
			return t.Description
		}
	}
	return ""
}

const Version = "1.0.0"

func New(st *store.Store) *server.MCPServer {
	s := server.NewMCPServer(
		"sqlmcp",
		Version,
		server.WithToolCapabilities(true),
		server.WithInstructions("SQL client MCP. Default is read-only. Use allowWrite=true only when the connection is not marked read-only."),
	)

	s.AddTool(mcp.NewTool("list_connections",
		mcp.WithDescription(desc("list_connections")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		items, err := st.ListConnections()
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		pub := make([]store.Connection, 0, len(items))
		for _, c := range items {
			pub = append(pub, store.PublicConnection(c))
		}
		return textJSON(pub)
	})

	s.AddTool(mcp.NewTool("list_tables",
		mcp.WithDescription(desc("list_tables")),
		mcp.WithString("connection_id", mcp.Required(), mcp.Description("Saved connection id")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id, err := req.RequireString("connection_id")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		_, src, err := open(st, id)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		defer src.Close()
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		tables, err := src.ListTables(ctx)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return textJSON(tables)
	})

	s.AddTool(mcp.NewTool("describe_table",
		mcp.WithDescription(desc("describe_table")),
		mcp.WithString("connection_id", mcp.Required(), mcp.Description("Saved connection id")),
		mcp.WithString("table", mcp.Required(), mcp.Description("Table name")),
		mcp.WithString("schema", mcp.Description("Optional schema")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id, err := req.RequireString("connection_id")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		table, err := req.RequireString("table")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		schema := req.GetString("schema", "")
		_, src, err := open(st, id)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		defer src.Close()
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		cols, err := src.DescribeTable(ctx, schema, table)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return textJSON(cols)
	})

	s.AddTool(mcp.NewTool("execute_sql",
		mcp.WithDescription(desc("execute_sql")),
		mcp.WithString("connection_id", mcp.Required(), mcp.Description("Saved connection id")),
		mcp.WithString("sql", mcp.Required(), mcp.Description("SQL statement")),
		mcp.WithBoolean("allow_write", mcp.Description("Allow INSERT/UPDATE/DELETE/DDL")),
		mcp.WithNumber("max_rows", mcp.Description("Max result rows, default 200")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id, err := req.RequireString("connection_id")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		sqlText, err := req.RequireString("sql")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		allowWrite := req.GetBool("allow_write", false)
		maxRows := int(req.GetFloat("max_rows", 200))
		c, src, err := open(st, id)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		defer src.Close()
		allow := allowWrite && !c.ReadOnly
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		start := time.Now()
		res, qerr := src.Execute(ctx, sqlText, maxRows, allow)
		hist := store.HistoryEntry{
			ConnectionID: id,
			SQL:          sqlText,
			OK:           qerr == nil,
			DurationMS:   time.Since(start).Milliseconds(),
			Source:       "mcp",
		}
		if qerr != nil {
			hist.Error = qerr.Error()
			_ = st.AddHistory(hist)
			return mcp.NewToolResultError(qerr.Error()), nil
		}
		if res.Mutating {
			hist.RowCount = int(res.RowsAffected)
			k := engine.KindOf(c.Driver)
			if (k == engine.KindSQL || k == engine.KindOBKV) && engine.IsDDL(sqlText) && st.GetSetting("migrations.capture", "1") != "0" {
				_, _ = st.AddMigration(store.Migration{ConnectionID: id, Description: engine.DDLDescription(sqlText), SQL: sqlText, Driver: c.Driver, Source: "mcp"})
			}
		} else {
			hist.RowCount = res.RowCount
		}
		_ = st.AddHistory(hist)
		return textJSON(res)
	})

	s.AddTool(mcp.NewTool("list_migrations",
		mcp.WithDescription(desc("list_migrations")),
		mcp.WithString("connection_id", mcp.Required(), mcp.Description("Saved connection id")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id, err := req.RequireString("connection_id")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		items, err := st.ListMigrations(id)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return textJSON(items)
	})

	s.AddTool(mcp.NewTool("query_history",
		mcp.WithDescription(desc("query_history")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		items, err := st.ListHistory(50)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return textJSON(items)
	})

	return s
}

func ServeStdio(st *store.Store) error {
	return server.ServeStdio(New(st))
}

// HTTPEndpoint is where the Streamable HTTP transport is mounted on the UI server.
const HTTPEndpoint = "/mcp"

// NewStreamableHandler returns an http.Handler speaking MCP's Streamable HTTP transport
// (POST for requests, GET for the notification stream). Mount it at HTTPEndpoint.
func NewStreamableHandler(st *store.Store) http.Handler {
	return server.NewStreamableHTTPServer(New(st), server.WithEndpointPath(HTTPEndpoint))
}

// ServeStreamableHTTP runs the MCP server over Streamable HTTP on its own address.
func ServeStreamableHTTP(st *store.Store, addr string) error {
	return server.NewStreamableHTTPServer(New(st), server.WithEndpointPath(HTTPEndpoint)).Start(addr)
}

func open(st *store.Store, id string) (store.Connection, engine.Source, error) {
	c, err := st.GetConnection(id)
	if err != nil {
		return store.Connection{}, nil, fmt.Errorf("connection not found: %w", err)
	}
	src, err := engine.OpenSource(c)
	return c, src, err
}

func textJSON(v any) (*mcp.CallToolResult, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(string(b)), nil
}
