package engine

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"
	"github.com/oceanbase/obkv-table-client-go/client"
	"github.com/oceanbase/obkv-table-client-go/client/filter"
	"github.com/oceanbase/obkv-table-client-go/client/option"
	"github.com/oceanbase/obkv-table-client-go/config"
	"github.com/oceanbase/obkv-table-client-go/table"

	"github.com/totoland/sqlmcp/internal/store"
)

// OBKV — OceanBase's table (NoSQL) API — is exposed with this model:
//
//   - table operations (browse, GET/SCAN/PUT/DEL, counts) go through the OBKV RPC client,
//     which bypasses the SQL layer;
//
//   - catalog data (tables, columns, primary keys, indexes) comes from OceanBase's
//     MySQL-compatible SQL port via information_schema, because the table API has no catalog;
//
//   - SQL typed into a query tab is executed on that same SQL port (OBKV tables are ordinary
//     OceanBase tables), everything else is parsed as a KV statement:
//
//     GET   <table> k=v[, k2=v2] [COLS c1,c2]
//     SCAN  <table> [WHERE c op v [AND ...]] [LIMIT n] [OFFSET n] [DESC] [COLS c1,c2]
//     COUNT <table> [WHERE ...]
//     PUT   <table> k=v[, ...] SET c=v[, ...]        (insert or update)
//     INSERT/UPDATE/REPLACE <table> k=v[, ...] SET c=v[, ...]
//     DELETE <table> k=v[, ...]
//
// Connection: Host = ODP (OceanBase Database Proxy) IP, Port = ODP RPC port (2885),
// User = "user@tenant#cluster", Database = database. The SQL port defaults to 2883 for
// ODP and 2881 for a direct observer (RPC 2882); override with `sqlport` on the DSN.
// DSN forms: `odp://host:2885/db?sqlport=2883` or a config-server URL
// `http://cfg-server/services?...&obkv_sys_user=root&obkv_sys_password=…&sqlhost=…&sqlport=2881`.
const (
	obkvDefaultRPCPort = 2885
	obkvScanBatch      = 1000
)

type obkvSource struct {
	cli     client.Client
	meta    *sql.DB // may be nil when the SQL port is unreachable
	metaErr error
	db      string
	mode    string // "odp" | "config"
}

