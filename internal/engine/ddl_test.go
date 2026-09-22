package engine

import "testing"

func TestIsDDL(t *testing.T) {
	yes := []string{"CREATE TABLE t(id int)", "-- c\nalter table t add x int", "DROP INDEX i", "TRUNCATE TABLE t", "CREATE INDEX i ON t(a)", "create or replace view v as select 1", "RENAME TABLE a TO b", "COMMENT ON TABLE t IS 'x'"}
	no := []string{"INSERT INTO t VALUES (1)", "UPDATE t SET a=1", "DELETE FROM t", "SELECT 1", "GRANT ALL ON t TO u", "WITH x AS (SELECT 1) SELECT * FROM x"}
	for _, s := range yes {
		if !IsDDL(s) {
			t.Errorf("%q should be DDL", s)
		}
	}
	for _, s := range no {
		if IsDDL(s) {
			t.Errorf("%q should not be DDL", s)
		}
	}
}

func TestDDLDescription(t *testing.T) {
	cases := map[string]string{
		"CREATE TABLE IF NOT EXISTS app.users (id INT)":       "create_table_users",
		"create unique index idx_users_email on users(email)": "create_index_idx_users_email",
		"ALTER TABLE `users` ADD COLUMN email TEXT":           "alter_table_users_add_column_email",
		"ALTER TABLE users DROP COLUMN email":                 "alter_table_users_drop_column_email",
		"DROP TABLE IF EXISTS orders;":                        "drop_table_orders",
		"TRUNCATE TABLE logs":                                 "truncate_table_logs",
		"CREATE OR REPLACE VIEW v_active AS SELECT * FROM t":  "create_view_v_active",
		"RENAME TABLE a TO b":                                 "rename_table_a",
		"INSERT INTO t VALUES (1)":                            "migration",
	}
	for sqlText, want := range cases {
		if got := DDLDescription(sqlText); got != want {
			t.Errorf("%q -> %q, want %q", sqlText, got, want)
		}
	}
}
