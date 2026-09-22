package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/oceanbase/obkv-table-client-go/table"
)

func TestKVDetection(t *testing.T) {
	kv := []string{
		"GET users id=1",
		"scan users where age > 30 limit 10",
		"COUNT users",
		"PUT users id=1 SET name='bob'",
		"INSERT users id=1 SET name='x'",
		"UPDATE users id=1, region='th' SET name='x'",
		"DELETE users id=1",
		"REPLACE users id=1 SET a=1",
	}
	sqlish := []string{
		"SELECT * FROM users",
		"INSERT INTO users (id) VALUES (1)",
		"DELETE FROM users WHERE id = 1",
		"UPDATE users SET name='x' WHERE id=1",
		"SHOW TABLES",
		"DELETE",
	}
	for _, s := range kv {
		if !isKVStatement(s) {
			t.Errorf("%q should be KV", s)
		}
	}
	for _, s := range sqlish {
		if isKVStatement(s) {
			t.Errorf("%q should be SQL", s)
		}
	}
}

func TestParseKV(t *testing.T) {
	st, err := parseKV(`PUT users id=1, region = 'ap-southeast' SET name="O'Brien", score=9.5, note=NULL;`)
	if err != nil {
		t.Fatal(err)
	}
	if st.Verb != "PUT" || st.Table != "users" || len(st.Keys) != 2 || st.Keys[1].Value != "ap-southeast" || !st.Keys[1].Quoted {
		t.Errorf("keys=%+v", st.Keys)
	}
	if len(st.Set) != 3 || st.Set[0].Value != "O'Brien" || st.Set[1].Value != "9.5" || st.Set[1].Quoted || st.Set[2].Value != "NULL" {
		t.Errorf("set=%+v", st.Set)
	}

	st, err = parseKV(`SCAN orders WHERE status = 'paid' AND amount >= 100 AND region IN ('th', 'sg') AND deleted_at IS NULL AND note IS NOT NULL LIMIT 20 OFFSET 40 DESC COLS id, amount`)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Where) != 5 {
		t.Fatalf("where=%+v", st.Where)
	}
	if st.Where[0].Op != "=" || st.Where[0].Value != "paid" || st.Where[1].Op != ">=" || st.Where[1].Value != "100" {
		t.Errorf("where01=%+v", st.Where[:2])
	}
	if st.Where[2].Op != "IN" || len(st.Where[2].Values) != 2 || st.Where[2].Values[1].Value != "sg" {
		t.Errorf("in=%+v", st.Where[2])
	}
	if st.Where[3].Op != "IS NULL" || st.Where[4].Op != "IS NOT NULL" {
		t.Errorf("null ops=%+v", st.Where[3:])
	}
	if st.Limit != 20 || st.Offset != 40 || !st.Desc || strings.Join(st.Cols, ",") != "id,amount" {
		t.Errorf("tail=%+v", st)
	}

	if _, err := parseKV("GET users"); err == nil {
		t.Error("GET without keys must fail")
	}
	if _, err := parseKV("GET users id"); err == nil {
		t.Error("dangling key must fail")
	}
	if _, err := parseKV("SCAN users WHERE name LIKE 'a%'"); err == nil {
		t.Error("LIKE must be rejected")
	}
	if _, err := parseKV(`GET users name='unterminated`); err == nil {
		t.Error("unterminated quote must fail")
	}
}

func TestOBKVCoerce(t *testing.T) {
	if v, err := obkvCoerce("bigint(20)", " 42 "); err != nil || v != int64(42) {
		t.Errorf("bigint: %v %v", v, err)
	}
	if v, err := obkvCoerce("double", "1.5"); err != nil || v != 1.5 {
		t.Errorf("double: %v %v", v, err)
	}
	if v, err := obkvCoerce("varchar(32)", "123"); err != nil || v != "123" {
		t.Errorf("varchar keeps text: %v %v", v, err)
	}
	if v, err := obkvCoerce("int(11)", "NULL"); err != nil || v != nil {
		t.Errorf("null: %v %v", v, err)
	}
	if _, err := obkvCoerce("int(11)", "abc"); err == nil {
		t.Error("bad int must fail")
	}
	v, err := obkvCoerce("datetime", "2026-09-18 10:30:00")
	if err != nil {
		t.Fatal(err)
	}
	if dt, ok := v.(table.DateTime); !ok || time.Time(dt).Hour() != 10 {
		t.Errorf("datetime: %T %v", v, v)
	}
	if v, _ := obkvCoerce("timestamp", "2026-09-18"); v == nil {
		t.Error("timestamp date-only should parse")
	}
	if obkvInfer("7", false) != int64(7) || obkvInfer("7", true) != "7" || obkvInfer("null", false) != nil {
		t.Error("infer")
	}
}

func TestBuildOBKVFilter(t *testing.T) {
	types := map[string]string{"id": "bigint(20)", "name": "varchar(64)", "score": "double", "deleted": "datetime"}
	f, err := buildOBKVFilter([]Filter{
		{Column: "id", Op: ">=", Value: "10"}, {Column: "name", Op: "in", Value: "a, b"}, {Column: "deleted", Op: "is null"}, {Column: "score", Op: "!=", Value: "2.5"},
	}, types)
	if err != nil {
		t.Fatal(err)
	}
	if f == nil || !strings.Contains(f.String(), "id") || !strings.Contains(f.String(), "name") {
		t.Errorf("filter=%v", f)
	}
	if f, err := buildOBKVFilter(nil, types); err != nil || f != nil {
		t.Errorf("empty filter: %v %v", f, err)
	}
	if _, err := buildOBKVFilter([]Filter{{Column: "name", Op: "contains", Value: "x"}}, types); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Errorf("contains should be rejected clearly: %v", err)
	}
	if _, err := buildOBKVFilter([]Filter{{Column: "nope", Op: "=", Value: "x"}}, types); err == nil {
		t.Error("unknown column")
	}
	if _, err := buildOBKVFilter([]Filter{{Column: "id", Op: "=", Value: "abc"}}, types); err == nil {
		t.Error("type mismatch must fail")
	}
}

func TestFullRange(t *testing.T) {
	r := fullRange([]string{"tenant", "id"})
	if len(r) != 1 || len(r[0].Start()) != 2 || r[0].Start()[0].Value() != table.Min || r[0].End()[1].Value() != table.Max || !r[0].IncludeStart() || !r[0].IncludeEnd() {
		t.Errorf("range=%v", r[0])
	}
}

func TestOBKVOpenValidation(t *testing.T) {
	if _, err := openOBKV(storeConn("obkv", "", "")); err == nil || !strings.Contains(err.Error(), "user is required") {
		t.Errorf("missing user: %v", err)
	}
	if _, err := openOBKV(storeConn("obkv", "root", "")); err == nil || !strings.Contains(err.Error(), "full user name") {
		t.Errorf("short user: %v", err)
	}
	if _, err := openOBKV(storeConn("obkv", "root@sys#c", "mysql://x")); err == nil || !strings.Contains(err.Error(), "DSN must start") {
		t.Errorf("bad dsn: %v", err)
	}
	if _, err := openOBKV(storeConn("obkv", "root@sys#c", "http://cfg/services?ObRegion=c")); err == nil || !strings.Contains(err.Error(), "obkv_sys_user") {
		t.Errorf("config mode without sys user: %v", err)
	}
	if obkvSQLPortFor(2882) != 2881 || obkvSQLPortFor(2885) != 2883 {
		t.Error("sql port heuristics")
	}
}
