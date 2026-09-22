package engine

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"github.com/totoland/sqlmcp/internal/store"
)

// Kind groups drivers by the shape of their data model. The UI uses it to pick
// labels ("Tables" vs "Indices"), the query language and which views apply.
type Kind string

const (
	KindSQL    Kind = "sql"    // sqlite, postgres, mysql, mssql
	KindKV     Kind = "kv"     // redis
	KindSearch Kind = "search" // opensearch
	KindOBKV   Kind = "obkv"   // OceanBase table API (SQL catalog + KV operations)
)

func KindOf(driver string) Kind {
	switch driver {
	case "redis":
		return KindKV
	case "opensearch":
		return KindSearch
	case "obkv":
		return KindOBKV
	default:
		return KindSQL
	}
}

// Source is a connected data source. Every front-end (HTTP, MCP) talks to
// connections exclusively through this interface so non-SQL stores can plug in.
//
// Terminology maps per Kind:
//   - SQL:    schema = schema, table = table/view, query = SQL
//   - Redis:  schema = "dbN", table = key namespace (prefix before ':'), query = command lines
//   - Search: schema = "", table = index/alias, query = REST request or SQL (via the SQL plugin)
type Source interface {
	Close() error
	Ping(ctx context.Context) error
	ListTables(ctx context.Context) ([]TableInfo, error)
	ListSchemaColumns(ctx context.Context) ([]SchemaColumn, error)
	DescribeTable(ctx context.Context, schema, table string) ([]ColumnInfo, error)
	ListIndexes(ctx context.Context, schema, table string) ([]IndexInfo, error)
	// FetchRows validates filter/sort columns itself (against DescribeTable).
	FetchRows(ctx context.Context, req RowsRequest) (RowsResult, error)
	// Execute runs free-form text in the source's query language. allowWrite is the
	// already-combined write permission (caller opt-in AND connection not read-only).
	Execute(ctx context.Context, text string, maxRows int, allowWrite bool) (QueryResult, error)
}

// OpenSource connects to c and verifies the connection with a ping.
func OpenSource(c store.Connection) (Source, error) {
	switch c.Driver {
	case "redis":
		return openRedis(c)
	case "opensearch":
		return openOpenSearch(c)
	case "obkv":
		return openOBKV(c)
	default:
		db, err := Open(c)
		if err != nil {
			return nil, err
		}
		return &sqlSource{db: db, driver: c.Driver}, nil
	}
}

// sqlSource adapts the database/sql based functions to Source.
type sqlSource struct {
	db     *sql.DB
	driver string
}

func (s *sqlSource) Close() error                   { return s.db.Close() }
func (s *sqlSource) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }
func (s *sqlSource) ListTables(ctx context.Context) ([]TableInfo, error) {
	return ListTables(ctx, s.db, s.driver)
}
func (s *sqlSource) ListSchemaColumns(ctx context.Context) ([]SchemaColumn, error) {
	return ListSchemaColumns(ctx, s.db, s.driver)
}
func (s *sqlSource) DescribeTable(ctx context.Context, schema, table string) ([]ColumnInfo, error) {
	return DescribeTable(ctx, s.db, s.driver, schema, table)
}
func (s *sqlSource) ListIndexes(ctx context.Context, schema, table string) ([]IndexInfo, error) {
	return ListIndexes(ctx, s.db, s.driver, schema, table)
}
func (s *sqlSource) FetchRows(ctx context.Context, req RowsRequest) (RowsResult, error) {
	cols, err := DescribeTable(ctx, s.db, s.driver, req.Schema, req.Table)
	if err != nil {
		return RowsResult{}, err
	}
	names := make([]string, 0, len(cols))
	for _, c := range cols {
		names = append(names, c.Name)
	}
	return FetchRows(ctx, s.db, s.driver, req, names)
}
func (s *sqlSource) Execute(ctx context.Context, text string, maxRows int, allowWrite bool) (QueryResult, error) {
	return Execute(ctx, s.db, text, maxRows, allowWrite)
}

// ---- shared helpers for the non-SQL sources ----

func normalizeLimit(limit, offset int) (int, int) {
	if limit <= 0 || limit > 5000 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// matchFilter evaluates one Filter against an in-memory value. Numbers compare
// numerically when both sides parse; everything else compares as strings.
func matchFilter(f Filter, actual any) bool {
	if f.Op == "is null" {
		return actual == nil
	}
	if f.Op == "is not null" {
		return actual != nil
	}
	if actual == nil {
		return false
	}
	s := fmt.Sprint(actual)
	ls, lv := strings.ToLower(s), strings.ToLower(f.Value)
	af, aerr := strconv.ParseFloat(s, 64)
	vf, verr := strconv.ParseFloat(strings.TrimSpace(f.Value), 64)
	numeric := aerr == nil && verr == nil
	switch f.Op {
	case "=":
		if numeric {
			return af == vf
		}
		return s == f.Value
	case "!=":
		if numeric {
			return af != vf
		}
		return s != f.Value
	case ">":
		return numeric && af > vf || !numeric && s > f.Value
	case ">=":
		return numeric && af >= vf || !numeric && s >= f.Value
	case "<":
		return numeric && af < vf || !numeric && s < f.Value
	case "<=":
		return numeric && af <= vf || !numeric && s <= f.Value
	case "contains":
		return strings.Contains(ls, lv)
	case "not contains":
		return !strings.Contains(ls, lv)
	case "starts with":
		return strings.HasPrefix(ls, lv)
	case "ends with":
		return strings.HasSuffix(ls, lv)
	case "in", "not in":
		found := false
		for _, it := range splitCSV(f.Value) {
			if it == s {
				found = true
				break
			}
		}
		return found == (f.Op == "in")
	}
	return false
}

func validOp(op string) bool {
	for _, o := range FilterOps {
		if o == op {
			return true
		}
	}
	return false
}

// flattenJSON turns nested objects into dotted keys; arrays are kept as values.
func flattenJSON(prefix string, v any, out map[string]any) {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		if prefix != "" {
			out[prefix] = v
		}
		return
	}
	for k, child := range m {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		if cm, ok := child.(map[string]any); ok && len(cm) > 0 {
			flattenJSON(key, cm, out)
		} else {
			out[key] = child
		}
	}
}
