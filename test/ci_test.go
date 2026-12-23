package test

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// trackedFiles returns the files of the repository that these pathspecs of Git choose.
func trackedFiles(t *testing.T, pathspecs ...string) map[string]bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	r := runToEnd(ctx, t, exec.CommandContext(ctx, "git", append([]string{"-C", "..", "ls-files", "--"}, pathspecs...)...))
	if r.exitCode != 0 {
		t.Fatalf("git exited with %d: %s", r.exitCode, r.stderr)
	}
	files := map[string]bool{}
	for line := range strings.Lines(r.stdout) {
		files[strings.TrimSuffix(line, "\n")] = true
	}
	return files
}

// pathsIn returns what can be the path of a file in the code of a Go file: each text in it,
// from the root of the repository and from the folder of the file, and what it embeds.
func pathsIn(t *testing.T, name string) []string {
	t.Helper()
	code, err := parser.ParseFile(token.NewFileSet(), "../"+name, nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	ast.Inspect(code, func(node ast.Node) bool {
		if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
			if text, err := strconv.Unquote(literal.Value); err == nil {
				paths = append(paths, path.Clean(text), path.Join(path.Dir(name), text))
			}
		}
		return true
	})
	for _, group := range code.Comments {
		for _, comment := range group.List {
			if embedded, ok := strings.CutPrefix(comment.Text, "//go:embed "); ok {
				for pattern := range strings.FieldsSeq(embedded) {
					for file := range trackedFiles(t, path.Join(path.Dir(name), pattern)) {
						paths = append(paths, file)
					}
				}
			}
		}
	}
	return paths
}

// CI does not check again what differs only in documents from something that passed.
func TestCIChecksAChangeToEveryFileThatTheCodeUses(t *testing.T) {
	t.Parallel()
	workflow, err := os.ReadFile("../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	comparison := regexp.MustCompile(`git diff --name-only --no-renames "\$passed" HEAD -- (.+)\) &&`).FindSubmatch(workflow)
	if comparison == nil {
		t.Fatal("the workflow does not compare the code as this test knows it")
	}
	checked := trackedFiles(t, strings.Fields(strings.ReplaceAll(string(comparison[1]), "'", ""))...)
	for document := range trackedFiles(t, "README*", "docs/adr") {
		if checked[document] {
			t.Errorf("CI checks everything again if only %s changes, which no code uses", document)
		}
	}
	all := trackedFiles(t)
	for name := range all {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		for _, used := range pathsIn(t, name) {
			if all[used] && !checked[used] {
				t.Errorf("CI checks nothing if only %s changes, which %s uses", used, name)
			}
		}
	}
}
