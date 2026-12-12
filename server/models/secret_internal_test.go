package models

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/schema"
)

// Every Secret or SecretConfig field must be listed in secretColumns:
// otherwise its rows are never re-sealed, and retiring a key would make
// them unreadable.
func TestSecretColumnsListEverySecretField(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	require.NoError(t, err)
	tables := map[string]string{} // struct -> table
	var fields [][2]string        // struct, column
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		require.NoError(t, err)
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Name.Name != "TableName" || d.Recv == nil || len(d.Body.List) != 1 {
					continue
				}
				ret, ok := d.Body.List[0].(*ast.ReturnStmt)
				if !ok || len(ret.Results) != 1 {
					continue
				}
				if lit, ok := ret.Results[0].(*ast.BasicLit); ok {
					recv, _ := d.Recv.List[0].Type.(*ast.Ident)
					tables[recv.Name], _ = strconv.Unquote(lit.Value)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					for _, fld := range st.Fields.List {
						typ := fld.Type
						if star, ok := typ.(*ast.StarExpr); ok {
							typ = star.X
						}
						id, ok := typ.(*ast.Ident)
						if !ok || (id.Name != "Secret" && id.Name != "SecretConfig") {
							continue
						}
						for _, name := range fld.Names {
							fields = append(fields, [2]string{ts.Name.Name, column(name.Name, fld.Tag)})
						}
					}
				}
			}
		}
	}
	require.NotEmpty(t, fields)
	for _, f := range fields {
		table := tables[f[0]]
		require.NotEmpty(t, table, "%s has no TableName", f[0])
		assert.True(t, slices.ContainsFunc(secretColumns, func(c secretColumn) bool {
			return c.table == table && c.column == f[1]
		}), "%s.%s (%s) is missing from secretColumns", table, f[1], f[0])
	}
}

// column is a field's column name, as gorm derives it.
func column(field string, tag *ast.BasicLit) string {
	if tag != nil {
		raw, _ := strconv.Unquote(tag.Value)
		for part := range strings.SplitSeq(reflect.StructTag(raw).Get("gorm"), ";") {
			if name, ok := strings.CutPrefix(part, "column:"); ok {
				return name
			}
		}
	}
	return schema.NamingStrategy{}.ColumnName("", field)
}
