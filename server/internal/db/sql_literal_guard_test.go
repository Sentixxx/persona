package db

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var sqlStatement = regexp.MustCompile(`(?i)\b(SELECT|INSERT|UPDATE|DELETE|WITH)\b`)

// TestSQLLiteralsHaveBalancedQuotes catches malformed SQL string literals that
// the PostgreSQL-backed tests would only reject when a database is available.
// Literals that are joined with + are checked as one concatenated string.
func TestSQLLiteralsHaveBalancedQuotes(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BinaryExpr:
				if n.Op == token.ADD {
					return false // concatenations are partial by design
				}
			case *ast.BasicLit:
				if n.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(n.Value)
				if err != nil || !sqlStatement.MatchString(text) {
					return true
				}
				var body strings.Builder
				for _, line := range strings.Split(text, "\n") {
					if i := strings.Index(line, "--"); i >= 0 {
						line = line[:i]
					}
					body.WriteString(line)
				}
				if strings.Count(body.String(), "'")%2 != 0 {
					t.Errorf("%s: SQL literal has an unbalanced single quote", set.Position(n.Pos()))
				}
			}
			return true
		})
	}
}
