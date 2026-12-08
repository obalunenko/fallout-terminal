package agent

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// forbiddenImportPrefixes are the imports the Local Agent Access dependency
// rule keeps out of internal/agent and its subpackages.
var forbiddenImportPrefixes = []string{
	"github.com/wailsapp/",
	"github.com/modelcontextprotocol/",
	"github.com/mark3labs/",
}

const rootModulePackage = "github.com/obalunenko/Fallout-Terminal/v2"

func TestImportBoundary(t *testing.T) {
	fset := token.NewFileSet()
	checked := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		checked++
		return checkImportBoundaryOfFile(t, fset, path)
	})
	if err != nil {
		t.Fatalf("walk internal/agent: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files checked under internal/agent")
	}
}

// checkImportBoundaryOfFile reports each import of the Go file at path that
// is the root module package or that the Local Agent Access dependency rule
// forbids. It returns an error when the file's imports cannot be read.
func checkImportBoundaryOfFile(t *testing.T, fset *token.FileSet, path string) error {
	t.Helper()
	file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
	if err != nil {
		return err
	}
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return err
		}
		if imported == rootModulePackage {
			t.Errorf("%s imports the root module package %q", path, imported)
		}
		for _, prefix := range forbiddenImportPrefixes {
			if strings.HasPrefix(imported, prefix) {
				t.Errorf("%s imports %q, which the Local Agent Access dependency rule forbids", path, imported)
			}
		}
	}
	return nil
}
