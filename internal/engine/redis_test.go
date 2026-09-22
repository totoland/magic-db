package engine

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/totoland/sqlmcp/internal/store"
)

func newTestRedis(t *testing.T) (*miniredis.Miniredis, Source) {
	t.Helper()
	m := miniredis.RunT(t)
	m.Set("user:1", "alice")
	m.Set("user:2", "bob")
	m.HSet("user:1:profile", "name", "Alice", "city", "Bangkok")
	for _, v := range []string{"c", "b", "a"} {
		m.Lpush("queue:jobs", v)
	}
	m.SetAdd("tags", "x", "y")
	m.ZAdd("leaderboard", 10, "alice")
	m.ZAdd("leaderboard", 20, "bob")
	m.Set("plain", "no-prefix")
	m.SetTTL("user:2", 90*time.Second)
	m.DB(2).Set("other:1", "in-db-2")

	host, port, _ := splitHostPort(m.Addr())
	src, err := OpenSource(store.Connection{Driver: "redis", Host: host, Port: port})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return m, src
}

func splitHostPort(addr string) (string, int, error) {
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			p, err := strconv.Atoi(addr[i+1:])
			return addr[:i], p, err
		}
	}
	return addr, 0, nil
}

func TestRedisListTables(t *testing.T) {
	_, src := newTestRedis(t)
	defer src.Close()
	tables, err := src.ListTables(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, tb := range tables {
		got[tb.Schema+"/"+tb.Name] = tb.Type
	}
	for _, want := range []string{"db0/(all keys)", "db0/user", "db0/queue", "db0/(no prefix)", "db2/(all keys)", "db2/other"} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing table %s in %v", want, got)
		}
	}
	if got["db0/user"] != redisTypeNS || got["db0/(all keys)"] != redisTypeKeyspace {
		t.Errorf("unexpected types: %v", got)
	}
}

