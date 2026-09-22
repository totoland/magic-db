package engine

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/totoland/sqlmcp/internal/store"
)

// OpenSearch (and Elasticsearch-compatible) is exposed with this model:
//   - schema  = "" (none)
//   - table   = index or alias
//   - columns = "_id" + flattened mapping fields
//   - row     = one document (_source flattened to dotted keys)
//   - query   = either a REST request in Dev Tools syntax (`GET /_cat/indices?v`,
//     `POST /idx/_search` + JSON body) or SQL, which is sent to the SQL plugin.
const (
	osTypeIndex   = "INDEX"
	osTypeAlias   = "ALIAS"
	osFieldsCap   = 2000
	osTotalHits   = true
	osMaxBodyRead = 32 << 20
)

type osSource struct {
	base *url.URL
	user string
	pass string
	http *http.Client
}

func openOpenSearch(c store.Connection) (*osSource, error) {
	raw := strings.TrimSpace(c.DSN)
	if raw == "" {
		host := orDefault(c.Host, "127.0.0.1")
		if !strings.Contains(host, "://") {
			host = "http://" + host
		}
		u, err := url.Parse(host)
		if err != nil {
			return nil, fmt.Errorf("opensearch host: %w", err)
		}
		if u.Port() == "" {
			u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(orDefaultInt(c.Port, 9200)))
		}
		raw = u.String()
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("opensearch URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("opensearch URL must start with http:// or https://")
	}
	q := u.Query()
	insecure := q.Get("insecure") == "1" || strings.EqualFold(q.Get("insecure"), "true")
	u.RawQuery = ""
	u.Fragment = ""
	user, pass := c.User, c.Password
	if u.User != nil {
		user = u.User.Username()
		if p, ok := u.User.Password(); ok {
			pass = p
		}
		u.User = nil
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: insecure}, //nolint:gosec // user opted in via ?insecure=1 for self-signed dev clusters
		DialContext:         (&net.Dialer{Timeout: 8 * time.Second}).DialContext,
		TLSHandshakeTimeout: 8 * time.Second,
	}
	s := &osSource{base: u, user: user, pass: pass, http: &http.Client{Transport: tr, Timeout: 60 * time.Second}}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := s.Ping(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *osSource) Close() error { s.http.CloseIdleConnections(); return nil }

func (s *osSource) Ping(ctx context.Context) error {
	_, _, err := s.do(ctx, http.MethodGet, "/", nil)
	return err
}

// do performs one request. body may be nil, a string/[]byte (sent verbatim) or any
// JSON-marshalable value. Error responses are turned into readable errors.
func (s *osSource) do(ctx context.Context, method, path string, body any) (int, []byte, error) {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := *s.base
	if i := strings.Index(path, "?"); i >= 0 {
		u.RawQuery = path[i+1:]
		path = path[:i]
	}
	u.Path = s.base.Path + path
	var rdr io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		if strings.TrimSpace(b) != "" {
			rdr = strings.NewReader(b)
		}
	case []byte:
		if len(bytes.TrimSpace(b)) > 0 {
			rdr = bytes.NewReader(b)
		}
	default:
		js, err := json.Marshal(b)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(js)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rdr)
	if err != nil {
		return 0, nil, err
	}
	if rdr != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if s.user != "" || s.pass != "" {
		req.SetBasicAuth(s.user, s.pass)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, osMaxBodyRead))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if resp.StatusCode >= 400 {
		return resp.StatusCode, data, fmt.Errorf("opensearch %s %s: %s", method, path, osErrorMessage(resp.StatusCode, data))
	}
	return resp.StatusCode, data, nil
}

func osErrorMessage(status int, data []byte) string {
	var env struct {
		Error any `json:"error"`
	}
	if json.Unmarshal(data, &env) == nil && env.Error != nil {
		switch e := env.Error.(type) {
		case string:
			return fmt.Sprintf("%d %s", status, e)
		case map[string]any:
			if rc, ok := e["root_cause"].([]any); ok && len(rc) > 0 {
				if m, ok := rc[0].(map[string]any); ok {
					if r, ok := m["reason"].(string); ok && r != "" {
						return fmt.Sprintf("%d %s: %s", status, m["type"], r)
					}
				}
			}
			if r, ok := e["reason"].(string); ok {
				return fmt.Sprintf("%d %s: %s", status, e["type"], r)
			}
		}
	}
	msg := strings.TrimSpace(string(data))
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	return fmt.Sprintf("%d %s", status, msg)
}

