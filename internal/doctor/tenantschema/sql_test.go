package tenantschema

import (
	"slices"
	"testing"
)

func TestPostgresStrings(t *testing.T) {
	for _, quoted := range []string{`E'foo\' WHERE tenant_id=$1 --'`, `e'foo\\bar'`, `'foo''bar'`, `$$a' WHERE tenant_id=$1$$`, `$tag$a' WHERE tenant_id=$1$tag$`, `$é$a' WHERE tenant_id=$1$é$`, "$tag$first\n-- name: Fake :many\n$tag$"} {
		t.Run(quoted, func(t *testing.T) {
			tokens, comments, complete := Scan("SELECT " + quoted + ";\n-- name: Real :one\nSELECT $1;")
			var words []string
			for _, token := range tokens {
				words = append(words, token.Text)
			}
			if !complete || !slices.Equal(words, []string{"select", quoted, ";", "select", "$1", ";"}) || len(comments) != 1 || comments[0].Text != "-- name: Real :one" {
				t.Fatalf("tokens = %+v, comments = %+v, complete = %v", tokens, comments, complete)
			}
			if tokens[len(tokens)-1].Line != comments[0].Line+1 {
				t.Fatalf("incorrect source lines: %+v, %+v", tokens, comments)
			}
		})
	}
}

func TestUnfinishedSQL(t *testing.T) {
	for _, sql := range []string{"SELECT 'text", `SELECT E'text\'`, "SELECT $$text", "SELECT $tag$text", "SELECT 1 /* comment", `SELECT "column`} {
		if _, _, complete := Scan(sql); complete {
			t.Errorf("accepted unfinished SQL: %s", sql)
		}
	}
}

func TestRealLineComments(t *testing.T) {
	sql := "/* outer\n/* inner */\n-- name: Fake :one\n*/\nSELECT 'text\n-- name: AlsoFake :one\n'; -- name: Inline :one\n  -- name: Real :one\n"
	_, comments, complete := Scan(sql)
	if !complete || len(comments) != 1 || comments[0].Text != "-- name: Real :one" || comments[0].Line != 8 {
		t.Fatalf("comments = %+v, complete = %v", comments, complete)
	}
}
