package sqlclass_test

import (
	"slices"
	"testing"

	"github.com/sollniss/dokime/internal/sqlclass"
	"github.com/sollniss/dokime/statement/sqlscan"
)

func TestClassify_FindsVerbKindAndTargets(t *testing.T) {
	tests := []struct {
		sql     string
		verb    string
		kind    sqlclass.Kind
		targets []string
	}{
		{"SELECT * FROM users WHERE id = $1", "SELECT", sqlclass.Read, []string{"users"}},
		{"select u.name from Users u join orders o on o.user_id = u.id", "SELECT", sqlclass.Read,
			[]string{"users", "orders"}},
		{"SELECT * FROM a, b AS bb, public.c WHERE a.x IN (1, 2)", "SELECT", sqlclass.Read,
			[]string{"a", "b", "public.c"}},
		{`SELECT * FROM "Users"`, "SELECT", sqlclass.Read, []string{"Users"}},
		{"SELECT * FROM `orders`", "SELECT", sqlclass.Read, []string{"orders"}},
		{"SELECT * FROM [dbo].[Orders]", "SELECT", sqlclass.Read, []string{"dbo.Orders"}},
		{"SELECT extract(year FROM created_at), trim(both ' ' from name) FROM events",
			"SELECT", sqlclass.Read, []string{"events"}},
		{"SELECT a IS DISTINCT FROM b FROM t", "SELECT", sqlclass.Read, []string{"t"}},
		{"SELECT * FROM generate_series(1, 3) g", "SELECT", sqlclass.Read, nil},
		{"SELECT * FROM t WHERE id IN (SELECT t_id FROM u)", "SELECT", sqlclass.Read,
			[]string{"t", "u"}},
		{"SELECT coalesce((SELECT max(v) FROM s), 0)", "SELECT", sqlclass.Read, []string{"s"}},
		{"SELECT 1", "SELECT", sqlclass.Read, nil},
		{"SELECT * FROM t FOR UPDATE", "SELECT", sqlclass.Read, []string{"t"}},

		{"INSERT INTO users (name, email) VALUES (?, ?) RETURNING id", "INSERT", sqlclass.Write,
			[]string{"users"}},
		{"INSERT INTO t (a) VALUES (1) ON CONFLICT (a) DO UPDATE SET a = excluded.a", "INSERT",
			sqlclass.Write, []string{"t"}},
		{"INSERT INTO archive SELECT * FROM orders WHERE done", "INSERT", sqlclass.Write,
			[]string{"archive", "orders"}},
		{"UPDATE accounts SET balance = balance - $1 WHERE id = $2", "UPDATE", sqlclass.Write,
			[]string{"accounts"}},
		{"UPDATE ONLY accounts a SET x = 1 FROM limits l WHERE a.id = l.id", "UPDATE",
			sqlclass.Write, []string{"accounts", "limits"}},
		{"UPDATE t1, t2 SET t1.a = t2.a", "UPDATE", sqlclass.Write, []string{"t1", "t2"}},
		{"DELETE FROM sessions WHERE expires < now()", "DELETE", sqlclass.Write,
			[]string{"sessions"}},
		{"DELETE FROM t USING u WHERE t.id = u.id", "DELETE", sqlclass.Write, []string{"t", "u"}},
		{"MERGE INTO stock s USING deliveries d ON s.id = d.id WHEN MATCHED THEN UPDATE SET n = d.n",
			"MERGE", sqlclass.Write, []string{"stock", "deliveries"}},
		{"REPLACE INTO kv (k, v) VALUES (?, ?)", "REPLACE", sqlclass.Write, []string{"kv"}},
		{"TRUNCATE TABLE logs", "TRUNCATE", sqlclass.Write, []string{"logs"}},
		{"TRUNCATE logs", "TRUNCATE", sqlclass.Write, []string{"logs"}},
		{"COPY items FROM STDIN", "COPY", sqlclass.Write, []string{"items"}},
		{"COPY items TO STDOUT", "COPY", sqlclass.Read, []string{"items"}},

		{"WITH recent AS (SELECT * FROM orders) SELECT * FROM recent JOIN users ON true",
			"SELECT", sqlclass.Read, []string{"users", "orders"}},
		{"WITH RECURSIVE tree(id) AS (SELECT id FROM nodes) UPDATE nodes SET seen = true",
			"UPDATE", sqlclass.Write, []string{"nodes"}},
		{"WITH moved AS (DELETE FROM queue RETURNING *) SELECT count(*) FROM moved",
			"SELECT", sqlclass.Write, []string{"queue"}},

		{"BEGIN", "BEGIN", sqlclass.Tx, nil},
		{"START TRANSACTION", "START", sqlclass.Tx, nil},
		{"COMMIT", "COMMIT", sqlclass.Tx, nil},
		{"ROLLBACK TO SAVEPOINT s1", "ROLLBACK", sqlclass.Tx, nil},

		{"CREATE TABLE IF NOT EXISTS users (id int REFERENCES orgs(id))", "CREATE", sqlclass.DDL,
			[]string{"users"}},
		{"DROP TABLE IF EXISTS a, b", "DROP", sqlclass.DDL, []string{"a", "b"}},
		{"ALTER TABLE users ADD COLUMN x int", "ALTER", sqlclass.DDL, []string{"users"}},

		{"SET search_path = app", "SET", sqlclass.Other, nil},
		{"LOCK TABLE accounts IN EXCLUSIVE MODE", "LOCK", sqlclass.Other, []string{"accounts"}},
		{"", "", sqlclass.Other, nil},
		{"-- only a comment", "", sqlclass.Other, nil},

		{"/* a /* nested */ comment */ SELECT 'FROM x', $$FROM y$$, E'it\\'s FROM z' FROM real_t",
			"SELECT", sqlclass.Read, []string{"real_t"}},
		{"SELECT 1; UPDATE t SET a = 1", "SELECT", sqlclass.Write, []string{"t"}},
		{"SELECT * FROM t WHERE name = 'a;b'", "SELECT", sqlclass.Read, []string{"t"}},

		{"COPY users (id, name) FROM STDIN", "COPY", sqlclass.Write, []string{"users"}},
		{"TRUNCATE a, b", "TRUNCATE", sqlclass.Write, []string{"a", "b"}},
		{"TRUNCATE TABLE a, b CASCADE", "TRUNCATE", sqlclass.Write, []string{"a", "b"}},
		{"SELECT * FROM a JOIN b USING (id), c", "SELECT", sqlclass.Read, []string{"a", "b", "c"}},
		{"SELECT * FROM a JOIN b ON a.id = b.id, c", "SELECT", sqlclass.Read, []string{"a", "b", "c"}},
		{"DELETE FROM t USING u, v WHERE t.id = u.id", "DELETE", sqlclass.Write, []string{"t", "u", "v"}},
		{"EXPLAIN ANALYZE DELETE FROM t", "EXPLAIN", sqlclass.Write, []string{"t"}},
		{"EXPLAIN (ANALYZE, FORMAT json) UPDATE t SET a = 1", "EXPLAIN", sqlclass.Write, []string{"t"}},
		{"EXPLAIN SELECT * FROM t", "EXPLAIN", sqlclass.Other, []string{"t"}},
		{"EXPLAIN DELETE FROM t", "EXPLAIN", sqlclass.Other, []string{"t"}},
		{"EXPLAIN UPDATE t SET a = 1", "EXPLAIN", sqlclass.Other, []string{"t"}},
		{"SELECT ARRAY[']'] FROM t", "SELECT", sqlclass.Read, []string{"t"}},
		{"SELECT a[1] FROM t", "SELECT", sqlclass.Read, []string{"t"}},
		{"SELECT 1 # 2 FROM t", "SELECT", sqlclass.Read, []string{"t"}},
	}
	for _, tt := range tests {
		got := sqlclass.Classify(tt.sql, sqlscan.Generic)
		if got.Verb != tt.verb || got.Kind != tt.kind || !slices.Equal(got.Targets, tt.targets) {
			t.Errorf("Classify(%q)\n got  verb=%q kind=%q targets=%q\n want verb=%q kind=%q targets=%q",
				tt.sql, got.Verb, got.Kind, got.Targets, tt.verb, tt.kind, tt.targets)
		}
	}
}

func TestClassifyMySQL_ReadsMySQLSyntax(t *testing.T) {
	// MySQL escapes a quote with a backslash. A # starts a comment.
	tests := []struct {
		sql     string
		verb    string
		kind    sqlclass.Kind
		targets []string
	}{
		{`SELECT * FROM t WHERE a = 'it\'s; DROP TABLE x'`, "SELECT", sqlclass.Read, []string{"t"}},
		{`SELECT * FROM t WHERE a = "say \"hi\"; DELETE FROM x"`, "SELECT", sqlclass.Read, []string{"t"}},
		{"SELECT * FROM t # FROM x\nWHERE a = 1", "SELECT", sqlclass.Read, []string{"t"}},
		{"# only a comment", "", sqlclass.Other, nil},
		{"SELECT * FROM `my table`", "SELECT", sqlclass.Read, []string{"my table"}},
		{"SELECT * FROM t1 STRAIGHT_JOIN t2 ON t1.id = t2.id", "SELECT", sqlclass.Read, []string{"t1", "t2"}},
		{"SELECT id INTO @v FROM t", "SELECT", sqlclass.Read, []string{"t"}},
		{"SELECT * INTO OUTFILE '/tmp/x' FROM t", "SELECT", sqlclass.Read, []string{"t"}},
	}
	for _, tt := range tests {
		got := sqlclass.Classify(tt.sql, sqlscan.MySQL)
		if got.Verb != tt.verb || got.Kind != tt.kind || !slices.Equal(got.Targets, tt.targets) {
			t.Errorf("ClassifyMySQL(%q)\n got  verb=%q kind=%q targets=%q\n want verb=%q kind=%q targets=%q",
				tt.sql, got.Verb, got.Kind, got.Targets, tt.verb, tt.kind, tt.targets)
		}
	}
}