func (s *osSource) ListTables(ctx context.Context) ([]TableInfo, error) {
	_, data, err := s.do(ctx, http.MethodGet, "/_cat/indices?format=json&h=index,status,health&s=index", nil)
	if err != nil {
		return nil, err
	}
	var idx []map[string]any
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, fmt.Errorf("unexpected _cat/indices response: %w", err)
	}
	out := []TableInfo{}
	for _, m := range idx {
		name, _ := m["index"].(string)
		if name == "" || strings.HasPrefix(name, ".") {
			continue // hide system indices
		}
		out = append(out, TableInfo{Schema: "", Name: name, Type: osTypeIndex})
	}
	if _, data, err := s.do(ctx, http.MethodGet, "/_cat/aliases?format=json&h=alias,index&s=alias", nil); err == nil {
		var al []map[string]any
		if json.Unmarshal(data, &al) == nil {
			seen := map[string]bool{}
			for _, m := range al {
				name, _ := m["alias"].(string)
				if name == "" || strings.HasPrefix(name, ".") || seen[name] {
					continue
				}
				seen[name] = true
				out = append(out, TableInfo{Schema: "", Name: name, Type: osTypeAlias})
			}
		}
	}
	return out, nil
}

// mappingFields flattens {"properties": {...}} into dotted field paths with types.
func mappingFields(props map[string]any, prefix string, out *[]ColumnInfo) {
	names := make([]string, 0, len(props))
	for n := range props {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if len(*out) >= osFieldsCap {
			return
		}
		m, _ := props[n].(map[string]any)
		full := n
		if prefix != "" {
			full = prefix + "." + n
		}
		typ, _ := m["type"].(string)
		sub, hasSub := m["properties"].(map[string]any)
		if typ == "" {
			typ = "object"
		}
		*out = append(*out, ColumnInfo{Name: full, Type: typ, Nullable: true})
		if hasSub {
			mappingFields(sub, full, out)
		}
	}
}

