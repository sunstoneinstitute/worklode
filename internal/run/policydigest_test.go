package run

import (
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// policyFiles are the files with a rule about what may merge without a person:
// those with a method of Policy.
func policyFiles(t *testing.T) []*ast.File {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(f.Decls, func(d ast.Decl) bool {
			fn, ok := d.(*ast.FuncDecl)
			return ok && fn.Recv != nil && calledName(fn.Recv.List[0].Type) == "Policy"
		}) {
			out = append(out, f)
		}
	}
	return out
}

// decisive returns everything in DefaultPolicy and in the patterns that decides
// whether a change needs a person. It leaves out what only a reader sees:
// comments, the wording and the order of reasons.
func decisive(t *testing.T) []string {
	t.Helper()
	var out []string
	p := DefaultPolicy()
	for _, r := range p.Paths {
		for _, g := range r.Globs {
			out = append(out, "Paths "+g)
		}
	}
	v := reflect.ValueOf(p)
	for i := range v.NumField() {
		switch name := v.Type().Field(i).Name; {
		case name == "Paths":
		case v.Field(i).Kind() == reflect.Slice:
			for j := range v.Field(i).Len() {
				out = append(out, fmt.Sprint(name, " ", v.Field(i).Index(j)))
			}
		default:
			out = append(out, fmt.Sprint(name, " ", v.Field(i)))
		}
	}
	for _, f := range policyFiles(t) {
		literals := func(kind string, in []ast.Expr) {
			for _, e := range in {
				ast.Inspect(e, func(n ast.Node) bool {
					if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
						s, err := strconv.Unquote(l.Value)
						if err != nil {
							t.Fatal(err)
						}
						out = append(out, kind+" "+s)
					}
					return true
				})
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if fn := calledName(n.Fun); fn == "MustCompile" || fn == "patterns" {
					literals("pattern", n.Args)
				}
			case *ast.CaseClause:
				literals("case", n.List) // a file's ending or mode
			}
			return true
		})
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func calledName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

func TestPolicyDigest(t *testing.T) {
	list := decisive(t)
	if len(list) < 300 {
		t.Fatalf("only %d patterns were found, so this test reads the wrong places", len(list))
	}
	sum := fmt.Sprintf("%.6x", sha256.Sum256([]byte(strings.Join(list, "\n"))))
	was, digest, _ := strings.Cut(policyDigest, " ")
	switch {
	case digest == sum && was == PolicyVersion:
	case was == PolicyVersion:
		n, err := strconv.Atoi(PolicyVersion)
		if err != nil {
			t.Fatal(err)
		}
		t.Errorf("what may merge without a person has changed, and a person authorizes a run under one version of it.\n"+
			"In internal/run/run.go set PolicyVersion to %q and policyDigest to %q.\n"+
			"Leave the version only when it was raised already on this branch, and set policyDigest to %q.",
			fmt.Sprint(n+1), fmt.Sprintf("%d %s", n+1, sum), PolicyVersion+" "+sum)
	default:
		t.Errorf("policyDigest was made for version %q. In internal/run/run.go set it to %q.", was, PolicyVersion+" "+sum)
	}
}

// Each list and each pattern counts, and the wording of a reason does not.
func TestDecisive(t *testing.T) {
	got := map[string]bool{}
	for _, l := range decisive(t) {
		got[l] = true
	}
	for _, want := range []string{
		"Paths deploy/**", "Tests **/*_test.go", "TestData e2e/**", "Storage **/*store/**", "Generated web/app/src/api/schema.d.ts",
		"ReadsMayMerge false", `pattern "os/exec"`, `pattern \.(GetObject|HeadObject|ListObjects(V2)?|GetItem|BatchGetItem)\(`, "case .png", "case 100755",
	} {
		if !got[want] {
			t.Errorf("%q is missing", want)
		}
	}
	for l := range maps.Keys(got) {
		if strings.Contains(l, "sign-in, permissions") || strings.Contains(l, "It ") {
			t.Errorf("the wording of a reason is in it: %q", l)
		}
	}
}
