package dialect

import "testing"

func TestSplitStatementsEdgeCases(t *testing.T) {
	t.Run("mysql comments quotes backticks and executable comments", func(t *testing.T) {
		sql := `
			-- line comment with ; semicolon
			# hash comment with ; semicolon
			SELECT 'a;b''c\'d' AS s1, ` + "`col;name`" + ` FROM t1 /* block ; comment */;
			SELECT 1 /*!50000 , 2 */ ;
		`
		stmts := SplitStatements(sql, "mysql")
		if len(stmts) != 2 {
			t.Fatalf("got %d statements, want 2: %+v", len(stmts), stmts)
		}
		// Executable comment tokens must be exposed to policy layer.
		foundTwo := false
		for _, tok := range stmts[1].Tokens {
			if tok.Kind == TokenNumber && tok.Value == "2" {
				foundTwo = true
			}
		}
		if !foundTwo {
			t.Fatalf("expected MySQL executable comment inner token '2' to be lexed, got %+v", stmts[1].Tokens)
		}
	})

	t.Run("postgres nested block comments and dollar quoting", func(t *testing.T) {
		sql := `
			/* outer /* nested ; comment */ still comment ; */
			SELECT $$semi;colon; /* not comment */$$ AS a, $tag$DELETE FROM x;$tag$ AS b;
			SELECT 42;
		`
		stmts := SplitStatements(sql, "postgres")
		if len(stmts) != 2 {
			t.Fatalf("got %d statements, want 2: %+v", len(stmts), stmts)
		}
		for _, tok := range stmts[0].Tokens {
			if tok.Kind == TokenWord && tok.Upper == "DELETE" {
				t.Fatalf("dollar-quoted DELETE must remain TokenString, not TokenWord")
			}
		}
	})
}
