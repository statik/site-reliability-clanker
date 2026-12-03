package audit_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// root is the root of the module, from the directory of this package.
const root = "../.."

// maxDepth bounds how far a value is followed through variables and calls.
const maxDepth = 6

var (
	// eventType is the form of an event type: a group, a dot and a name.
	eventType = regexp.MustCompile(`^[a-z_]+\.[a-z_]+$`)
	codeSpan  = regexp.MustCompile("`([^`]+)`")
)

// documentedTypes returns the event types in the table "Event types" of docs/API.md.
func documentedTypes(t *testing.T) []string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(root, "docs", "API.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(text), "\n## Event types\n")
	if !found {
		t.Fatal("docs/API.md has no section Event types")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	types := []string{}
	for _, line := range strings.Split(section, "\n") {
		if !strings.HasPrefix(line, "| ") {
			continue
		}
		for _, code := range codeSpan.FindAllStringSubmatch(line, -1) {
			if eventType.MatchString(code[1]) {
				types = append(types, code[1])
			}
		}
	}
	return types
}

// parsePackages parses the Go files of internal/ and cmd/, outside the tests, by directory.
func parsePackages(t *testing.T, files *token.FileSet) map[string][]*ast.File {
	t.Helper()
	packages := map[string][]*ast.File{}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry,
			err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") ||
				strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(files, path, nil, 0)
			if err == nil {
				packages[filepath.Dir(path)] = append(packages[filepath.Dir(path)], file)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return packages
}

// emitted maps each event type that the code of the module records to the place of one
// audit.Event literal that records it. unknown lists the literals whose Type the scan
// cannot read.
func emitted(t *testing.T) (types map[string]string, unknown []string) {
	t.Helper()
	files := token.NewFileSet()
	types = map[string]string{}
	for _, parsed := range parsePackages(t, files) {
		r := newResolver(parsed)
		for _, fn := range r.funcs {
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				value, ok := eventTypeOf(node)
				if !ok {
					return true
				}
				place := files.Position(value.Pos()).String()
				values, known := r.values(value, fn, 0)
				if !known {
					unknown = append(unknown, place)
				}
				for _, name := range values {
					types[name] = place
				}
				return true
			})
		}
	}
	return types, unknown
}

// eventTypeOf returns the value of the field Type of an audit.Event literal.
func eventTypeOf(node ast.Node) (ast.Expr, bool) {
	literal, ok := node.(*ast.CompositeLit)
	if !ok || !isAuditEvent(literal.Type) {
		return nil, false
	}
	for _, element := range literal.Elts {
		field, ok := element.(*ast.KeyValueExpr)
		if key, isIdent := field.Key.(*ast.Ident); ok && isIdent && key.Name == "Type" {
			return field.Value, true
		}
	}
	return nil, false
}

func isAuditEvent(expression ast.Expr) bool {
	selector, ok := expression.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Event" {
		return false
	}
	pkg, ok := selector.X.(*ast.Ident)
	return ok && pkg.Name == "audit"
}

// resolver finds the strings that an expression of one package can be.
type resolver struct {
	consts map[string]string
	funcs  []*ast.FuncDecl
}

func newResolver(files []*ast.File) resolver {
	r := resolver{consts: map[string]string{}}
	for _, file := range files {
		for _, declaration := range file.Decls {
			switch d := declaration.(type) {
			case *ast.FuncDecl:
				if d.Body != nil {
					r.funcs = append(r.funcs, d)
				}
			case *ast.GenDecl:
				addConstants(d, r.consts)
			}
		}
	}
	return r
}

// addConstants adds the string constants of a declaration of the package.
func addConstants(declaration *ast.GenDecl, consts map[string]string) {
	if declaration.Tok != token.CONST {
		return
	}
	for _, spec := range declaration.Specs {
		values := spec.(*ast.ValueSpec)
		for i, name := range values.Names {
			if i >= len(values.Values) {
				continue
			}
			if text, ok := stringLiteral(values.Values[i]); ok {
				consts[name.Name] = text
			}
		}
	}
}

func stringLiteral(expression ast.Expr) (string, bool) {
	literal, ok := expression.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(literal.Value)
	return text, err == nil
}

// values returns the strings that expression can be in fn, or false when it cannot tell.
// It follows string literals, constants of the package, local variables, and parameters
// through each call of fn in the package.
func (r resolver) values(expression ast.Expr, fn *ast.FuncDecl, depth int) ([]string, bool) {
	if text, ok := stringLiteral(expression); ok {
		return []string{text}, true
	}
	name, ok := expression.(*ast.Ident)
	if !ok || depth > maxDepth {
		return nil, false
	}
	if index := paramIndex(fn, name.Name); index >= 0 {
		return r.argumentValues(fn, index, depth)
	}
	if assigned := assignedTo(fn.Body, name.Name); len(assigned) > 0 {
		return r.allValues(assigned, fn, depth)
	}
	text, ok := r.consts[name.Name]
	return []string{text}, ok
}