func (s *osSource) fieldsFor(ctx context.Context, index string) ([]ColumnInfo, error) {
	_, data, err := s.do(ctx, http.MethodGet, "/"+url.PathEscape(index)+"/_mapping", nil)
	if err != nil {
		return nil, err
	}
	var resp map[string]struct {
		Mappings struct {
			Properties map[string]any `json:"properties"`
		} `json:"mappings"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("unexpected _mapping response: %w", err)
	}
	// An alias may resolve to several indices; merge their fields.
	merged := map[string]ColumnInfo{}
	for _, m := range resp {
		var cols []ColumnInfo
		mappingFields(m.Mappings.Properties, "", &cols)
		for _, c := range cols {
			if _, ok := merged[c.Name]; !ok {
				merged[c.Name] = c
			}
		}
	}
	names := make([]string, 0, len(merged))
	for n := range merged {
		names = append(names, n)
	}
	sort.Strings(names)
	out := []ColumnInfo{{Name: "_id", Type: "_id", Nullable: false, PK: true}}
	for _, n := range names {
		out = append(out, merged[n])
	}
	return out, nil
}

func (s *osSource) DescribeTable(ctx context.Context, _, table string) ([]ColumnInfo, error) {
	return s.fieldsFor(ctx, table)
}

func (s *osSource) ListSchemaColumns(ctx context.Context) ([]SchemaColumn, error) {
	_, data, err := s.do(ctx, http.MethodGet, "/_mapping", nil)
	if err != nil {
		return nil, err
	}
	var resp map[string]struct {
		Mappings struct {
			Properties map[string]any `json:"properties"`
		} `json:"mappings"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("unexpected _mapping response: %w", err)
	}
	names := make([]string, 0, len(resp))
	for n := range resp {
		if !strings.HasPrefix(n, ".") {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	out := []SchemaColumn{}
	for _, idx := range names {
		var cols []ColumnInfo
		mappingFields(resp[idx].Mappings.Properties, "", &cols)
		out = append(out, SchemaColumn{Schema: "", Table: idx, Name: "_id", Type: "_id"})
		for _, c := range cols {
			out = append(out, SchemaColumn{Schema: "", Table: idx, Name: c.Name, Type: c.Type})
		}
		if len(out) > 20000 {
			break
		}
	}
	return out, nil
}

// ListIndexes shows index-level facts (shards, replicas, docs, size, aliases) in the Index tab.
func (s *osSource) ListIndexes(ctx context.Context, _, table string) ([]IndexInfo, error) {
	out := []IndexInfo{}
	if _, data, err := s.do(ctx, http.MethodGet, "/_cat/indices/"+url.PathEscape(table)+"?format=json&h=index,health,status,pri,rep,docs.count,store.size,uuid", nil); err == nil {
		var rows []map[string]any
		if json.Unmarshal(data, &rows) == nil {
			for _, r := range rows {
				idx, _ := r["index"].(string)
				for _, k := range []string{"health", "status", "pri", "rep", "docs.count", "store.size", "uuid"} {
					out = append(out, IndexInfo{Name: idx + " · " + k, Columns: fmt.Sprint(r[k])})
				}
			}
		}
	}
	if _, data, err := s.do(ctx, http.MethodGet, "/_cat/aliases/"+url.PathEscape(table)+"?format=json&h=alias,index", nil); err == nil {
		var rows []map[string]any
		if json.Unmarshal(data, &rows) == nil {
			for _, r := range rows {
				out = append(out, IndexInfo{Name: "alias " + fmt.Sprint(r["alias"]), Columns: "→ " + fmt.Sprint(r["index"])})
			}
		}
	}
	return out, nil
}

// BuildOSQuery translates a browse request into an OpenSearch _search body.
// Exported for tests. allowed must contain every referenced field.
func BuildOSQuery(req RowsRequest, allowed map[string]bool) (map[string]any, error) {
	limit, offset := normalizeLimit(req.Limit, req.Offset)
	var filter, mustNot []any
	for _, f := range req.Filters {
		if !allowed[f.Column] {
			return nil, fmt.Errorf("unknown field %q", f.Column)
		}
		if !validOp(f.Op) {
			return nil, fmt.Errorf("unsupported operator %q", f.Op)
		}
		col := f.Column
		isID := col == "_id"
		switch f.Op {
		case "=":
			if isID {
				filter = append(filter, map[string]any{"ids": map[string]any{"values": []string{f.Value}}})
			} else {
				filter = append(filter, map[string]any{"match_phrase": map[string]any{col: f.Value}})
			}
		case "!=":
			if isID {
				mustNot = append(mustNot, map[string]any{"ids": map[string]any{"values": []string{f.Value}}})
			} else {
				mustNot = append(mustNot, map[string]any{"match_phrase": map[string]any{col: f.Value}})
			}
		case ">", ">=", "<", "<=":
			op := map[string]string{">": "gt", ">=": "gte", "<": "lt", "<=": "lte"}[f.Op]
			filter = append(filter, map[string]any{"range": map[string]any{col: map[string]any{op: f.Value}}})
		case "contains":
			filter = append(filter, map[string]any{"wildcard": map[string]any{col: map[string]any{"value": "*" + osWildcardEscape(f.Value) + "*", "case_insensitive": true}}})
		case "not contains":
			mustNot = append(mustNot, map[string]any{"wildcard": map[string]any{col: map[string]any{"value": "*" + osWildcardEscape(f.Value) + "*", "case_insensitive": true}}})
		case "starts with":
			filter = append(filter, map[string]any{"prefix": map[string]any{col: map[string]any{"value": f.Value, "case_insensitive": true}}})
		case "ends with":
			filter = append(filter, map[string]any{"wildcard": map[string]any{col: map[string]any{"value": "*" + osWildcardEscape(f.Value), "case_insensitive": true}}})
		case "is null":
			mustNot = append(mustNot, map[string]any{"exists": map[string]any{"field": col}})
		case "is not null":
			filter = append(filter, map[string]any{"exists": map[string]any{"field": col}})
		case "in", "not in":
			items := splitCSV(f.Value)
			if len(items) == 0 {
				return nil, fmt.Errorf("%q needs at least one value", f.Op)
			}
			var clause map[string]any
			if isID {
				clause = map[string]any{"ids": map[string]any{"values": items}}
			} else {
				clause = map[string]any{"terms": map[string]any{col: items}}
			}
			if f.Op == "in" {
				filter = append(filter, clause)
			} else {
				mustNot = append(mustNot, clause)
			}
		}
	}
	body := map[string]any{"from": offset, "size": limit, "track_total_hits": osTotalHits}
	if len(filter) == 0 && len(mustNot) == 0 {
		body["query"] = map[string]any{"match_all": map[string]any{}}
	} else {
		b := map[string]any{}
		if len(filter) > 0 {
			b["filter"] = filter
		}
		if len(mustNot) > 0 {
			b["must_not"] = mustNot
		}
		body["query"] = map[string]any{"bool": b}
	}
	if req.OrderBy != "" {
		if !allowed[req.OrderBy] {
			return nil, fmt.Errorf("unknown sort field %q", req.OrderBy)
		}
		order := "asc"
		if req.Desc {
			order = "desc"
		}
		if req.OrderBy == "_id" {
			body["sort"] = []any{map[string]any{"_id": map[string]any{"order": order}}}
		} else {
			body["sort"] = []any{map[string]any{req.OrderBy: map[string]any{"order": order, "unmapped_type": "keyword"}}}
		}
	}
	return body, nil
}

func osWildcardEscape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "*", `\*`)
	s = strings.ReplaceAll(s, "?", `\?`)
	return s
}

