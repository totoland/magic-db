package engine

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Filter is one predicate in a table browse request. Value is always a string;
// the database coerces it to the column type.
type Filter struct {
	Column string `json:"column"`
	Op     string `json:"op"`
	Value  string `json:"value"`
}

type RowsRequest struct {
	Schema  string   `json:"schema"`
	Table   string   `json:"table"`
	Filters []Filter `json:"filters"`
	OrderBy string   `json:"orderBy"`
	Desc    bool     `json:"desc"`
	Limit   int      `json:"limit"`
	Offset  int      `json:"offset"`
}

type RowsResult struct {
	Columns    []string         `json:"columns"`
	Rows       []map[string]any `json:"rows"`
	RowCount   int              `json:"rowCount"`
	Total      int64            `json:"total"`
	Limit      int              `json:"limit"`
	Offset     int              `json:"offset"`
	DurationMS int64            `json:"durationMs"`
	SQL        string           `json:"sql"`
}

type IndexInfo struct {
	Name    string `json:"name"`
	Columns string `json:"columns"`
	Unique  bool   `json:"unique"`
	Primary bool   `json:"primary"`
}

// Operators accepted in Filter.Op. Keep in sync with the UI operator list.
var FilterOps = []string{"=", "!=", ">", ">=", "<", "<=", "contains", "not contains", "starts with", "ends with", "is null", "is not null", "in", "not in"}

func QuoteIdent(driver, name string) string {
	switch driver {
	case "mysql":
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	case "mssql":
		return "[" + strings.ReplaceAll(name, "]", "]]") + "]"
	default:
		return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
	}
}

func qualifiedTable(driver, schema, table string) string {
	if schema == "" || (driver == "sqlite" || driver == "") && schema == "main" {
		return QuoteIdent(driver, table)
	}
	return QuoteIdent(driver, schema) + "." + QuoteIdent(driver, table)
}

func placeholder(driver string, n int) string {
	switch driver {
	case "postgres":
		return fmt.Sprintf("$%d", n)
	case "mssql":
		return fmt.Sprintf("@p%d", n)
	default:
		return "?"
	}
}

func textExpr(driver, col string) string {
	switch driver {
	case "postgres":
		return col + "::text"
	case "mssql":
		return "CAST(" + col + " AS NVARCHAR(MAX))"
	default:
		return col
	}
}

// buildWhere returns the WHERE clause (including the keyword, or "" if none) and args.
func buildWhere(driver string, filters []Filter, allowed map[string]bool) (string, []any, error) {
	var parts []string
	var args []any
	for _, f := range filters {
		if !allowed[f.Column] {
			return "", nil, fmt.Errorf("unknown column %q", f.Column)
		}
		col := QuoteIdent(driver, f.Column)
		like := "LIKE"
		if driver == "postgres" {
			like = "ILIKE"
		}
		const esc = " ESCAPE '!'"
		next := func(v any) string {
			args = append(args, v)
			return placeholder(driver, len(args))
		}
		switch f.Op {
		case "=", "!=", ">", ">=", "<", "<=":
			op := f.Op
			if op == "!=" {
				op = "<>"
			}
			parts = append(parts, fmt.Sprintf("%s %s %s", col, op, next(f.Value)))
		case "contains":
			parts = append(parts, fmt.Sprintf("%s %s %s%s", textExpr(driver, col), like, next("%"+escapeLike(f.Value)+"%"), esc))
		case "not contains":
			parts = append(parts, fmt.Sprintf("%s NOT %s %s%s", textExpr(driver, col), like, next("%"+escapeLike(f.Value)+"%"), esc))
		case "starts with":
			parts = append(parts, fmt.Sprintf("%s %s %s%s", textExpr(driver, col), like, next(escapeLike(f.Value)+"%"), esc))
		case "ends with":
			parts = append(parts, fmt.Sprintf("%s %s %s%s", textExpr(driver, col), like, next("%"+escapeLike(f.Value)), esc))
		case "is null":
			parts = append(parts, col+" IS NULL")
		case "is not null":
			parts = append(parts, col+" IS NOT NULL")
		case "in", "not in":
			items := splitCSV(f.Value)
			if len(items) == 0 {
				return "", nil, fmt.Errorf("%q needs at least one value", f.Op)
			}
			ph := make([]string, 0, len(items))
			for _, it := range items {
				ph = append(ph, next(it))
			}
			parts = append(parts, fmt.Sprintf("%s %s (%s)", col, strings.ToUpper(f.Op), strings.Join(ph, ", ")))
		default:
			return "", nil, fmt.Errorf("unsupported operator %q", f.Op)
		}
	}
	if len(parts) == 0 {
		return "", nil, nil
	}
	return " WHERE " + strings.Join(parts, " AND "), args, nil
}