func openOBKV(c store.Connection) (*obkvSource, error) {
	cfg := config.NewDefaultClientConfig()
	cfg.ConnConnectTimeOut = 8 * time.Second
	cfg.ConnLoginTimeout = 8 * time.Second
	cfg.OperationTimeOut = 30 * time.Second

	fullUser := strings.TrimSpace(c.User)
	if fullUser == "" {
		return nil, fmt.Errorf("obkv: user is required in the form user@tenant#cluster")
	}
	if !strings.Contains(fullUser, "@") {
		return nil, fmt.Errorf("obkv: user must be a full user name like root@sys#obcluster (got %q)", fullUser)
	}

	s := &obkvSource{db: strings.TrimSpace(c.Database)}
	var (
		cli                       client.Client
		err                       error
		sqlHost, sqlPortS, sqlDSN string
	)
	dsn := strings.TrimSpace(c.DSN)
	switch {
	case dsn == "":
		host := orDefault(c.Host, "127.0.0.1")
		rpcPort := orDefaultInt(c.Port, obkvDefaultRPCPort)
		s.mode = "odp"
		cli, err = client.NewOdpClient(fullUser, c.Password, host, rpcPort, s.db, cfg)
		sqlHost, sqlPortS = host, strconv.Itoa(obkvSQLPortFor(rpcPort))
	case strings.HasPrefix(dsn, "odp://"):
		u, perr := url.Parse(dsn)
		if perr != nil {
			return nil, fmt.Errorf("obkv DSN: %w", perr)
		}
		rpcPort := obkvDefaultRPCPort
		if p := u.Port(); p != "" {
			rpcPort, _ = strconv.Atoi(p)
		}
		if d := strings.Trim(u.Path, "/"); d != "" {
			s.db = d
		}
		s.mode = "odp"
		cli, err = client.NewOdpClient(fullUser, c.Password, u.Hostname(), rpcPort, s.db, cfg)
		sqlHost = u.Hostname()
		sqlPortS = orDefault(u.Query().Get("sqlport"), strconv.Itoa(obkvSQLPortFor(rpcPort)))
	case strings.HasPrefix(dsn, "http://") || strings.HasPrefix(dsn, "https://"):
		u, perr := url.Parse(dsn)
		if perr != nil {
			return nil, fmt.Errorf("obkv DSN: %w", perr)
		}
		q := u.Query()
		sysUser, sysPass := q.Get("obkv_sys_user"), q.Get("obkv_sys_password")
		sqlHost, sqlPortS, sqlDSN = q.Get("sqlhost"), orDefault(q.Get("sqlport"), "2881"), q.Get("sqldsn")
		for _, k := range []string{"obkv_sys_user", "obkv_sys_password", "sqlhost", "sqlport", "sqldsn"} {
			q.Del(k)
		}
		u.RawQuery = q.Encode()
		if sysUser == "" {
			return nil, fmt.Errorf("obkv: config-server mode needs obkv_sys_user (and obkv_sys_password) on the DSN")
		}
		s.mode = "config"
		cli, err = client.NewClient(u.String(), fullUser, c.Password, sysUser, sysPass, cfg)
	default:
		return nil, fmt.Errorf("obkv DSN must start with odp:// or http(s):// (config server)")
	}
	if err != nil {
		return nil, fmt.Errorf("obkv connect: %w", err)
	}
	s.cli = cli

	// Metadata connection over the MySQL protocol. Non-fatal: browsing explains what is missing.
	if sqlDSN == "" && sqlHost != "" {
		mc := mysqldrv.NewConfig()
		mc.User, mc.Passwd, mc.Net = fullUser, c.Password, "tcp"
		mc.Addr = net.JoinHostPort(sqlHost, sqlPortS)
		mc.DBName = s.db
		mc.ParseTime = true
		mc.Timeout = 8 * time.Second
		sqlDSN = mc.FormatDSN()
	}
	if sqlDSN != "" {
		db, derr := sql.Open("mysql", sqlDSN)
		if derr == nil {
			db.SetMaxOpenConns(3)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			derr = db.PingContext(ctx)
			cancel()
			if derr == nil {
				s.meta = db
			} else {
				_ = db.Close()
			}
		}
		if derr != nil {
			s.metaErr = fmt.Errorf("OBKV table API is connected, but the SQL port needed for table metadata is not (%s): %v. Set sqlport= on the DSN (ODP 2883, observer 2881)", net.JoinHostPort(sqlHost, sqlPortS), derr)
		}
	} else {
		s.metaErr = fmt.Errorf("OBKV table API is connected, but no SQL endpoint for table metadata is configured; add sqlhost=&sqlport= to the DSN")
	}
	return s, nil
}

func obkvSQLPortFor(rpcPort int) int {
	switch rpcPort {
	case 2882:
		return 2881
	default:
		return 2883
	}
}

func (s *obkvSource) Close() error {
	if s.cli != nil {
		s.cli.Close()
	}
	if s.meta != nil {
		return s.meta.Close()
	}
	return nil
}

func (s *obkvSource) Ping(ctx context.Context) error {
	if s.meta != nil {
		return s.meta.PingContext(ctx)
	}
	return nil // the RPC client authenticated at open time
}

func (s *obkvSource) needMeta() error {
	if s.meta == nil {
		return s.metaErr
	}
	return nil
}

func (s *obkvSource) ListTables(ctx context.Context) ([]TableInfo, error) {
	if err := s.needMeta(); err != nil {
		return nil, err
	}
	return ListTables(ctx, s.meta, "mysql")
}

func (s *obkvSource) ListSchemaColumns(ctx context.Context) ([]SchemaColumn, error) {
	if err := s.needMeta(); err != nil {
		return nil, err
	}
	return ListSchemaColumns(ctx, s.meta, "mysql")
}

func (s *obkvSource) DescribeTable(ctx context.Context, schema, tbl string) ([]ColumnInfo, error) {
	if err := s.needMeta(); err != nil {
		return nil, err
	}
	return DescribeTable(ctx, s.meta, "mysql", schema, tbl)
}

