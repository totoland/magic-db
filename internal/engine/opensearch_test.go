package engine

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/totoland/sqlmcp/internal/store"
)

// fakeOS is a minimal OpenSearch look-alike covering the endpoints the source uses.
func fakeOS(t *testing.T) (*httptest.Server, *[]string, *map[string]any) {
	t.Helper()
	var calls []string
	lastBody := map[string]any{}
	mapping := map[string]any{
		"products": map[string]any{"mappings": map[string]any{"properties": map[string]any{
			"name":  map[string]any{"type": "text", "fields": map[string]any{"keyword": map[string]any{"type": "keyword"}}},
			"price": map[string]any{"type": "float"},
			"meta":  map[string]any{"properties": map[string]any{"brand": map[string]any{"type": "keyword"}, "tags": map[string]any{"type": "keyword"}}},
		}}},
	}
	h := http.NewServeMux()
	h.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":{"root_cause":[{"type":"security_exception","reason":"missing credentials"}]}}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		if len(body) > 0 && json.Valid(body) {
			var b map[string]any
			_ = json.Unmarshal(body, &b)
			lastBody = b
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/":
			_, _ = w.Write([]byte(`{"name":"node-1","version":{"number":"2.15.0","distribution":"opensearch"}}`))
		case r.URL.Path == "/_cat/indices":
			_, _ = w.Write([]byte(`[{"index":".kibana","status":"open"},{"index":"products","status":"open"},{"index":"orders","status":"open"}]`))
		case strings.HasPrefix(r.URL.Path, "/_cat/indices/"):
			_, _ = w.Write([]byte(`[{"index":"products","health":"green","status":"open","pri":"1","rep":"1","docs.count":"3","store.size":"10kb","uuid":"abc"}]`))
		case r.URL.Path == "/_cat/aliases":
			_, _ = w.Write([]byte(`[{"alias":"catalog","index":"products"}]`))
		case strings.HasPrefix(r.URL.Path, "/_cat/aliases/"):
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/_mapping" || r.URL.Path == "/products/_mapping" || r.URL.Path == "/catalog/_mapping":
			_ = json.NewEncoder(w).Encode(mapping)
		case r.URL.Path == "/products/_search" || r.URL.Path == "/catalog/_search":
			_, _ = w.Write([]byte(`{"hits":{"total":{"value":42,"relation":"eq"},"hits":[
				{"_index":"products","_id":"p1","_score":1,"_source":{"name":"Widget","price":9.5,"meta":{"brand":"Acme","tags":["a","b"]}}},
				{"_index":"products","_id":"p2","_score":1,"_source":{"name":"Gadget","price":19,"extra":"unmapped"}}]}}`))
		case r.URL.Path == "/_plugins/_sql":
			_, _ = w.Write([]byte(`{"schema":[{"name":"name","type":"text"},{"name":"price","type":"float"}],"datarows":[["Widget",9.5],["Gadget",19]],"total":2,"size":2,"status":200}`))
		case r.Method == "PUT" || r.Method == "DELETE":
			_, _ = w.Write([]byte(`{"acknowledged":true,"index":"products"}`))
		default:
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"type":"index_not_found_exception","reason":"no such index [nope]"},"status":404}`))
		}
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, &calls, &lastBody
}

func TestOpenSearchSource(t *testing.T) {
	srv, calls, lastBody := fakeOS(t)
	ctx := context.Background()

	// Missing credentials surface the server's reason.
	if _, err := OpenSource(store.Connection{Driver: "opensearch", Host: srv.URL}); err == nil || !strings.Contains(err.Error(), "missing credentials") {
		t.Fatalf("expected auth error, got %v", err)
	}
	src, err := OpenSource(store.Connection{Driver: "opensearch", Host: srv.URL, User: "admin", Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	tables, err := src.ListTables(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, tb := range tables {
		names = append(names, tb.Name+":"+tb.Type)
	}
	if strings.Join(names, ",") != "products:INDEX,orders:INDEX,catalog:ALIAS" {
		t.Errorf("tables=%v (system index must be hidden)", names)
	}

	cols, err := src.DescribeTable(ctx, "", "products")
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, c := range cols {
		got = append(got, c.Name+"("+c.Type+")")
	}
	if strings.Join(got, " ") != "_id(_id) meta(object) meta.brand(keyword) meta.tags(keyword) name(text) price(float)" {
		t.Errorf("columns=%v", got)
	}

	res, err := src.FetchRows(ctx, RowsRequest{Table: "products", Limit: 50, Offset: 100, OrderBy: "price", Desc: true,
		Filters: []Filter{{Column: "name", Op: "contains", Value: "wid*"}, {Column: "price", Op: ">=", Value: "5"}, {Column: "meta.brand", Op: "in", Value: "Acme, Bolt"}, {Column: "_id", Op: "!=", Value: "p9"}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 42 || res.RowCount != 2 {
		t.Errorf("total=%d rows=%d", res.Total, res.RowCount)
	}
	if res.Rows[0]["_id"] != "p1" || res.Rows[0]["meta.brand"] != "Acme" || res.Rows[1]["extra"] != "unmapped" || res.Rows[1]["meta.brand"] != nil {
		t.Errorf("rows=%v", res.Rows)
	}
	if res.Columns[0] != "_id" || res.Columns[len(res.Columns)-1] != "extra" {
		t.Errorf("columns=%v", res.Columns)
	}
	// Inspect the query the fake received.
	b := *lastBody
	if b["from"] != float64(100) || b["size"] != float64(50) || b["track_total_hits"] != true {
		t.Errorf("paging=%v", b)
	}
	q := b["query"].(map[string]any)["bool"].(map[string]any)
	filter := q["filter"].([]any)
	if len(filter) != 3 || len(q["must_not"].([]any)) != 1 {
		t.Errorf("clauses=%v", q)
	}
	wc := filter[0].(map[string]any)["wildcard"].(map[string]any)["name"].(map[string]any)
	if wc["value"] != `*wid\**` || wc["case_insensitive"] != true {
		t.Errorf("wildcard=%v", wc)
	}
	if rg := filter[1].(map[string]any)["range"].(map[string]any)["price"].(map[string]any); rg["gte"] != "5" {
		t.Errorf("range=%v", rg)
	}
	if terms := filter[2].(map[string]any)["terms"].(map[string]any)["meta.brand"].([]any); len(terms) != 2 || terms[1] != "Bolt" {
		t.Errorf("terms=%v", terms)
	}
	if srt := b["sort"].([]any)[0].(map[string]any)["price"].(map[string]any); srt["order"] != "desc" {
		t.Errorf("sort=%v", srt)
	}

	// Unknown field is rejected before any request.
	before := len(*calls)
	if _, err := src.FetchRows(ctx, RowsRequest{Table: "products", Filters: []Filter{{Column: "nope", Op: "=", Value: "1"}}}); err == nil {
		t.Error("expected unknown field error")
	}
	if len(*calls) != before+1 { // only the _mapping lookup
		t.Errorf("unexpected requests: %v", (*calls)[before:])
	}

	// Execute: REST GET (auto format=json for _cat), search response, SQL plugin, write gating.
	qr, err := src.Execute(ctx, "GET _cat/indices?v", 100, false)
	if err != nil || len(qr.Rows) != 3 || qr.Mutating {
		t.Fatalf("cat: %v %v", qr, err)
	}
	if last := (*calls)[len(*calls)-1]; !strings.Contains(last, "format=json") {
		t.Errorf("format=json not appended: %s", last)
	}
	qr, err = src.Execute(ctx, "POST /products/_search\n{\"query\": {\"match_all\": {}}}", 100, false)
	if err != nil || len(qr.Rows) != 2 || qr.Rows[0]["_id"] != "p1" || qr.Columns[0] != "_index" {
		t.Fatalf("search: %v %v", qr, err)
	}
	qr, err = src.Execute(ctx, "SELECT name, price FROM products LIMIT 2;", 100, false)
	if err != nil || len(qr.Rows) != 2 || qr.Rows[1]["price"] != float64(19) || qr.Statement != "SELECT" {
		t.Fatalf("sql: %v %v", qr, err)
	}
	if (*lastBody)["query"] != "SELECT name, price FROM products LIMIT 2" {
		t.Errorf("sql body=%v", *lastBody)
	}
	if _, err := src.Execute(ctx, "DELETE /products", 100, false); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("DELETE must be blocked: %v", err)
	}
	if _, err := src.Execute(ctx, "PUT /products/_doc/1\n{\"name\":\"x\"}", 100, false); err == nil {
		t.Fatal("PUT must be blocked")
	}
	qr, err = src.Execute(ctx, "DELETE /products", 100, true)
	if err != nil || !qr.Mutating || qr.Rows[0]["acknowledged"] != true {
		t.Fatalf("DELETE allowed: %v %v", qr, err)
	}
	if _, err := src.Execute(ctx, "POST /products/_search\n{not json", 100, false); err == nil {
		t.Error("invalid JSON body must be rejected")
	}
	if _, err := src.Execute(ctx, "GET /nope/_search", 100, false); err == nil || !strings.Contains(err.Error(), "no such index") {
		t.Errorf("error reason not surfaced: %v", err)
	}
}

func TestIsOSMutating(t *testing.T) {
	cases := map[string]bool{
		"GET /_cat/indices": false, "HEAD /idx": false, "POST /idx/_search": false, "POST /idx/_count?q=x": false,
		"POST /_plugins/_sql": false, "POST /idx/_doc": true, "POST /_bulk": true, "POST /idx/_update_by_query": true,
		"PUT /idx": true, "DELETE /idx/_doc/1": true, "POST /idx/_delete_by_query": true, "POST /_validate/query": false,
	}
	for line, want := range cases {
		parts := strings.SplitN(line, " ", 2)
		if got := IsOSMutating(parts[0], parts[1]); got != want {
			t.Errorf("%s mutating=%v want %v", line, got, want)
		}
	}
}
