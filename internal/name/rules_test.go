package name

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The tests in this file guard rules of AGENTS.md that a script can judge
// (app decision 2026-12-24-lasting-checks).

// interfaces are the only interface types the runner declares.
var interfaces = []string{
	"internal/client.Client",
	"internal/environment.Environment",
	"internal/forge.Forge",
	"internal/workspace.Workspace",
}

// goFiles parses every Go file under dirs, whatever system it builds for, and
// calls check with its slash-separated path from the root of the repository.
func goFiles(t *testing.T, dirs []string, check func(file string, fset *token.FileSet, f *ast.File)) {
	t.Helper()
	root := os.DirFS(filepath.Join("..", ".."))
	fset := token.NewFileSet()
	for _, dir := range dirs {
		err := fs.WalkDir(root, dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || path.Ext(p) != ".go" {
				return err
			}
			src, err := fs.ReadFile(root, p)
			if err != nil {
				return err
			}
			f, err := parser.ParseFile(fset, p, src, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			check(p, fset, f)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestOnlyKnownInterfaces(t *testing.T) {
	goFiles(t, []string{"cmd", "internal"}, func(file string, fset *token.FileSet, f *ast.File) {
		ast.Inspect(f, func(n ast.Node) bool {
			spec, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			if _, ok := spec.Type.(*ast.InterfaceType); ok && !slices.Contains(interfaces, path.Dir(file)+"."+spec.Name.Name) {
				t.Errorf("%s: declares the interface %s, but the only interfaces are %s: use the concrete type or a func value; a new interface needs Willem's decision, and then a line in interfaces in internal/name/rules_test.go", fset.Position(spec.Pos()), spec.Name.Name, strings.Join(interfaces, ", "))
			}
			return true
		})
	})
}

// TestNameSpelledOnce looks at strings without a space inside: a command, path,
// prefix or key, not a sentence. "Cinderline" with a capital is the app's name
// in texts for people. Tests spell the name to pin what it becomes.
func TestNameSpelledOnce(t *testing.T) {
	goFiles(t, []string{"cmd", "internal"}, func(file string, fset *token.FileSet, f *ast.File) {
		if path.Dir(file) == "internal/name" || strings.HasSuffix(file, "_test.go") {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if _, ok := n.(*ast.ImportSpec); ok {
				return false
			}
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatalf("%s: %v", fset.Position(lit.Pos()), err)
			}
			if len(strings.Fields(s)) == 1 && (strings.Contains(s, Name) || strings.Contains(s, strings.ToUpper(Name))) {
				t.Errorf("%s: %s spells the product name: build the string from name.Name (internal/name), the one place it is spelled", fset.Position(lit.Pos()), lit.Value)
			}
			return true
		})
	})
}

func TestLoggingIsSlog(t *testing.T) {
	goFiles(t, []string{"cmd", "images", "internal", "scripts"}, func(file string, fset *token.FileSet, f *ast.File) {
		if strings.HasSuffix(file, "_test.go") {
			return
		}
		for _, imp := range f.Imports {
			if imp.Path.Value == `"log"` || imp.Path.Value == "`log`" {
				t.Errorf("%s: imports the standard log package: log with log/slog, one structured line per event", fset.Position(imp.Pos()))
			}
		}
	})
}

func TestOnlyAllowedDependencies(t *testing.T) {
	read := func(file string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(file)))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	const decisions = "docs/decisions/current.md"
	allowed := map[string]bool{}
	_, list, _ := strings.Cut(read(decisions), "The allowed ones:")
	for line := range strings.Lines(strings.TrimSpace(list)) {
		item, ok := strings.CutPrefix(strings.TrimSpace(line), "- `")
		module, _, closed := strings.Cut(item, "`: ")
		if !ok || !closed {
			break
		}
		allowed[module] = true
	}
	if len(allowed) == 0 {
		t.Fatalf("%s: no list of dependencies after \"The allowed ones:\", one \"- `module`: reason\" per line: restore it, or change this test with it", decisions)
	}

	direct := map[string]bool{}
	block := false
	for line := range strings.Lines(read("go.mod")) {
		words := strings.Fields(line)
		switch {
		case len(words) == 0:
		case words[0] == "require" && len(words) > 1 && words[1] == "(":
			block = true
		case words[0] == ")":
			block = false
		case (block || words[0] == "require") && !strings.HasPrefix(words[0], "//") && !strings.Contains(line, "// indirect"):
			if !block {
				words = words[1:]
			}
			direct[strings.Trim(words[0], "\"`")] = true
		}
	}

	for _, module := range slices.Sorted(maps.Keys(direct)) {
		if !allowed[module] {
			t.Errorf("go.mod: requires %s, which is not an allowed dependency: use Go's standard library; a new dependency needs a one-line reason in a decision record in docs/decisions/, and a line in the list in %s", module, decisions)
		}
	}
	for _, module := range slices.Sorted(maps.Keys(allowed)) {
		if !direct[module] {
			t.Errorf("%s: allows %s, which go.mod does not require directly: remove it from the list, or run go mod tidy if the code does import it", decisions, module)
		}
	}
}
