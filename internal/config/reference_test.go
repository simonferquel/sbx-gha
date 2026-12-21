package config

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDocTagDefaultsMatchConstants(t *testing.T) {
	tests := []struct {
		name  string
		field reflect.StructField
		want  string
	}{
		{"maxConcurrentCreates", fieldOf(t, Controller{}, "MaxConcurrentCreates"), fmt.Sprint(DefaultMaxConcurrentCreates)},
		{"deployment", fieldOf(t, Sandboxes{}, "Deployment"), DeploymentCloud},
		{"jobTimeout", fieldOf(t, Pool{}, "JobTimeout"), "6h"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.field.Tag.Get("doc"); got != "default="+tt.want {
				t.Errorf("doc tag = %q, want %q", got, "default="+tt.want)
			}
		})
	}
	if want, _ := time.ParseDuration("6h"); want != DefaultJobTimeout {
		t.Errorf("DefaultJobTimeout = %v, want 6h", DefaultJobTimeout)
	}
}

func fieldOf(t *testing.T, value any, name string) reflect.StructField {
	t.Helper()
	field, ok := reflect.TypeOf(value).FieldByName(name)
	if !ok {
		t.Fatalf("%T has no field %s", value, name)
	}
	return field
}

func TestSizeCommentListsEverySandboxSize(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "config.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	comment := fieldComment(t, file, "Pool", "Size")

	last := len(sandboxSizes) - 1
	want := strings.Join(sandboxSizes[:last], ", ") + " or " + sandboxSizes[last]
	if !strings.Contains(comment, want) {
		t.Errorf("the Size comment %q does not contain %q", comment, want)
	}
}

func fieldComment(t *testing.T, file *ast.File, typeName, fieldName string) string {
	t.Helper()
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gen.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			if !ok || typeSpec.Name.Name != typeName {
				continue
			}
			for _, field := range typeSpec.Type.(*ast.StructType).Fields.List {
				if field.Names[0].Name == fieldName {
					return field.Doc.Text()
				}
			}
		}
	}
	t.Fatalf("no field %s.%s in config.go", typeName, fieldName)
	return ""
}
