// Command configdoc generates docs/configuration.md from the doc comments and
// struct tags of the configuration types in internal/config.
package main

import (
	_ "embed"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

//go:embed intro.txt
var intro string

const (
	typesFile  = "internal/config/config.go"
	outputFile = "docs/configuration.md"
	rootType   = "Config"
)

func main() {
	page, err := generate(".")
	if err == nil {
		err = os.WriteFile(outputFile, page, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "configdoc:", err)
		os.Exit(1)
	}
}

type structType struct {
	doc    string
	fields []*ast.Field
}

// generate renders the configuration reference for the repository rooted at root.
func generate(root string) ([]byte, error) {
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, typesFile), nil, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	structs := map[string]structType{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			typeSpec := spec.(*ast.TypeSpec)
			if st, ok := typeSpec.Type.(*ast.StructType); ok {
				structs[typeSpec.Name.Name] = structType{doc: oneLine(gen.Doc.Text()), fields: st.Fields.List}
			}
		}
	}
	if _, ok := structs[rootType]; !ok {
		return nil, fmt.Errorf("%s does not declare %s", typesFile, rootType)
	}

	var out strings.Builder
	out.WriteString(intro)
	if err := renderSection(&out, structs, rootType, ""); err != nil {
		return nil, err
	}
	return []byte(out.String()), nil
}

func renderSection(out *strings.Builder, structs map[string]structType, typeName, path string) error {
	section := structs[typeName]
	heading := "`" + path + "`"
	if path == "" {
		heading = "Top level"
	}
	fmt.Fprintf(out, "\n## %s\n\n%s\n\n| Field | Type | Required or default | Description |\n|-------|------|---------------------|-------------|\n", heading, section.doc)

	type child struct{ typeName, path string }
	var children []child
	for _, field := range section.fields {
		fieldName := fieldGoName(field)
		tag := structTag(field)
		name := tag.Get("yaml")
		if name == "" {
			return fmt.Errorf("%s.%s has no yaml tag", typeName, fieldName)
		}
		fieldPath := strings.TrimPrefix(path+"."+name, ".")
		typeText, childType, childSuffix, err := describeType(field.Type, structs)
		if err != nil {
			return fmt.Errorf("%s.%s: %w", typeName, fieldName, err)
		}
		fmt.Fprintf(out, "| `%s` | %s | %s | %s |\n", name, typeText, requirement(tag.Get("doc")), strings.ReplaceAll(oneLine(field.Doc.Text()), "|", `\|`))
		if childType != "" {
			children = append(children, child{childType, fieldPath + childSuffix})
		}
	}
	for _, c := range children {
		if err := renderSection(out, structs, c.typeName, c.path); err != nil {
			return err
		}
	}
	return nil
}

func structTag(field *ast.Field) reflect.StructTag {
	if field.Tag == nil {
		return ""
	}
	return reflect.StructTag(strings.Trim(field.Tag.Value, "`"))
}

func fieldGoName(field *ast.Field) string {
	if len(field.Names) == 0 {
		return "(embedded field)"
	}
	return field.Names[0].Name
}

// describeType returns the reference text of a Go type and, for a struct type,
// the name of the struct and the suffix its path takes (list entries add "[]").
func describeType(expr ast.Expr, structs map[string]structType) (text, structName, pathSuffix string, err error) {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return describeType(t.X, structs)
	case *ast.ArrayType:
		text, structName, _, err = describeType(t.Elt, structs)
		return "list of " + text, structName, "[]", err
	case *ast.MapType:
		if types.ExprString(t) == "map[string]string" {
			return "map of strings", "", "", nil
		}
	case *ast.SelectorExpr:
		if types.ExprString(t) == "time.Duration" {
			return "duration, for example `2h30m`", "", "", nil
		}
	case *ast.Ident:
		if _, ok := structs[t.Name]; ok {
			return "object", t.Name, "", nil
		}
		switch t.Name {
		case "string":
			return "string", "", "", nil
		case "int", "int64":
			return "integer", "", "", nil
		}
	}
	return "", "", "", fmt.Errorf("type %s is not supported by the generator", types.ExprString(expr))
}

func requirement(docTag string) string {
	switch {
	case docTag == "required":
		return "required"
	case strings.HasPrefix(docTag, "default="):
		return "default `" + strings.TrimPrefix(docTag, "default=") + "`"
	}
	return "optional"
}

func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }
