package postgres

import (
	"reflect"
	"testing"
)

func TestClassifySQLStatements(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		want []StmtKind
	}{
		{"empty", "   \n\t  ", nil},
		{"comments only", "-- BEGIN; COMMIT;\n/* nested /* COMMIT */ still comment */", nil},
		{"simple begin", "BEGIN", []StmtKind{StmtBegin}},
		{"start transaction", "start /* inline */ transaction isolation level serializable;", []StmtKind{StmtBegin}},
		{"commit and chain", "COMMIT AND CHAIN;", []StmtKind{StmtCommit}},
		{"end tx", "END;", []StmtKind{StmtCommit}},
		{"rollback tx", "ROLLBACK;", []StmtKind{StmtRollback}},
		{"rollback to savepoint is not tx rollback", "ROLLBACK TO SAVEPOINT sp1;", []StmtKind{StmtOther}},
		{"rollback to shorthand", "rollback to sp_a;", []StmtKind{StmtOther}},
		{"multi statement batch", "BEGIN; INSERT INTO orders VALUES (1); UPDATE inventory SET stock = 9; COMMIT;", []StmtKind{StmtBegin, StmtWrite, StmtWrite, StmtCommit}},
		{"string literal containing commit", "SELECT 'BEGIN; COMMIT; ROLLBACK';", []StmtKind{StmtRead}},
		{"escaped quote string", "SELECT 'it''s; COMMIT; still string';", []StmtKind{StmtRead}},
		{"E-string backslash escape", `SELECT E'foo\'; COMMIT; bar';`, []StmtKind{StmtRead}},
		{"double quoted identifier", `SELECT "COMMIT" FROM "BEGIN";`, []StmtKind{StmtRead}},
		{"dollar quoted string", "SELECT $$BEGIN; INSERT INTO x VALUES (1); COMMIT;$$;", []StmtKind{StmtRead}},
		{"tagged dollar quote", "SELECT $tag$COMMIT; $$nested$$; ROLLBACK;$tag$;", []StmtKind{StmtRead}},
		{"nested block comment with commit", "/* outer /* COMMIT */ still outer */ SELECT 1;", []StmtKind{StmtRead}},
		{"line comment before commit", "-- skip this SELECT\nCOMMIT", []StmtKind{StmtCommit}},
		{"insert with string commit", "INSERT INTO logs(msg) VALUES ('COMMIT');", []StmtKind{StmtWrite}},
		{"unterminated comment fails safely to non-commit", "/* COMMIT", nil},
		{"savepoint", "SAVEPOINT sp1;", []StmtKind{StmtOther}},
		{"release savepoint", "RELEASE SAVEPOINT sp1;", []StmtKind{StmtOther}},
		{"delete write", "DELETE FROM orders WHERE id = $1", []StmtKind{StmtWrite}},
		{"merge write", "MERGE INTO t USING s ON t.id = s.id WHEN MATCHED THEN DELETE", []StmtKind{StmtWrite}},
		{"prepare transaction is other", "PREPARE TRANSACTION 'tx1'", []StmtKind{StmtOther}},
		{"commit prepared is commit", "COMMIT PREPARED 'tx1'", []StmtKind{StmtCommit}},
		{"rollback work to savepoint", "ROLLBACK WORK TO SAVEPOINT sp1", []StmtKind{StmtOther}},
		{"rollback transaction to savepoint", "ROLLBACK TRANSACTION TO sp1", []StmtKind{StmtOther}},
		{"abort synonym for rollback", "ABORT;", []StmtKind{StmtRollback}},
		{"with cte insert is write", "WITH ins AS (INSERT INTO orders VALUES (1) RETURNING *) SELECT * FROM ins;", []StmtKind{StmtWrite}},
		{"with cte update is write", "WITH upd AS (UPDATE inventory SET stock = 9 RETURNING *) SELECT * FROM upd;", []StmtKind{StmtWrite}},
		{"with cte read-only select", "WITH x AS (SELECT 1) SELECT * FROM x;", []StmtKind{StmtRead}},
		{"with cte string literal insert stays read", "WITH x AS (SELECT 'INSERT INTO t') SELECT * FROM x;", []StmtKind{StmtRead}},
		{"with cte top-level insert", "WITH c AS (SELECT 1) INSERT INTO u SELECT * FROM c;", []StmtKind{StmtWrite}},
		{"with cte nested double paren insert", "WITH a AS ((INSERT INTO orders VALUES (1) RETURNING *)) SELECT * FROM a;", []StmtKind{StmtWrite}},
		{"with cte materialized insert", "WITH a AS MATERIALIZED ((DELETE FROM orders RETURNING *)) SELECT * FROM a;", []StmtKind{StmtWrite}},
		{"with cte read-only for update", "WITH a AS (SELECT id FROM orders) SELECT * FROM a FOR UPDATE;", []StmtKind{StmtRead}},
		{"with cte column named update", "WITH a AS (SELECT update FROM orders) SELECT (update) FROM a;", []StmtKind{StmtRead}},
		{"create function begin atomic case end", "CREATE FUNCTION f(x int) RETURNS int BEGIN ATOMIC SELECT CASE WHEN x > 0 THEN 1 ELSE 0 END; END;", []StmtKind{StmtWrite}},
		{"create function begin atomic if end if", "CREATE FUNCTION f(x int) RETURNS int BEGIN ATOMIC IF x > 0 THEN RETURN 1; END IF; RETURN 0; END;", []StmtKind{StmtWrite}},
		{"create function begin atomic end", "CREATE FUNCTION f(x int) RETURNS int BEGIN ATOMIC SELECT x + 1; END;", []StmtKind{StmtWrite}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifySQL(tc.sql)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ClassifySQL(%q) = %v, want %v", tc.sql, got, tc.want)
			}
		})
	}
}