// TestClassifyPostgres_ReadsPostgresSyntax checks that SELECT INTO creates a
// table and that the names of a nested WITH are not targets.
func TestClassifyPostgres_ReadsPostgresSyntax(t *testing.T) {
	tests := []struct {
		sql     string
		verb    string
		kind    sqlclass.Kind
		targets []string
	}{
		{"SELECT * INTO new_t FROM t", "SELECT", sqlclass.DDL, []string{"new_t", "t"}},
		{"INSERT INTO t SELECT * FROM u", "INSERT", sqlclass.Write, []string{"t", "u"}},
		{"SELECT 1 FROM t WHERE x IN (WITH d AS (SELECT id FROM u) SELECT id FROM d)",
			"SELECT", sqlclass.Read, []string{"t", "u"}},
		{"WITH d AS (SELECT 1) SELECT * FROM d JOIN t ON true", "SELECT", sqlclass.Read, []string{"t"}},
	}
	for _, tt := range tests {
		got := sqlclass.Classify(tt.sql, sqlscan.Postgres)
		if got.Verb != tt.verb || got.Kind != tt.kind || !slices.Equal(got.Targets, tt.targets) {
			t.Errorf("ClassifyPostgres(%q)\n got  verb=%q kind=%q targets=%q\n want verb=%q kind=%q targets=%q",
				tt.sql, got.Verb, got.Kind, got.Targets, tt.verb, tt.kind, tt.targets)
		}
	}
	// This check covers only the kind of SELECT INTO TEMP.
	const temp = "SELECT id INTO TEMP new_t FROM t"
	if got := sqlclass.Classify(temp, sqlscan.Postgres).Kind; got != sqlclass.DDL {
		t.Errorf("ClassifyPostgres(%q).Kind = %q, want %q", temp, got, sqlclass.DDL)
	}
}