func (s *obkvSource) ListIndexes(ctx context.Context, schema, tbl string) ([]IndexInfo, error) {
	if err := s.needMeta(); err != nil {
		return nil, err
	}
	return ListIndexes(ctx, s.meta, "mysql", schema, tbl)
}

// primaryKeys returns PK column names in key order.
func (s *obkvSource) primaryKeys(ctx context.Context, tbl string) ([]string, error) {
	rows, err := s.meta.QueryContext(ctx, `SELECT COLUMN_NAME FROM information_schema.KEY_COLUMN_USAGE
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND CONSTRAINT_NAME = 'PRIMARY' ORDER BY ORDINAL_POSITION`, tbl)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pks []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		pks = append(pks, n)
	}
	return pks, rows.Err()
}

// obkvCoerce converts user text to the Go type the OBKV client expects for a column type
// (information_schema COLUMN_TYPE such as "bigint(20) unsigned", "varchar(64)", "datetime").
func obkvCoerce(colType, v string) (any, error) {
	if strings.EqualFold(strings.TrimSpace(v), "null") {
		return nil, nil
	}
	t := strings.ToLower(colType)
	if i := strings.Index(t, "("); i >= 0 {
		t = t[:i]
	}
	t = strings.TrimSpace(t)
	switch t {
	case "tinyint", "smallint", "mediumint", "int", "integer", "bigint", "year":
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not an integer", v)
		}
		return n, nil
	case "float", "double", "real":
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a number", v)
		}
		return f, nil
	case "datetime", "timestamp", "date":
		for _, layout := range []string{"2006-01-02 15:04:05.999999", "2006-01-02 15:04:05", "2006-01-02T15:04:05Z07:00", "2006-01-02"} {
			if ts, err := time.ParseInLocation(layout, strings.TrimSpace(v), time.Local); err == nil {
				if t == "timestamp" {
					return table.TimeStamp(ts), nil
				}
				return table.DateTime(ts), nil
			}
		}
		return nil, fmt.Errorf("%q is not a date/time (use YYYY-MM-DD HH:MM:SS)", v)
	default:
		return v, nil
	}
}

// obkvInfer types a literal when no column metadata is available.
func obkvInfer(v string, quoted bool) any {
	if quoted {
		return v
	}
	if strings.EqualFold(v, "null") {
		return nil
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(v, 64); err == nil {
		return f
	}
	return v
}

func obkvValue(v any) any {
	switch t := v.(type) {
	case table.DateTime:
		return time.Time(t).Format("2006-01-02 15:04:05")
	case table.TimeStamp:
		return time.Time(t).Format(time.RFC3339Nano)
	default:
		return normalizeValue(v)
	}
}

var obkvOps = map[string]filter.ObCompareOperator{
	"=": filter.Equal, "!=": filter.NotEqual, "<>": filter.NotEqual, ">": filter.GreaterThan, ">=": filter.GreaterOrEqualThan,
	"<": filter.LessThan, "<=": filter.LessOrEqualThan,
}

// buildOBKVFilter turns browse filters into an OBKV filter. types maps column -> COLUMN_TYPE.
func buildOBKVFilter(filters []Filter, types map[string]string) (filter.ObTableFilter, error) {
	var parts []filter.ObTableFilter
	for _, f := range filters {
		ct, ok := types[f.Column]
		if !ok {
			return nil, fmt.Errorf("unknown column %q", f.Column)
		}
		switch f.Op {
		case "=", "!=", ">", ">=", "<", "<=":
			v, err := obkvCoerce(ct, f.Value)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", f.Column, err)
			}
			parts = append(parts, filter.CompareVal(obkvOps[f.Op], f.Column, v))
		case "is null":
			parts = append(parts, filter.CompareVal(filter.IsNull, f.Column, nil))
		case "is not null":
			parts = append(parts, filter.CompareVal(filter.IsNotNull, f.Column, nil))
		case "in", "not in":
			items := splitCSV(f.Value)
			if len(items) == 0 {
				return nil, fmt.Errorf("%q needs at least one value", f.Op)
			}
			vals := make([]any, 0, len(items))
			for _, it := range items {
				v, err := obkvCoerce(ct, it)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", f.Column, err)
				}
				vals = append(vals, v)
			}
			if f.Op == "in" {
				parts = append(parts, filter.In(f.Column, vals...))
			} else {
				parts = append(parts, filter.NotIn(f.Column, vals...))
			}
		case "contains", "not contains", "starts with", "ends with":
			return nil, fmt.Errorf("operator %q is not supported by the OBKV table API; use =, comparisons, IN, or run SQL instead", f.Op)
		default:
			return nil, fmt.Errorf("unsupported operator %q", f.Op)
		}
	}
	switch len(parts) {
	case 0:
		return nil, nil
	case 1:
		return parts[0], nil
	default:
		return filter.AndList(parts...), nil
	}
}