func TestRedisFetchRows(t *testing.T) {
	_, src := newTestRedis(t)
	defer src.Close()
	ctx := context.Background()

	// namespace + default sort by key
	res, err := src.FetchRows(ctx, RowsRequest{Schema: "db0", Table: "user", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 3 || res.RowCount != 3 {
		t.Fatalf("total=%d rows=%d", res.Total, res.RowCount)
	}
	if res.Rows[0]["key"] != "user:1" || res.Rows[0]["type"] != "string" || res.Rows[0]["value"] != "alice" {
		t.Errorf("row0=%v", res.Rows[0])
	}
	if res.Rows[1]["key"] != "user:1:profile" || res.Rows[1]["type"] != "hash" {
		t.Errorf("row1=%v", res.Rows[1])
	}
	if prof, ok := res.Rows[1]["value"].(map[string]string); !ok || prof["city"] != "Bangkok" {
		t.Errorf("hash value=%v", res.Rows[1]["value"])
	}
	if res.Rows[2]["key"] != "user:2" || res.Rows[2]["ttl"] == nil {
		t.Errorf("row2 should have ttl: %v", res.Rows[2])
	}
	if res.Rows[0]["ttl"] != nil {
		t.Errorf("user:1 has no expiry, ttl=%v", res.Rows[0]["ttl"])
	}

	// type filter + pagination + desc
	res, err = src.FetchRows(ctx, RowsRequest{Schema: "db0", Table: redisAllKeys, Filters: []Filter{{Column: "type", Op: "=", Value: "string"}}, Desc: true, Limit: 2, Offset: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 3 || res.RowCount != 2 || res.Rows[0]["key"] != "user:1" {
		t.Errorf("filtered: total=%d rows=%v", res.Total, res.Rows)
	}

	// key contains filter and no-prefix pseudo table
	res, err = src.FetchRows(ctx, RowsRequest{Schema: "db0", Table: redisNoPrefix, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{}
	for _, r := range res.Rows {
		keys = append(keys, r["key"].(string))
	}
	if len(keys) != 3 { // plain, tags, leaderboard
		t.Errorf("no-prefix keys=%v", keys)
	}
	res, err = src.FetchRows(ctx, RowsRequest{Schema: "db0", Table: redisAllKeys, Filters: []Filter{{Column: "key", Op: "contains", Value: "BOARD"}}, Limit: 10})
	if err != nil || res.Total != 1 || res.Rows[0]["type"] != "zset" {
		t.Fatalf("contains: %v %v", res, err)
	}
	if zs, ok := res.Rows[0]["value"].([]map[string]any); !ok || len(zs) != 2 || zs[1]["member"] != "bob" {
		t.Errorf("zset value=%v", res.Rows[0]["value"])
	}

	// other db
	res, err = src.FetchRows(ctx, RowsRequest{Schema: "db2", Table: "other", Limit: 10})
	if err != nil || res.Total != 1 || res.Rows[0]["value"] != "in-db-2" {
		t.Fatalf("db2: %v %v", res, err)
	}

	// unsupported filter column is a clear error
	if _, err := src.FetchRows(ctx, RowsRequest{Schema: "db0", Table: "user", Filters: []Filter{{Column: "value", Op: "contains", Value: "a"}}, Limit: 10}); err == nil {
		t.Error("expected error filtering on value")
	}
}

func TestRedisExecute(t *testing.T) {
	m, src := newTestRedis(t)
	defer src.Close()
	ctx := context.Background()

	res, err := src.Execute(ctx, "GET user:1", 100, false)
	if err != nil || res.Rows[0]["value"] != "alice" || res.Mutating {
		t.Fatalf("GET: %v %v", res, err)
	}
	res, err = src.Execute(ctx, "HGETALL user:1:profile", 100, false)
	if err != nil || len(res.Rows) != 2 || res.Columns[0] != "field" {
		t.Fatalf("HGETALL: %v %v", res, err)
	}
	res, err = src.Execute(ctx, `LRANGE queue:jobs 0 -1`, 100, false)
	if err != nil || len(res.Rows) != 3 || res.Rows[0]["value"] != "a" {
		t.Fatalf("LRANGE: %v %v", res, err)
	}
	res, err = src.Execute(ctx, "SCAN 0 MATCH user:* COUNT 100", 100, false)
	if err != nil || res.Columns[0] != "cursor" || len(res.Rows) != 3 {
		t.Fatalf("SCAN: %v %v", res, err)
	}

	// write blocked, then allowed
	if _, err := src.Execute(ctx, `SET user:3 "carol smith"`, 100, false); err == nil {
		t.Fatal("SET should be blocked when writes are off")
	}
	res, err = src.Execute(ctx, `SET user:3 "carol smith"`, 100, true)
	if err != nil || !res.Mutating {
		t.Fatalf("SET allowed: %v %v", res, err)
	}
	if v, _ := m.Get("user:3"); v != "carol smith" {
		t.Errorf("quoted arg not preserved: %q", v)
	}

	// multi-line: SELECT switches db, results tabulated per command
	res, err = src.Execute(ctx, "SELECT 2\nGET other:1", 100, false)
	if err != nil || len(res.Rows) != 2 || res.Rows[1]["reply"] != "in-db-2" {
		t.Fatalf("multi: %v %v", res, err)
	}

	// blocking commands refused outright
	if _, err := src.Execute(ctx, "SUBSCRIBE chan", 100, true); err == nil {
		t.Error("SUBSCRIBE should be refused")
	}
}

func TestRedisClassifier(t *testing.T) {
	cases := map[string]bool{
		"GET k": false, "hgetall h": false, "SCAN 0": false, "CONFIG GET maxmemory": false, "CONFIG SET maxmemory 1": true,
		"SET k v": true, "DEL k": true, "FLUSHALL": true, "SORT l ALPHA": false, "SORT l STORE out": true,
		"CLIENT LIST": false, "CLIENT KILL x": true, "EVAL 'return 1' 0": true, "EVAL_RO 'return 1' 0": false, "JSON.GET d": false, "JSON.SET d $ {}": true,
	}
	for line, want := range cases {
		args, err := splitRedisArgs(line)
		if err != nil {
			t.Fatal(err)
		}
		if got := IsRedisMutating(args); got != want {
			t.Errorf("%q mutating=%v want %v", line, got, want)
		}
	}
	args, err := splitRedisArgs(`SET "a key" 'it''s' "tab\there"`)
	if err != nil || len(args) != 4 || args[1] != "a key" || args[3] != "tab\there" {
		t.Errorf("split=%q err=%v", args, err)
	}
	if _, err := splitRedisArgs(`GET "unterminated`); err == nil {
		t.Error("expected unbalanced quote error")
	}
}