func (s *osSource) FetchRows(ctx context.Context, req RowsRequest) (RowsResult, error) {
	cols, err := s.fieldsFor(ctx, req.Table)
	if err != nil {
		return RowsResult{}, err
	}
	allowed := map[string]bool{}
	names := make([]string, 0, len(cols))
	for _, c := range cols {
		allowed[c.Name] = true
		names = append(names, c.Name)
	}
	body, err := BuildOSQuery(req, allowed)
	if err != nil {
		return RowsResult{}, err
	}
	start := time.Now()
	_, data, err := s.do(ctx, http.MethodPost, "/"+url.PathEscape(req.Table)+"/_search", body)
	if err != nil {
		return RowsResult{}, err
	}
	rows, total, err := osHitsToRows(data, 0)
	if err != nil {
		return RowsResult{}, err
	}
	// Columns: mapping order first, then any extra keys seen in documents.
	seen := map[string]bool{}
	for _, n := range names {
		seen[n] = true
	}
	extra := []string{}
	for _, r := range rows {
		for k := range r {
			if !seen[k] && k != "_index" && k != "_score" {
				seen[k] = true
				extra = append(extra, k)
			}
		}
	}
	sort.Strings(extra)
	columns := append(names, extra...)
	for _, r := range rows {
		delete(r, "_index")
		delete(r, "_score")
		for _, c := range columns {
			if _, ok := r[c]; !ok {
				r[c] = nil
			}
		}
	}
	pretty, _ := json.MarshalIndent(body, "", "  ")
	limit, offset := normalizeLimit(req.Limit, req.Offset)
	return RowsResult{
		Columns: columns, Rows: rows, RowCount: len(rows), Total: total, Limit: limit, Offset: offset,
		DurationMS: time.Since(start).Milliseconds(),
		SQL:        "POST /" + req.Table + "/_search\n" + string(pretty),
	}, nil
}

