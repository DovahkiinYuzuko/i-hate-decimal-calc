package lint

import (
	"os"
	"path/filepath"
	"testing"
)

func setupCASAuditTempRepo(t *testing.T, obligationsJSON, pitfallsJSON, csvContent, docSpecsJSON, skillMD string) string {
	t.Helper()
	root := t.TempDir()

	writeFile := func(rel, content string) {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(abs, []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	writeFile("tools/cas-audit/obligations.json", obligationsJSON)
	writeFile("tools/cas-audit/pitfalls.json", pitfallsJSON)
	writeFile("tools/e2e/test-cases/sample.csv", csvContent)
	writeFile("internal/calc/sample_test.go", "package calc\nimport \"testing\"\nfunc TestSample(t *testing.T) {}\n")
	if docSpecsJSON != "" {
		writeFile("docs/references/dist/doc_specs.json", docSpecsJSON)
	}
	if skillMD != "" {
		writeFile(".agents/skills/cas-test-deduction/references/cas-patterns-antipatterns.md", skillMD)
	}
	return root
}

func TestCASObligationsChecker_Valid(t *testing.T) {
	ob := `{"schema_version":"1.0","features":[{"feature_id":"expand","aliases":["expand"],"category":"Algebra","obligations":[{"id":"OBL-EXPAND-CORE","dimension":"mathematical_guarantee","summary":"Expand","status":"executed","spec":"expand((x+1)^2)","e2e_ids":["CAT10-001"],"go_tests":["internal/calc/sample_test.go::TestSample"]}]}]}`
	pit := `{"schema_version":"1.0","pitfalls":[{"id":"PIT-TEST-ONE","title":"Expand pitfall","functions":["expand"],"status":"executed","e2e_ids":["CAT10-001"],"go_tests":[],"required_pattern":"expand\\s*\\("}]}`
	csvData := "id,category,flags,pipe_input,match_mode,expected_stdout,expected_stderr,expected_exit_code,deduction_method,description\nCAT10-001,cat_10,\"expand((x+1)^2)\",,exact,1 + 2*x + x^2,,0,deductive,Expand\n"
	docSpecs := `{"version":"1.0","languages":{"en":{"functions":[{"category":"Algebra","names":["expand"]}]}}}`
	skillMD := "# Pitfalls\n- PIT-TEST-ONE\n"

	root := setupCASAuditTempRepo(t, ob, pit, csvData, docSpecs, skillMD)
	c := NewCASObligationsChecker()
	diags, err := c.Run(&LintContext{RepoRoot: root, Mode: ModeAll})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics, got %+v", diags)
	}
}

func TestCASObligationsChecker_DetectsViolations(t *testing.T) {
	ob := `{"schema_version":"1.0","features":[{"feature_id":"expand","aliases":["expand"],"category":"Algebra","obligations":[{"id":"OBL-EXPAND-CORE","dimension":"mathematical_guarantee","summary":"Broken","status":"implemented","spec":"s","e2e_ids":["MISSING-ID"],"go_tests":["internal/calc/sample_test.go::TestMissing"]}]}]}`
	pit := `{"schema_version":"1.0","pitfalls":[{"id":"PIT-TEST-ONE","title":"Bad pattern","functions":["expand"],"status":"executed","e2e_ids":["CAT10-001"],"go_tests":[],"required_pattern":"integrate\\s*\\("}]}`
	csvData := "id,category,flags,pipe_input,match_mode,expected_stdout,expected_stderr,expected_exit_code,deduction_method,description\nCAT10-001,cat_10,\"expand((x+1)^2)\",,exact,1 + 2*x + x^2,,0,deductive,Expand\n"
	docSpecs := `{"version":"1.0","languages":{"en":{"functions":[{"category":"Algebra","names":["expand"]},{"category":"Algebra","names":["missing_fn"]}]}}}`
	skillMD := "# Pitfalls\n- PIT-TEST-ONE\n- PIT-UNSYNCED-DOC\n"

	root := setupCASAuditTempRepo(t, ob, pit, csvData, docSpecs, skillMD)
	c := NewCASObligationsChecker()
	diags, err := c.Run(&LintContext{RepoRoot: root, Mode: ModeAll})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	rules := make(map[string]bool)
	for _, d := range diags {
		rules[d.RuleID] = true
	}
	for _, expectedRule := range []string{
		"cas-obligations-broken-ref",
		"cas-obligations-pitfall-pattern",
		"cas-obligations-missing-function",
		"cas-obligations-doc-sync",
	} {
		if !rules[expectedRule] {
			t.Errorf("expected rule %q to be reported, got rules: %+v", expectedRule, rules)
		}
	}
}
