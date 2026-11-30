package layerpreview

import (
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"path"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// module is the configuration in one directory.
type module struct {
	dir string
	// sources holds the text of each file, for the text of an expression in a note.
	sources   map[string][]byte
	variables map[string]variable
	// blocks are the resource and module blocks, in the order of the files.
	blocks []*hclsyntax.Block
}

// variable is one variable block: the kind of its type and its default.
type variable struct {
	// kind is string, number or bool for those types, kindNone without a type and
	// kindOther for another type.
	kind string
	// value is the default when set is true.
	value cty.Value
	set   bool
}

const (
	kindNone  = ""
	kindOther = "other"
)

var primitiveTypes = map[string]cty.Type{"string": cty.String, "number": cty.Number,
	"bool": cty.Bool}

// readModule parses the .tf files in dir. An override file changes the blocks of the other
// files and declares no block of its own, so it is not read.
func readModule(files fs.FS, dir string) (module, error) {
	entries, err := fs.ReadDir(files, dir)
	if err != nil {
		return module{}, fmt.Errorf("read the configuration in %s: %w", dir, err)
	}
	mod := module{dir: dir, sources: map[string][]byte{}, variables: map[string]variable{}}
	for _, entry := range entries {
		if !isConfigFile(entry) {
			continue
		}
		if err := mod.addFile(files, path.Join(dir, entry.Name())); err != nil {
			return module{}, err
		}
	}
	if len(mod.sources) == 0 {
		return module{}, fmt.Errorf("%s has no .tf file", dir)
	}
	return mod, nil
}

// isConfigFile reports whether a directory entry is a .tf file that declares blocks.
func isConfigFile(entry fs.DirEntry) bool {
	name := entry.Name()
	override := name == "override.tf" || strings.HasSuffix(name, "_override.tf")
	return !entry.IsDir() && strings.HasSuffix(name, ".tf") && !override
}

func (m *module) addFile(files fs.FS, name string) error {
	body, src, err := parse(files, name)
	if err != nil {
		return err
	}
	m.sources[name] = src
	for _, block := range body.Blocks {
		switch block.Type {
		case "resource", "module":
			m.blocks = append(m.blocks, block)
		case "variable":
			if len(block.Labels) == 1 {
				m.variables[block.Labels[0]] = declared(block.Body)
			}
		}
	}
	return nil
}

// parse reads and parses one file in the native syntax of HCL.
func parse(files fs.FS, name string) (*hclsyntax.Body, []byte, error) {
	src, err := fs.ReadFile(files, name)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", name, err)
	}
	file, diags := hclsyntax.ParseConfig(src, name, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, nil, fmt.Errorf("parse %s: %w", name, diags)
	}
	body, ok := file.Body.(*hclsyntax.Body)
	if !ok {
		return nil, nil, fmt.Errorf("parse %s: the file has no body of the native syntax", name)
	}
	return body, src, nil
}

// declared reads the type and the default of a variable block. A default that is not a
// literal value is unknown.
func declared(body *hclsyntax.Body) variable {
	v := variable{kind: kindNone}
	if attr, ok := body.Attributes["type"]; ok {
		v.kind = kindOther
		if _, primitive := primitiveTypes[hcl.ExprAsKeyword(attr.Expr)]; primitive {
			v.kind = hcl.ExprAsKeyword(attr.Expr)
		}
	}
	if attr, ok := body.Attributes["default"]; ok {
		value, known := evaluate(attr.Expr, nil)
		if !known {
			value = cty.DynamicVal
		}
		v.value, v.set = convertTo(value, v.kind), true
	}
	return v
}

// convertTo converts a value to the primitive type of a variable of that kind. A value for
// another kind stays as it is. A value that does not convert is unknown, as it is for
// OpenTofu, which refuses it.
func convertTo(value cty.Value, kind string) cty.Value {
	ty, primitive := primitiveTypes[kind]
	if !primitive {
		return value
	}
	converted, err := convert.Convert(value, ty)
	if err != nil {
		return cty.DynamicVal
	}
	return converted
}

// rootValues returns the values of the variables of the layer. As for OpenTofu, the
// default comes first, then the variable of the job (TF_VAR_<name>), and terraform.tfvars
// wins over both.
func rootValues(files fs.FS, mod module, inputs map[string]string) (map[string]cty.Value,
	error) {
	values := map[string]cty.Value{}
	for name, v := range mod.variables {
		if v.set {
			values[name] = v.value
		}
		if text, ok := inputs["TF_VAR_"+name]; ok {
			values[name] = fromEnvironment(text, v.kind)
		}
	}
	assigned, err := readTFVars(files, path.Join(mod.dir, "terraform.tfvars"))
	if err != nil {
		return nil, err
	}
	for name, value := range assigned {
		if v, ok := mod.variables[name]; ok {
			values[name] = convertTo(value, v.kind)
		}
	}
	return values, nil
}