// osHitsToRows flattens a _search response. maxRows <= 0 means unlimited.
func osHitsToRows(data []byte, maxRows int) ([]map[string]any, int64, error) {
	var resp struct {
		Hits struct {
			Total any `json:"total"`
			Hits  []struct {
				Index  string         `json:"_index"`
				ID     string         `json:"_id"`
				Score  any            `json:"_score"`
				Source map[string]any `json:"_source"`
				Fields map[string]any `json:"fields"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, 0, fmt.Errorf("unexpected _search response: %w", err)
	}
	var total int64
	switch t := resp.Hits.Total.(type) {
	case float64:
		total = int64(t)
	case map[string]any:
		if v, ok := t["value"].(float64); ok {
			total = int64(v)
		}
	}
	rows := make([]map[string]any, 0, len(resp.Hits.Hits))
	for _, h := range resp.Hits.Hits {
		if maxRows > 0 && len(rows) >= maxRows {
			break
		}
		row := map[string]any{"_index": h.Index, "_id": h.ID, "_score": h.Score}
		flattenJSON("", h.Source, row)
		for k, v := range h.Fields {
			if _, exists := row[k]; !exists {
				row[k] = v
			}
		}
		rows = append(rows, row)
	}
	return rows, total, nil
}

// ---- free-form queries ----

var osRestRE = regexp.MustCompile(`(?is)^\s*(GET|POST|PUT|DELETE|HEAD|PATCH)\s+(\S+)\s*(.*)$`)

// read-only endpoints reachable via POST
var osReadPOST = map[string]bool{
	"_search": true, "_count": true, "_msearch": true, "_explain": true, "_validate": true, "_field_caps": true,
	"_analyze": true, "_mget": true, "_termvectors": true, "_mtermvectors": true, "_rank_eval": true, "_render": true,
	"_sql": true, "_ppl": true, "_knn_search": true, "_search_shards": true, "_cat": true, "_nodes": true, "_cluster": true, "_stats": true,
}

// IsOSMutating classifies a REST request. GET/HEAD never mutate; POST only when the
// path targets a known read-only API; PUT/DELETE/PATCH always mutate.
func IsOSMutating(method, path string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead:
		return false
	case http.MethodPost:
		p := path
		if i := strings.Index(p, "?"); i >= 0 {
			p = p[:i]
		}
		for _, seg := range strings.Split(strings.Trim(p, "/"), "/") {
			if osReadPOST[seg] {
				return false
			}
		}
		return true
	default:
		return true
	}
}

func (s *osSource) Execute(ctx context.Context, text string, maxRows int, allowWrite bool) (QueryResult, error) {
	if maxRows <= 0 || maxRows > 5000 {
		maxRows = 500
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return QueryResult{}, fmt.Errorf("request is empty")
	}
	start := time.Now()
	if m := osRestRE.FindStringSubmatch(text); m != nil {
		method, path, body := strings.ToUpper(m[1]), m[2], strings.TrimSpace(m[3])
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		if strings.Contains(path, "/_cat") && !strings.Contains(path, "format=") {
			if strings.Contains(path, "?") {
				path += "&format=json"
			} else {
				path += "?format=json"
			}
		}
		mutating := IsOSMutating(method, path)
		if mutating && !allowWrite {
			return QueryResult{}, fmt.Errorf("%s %s is blocked (read-only). Enable writes on the connection to run requests that modify data", method, strings.SplitN(path, "?", 2)[0])
		}
		if body != "" && !json.Valid([]byte(body)) {
			// Allow NDJSON for _bulk / _msearch; otherwise insist on valid JSON so typos surface here.
			if !strings.Contains(path, "_bulk") && !strings.Contains(path, "_msearch") {
				return QueryResult{}, fmt.Errorf("request body is not valid JSON")
			}
			if !strings.HasSuffix(body, "\n") {
				body += "\n"
			}
		}
		_, data, err := s.do(ctx, method, path, body)
		if err != nil {
			return QueryResult{}, err
		}
		cols, rows := osResponseRows(data, maxRows)
		return QueryResult{Columns: cols, Rows: rows, RowCount: len(rows), DurationMS: time.Since(start).Milliseconds(), Statement: method, Mutating: mutating}, nil
	}

	// SQL via the SQL plugin.
	sqlText := strings.TrimSuffix(strings.TrimSpace(text), ";")
	mutating := IsMutating(sqlText)
	if mutating && !allowWrite {
		return QueryResult{}, fmt.Errorf("write SQL is blocked (read-only). Enable writes on the connection to run statements that modify data")
	}
	status, data, err := s.do(ctx, http.MethodPost, "/_plugins/_sql?format=jdbc", map[string]any{"query": sqlText})
	if err != nil {
		if status == http.StatusNotFound || status == http.StatusBadRequest && strings.Contains(err.Error(), "no handler") {
			return QueryResult{}, fmt.Errorf("the OpenSearch SQL plugin is not available on this cluster; use REST syntax instead, e.g. GET /_cat/indices or POST /my-index/_search {\"query\":{\"match_all\":{}}}")
		}
		return QueryResult{}, err
	}
	var resp struct {
		Schema []struct {
			Name  string `json:"name"`
			Alias string `json:"alias"`
			Type  string `json:"type"`
		} `json:"schema"`
		DataRows [][]any `json:"datarows"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return QueryResult{}, fmt.Errorf("unexpected SQL plugin response: %w", err)
	}
	cols := make([]string, 0, len(resp.Schema))
	for _, c := range resp.Schema {
		if c.Alias != "" {
			cols = append(cols, c.Alias)
		} else {
			cols = append(cols, c.Name)
		}
	}
	rows := make([]map[string]any, 0, len(resp.DataRows))
	for _, dr := range resp.DataRows {
		if len(rows) >= maxRows {
			break
		}
		row := map[string]any{}
		for i, c := range cols {
			if i < len(dr) {
				row[c] = dr[i]
			}
		}
		rows = append(rows, row)
	}
	return QueryResult{Columns: cols, Rows: rows, RowCount: len(rows), DurationMS: time.Since(start).Milliseconds(), Statement: firstKeyword(sqlText), Mutating: mutating}, nil
}

// osResponseRows renders any REST response as a grid: arrays → one row per element,
// _search responses → one row per hit, other objects → a single flattened row.
func osResponseRows(data []byte, maxRows int) ([]string, []map[string]any) {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return []string{"response"}, []map[string]any{{"response": string(data)}}
	}
	switch t := v.(type) {
	case []any:
		rows := make([]map[string]any, 0, len(t))
		var cols []string
		seen := map[string]bool{}
		for i, el := range t {
			if len(rows) >= maxRows {
				break
			}
			row := map[string]any{}
			if m, ok := el.(map[string]any); ok {
				flattenJSON("", m, row)
			} else {
				row["value"] = el
			}
			row["#"] = i + 1
			for k := range row {
				if !seen[k] {
					seen[k] = true
					cols = append(cols, k)
				}
			}
			rows = append(rows, row)
		}
		sort.SliceStable(cols, func(i, j int) bool {
			if cols[i] == "#" {
				return true
			}
			if cols[j] == "#" {
				return false
			}
			return false
		})
		return cols, rows
	case map[string]any:
		if hits, ok := t["hits"].(map[string]any); ok {
			if _, ok := hits["hits"].([]any); ok {
				rows, _, err := osHitsToRows(data, maxRows)
				if err == nil {
					cols := []string{"_index", "_id", "_score"}
					seen := map[string]bool{"_index": true, "_id": true, "_score": true}
					var extra []string
					for _, r := range rows {
						for k := range r {
							if !seen[k] {
								seen[k] = true
								extra = append(extra, k)
							}
						}
					}
					sort.Strings(extra)
					return append(cols, extra...), rows
				}
			}
		}
		if sch, ok := t["schema"].([]any); ok {
			if dr, ok := t["datarows"].([]any); ok {
				cols := make([]string, 0, len(sch))
				for _, c := range sch {
					if m, ok := c.(map[string]any); ok {
						if a, ok := m["alias"].(string); ok && a != "" {
							cols = append(cols, a)
						} else {
							cols = append(cols, fmt.Sprint(m["name"]))
						}
					}
				}
				rows := make([]map[string]any, 0, len(dr))
				for _, r := range dr {
					if len(rows) >= maxRows {
						break
					}
					vals, _ := r.([]any)
					row := map[string]any{}
					for i, c := range cols {
						if i < len(vals) {
							row[c] = vals[i]
						}
					}
					rows = append(rows, row)
				}
				return cols, rows
			}
		}
		row := map[string]any{}
		flattenJSON("", t, row)
		cols := make([]string, 0, len(row))
		for k := range row {
			cols = append(cols, k)
		}
		sort.Strings(cols)
		return cols, []map[string]any{row}
	default:
		return []string{"value"}, []map[string]any{{"value": v}}
	}
}
