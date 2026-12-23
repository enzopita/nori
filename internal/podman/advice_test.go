package podman_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/app"
)

// The server drops the advice of a machine about an app that is gone, so it has to
// recognize each sentence that this package writes.
func TestServerRecognizesEveryAdviceAboutAnApp(t *testing.T) {
	t.Parallel()
	advised := 0
	for _, text := range textsOfPackage(t) {
		before, _, advises := strings.Cut("it failed. "+text, ". To ")
		if !advises || !strings.Contains(text, "nori app ") {
			continue
		}
		advised++
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			got := app.WithoutAdvice("it failed. "+text, func(name string) bool { return name != "my_db" })
			if strings.TrimSuffix(got, ".") != before {
				t.Errorf("without its advice, the reason is %q, want %q", got, before)
			}
		})
	}
	if advised == 0 {
		t.Error("the package has no advice about an app")
	}
}

// A command with an option right after its name, as nori import has, is about no app and no
// project. The server has to keep it, also when the project of an import is gone.
func TestServerKeepsEveryAdviceThatNamesNothing(t *testing.T) {
	t.Parallel()
	namesNothing, found := regexp.MustCompile(`\bnori [a-z]+ --`), 0
	for _, text := range textsOfPackage(t) {
		if !namesNothing.MatchString(text) {
			continue
		}
		found++
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			reason := "it failed. To solve it: " + text
			if got := app.WithoutAdvice(reason, func(string) bool { return false }); got != reason {
				t.Errorf("the reason is %q, want %q", got, reason)
			}
		})
	}
	if found == 0 {
		t.Error("the package has no such advice")
	}
}

// textsOfPackage returns each text in the code of the package, as it is about an app.
func textsOfPackage(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.BasicLit:
				texts = append(texts, textOf(node))
			case *ast.BinaryExpr:
				if node.Op == token.ADD {
					texts = append(texts, textOf(node))
					return false
				}
			}
			return true
		})
	}
	return texts
}

const fullName = "my_blog/my_db"

var verb = regexp.MustCompile(`%(?:\[\d+\])?[a-z]`)

// textOf returns the text that an expression makes, where each value is the name of an app.
func textOf(expression ast.Expr) string {
	switch expression := expression.(type) {
	case *ast.BasicLit:
		if text, err := strconv.Unquote(expression.Value); err == nil {
			return verb.ReplaceAllString(text, fullName)
		}
	case *ast.BinaryExpr:
		return textOf(expression.X) + textOf(expression.Y)
	}
	return fullName
}
