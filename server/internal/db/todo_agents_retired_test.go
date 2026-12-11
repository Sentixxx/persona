package db

import (
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestRetiredTodoAgentsHasNoProductionReferences(t *testing.T) {
	// Historical migrations can backfill and verify old schema. Every Go caller
	// must use governed links, including schema probes that pass a table name.
	allowlist := map[string]string{
		filepath.Join("internal", "db", "copy.go"): `"todo_agents"`, // Excludes the table from generic manager copies.
	}
	retiredTable := regexp.MustCompile(`(?i)\btodo_agents\b`)
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" || relative == filepath.Join("internal", "db", "migrations") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		file := token.NewFileSet().AddFile(path, -1, len(source))
		var lexer scanner.Scanner
		lexer.Init(file, source, nil, 0)
		for pos, kind, literal := lexer.Scan(); kind != token.EOF; pos, kind, literal = lexer.Scan() {
			if literal == allowlist[relative] && literal != "" {
				delete(allowlist, relative)
				continue
			}
			if (kind == token.STRING || kind == token.IDENT) && retiredTable.MatchString(literal) {
				t.Errorf("%s:%d references the retired todo_agents table", relative, file.Line(pos))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