// escapeLike neutralises LIKE wildcards typed literally by the user. Every LIKE built here
// carries an explicit ESCAPE '!' clause because the default escape character differs per engine.
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, "!", "!!")
	s = strings.ReplaceAll(s, "%", "!%")
	s = strings.ReplaceAll(s, "_", "!_")
	return s
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// BuildRowsSQL returns the paginated SELECT and COUNT statements plus args for a browse request.
func BuildRowsSQL(driver string, req RowsRequest, columns []string) (selectSQL, countSQL string, args []any, err error) {
	allowed := map[string]bool{}
	for _, c := range columns {
		allowed[c] = true
	}
	where, args, err := buildWhere(driver, req.Filters, allowed)
	if err != nil {
		return "", "", nil, err
	}
	from := " FROM " + qualifiedTable(driver, req.Schema, req.Table)
	countSQL = "SELECT COUNT(*)" + from + where

	order := ""
	if req.OrderBy != "" {
		if !allowed[req.OrderBy] {
			return "", "", nil, fmt.Errorf("unknown sort column %q", req.OrderBy)
		}
		order = " ORDER BY " + QuoteIdent(driver, req.OrderBy)
		if req.Desc {
			order += " DESC"
		}
	}
	if driver == "mssql" {
		if order == "" {
			order = " ORDER BY (SELECT NULL)"
		}
		selectSQL = fmt.Sprintf("SELECT *%s%s%s OFFSET %d ROWS FETCH NEXT %d ROWS ONLY", from, where, order, req.Offset, req.Limit)
	} else {
		selectSQL = fmt.Sprintf("SELECT *%s%s%s LIMIT %d OFFSET %d", from, where, order, req.Limit, req.Offset)
	}
	return selectSQL, countSQL, args, nil
}

// FetchRows runs a paginated, filtered SELECT over a table. columns must come from
// DescribeTable and is used to validate identifiers before they are interpolated.
func FetchRows(ctx context.Context, db *sql.DB, driver string, req RowsRequest, columns []string) (RowsResult, error) {
	if req.Limit <= 0 || req.Limit > 5000 {
		req.Limit = 100
	}
	if req.Offset < 0 {
		req.Offset = 0
	}
	selectSQL, countSQL, args, err := BuildRowsSQL(driver, req, columns)
	if err != nil {
		return RowsResult{}, err
	}
	start := time.Now()
	var total int64
	if err := db.QueryRowContext(ctx, countSQL, args...).Scan(&total); err != nil {
		return RowsResult{}, err
	}
	rows, err := db.QueryContext(ctx, selectSQL, args...)
	if err != nil {
		return RowsResult{}, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return RowsResult{}, err
	}
	out := RowsResult{Columns: cols, Rows: []map[string]any{}, Total: total, Limit: req.Limit, Offset: req.Offset, SQL: selectSQL}
	for rows.Next() {
		raw := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return RowsResult{}, err
		}
		row := map[string]any{}
		for i, c := range cols {
			row[c] = normalizeValue(raw[i])
		}
		out.Rows = append(out.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return RowsResult{}, err
	}
	out.RowCount = len(out.Rows)
	out.DurationMS = time.Since(start).Milliseconds()
	return out, nil
}

