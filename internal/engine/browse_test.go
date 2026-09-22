package engine

import "testing"

func TestBuildRowsSQL(t *testing.T) {
	cols := []string{"id", "name", "created_at"}
	req := RowsRequest{
		Schema:  "app",
		Table:   "users",
		Filters: []Filter{{Column: "name", Op: "contains", Value: "bob"}, {Column: "id", Op: ">=", Value: "10"}, {Column: "created_at", Op: "is not null"}},
		OrderBy: "id", Desc: true, Limit: 50, Offset: 100,
	}
	cases := map[string]struct {
		sel, cnt string
		nargs    int
	}{
		"postgres": {
			`SELECT * FROM "app"."users" WHERE "name"::text ILIKE $1 ESCAPE '!' AND "id" >= $2 AND "created_at" IS NOT NULL ORDER BY "id" DESC LIMIT 50 OFFSET 100`,
			`SELECT COUNT(*) FROM "app"."users" WHERE "name"::text ILIKE $1 ESCAPE '!' AND "id" >= $2 AND "created_at" IS NOT NULL`, 2},
		"mysql": {
			"SELECT * FROM `app`.`users` WHERE `name` LIKE ? ESCAPE '!' AND `id` >= ? AND `created_at` IS NOT NULL ORDER BY `id` DESC LIMIT 50 OFFSET 100",
			"SELECT COUNT(*) FROM `app`.`users` WHERE `name` LIKE ? ESCAPE '!' AND `id` >= ? AND `created_at` IS NOT NULL", 2},
		"mssql": {
			`SELECT * FROM [app].[users] WHERE CAST([name] AS NVARCHAR(MAX)) LIKE @p1 ESCAPE '!' AND [id] >= @p2 AND [created_at] IS NOT NULL ORDER BY [id] DESC OFFSET 100 ROWS FETCH NEXT 50 ROWS ONLY`,
			`SELECT COUNT(*) FROM [app].[users] WHERE CAST([name] AS NVARCHAR(MAX)) LIKE @p1 ESCAPE '!' AND [id] >= @p2 AND [created_at] IS NOT NULL`, 2},
	}
	for driver, want := range cases {
		sel, cnt, args, err := BuildRowsSQL(driver, req, cols)
		if err != nil {
			t.Fatalf("%s: %v", driver, err)
		}
		if sel != want.sel {
			t.Errorf("%s select:\n got %s\nwant %s", driver, sel, want.sel)
		}
		if cnt != want.cnt {
			t.Errorf("%s count:\n got %s\nwant %s", driver, cnt, want.cnt)
		}
		if len(args) != want.nargs {
			t.Errorf("%s args=%d want %d", driver, len(args), want.nargs)
		}
		if args[0] != "%bob%" {
			t.Errorf("%s like arg=%v", driver, args[0])
		}
	}
}

func TestEscapeLike(t *testing.T) {
	if got := escapeLike("50%_off!"); got != "50!%!_off!!" {
		t.Fatalf("got %q", got)
	}
}

func TestBuildRowsSQLSqliteAndErrors(t *testing.T) {
	sel, _, _, err := BuildRowsSQL("sqlite", RowsRequest{Schema: "main", Table: "t", Limit: 10}, []string{"a"})
	if err != nil || sel != `SELECT * FROM "t" LIMIT 10 OFFSET 0` {
		t.Fatalf("sqlite: %q %v", sel, err)
	}
	sel, _, args, err := BuildRowsSQL("sqlite", RowsRequest{Table: "t", Limit: 10, Filters: []Filter{{Column: "a", Op: "in", Value: "1, 2,3"}}}, []string{"a"})
	if err != nil || sel != `SELECT * FROM "t" WHERE "a" IN (?, ?, ?) LIMIT 10 OFFSET 0` || len(args) != 3 {
		t.Fatalf("in: %q %v %v", sel, args, err)
	}
	if _, _, _, err := BuildRowsSQL("sqlite", RowsRequest{Table: "t", Limit: 10, Filters: []Filter{{Column: `x" OR 1=1 --`, Op: "=", Value: "1"}}}, []string{"a"}); err == nil {
		t.Fatal("expected unknown column error")
	}
	if _, _, _, err := BuildRowsSQL("sqlite", RowsRequest{Table: "t", Limit: 10, OrderBy: "nope"}, []string{"a"}); err == nil {
		t.Fatal("expected unknown sort column error")
	}
	if _, _, _, err := BuildRowsSQL("sqlite", RowsRequest{Table: "t", Limit: 10, Filters: []Filter{{Column: "a", Op: "like", Value: "1"}}}, []string{"a"}); err == nil {
		t.Fatal("expected unsupported operator error")
	}
}
