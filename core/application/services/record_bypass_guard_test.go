package services

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// classifiedEdgeFunc is the one function allowed to record a state transition
// without recordBypass: the classify pass's own published edge, which the
// pass's trace line already carries.
const classifiedEdgeFunc = "applyStateTransition"

// TestRecordBypass_EveryOtherTransitionRecordGoesThroughIt is the guard behind
// #2222's "transitions outside classifyAndTransition also leave a line that
// names their site". The trace learns about such a transition only through
// recordBypass, so a new site written as d.record(lifecycle.Event{Kind:
// lifecycle.KindStateTransition, ...}) would change state with no trace line
// and nothing would notice. Statically: every lifecycle.KindStateTransition
// literal in this package's non-test code is recordBypass's argument, except
// the single record call in applyStateTransition.
//
// It reads a literal, not a variable, so an event built into a variable first
// and recorded later is not caught; no site does that today (grep for
// KindStateTransition in this directory's non-test files). Its mutation
// fixture is tools/lib/decision-trace-mutations_test.sh.
func TestRecordBypass_EveryOtherTransitionRecordGoesThroughIt(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var findings []string
	bypassed, classified := 0, 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			allowed := transitionLiteralsAllowedIn(fn)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok || !isStateTransitionLiteral(lit) {
					return true
				}
				switch {
				case allowed.bypass[lit]:
					bypassed++
				case allowed.classified[lit]:
					classified++
				default:
					findings = append(findings, fset.Position(lit.Pos()).String()+" in "+fn.Name.Name)
				}
				return true
			})
		}
	}
	if bypassed == 0 || classified != 1 {
		t.Fatalf("found %d recordBypass transition literal(s) and %d in %s (want >0 and exactly 1) — this guard cannot see the sites it exists to check, which is not the same as finding none",
			bypassed, classified, classifiedEdgeFunc)
	}
	for _, f := range findings {
		t.Errorf("%s records a state transition without recordBypass, so the decision trace (#2222) never sees it; call d.recordBypass(\"<site>\", ...) instead", f)
	}
}

type transitionLiterals struct {
	bypass     map[*ast.CompositeLit]bool
	classified map[*ast.CompositeLit]bool
}

// transitionLiteralsAllowedIn collects the composite literals passed directly
// to recordBypass in fn, and — in applyStateTransition only — to record.
func transitionLiteralsAllowedIn(fn *ast.FuncDecl) transitionLiterals {
	out := transitionLiterals{bypass: map[*ast.CompositeLit]bool{}, classified: map[*ast.CompositeLit]bool{}}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		for _, arg := range call.Args {
			lit, ok := arg.(*ast.CompositeLit)
			if !ok {
				continue
			}
			switch {
			case sel.Sel.Name == "recordBypass":
				out.bypass[lit] = true
			case sel.Sel.Name == "record" && fn.Name.Name == classifiedEdgeFunc:
				out.classified[lit] = true
			}
		}
		return true
	})
	return out
}

// isStateTransitionLiteral reports whether lit sets Kind:
// lifecycle.KindStateTransition.
func isStateTransitionLiteral(lit *ast.CompositeLit) bool {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok || key.Name != "Kind" {
			continue
		}
		val, ok := kv.Value.(*ast.SelectorExpr)
		if ok && val.Sel.Name == "KindStateTransition" {
			return true
		}
	}
	return false
}
