package release_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/fzipp/gocyclo"
	"github.com/uudashr/gocognit"
)

// Functions above these limits fail CI unless the baseline already lists them.
// Lower the limits as the baseline shrinks.
const (
	maxCyclomatic = 15
	maxCognitive  = 30
)

const complexityBaseline = ".github/complexity-baseline.tsv"

const complexityHelp = `Split functions over the limits (gocyclo %d, gocognit %d) instead of growing them.
After lowering or removing listed functions, tighten the baseline from the repository root:
  (cd .github/tests && UPDATE_COMPLEXITY_BASELINE=1 GOWORK=off go test -count=1 -run '^TestCIComplexity$' .)
The update only lowers or removes entries; adding or raising one is a reviewed manual edit.`

// complexityKey names a function independently of its line, so moving code
// within a file keeps its baseline entry.
type complexityKey struct {
	Metric, File, Func string
}

type complexityScores map[complexityKey]int

func TestCIComplexity(t *testing.T) {
	_, source, _, _ := runtime.Caller(0)
	root := filepath.Dir(filepath.Dir(filepath.Dir(source)))
	current := scanComplexity(t, root)
	path := filepath.Join(root, complexityBaseline)
	baseline := readComplexityBaseline(t, path)
	if os.Getenv("UPDATE_COMPLEXITY_BASELINE") != "" {
		baseline = tightenComplexity(current, baseline)
		writeComplexityBaseline(t, path, baseline)
	}
	problems := complexityProblems(current, baseline)
	for _, problem := range problems {
		t.Error(problem)
	}
	if len(problems) > 0 {
		t.Logf(complexityHelp, maxCyclomatic, maxCognitive)
	}
}

func TestCIComplexityRatchet(t *testing.T) {
	key := complexityKey{"gocognit", "framework/a.go", "Run"}
	cases := []struct {
		name      string
		current   int
		baseline  int
		wantError string
		wantKept  int
	}{
		{name: "within limit", current: 0},
		{name: "new function over limit", current: 40, wantError: "exceeds"},
		{name: "unchanged entry", current: 40, baseline: 40, wantKept: 40},
		{name: "grown entry", current: 41, baseline: 40, wantError: "grew", wantKept: 40},
		{name: "lowered entry", current: 35, baseline: 40, wantError: "lower", wantKept: 35},
		{name: "entry now within limit", baseline: 40, wantError: "remove"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			current, baseline := complexityScores{}, complexityScores{}
			if tc.current > 0 {
				current[key] = tc.current
			}
			if tc.baseline > 0 {
				baseline[key] = tc.baseline
			}

			problems := complexityProblems(current, baseline)
			tightened := tightenComplexity(current, baseline)

			if got := strings.Join(problems, "\n"); tc.wantError == "" && got != "" || !strings.Contains(got, tc.wantError) {
				t.Errorf("problems = %q, want %q", got, tc.wantError)
			}
			if tightened[key] != tc.wantKept {
				t.Errorf("tightened baseline = %d, want %d", tightened[key], tc.wantKept)
			}
		})
	}
}

// complexityProblems reports functions that are over a limit without a
// baseline entry, that grew past their entry, or whose entry is now too high.
func complexityProblems(current, baseline complexityScores) []string {
	var problems []string
	for key, score := range current {
		allowed, listed := baseline[key]
		switch {
		case !listed:
			problems = append(problems, fmt.Sprintf("%s %s: %s %d exceeds the limit", key.File, key.Func, key.Metric, score))
		case score > allowed:
			problems = append(problems, fmt.Sprintf("%s %s: %s grew from %d to %d", key.File, key.Func, key.Metric, allowed, score))
		case score < allowed:
			problems = append(problems, fmt.Sprintf("%s %s: %s is now %d; lower its baseline from %d", key.File, key.Func, key.Metric, score, allowed))
		}
	}
	for key, allowed := range baseline {
		if _, over := current[key]; !over {
			problems = append(problems, fmt.Sprintf("%s %s: %s is within the limit or gone; remove its baseline entry (%d)", key.File, key.Func, key.Metric, allowed))
		}
	}
	slices.Sort(problems)
	return problems
}

// tightenComplexity lowers or drops baseline entries; it never adds or raises one.
func tightenComplexity(current, baseline complexityScores) complexityScores {
	tightened := complexityScores{}
	for key, allowed := range baseline {
		if score, over := current[key]; over {
			tightened[key] = min(score, allowed)
		}
	}
	return tightened
}

// scanComplexity scores non-test functions in every workspace module and keeps
// those over a limit. Test files, tests/ trees and generated code are exempt.
func scanComplexity(t *testing.T, root string) complexityScores {
	t.Helper()
	var work workspace
	if err := json.Unmarshal(runGo(t, root, "work", "edit", "-json", filepath.Join(root, "go.work")), &work); err != nil {
		t.Fatal(err)
	}
	scores := complexityScores{}
	for _, module := range work.Use {
		dir := filepath.Join(root, module.DiskPath)
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return skipComplexityDir(dir, path, entry.Name())
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			return scoreComplexityFile(root, path, scores)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return scores
}

func skipComplexityDir(module, path, name string) error {
	if path == module {
		return nil
	}
	if name == "tests" || name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".") {
		return filepath.SkipDir
	}
	if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
		return filepath.SkipDir
	}
	return nil
}

func scoreComplexityFile(root, path string, scores complexityScores) error {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, path, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	if ast.IsGenerated(file) {
		return nil
	}
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	relative = filepath.ToSlash(relative)
	record := func(metric, function string, score, limit int) {
		key := complexityKey{metric, relative, function}
		if score > limit && score > scores[key] {
			scores[key] = score
		}
	}
	for _, stat := range gocyclo.AnalyzeASTFile(file, files, nil) {
		record("gocyclo", stat.FuncName, stat.Complexity, maxCyclomatic)
	}
	for _, stat := range gocognit.ComplexityStats(file, files, nil) {
		record("gocognit", stat.FuncName, stat.Complexity, maxCognitive)
	}
	return nil
}

func readComplexityBaseline(t *testing.T, path string) complexityScores {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	baseline := complexityScores{}
	for number, line := range strings.Split(string(data), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			t.Fatalf("%s:%d: want metric, score, file and function separated by tabs", complexityBaseline, number+1)
		}
		score, err := strconv.Atoi(fields[1])
		if err != nil {
			t.Fatalf("%s:%d: invalid score %q", complexityBaseline, number+1, fields[1])
		}
		baseline[complexityKey{fields[0], fields[2], fields[3]}] = score
	}
	return baseline
}

func writeComplexityBaseline(t *testing.T, path string, baseline complexityScores) {
	t.Helper()
	keys := make([]complexityKey, 0, len(baseline))
	for key := range baseline {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b complexityKey) int {
		return cmp.Or(cmp.Compare(a.Metric, b.Metric), cmp.Compare(a.File, b.File), cmp.Compare(a.Func, b.Func))
	})
	var out strings.Builder
	out.WriteString("# Known functions over the complexity limits in .github/tests/complexity_test.go.\n")
	out.WriteString("# metric\tscore\tfile\tfunction. Entries may only shrink; see TestCIComplexity.\n")
	for _, key := range keys {
		fmt.Fprintf(&out, "%s\t%d\t%s\t%s\n", key.Metric, baseline[key], key.File, key.Func)
	}
	if err := os.WriteFile(path, []byte(out.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
