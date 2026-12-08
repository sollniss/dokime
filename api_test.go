package dokime_test

import (
	"go/ast"
	godoc "go/doc"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
)

func TestPublicTypes_DefinedInRootPackage(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[dokime.Call](),
		reflect.TypeFor[dokime.CallSet](),
		reflect.TypeFor[dokime.Core](),
		reflect.TypeFor[dokime.Recorder](),
		reflect.TypeFor[dokime.StoreConfig](),
		reflect.TypeFor[dokime.EnvironmentOf[*dokime.Core]](),
	} {
		t.Run(typ.Name(), func(t *testing.T) {
			if got := typ.PkgPath(); got != "github.com/sollniss/dokime" {
				t.Errorf("%s is defined in %q, want the root package", typ, got)
			}
		})
	}
}

func TestRootDocumentation_ExposesFieldsAndMethods(t *testing.T) {
	pkg := rootDocumentation(t)
	types := make(map[string]*godoc.Type)
	for _, typ := range pkg.Types {
		types[typ.Name] = typ
	}

	t.Run("Call fields", func(t *testing.T) {
		assertCallFieldsDocumented(t, types["Call"])
	})

	for _, tc := range []struct{ typ, method string }{
		{"EnvironmentOf", "Run"},
		{"SessionBase", "T"},
		{"SessionBase", "Store"},
		{"SessionBase", "Fixture"},
		{"SessionBase", "Eventually"},
		{"Recorder", "Record"},
		{"Core", "StartSpan"},
	} {
		t.Run(tc.typ+"."+tc.method, func(t *testing.T) {
			assertMethodDocumented(t, types[tc.typ], tc.typ, tc.method)
		})
	}
}

func assertCallFieldsDocumented(t *testing.T, call *godoc.Type) {
	t.Helper()
	if call == nil {
		t.Fatal("root documentation is missing Call")
	}
	fields := make(map[string]*ast.Field)
	for _, spec := range call.Decl.Specs {
		typ, ok := spec.(*ast.TypeSpec)
		if !ok || typ.Name.Name != "Call" {
			continue
		}
		st, ok := typ.Type.(*ast.StructType)
		if !ok {
			t.Fatal("Call must expose its struct declaration in the root package")
		}
		for _, field := range st.Fields.List {
			for _, name := range field.Names {
				fields[name.Name] = field
			}
		}
	}
	for _, name := range []string{"Upstream", "Target", "Op", "Route", "Display", "Err", "Exchange"} {
		if field := fields[name]; field == nil || strings.TrimSpace(field.Doc.Text()) == "" {
			t.Errorf("Call.%s is missing its field declaration or documentation", name)
		}
	}
}

func assertMethodDocumented(t *testing.T, typ *godoc.Type, typeName, methodName string) {
	t.Helper()
	if typ == nil {
		t.Fatalf("root documentation is missing %s", typeName)
	}
	for _, method := range typ.Methods {
		if method.Name == methodName && strings.TrimSpace(method.Doc) != "" {
			return
		}
	}
	t.Errorf("%s.%s is missing its method documentation", typeName, methodName)
}

// rootDocumentation reads only the root source files. An alias must not hide
// fields and methods in another package, because documentation tools must
// then load that package separately.
func rootDocumentation(t *testing.T) *godoc.Package {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, parseErr := parser.ParseFile(fset, name, nil, parser.ParseComments|parser.SkipObjectResolution)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		files = append(files, file)
	}
	pkg, err := godoc.NewFromFiles(fset, files, "github.com/sollniss/dokime")
	if err != nil {
		t.Fatal(err)
	}
	return pkg
}