// fullRange scans every row: [Min..Max] on every primary-key column.
func fullRange(pks []string) []*table.RangePair {
	start := make([]*table.Column, 0, len(pks))
	end := make([]*table.Column, 0, len(pks))
	for _, pk := range pks {
		start = append(start, table.NewColumn(pk, table.Min))
		end = append(end, table.NewColumn(pk, table.Max))
	}
	return []*table.RangePair{table.NewRangePair(start, end, true, true)}
}

func (s *obkvSource) tableMeta(ctx context.Context, tbl string) (cols []ColumnInfo, pks []string, types map[string]string, err error) {
	if err = s.needMeta(); err != nil {
		return
	}
	cols, err = DescribeTable(ctx, s.meta, "mysql", "", tbl)
	if err != nil {
		return
	}
	if len(cols) == 0 {
		err = fmt.Errorf("table %q not found in database %q", tbl, s.db)
		return
	}
	pks, err = s.primaryKeys(ctx, tbl)
	if err != nil {
		return
	}
	if len(pks) == 0 {
		err = fmt.Errorf("table %q has no primary key; the OBKV table API can only scan by primary key", tbl)
		return
	}
	types = make(map[string]string, len(cols))
	for _, c := range cols {
		types[c.Name] = c.Type
	}
	return
}

func (s *obkvSource) FetchRows(ctx context.Context, req RowsRequest) (RowsResult, error) {
	cols, pks, types, err := s.tableMeta(ctx, req.Table)
	if err != nil {
		return RowsResult{}, err
	}
	limit, offset := normalizeLimit(req.Limit, req.Offset)
	names := make([]string, 0, len(cols))
	for _, c := range cols {
		names = append(names, c.Name)
	}
	flt, err := buildOBKVFilter(req.Filters, types)
	if err != nil {
		return RowsResult{}, err
	}
	order := table.Forward
	if req.OrderBy != "" {
		if req.OrderBy != pks[0] {
			return RowsResult{}, fmt.Errorf("OBKV scans in primary-key order; sort by %q (asc/desc) or run SQL for other orderings", pks[0])
		}
		if req.Desc {
			order = table.Reverse
		}
	}
	ranges := fullRange(pks)
	opts := []option.ObQueryOption{
		option.WithQuerySelectColumns(names),
		option.WithQueryBatchSize(minInt(limit, obkvScanBatch)),
		option.WithQueryLimit(limit),
		option.WithQueryOffset(offset),
		option.WithQueryScanOrder(order),
	}
	if flt != nil {
		opts = append(opts, option.WithQueryFilter(flt))
	}
	start := time.Now()
	it, err := s.cli.Query(ctx, req.Table, ranges, opts...)
	if err != nil {
		return RowsResult{}, fmt.Errorf("obkv query: %w", err)
	}
	defer it.Close()
	rows := make([]map[string]any, 0, limit)
	for {
		r, err := it.Next()
		if err != nil {
			return RowsResult{}, fmt.Errorf("obkv query: %w", err)
		}
		if r == nil || len(rows) >= limit { // limit/offset apply per partition, so trim here too
			break
		}
		row := make(map[string]any, len(names))
		for _, n := range names {
			row[n] = obkvValue(r.Value(n))
		}
		rows = append(rows, row)
	}

	// Total via the aggregate executor; unknown (-1) when the cluster rejects it.
	total := int64(-1)
	aggOpts := []option.ObQueryOption{}
	if flt != nil {
		aggOpts = append(aggOpts, option.WithQueryFilter(flt))
	}
	if agg, err := s.cli.NewAggExecutor(req.Table, ranges, aggOpts...).Count().Execute(ctx); err == nil && agg != nil {
		if vals := agg.Values(); len(vals) > 0 {
			total = toInt64(vals[0])
		}
	}

	desc := fmt.Sprintf("OBKV SCAN %s [%s..%s]%s LIMIT %d OFFSET %d", req.Table, "MIN", "MAX", filterDesc(flt), limit, offset)
	return RowsResult{Columns: names, Rows: rows, RowCount: len(rows), Total: total, Limit: limit, Offset: offset, DurationMS: time.Since(start).Milliseconds(), SQL: desc}, nil
}