// fromEnvironment reads the text of TF_VAR_<name> as OpenTofu does for a variable without
// a type or of a primitive type: as a literal string. For another type the text is an HCL
// expression, which the preview does not read, so the value is unknown.
func fromEnvironment(text, kind string) cty.Value {
	if kind == kindOther {
		return cty.DynamicVal
	}
	return convertTo(cty.StringVal(text), kind)
}

// readTFVars returns the values of a terraform.tfvars file, and none when there is no
// such file. A value that is not a literal is unknown.
func readTFVars(files fs.FS, name string) (map[string]cty.Value, error) {
	body, _, err := parse(files, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	attributes, diags := body.JustAttributes()
	if diags.HasErrors() {
		return nil, fmt.Errorf("parse %s: %w", name, diags)
	}
	values := map[string]cty.Value{}
	for _, attr := range attributes {
		value, known := evaluate(attr.Expr, nil)
		if !known {
			value = cty.DynamicVal
		}
		values[attr.Name] = value
	}
	return values, nil
}

// arguments returns the values of the variables of a module for one call of it: the
// argument of the call, evaluated where the call is, or else the default.
func (m module) arguments(call *hclsyntax.Block, caller map[string]cty.Value) map[string]cty.Value {
	values := map[string]cty.Value{}
	for name, v := range m.variables {
		attr, given := call.Body.Attributes[name]
		switch {
		case given:
			value, known := evaluate(attr.Expr, caller)
			if !known {
				value = cty.DynamicVal
			}
			values[name] = convertTo(value, v.kind)
		case v.set:
			values[name] = v.value
		}
	}
	return values
}

// source returns the source of a module call, which must be a literal string.
func (m module) source(call *hclsyntax.Block) (string, error) {
	attr, ok := call.Body.Attributes["source"]
	if !ok {
		return "", errors.New("the module call has no source")
	}
	value, known := evaluate(attr.Expr, nil)
	if !known || value.IsNull() || !value.Type().Equals(cty.String) {
		return "", fmt.Errorf("%s: the source of a module call must be a literal string",
			attr.SrcRange)
	}
	return value.AsString(), nil
}

// instances returns the number of instances that count or for_each of a block gives.
func (m module) instances(block *hclsyntax.Block, vars map[string]cty.Value) instances {
	for _, meta := range []string{"count", "for_each"} {
		attr, ok := block.Body.Attributes[meta]
		if !ok {
			continue
		}
		text := meta + " = " + m.text(attr.Expr)
		n, known := instanceCount(meta, attr.Expr, vars)
		switch {
		case !known:
			return instances{note: "The number of instances depends on " + text}
		case n == 1:
			return instances{n: n, known: true, note: "1 instance (" + text + ")"}
		default:
			return instances{n: n, known: true, note: fmt.Sprintf("%d instances (%s)", n, text)}
		}
	}
	return one
}

// text returns the text of an expression on one line.
func (m module) text(expr hclsyntax.Expression) string {
	rng := expr.Range()
	return strings.Join(strings.Fields(string(rng.SliceBytes(m.sources[rng.Filename]))), " ")
}

// instanceCount returns the number of instances that the value of count or for_each gives,
// and false when the inputs do not fix it.
func instanceCount(meta string, expr hcl.Expression, vars map[string]cty.Value) (int, bool) {
	value, known := evaluate(expr, vars)
	if !known || value.IsNull() {
		return 0, false
	}
	if meta == "count" {
		return wholeNumber(value)
	}
	ty := value.Type()
	if !ty.IsMapType() && !ty.IsObjectType() && !ty.IsSetType() {
		return 0, false
	}
	return value.LengthInt(), true
}

// wholeNumber returns a value as a number of 0 or more, and false when it is not one.
func wholeNumber(value cty.Value) (int, bool) {
	number, err := convert.Convert(value, cty.Number)
	if err != nil || number.IsNull() {
		return 0, false
	}
	n, accuracy := number.AsBigFloat().Int64()
	if accuracy != big.Exact || n < 0 {
		return 0, false
	}
	return int(n), true
}

// evaluate returns the value of an expression, and true when the expression is a literal
// or reads only variables with known values. An expression that reads anything else, such
// as a local value, a data source, another resource or a function, is not evaluated: its
// value is known at apply time.
func evaluate(expr hcl.Expression, vars map[string]cty.Value) (cty.Value, bool) {
	for _, traversal := range expr.Variables() {
		if !readsKnownVariable(traversal, vars) {
			return cty.NilVal, false
		}
	}
	ctx := &hcl.EvalContext{Variables: map[string]cty.Value{"var": cty.ObjectVal(vars)}}
	value, diags := expr.Value(ctx)
	if diags.HasErrors() || !value.IsWhollyKnown() {
		return cty.NilVal, false
	}
	return value, true
}

func readsKnownVariable(traversal hcl.Traversal, vars map[string]cty.Value) bool {
	if traversal.RootName() != "var" || len(traversal) < 2 {
		return false
	}
	attr, ok := traversal[1].(hcl.TraverseAttr)
	if !ok {
		return false
	}
	value, ok := vars[attr.Name]
	return ok && value.IsWhollyKnown()
}