func (r resolver) allValues(expressions []ast.Expr, fn *ast.FuncDecl, depth int) ([]string,
	bool) {
	found := []string{}
	for _, expression := range expressions {
		values, ok := r.values(expression, fn, depth+1)
		if !ok {
			return nil, false
		}
		found = append(found, values...)
	}
	return found, true
}

// argumentValues returns the strings of the parameter at index over every call of fn in the
// package. A function that nothing in the package calls gives false.
func (r resolver) argumentValues(fn *ast.FuncDecl, index, depth int) ([]string, bool) {
	found, calls := []string{}, 0
	for _, caller := range r.funcs {
		for _, call := range callsOf(caller, fn) {
			values, ok := r.values(call.Args[index], caller, depth+1)
			if !ok {
				return nil, false
			}
			found = append(found, values...)
			calls++
		}
	}
	return found, calls > 0
}

// paramIndex returns the position of the parameter name of fn, or -1.
func paramIndex(fn *ast.FuncDecl, name string) int {
	index := 0
	for _, field := range fn.Type.Params.List {
		if len(field.Names) == 0 {
			index++
		}
		for _, param := range field.Names {
			if param.Name == name {
				return index
			}
			index++
		}
	}
	return -1
}

func paramCount(fn *ast.FuncDecl) int {
	count := 0
	for _, field := range fn.Type.Params.List {
		count += max(len(field.Names), 1)
	}
	return count
}

// callsOf returns the calls of fn in the body of caller: by name, as a function or as a
// method, with as many arguments as fn has parameters.
func callsOf(caller, fn *ast.FuncDecl) []*ast.CallExpr {
	calls := []*ast.CallExpr{}
	ast.Inspect(caller.Body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && isCallOf(call, fn) {
			calls = append(calls, call)
		}
		return true
	})
	return calls
}

func isCallOf(call *ast.CallExpr, fn *ast.FuncDecl) bool {
	if len(call.Args) != paramCount(fn) {
		return false
	}
	switch called := call.Fun.(type) {
	case *ast.Ident:
		return fn.Recv == nil && called.Name == fn.Name.Name
	case *ast.SelectorExpr:
		return fn.Recv != nil && called.Sel.Name == fn.Name.Name
	}
	return false
}

// assignedTo returns each expression that body assigns to the variable name.
func assignedTo(body *ast.BlockStmt, name string) []ast.Expr {
	assigned := []ast.Expr{}
	ast.Inspect(body, func(node ast.Node) bool {
		var left []*ast.Ident
		var right []ast.Expr
		switch statement := node.(type) {
		case *ast.AssignStmt:
			for _, expression := range statement.Lhs {
				identifier, _ := expression.(*ast.Ident)
				left = append(left, identifier)
			}
			right = statement.Rhs
		case *ast.ValueSpec:
			left, right = statement.Names, statement.Values
		}
		for i, identifier := range left {
			if identifier != nil && identifier.Name == name && len(left) == len(right) {
				assigned = append(assigned, right[i])
			}
		}
		return true
	})
	return assigned
}

// wantDocumented checks that each event type of the code is of the form group.name and is in
// the documented types.
func wantDocumented(t *testing.T, types map[string]string, documented []string) {
	t.Helper()
	names := make([]string, 0, len(types))
	for name := range types {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		switch {
		case !eventType.MatchString(name):
			t.Errorf("%s: event type %q is not of the form group.name", types[name], name)
		case !slices.Contains(documented, name):
			t.Errorf("%s: event type %q is missing in the table Event types of docs/API.md",
				types[name], name)
		}
	}
}

// The table "Event types" of docs/API.md lists each event type that the core records, and
// no other.
func TestTheAPIDocumentListsEachEventTypeOfTheCore(t *testing.T) {
	documented := documentedTypes(t)
	types, unknown := emitted(t)
	for _, place := range unknown {
		t.Errorf("%s: the scan cannot read the Type of this audit.Event. Give it a string "+
			"literal, a constant, or a variable or parameter that gets only those", place)
	}
	if len(types) < 50 {
		t.Fatalf("found only %d event types in the code; the scan is broken", len(types))
	}
	wantDocumented(t, types, documented)
	for _, name := range documented {
		if _, ok := types[name]; !ok {
			t.Errorf("docs/API.md lists event type %q, which no code records", name)
		}
	}
}