func filterDesc(f filter.ObTableFilter) string {
	if f == nil {
		return ""
	}
	return " WHERE " + fmt.Sprint(f)
}

func toInt64(v any) int64 {
	switch t := v.(type) {
	case int64:
		return t
	case int:
		return int64(t)
	case int32:
		return int64(t)
	case uint64:
		return int64(t)
	case float64:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(t, 10, 64)
		return n
	default:
		return -1
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ---- KV statements ----

type kvPair struct {
	Name   string
	Value  string
	Quoted bool
}

type kvCond struct {
	Column string
	Op     string // =, !=, >, >=, <, <=, IS NULL, IS NOT NULL, IN
	Value  string
	Quoted bool
	Values []kvPair // for IN
}

type kvStmt struct {
	Verb   string
	Table  string
	Keys   []kvPair
	Set    []kvPair
	Where  []kvCond
	Cols   []string
	Limit  int
	Offset int
	Desc   bool
}

var kvVerbs = map[string]bool{"GET": true, "SCAN": true, "COUNT": true, "PUT": true, "INSERT": true, "UPDATE": true, "REPLACE": true, "DELETE": true}

// isKVStatement decides between the KV mini-language and SQL. SQL forms (INSERT INTO,
// DELETE FROM, UPDATE t SET …) keep their SQL meaning.
func isKVStatement(text string) bool {
	toks, err := kvTokenize(text)
	if err != nil || len(toks) == 0 {
		return false
	}
	verb := strings.ToUpper(toks[0].text)
	if !kvVerbs[verb] {
		return false
	}
	switch verb {
	case "GET", "SCAN", "COUNT", "PUT":
		return true
	}
	if len(toks) < 2 {
		return false
	}
	second := strings.ToUpper(toks[1].text)
	if second == "INTO" || second == "FROM" || second == "LOW_PRIORITY" || second == "IGNORE" {
		return false
	}
	// UPDATE/INSERT/REPLACE/DELETE <table> k=v …  — the KV form has a key pair right after the table.
	if len(toks) < 3 {
		return verb == "DELETE"
	}
	third := strings.ToUpper(toks[2].text)
	return third != "SET" && third != "WHERE" && third != "VALUES" && third != "SELECT" && third != "("
}

type kvTok struct {
	text   string
	quoted bool
}

// kvTokenize splits on whitespace and the punctuation , ( ) = ! < > while keeping quoted
// strings intact; comparison operators are merged (>=, <=, !=, <>).
func kvTokenize(s string) ([]kvTok, error) {
	var (
		toks []kvTok
		cur  strings.Builder
		in   bool
	)
	flush := func() {
		if in {
			toks = append(toks, kvTok{text: cur.String()})
			cur.Reset()
			in = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			flush()
			q := c
			j := i + 1
			var b strings.Builder
			for ; j < len(s); j++ {
				if s[j] == '\\' && j+1 < len(s) && q != '`' {
					j++
					b.WriteByte(s[j])
					continue
				}
				if s[j] == q {
					if j+1 < len(s) && s[j+1] == q { // doubled quote
						b.WriteByte(q)
						j++
						continue
					}
					break
				}
				b.WriteByte(s[j])
			}
			if j >= len(s) {
				return nil, fmt.Errorf("unterminated quote")
			}
			toks = append(toks, kvTok{text: b.String(), quoted: q != '`'})
			i = j
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			flush()
		case c == ',' || c == '(' || c == ')':
			flush()
			toks = append(toks, kvTok{text: string(c)})
		case c == '=' || c == '!' || c == '<' || c == '>':
			flush()
			op := string(c)
			if i+1 < len(s) && (s[i+1] == '=' || (c == '<' && s[i+1] == '>')) {
				op += string(s[i+1])
				i++
			}
			toks = append(toks, kvTok{text: op})
		default:
			in = true
			cur.WriteByte(c)
		}
	}
	flush()
	return toks, nil
}

var kvKeywords = map[string]bool{"SET": true, "WHERE": true, "LIMIT": true, "OFFSET": true, "DESC": true, "ASC": true, "COLS": true, "AND": true}

// parseKV parses one KV statement.
func parseKV(text string) (*kvStmt, error) {
	toks, err := kvTokenize(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), ";")))
	if err != nil {
		return nil, err
	}
	if len(toks) < 2 {
		return nil, fmt.Errorf("expected: <GET|SCAN|COUNT|PUT|INSERT|UPDATE|REPLACE|DELETE> <table> …")
	}
	st := &kvStmt{Verb: strings.ToUpper(toks[0].text), Table: toks[1].text}
	if !kvVerbs[st.Verb] {
		return nil, fmt.Errorf("unknown verb %q", toks[0].text)
	}
	i := 2
	peekKW := func() string {
		if i < len(toks) && !toks[i].quoted {
			return strings.ToUpper(toks[i].text)
		}
		return ""
	}
	// pairs: NAME = VALUE [, NAME = VALUE]…
	parsePairs := func() ([]kvPair, error) {
		var out []kvPair
		for i < len(toks) {
			if kw := peekKW(); kvKeywords[kw] {
				break
			}
			if toks[i].text == "," {
				i++
				continue
			}
			if i+2 >= len(toks) || toks[i+1].text != "=" {
				return nil, fmt.Errorf("expected name = value near %q", toks[i].text)
			}
			out = append(out, kvPair{Name: toks[i].text, Value: toks[i+2].text, Quoted: toks[i+2].quoted})
			i += 3
		}
		return out, nil
	}
	if st.Verb != "SCAN" && st.Verb != "COUNT" {
		if st.Keys, err = parsePairs(); err != nil {
			return nil, err
		}
		if len(st.Keys) == 0 {
			return nil, fmt.Errorf("%s needs primary-key pairs, e.g. %s %s id=1", st.Verb, st.Verb, st.Table)
		}
	}
	for i < len(toks) {
		kw := peekKW()
		i++
		switch kw {
		case "SET":
			if st.Set, err = parsePairs(); err != nil {
				return nil, err
			}
		case "WHERE":
			for i < len(toks) {
				if k := peekKW(); k == "AND" {
					i++
					continue
				} else if kvKeywords[k] && k != "AND" {
					break
				}
				if i+1 >= len(toks) {
					return nil, fmt.Errorf("incomplete condition near %q", toks[i].text)
				}
				cond := kvCond{Column: toks[i].text}
				op := strings.ToUpper(toks[i+1].text)
				switch op {
				case "IS":
					if i+2 < len(toks) && strings.EqualFold(toks[i+2].text, "NOT") {
						cond.Op = "IS NOT NULL"
						i += 4
					} else {
						cond.Op = "IS NULL"
						i += 3
					}
				case "IN", "NOT":
					if op == "NOT" {
						i++
						cond.Op = "NOT IN"
					} else {
						cond.Op = "IN"
					}
					if i+2 >= len(toks) || toks[i+2].text != "(" {
						return nil, fmt.Errorf("IN needs a parenthesised list")
					}
					i += 3
					for i < len(toks) && toks[i].text != ")" {
						if toks[i].text != "," {
							cond.Values = append(cond.Values, kvPair{Value: toks[i].text, Quoted: toks[i].quoted})
						}
						i++
					}
					i++ // ')'
				case "=", "!=", "<>", ">", ">=", "<", "<=":
					if i+2 >= len(toks) {
						return nil, fmt.Errorf("missing value after %s", op)
					}
					cond.Op, cond.Value, cond.Quoted = op, toks[i+2].text, toks[i+2].quoted
					i += 3
				default:
					return nil, fmt.Errorf("unsupported operator %q in WHERE", toks[i+1].text)
				}
				st.Where = append(st.Where, cond)
			}
		case "LIMIT":
			if i >= len(toks) {
				return nil, fmt.Errorf("LIMIT needs a number")
			}
			st.Limit, err = strconv.Atoi(toks[i].text)
			if err != nil {
				return nil, fmt.Errorf("LIMIT needs a number")
			}
			i++
		case "OFFSET":
			if i >= len(toks) {
				return nil, fmt.Errorf("OFFSET needs a number")
			}
			st.Offset, err = strconv.Atoi(toks[i].text)
			if err != nil {
				return nil, fmt.Errorf("OFFSET needs a number")
			}
			i++
		case "DESC":
			st.Desc = true
		case "ASC":
		case "COLS":
			for i < len(toks) && !kvKeywords[peekKW()] {
				if toks[i].text != "," {
					st.Cols = append(st.Cols, toks[i].text)
				}
				i++
			}
		default:
			return nil, fmt.Errorf("unexpected %q", toks[i-1].text)
		}
	}
	return st, nil
}