func TestCoreMethods_AreClassified(t *testing.T) {
	// Each method of Core has 1 of 2 places:
	//
	//   - A method for tests: sessionAPI declares it, so Core and SessionBase
	//     both have it, at level 1 of their documentation.
	//   - A method for protocol packages only: *Core declares it, so test
	//     sessions do not have it. Only a method that creates a type of package
	//     dokime from its private fields belongs here. Put the other operations
	//     of protocol packages in package ext.
	//
	// A new method of *Core fails this test until it is in protocolOnly.
	protocolOnly := map[string]bool{
		"CallsMatching":  true,
		"FactoryContext": true,
		"Recorder":       true,
		"StartSpan":      true,
	}
	// The methods of SessionBase with S in their signatures. Core does not
	// have them.
	typedOnly := map[string]bool{"Run": true, "Concurrent": true}

	types := make(map[string]*godoc.Type)
	for _, typ := range rootDocumentation(t).Types {
		types[typ.Name] = typ
	}
	coreDocs := methodDocs(types["Core"])
	baseDocs := methodDocs(types["SessionBase"])
	session := reflect.TypeFor[*classifiedSession]()

	for name, core := range coreDocs {
		switch {
		case core.Level == 0 && !protocolOnly[name]:
			t.Errorf("*Core declares %s: declare a method for tests on sessionAPI, "+
				"or add a method for protocol packages to protocolOnly", name)
		case core.Level == 0:
			if _, onSession := session.MethodByName(name); onSession {
				t.Errorf("Core.%s is for protocol packages, but test sessions have it", name)
			}
		case baseDocs[name] == nil:
			t.Errorf("the documentation of SessionBase does not show the method %s of Core", name)
		}
	}
	for name := range baseDocs {
		if core := coreDocs[name]; core == nil && !typedOnly[name] {
			t.Errorf("SessionBase.%s is not a method of Core; add it to typedOnly if it needs S", name)
		}
	}
}

func TestSessionBase_DeclaresNoExportedIdentifiers(t *testing.T) {
	var typ *godoc.Type
	for _, ty := range rootDocumentation(t).Types {
		if ty.Name == "SessionBase" {
			typ = ty
		}
	}
	if typ == nil {
		t.Fatal("root documentation is missing SessionBase")
	}
	// The methods of the embedded types are at level 1 of SessionBase. A method
	// at level 0 is a method of SessionBase itself.
	for _, m := range typ.Methods {
		if m.Level == 0 {
			t.Errorf("SessionBase declares the method %s, declare it on sessionAPI or typedMethods", m.Name)
		}
	}
	for _, spec := range typ.Decl.Specs {
		if ts, ok := spec.(*ast.TypeSpec); ok {
			assertOnlyMethodFields(t, ts.Type.(*ast.StructType))
		}
	}
}

// assertOnlyMethodFields checks that the struct of SessionBase has no
// exported field and embeds only sessionAPI and typedMethods.
func assertOnlyMethodFields(t *testing.T, st *ast.StructType) {
	t.Helper()
	for _, field := range st.Fields.List {
		for _, name := range field.Names {
			if name.IsExported() {
				t.Errorf("SessionBase has the field %s, put its data in Core", name.Name)
			}
		}
		if len(field.Names) > 0 {
			continue
		}
		if name := fieldTypeName(field.Type); name != "sessionAPI" && name != "typedMethods" {
			t.Errorf("SessionBase embeds %s, which adds its methods at level 1 of a session", name)
		}
	}
}

// fieldTypeName returns the name of the type of an embedded field, without
// the pointer and the type arguments.
func fieldTypeName(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.StarExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		case *ast.SelectorExpr:
			return x.Sel.Name
		case *ast.Ident:
			return x.Name
		default:
			return ""
		}
	}
}

type classifiedSession struct {
	dokime.SessionBase[*classifiedSession]
}

// methodDocs returns the methods of typ by name. Level is 0 for a method of
// typ itself and more for a method of an embedded type.
func methodDocs(typ *godoc.Type) map[string]*godoc.Func {
	docs := make(map[string]*godoc.Func)
	if typ == nil {
		return docs
	}
	for _, m := range typ.Methods {
		docs[m.Name] = m
	}
	return docs
}