func ListIndexes(ctx context.Context, db *sql.DB, driver, schema, table string) ([]IndexInfo, error) {
	out := []IndexInfo{}
	switch driver {
	case "postgres":
		q := `SELECT i.relname, ix.indisunique, ix.indisprimary,
		        (SELECT string_agg(a.attname, ', ' ORDER BY k.ord)
		           FROM unnest(ix.indkey) WITH ORDINALITY AS k(attnum, ord)
		           JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum)
		      FROM pg_class t
		      JOIN pg_namespace n ON n.oid = t.relnamespace
		      JOIN pg_index ix ON ix.indrelid = t.oid
		      JOIN pg_class i ON i.oid = ix.indexrelid
		      WHERE n.nspname = $1 AND t.relname = $2
		      ORDER BY ix.indisprimary DESC, i.relname`
		rows, err := db.QueryContext(ctx, q, orDefault(schema, "public"), table)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var ix IndexInfo
			var cols sql.NullString
			if err := rows.Scan(&ix.Name, &ix.Unique, &ix.Primary, &cols); err != nil {
				return nil, err
			}
			ix.Columns = cols.String
			out = append(out, ix)
		}
		return out, rows.Err()
	case "mysql":
		q := `SELECT INDEX_NAME, GROUP_CONCAT(COLUMN_NAME ORDER BY SEQ_IN_INDEX SEPARATOR ', '), MIN(NON_UNIQUE) = 0, INDEX_NAME = 'PRIMARY'
		      FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ?
		      GROUP BY INDEX_NAME ORDER BY INDEX_NAME = 'PRIMARY' DESC, INDEX_NAME`
		rows, err := db.QueryContext(ctx, q, table)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var ix IndexInfo
			var cols sql.NullString
			var uniq, prim any
			if err := rows.Scan(&ix.Name, &cols, &uniq, &prim); err != nil {
				return nil, err
			}
			ix.Columns, ix.Unique, ix.Primary = cols.String, isTrue(uniq), isTrue(prim)
			out = append(out, ix)
		}
		return out, rows.Err()
	case "mssql":
		q := `SELECT i.name, STRING_AGG(c.name, ', ') WITHIN GROUP (ORDER BY ic.key_ordinal), i.is_unique, i.is_primary_key
		      FROM sys.indexes i
		      JOIN sys.index_columns ic ON ic.object_id = i.object_id AND ic.index_id = i.index_id
		      JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
		      WHERE i.object_id = OBJECT_ID(@p1) AND i.name IS NOT NULL
		      GROUP BY i.name, i.is_unique, i.is_primary_key
		      ORDER BY i.is_primary_key DESC, i.name`
		rows, err := db.QueryContext(ctx, q, QuoteIdent(driver, orDefault(schema, "dbo"))+"."+QuoteIdent(driver, table))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var ix IndexInfo
			var cols sql.NullString
			if err := rows.Scan(&ix.Name, &cols, &ix.Unique, &ix.Primary); err != nil {
				return nil, err
			}
			ix.Columns = cols.String
			out = append(out, ix)
		}
		return out, rows.Err()
	default: // sqlite
		rows, err := db.QueryContext(ctx, `PRAGMA index_list(`+QuoteIdent(driver, table)+`)`)
		if err != nil {
			return nil, err
		}
		type idx struct {
			name   string
			unique bool
			origin string
		}
		var list []idx
		for rows.Next() {
			var seq int
			var name, origin string
			var uniq, partial int
			if err := rows.Scan(&seq, &name, &uniq, &origin, &partial); err != nil {
				rows.Close()
				return nil, err
			}
			list = append(list, idx{name, uniq == 1, origin})
		}
		rows.Close()
		for _, ix := range list {
			crows, err := db.QueryContext(ctx, `PRAGMA index_info(`+QuoteIdent(driver, ix.name)+`)`)
			if err != nil {
				return nil, err
			}
			var cols []string
			for crows.Next() {
				var seqno, cid int
				var name sql.NullString
				if err := crows.Scan(&seqno, &cid, &name); err != nil {
					crows.Close()
					return nil, err
				}
				cols = append(cols, name.String)
			}
			crows.Close()
			out = append(out, IndexInfo{Name: ix.name, Columns: strings.Join(cols, ", "), Unique: ix.unique, Primary: ix.origin == "pk"})
		}
		return out, nil
	}
}