func kvMutating(verb string) bool {
	switch verb {
	case "GET", "SCAN", "COUNT":
		return false
	}
	return true
}

func (s *obkvSource) Execute(ctx context.Context, text string, maxRows int, allowWrite bool) (QueryResult, error) {
	if maxRows <= 0 || maxRows > 5000 {
		maxRows = 500
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return QueryResult{}, fmt.Errorf("statement is empty")
	}
	if !isKVStatement(text) {
		if err := s.needMeta(); err != nil {
			return QueryResult{}, fmt.Errorf("SQL needs the OceanBase SQL port: %w", err)
		}
		return Execute(ctx, s.meta, text, maxRows, allowWrite)
	}
	st, err := parseKV(text)
	if err != nil {
		return QueryResult{}, err
	}
	mutating := kvMutating(st.Verb)
	if mutating && !allowWrite {
		return QueryResult{}, fmt.Errorf("%s is blocked (read-only). Enable writes on the connection to run statements that modify data", st.Verb)
	}

	// Column types when available; otherwise infer from literals.
	var cols []ColumnInfo
	types := map[string]string{}
	if s.meta != nil {
		if c, _, t, err := s.tableMeta(ctx, st.Table); err == nil {
			cols, types = c, t
		}
	}
	coerce := func(p kvPair) (any, error) {
		if ct, ok := types[p.Name]; ok && p.Name != "" {
			return obkvCoerce(ct, p.Value)
		}
		return obkvInfer(p.Value, p.Quoted), nil
	}
	toColumns := func(pairs []kvPair) ([]*table.Column, error) {
		out := make([]*table.Column, 0, len(pairs))
		for _, p := range pairs {
			v, err := coerce(p)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", p.Name, err)
			}
			out = append(out, table.NewColumn(p.Name, v))
		}
		return out, nil
	}
	selectCols := st.Cols
	if len(selectCols) == 0 {
		for _, c := range cols {
			selectCols = append(selectCols, c.Name)
		}
	}
	start := time.Now()
	res := QueryResult{Statement: st.Verb, Mutating: mutating, Columns: []string{}, Rows: []map[string]any{}}
	switch st.Verb {
	case "GET":
		rowKey, err := toColumns(st.Keys)
		if err != nil {
			return QueryResult{}, err
		}
		r, err := s.cli.Get(ctx, st.Table, rowKey, selectCols)
		if err != nil {
			return QueryResult{}, fmt.Errorf("obkv GET: %w", err)
		}
		if r != nil && !r.IsEmptySet() {
			vals := r.Values()
			row := map[string]any{}
			names := selectCols
			if len(names) == 0 {
				for k := range vals {
					names = append(names, k)
				}
			}
			for _, n := range names {
				row[n] = obkvValue(vals[n])
			}
			res.Columns, res.Rows = names, []map[string]any{row}
		} else {
			res.Columns = selectCols
		}
	case "SCAN", "COUNT":
		if s.meta == nil {
			return QueryResult{}, fmt.Errorf("%s needs table metadata (primary key) from the SQL port: %w", st.Verb, s.metaErr)
		}
		_, pks, _, err := s.tableMeta(ctx, st.Table)
		if err != nil {
			return QueryResult{}, err
		}
		var filters []Filter
		for _, c := range st.Where {
			f := Filter{Column: c.Column, Value: c.Value}
			switch c.Op {
			case "IS NULL":
				f.Op = "is null"
			case "IS NOT NULL":
				f.Op = "is not null"
			case "IN", "NOT IN":
				f.Op = strings.ToLower(c.Op)
				vs := make([]string, 0, len(c.Values))
				for _, v := range c.Values {
					vs = append(vs, v.Value)
				}
				f.Value = strings.Join(vs, ", ")
			case "<>":
				f.Op = "!="
			default:
				f.Op = c.Op
			}
			filters = append(filters, f)
		}
		flt, err := buildOBKVFilter(filters, types)
		if err != nil {
			return QueryResult{}, err
		}
		ranges := fullRange(pks)
		if st.Verb == "COUNT" {
			opts := []option.ObQueryOption{}
			if flt != nil {
				opts = append(opts, option.WithQueryFilter(flt))
			}
			agg, err := s.cli.NewAggExecutor(st.Table, ranges, opts...).Count().Execute(ctx)
			if err != nil {
				return QueryResult{}, fmt.Errorf("obkv COUNT: %w", err)
			}
			var n any = nil
			if vals := agg.Values(); len(vals) > 0 {
				n = obkvValue(vals[0])
			}
			res.Columns, res.Rows = []string{"count"}, []map[string]any{{"count": n}}
			break
		}
		limit := st.Limit
		if limit <= 0 || limit > maxRows {
			limit = maxRows
		}
		order := table.Forward
		if st.Desc {
			order = table.Reverse
		}
		opts := []option.ObQueryOption{option.WithQuerySelectColumns(selectCols), option.WithQueryBatchSize(minInt(limit, obkvScanBatch)), option.WithQueryLimit(limit), option.WithQueryOffset(st.Offset), option.WithQueryScanOrder(order)}
		if flt != nil {
			opts = append(opts, option.WithQueryFilter(flt))
		}
		it, err := s.cli.Query(ctx, st.Table, ranges, opts...)
		if err != nil {
			return QueryResult{}, fmt.Errorf("obkv SCAN: %w", err)
		}
		defer it.Close()
		res.Columns = selectCols
		for {
			r, err := it.Next()
			if err != nil {
				return QueryResult{}, fmt.Errorf("obkv SCAN: %w", err)
			}
			if r == nil || len(res.Rows) >= limit {
				break
			}
			row := map[string]any{}
			for _, n := range selectCols {
				row[n] = obkvValue(r.Value(n))
			}
			res.Rows = append(res.Rows, row)
		}
	case "PUT", "INSERT", "UPDATE", "REPLACE":
		if len(st.Set) == 0 {
			return QueryResult{}, fmt.Errorf("%s needs SET c=v[, …]", st.Verb)
		}
		rowKey, err := toColumns(st.Keys)
		if err != nil {
			return QueryResult{}, err
		}
		mut, err := toColumns(st.Set)
		if err != nil {
			return QueryResult{}, err
		}
		var n int64
		switch st.Verb {
		case "PUT":
			n, err = s.cli.InsertOrUpdate(ctx, st.Table, rowKey, mut)
		case "INSERT":
			n, err = s.cli.Insert(ctx, st.Table, rowKey, mut)
		case "UPDATE":
			n, err = s.cli.Update(ctx, st.Table, rowKey, mut)
		case "REPLACE":
			n, err = s.cli.Replace(ctx, st.Table, rowKey, mut)
		}
		if err != nil {
			return QueryResult{}, fmt.Errorf("obkv %s: %w", st.Verb, err)
		}
		res.RowsAffected = n
	case "DELETE":
		rowKey, err := toColumns(st.Keys)
		if err != nil {
			return QueryResult{}, err
		}
		n, err := s.cli.Delete(ctx, st.Table, rowKey)
		if err != nil {
			return QueryResult{}, fmt.Errorf("obkv DELETE: %w", err)
		}
		res.RowsAffected = n
	}
	res.RowCount = len(res.Rows)
	res.DurationMS = time.Since(start).Milliseconds()
	return res, nil
}
