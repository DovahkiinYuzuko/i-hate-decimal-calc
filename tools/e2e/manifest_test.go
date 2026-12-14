package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/DovahkiinYuzuko/i-hate-decimal-calc/tools/e2e/runner"
)

func TestWriteExecutedManifest(t *testing.T) {
	tmpDir := t.TempDir()
	outPath := filepath.Join(tmpDir, "nested", "manifest.json")

	results := []runner.TestResult{
		{Case: runner.TestCase{ID: "CAT02-001"}, Passed: true},
		{Case: runner.TestCase{ID: "CAT01-002"}, Passed: false},
		{Case: runner.TestCase{ID: "CAT01-001"}, Passed: true},
	}

	if err := writeExecutedManifest(outPath, results); err != nil {
		t.Fatalf("writeExecutedManifest failed: %v", err)
	}

	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}

	var got executedManifest
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}

	if got.SchemaVersion != "1.0" {
		t.Errorf("schema_version: got %q, want 1.0", got.SchemaVersion)
	}
	if got.TotalCases != 3 || got.PassedCount != 2 || got.FailedCount != 1 {
		t.Errorf("counts mismatch: %+v", got)
	}
	wantPassed := []string{"CAT01-001", "CAT02-001"}
	if !reflect.DeepEqual(got.PassedIDs, wantPassed) {
		t.Errorf("passed_ids: got %v, want %v", got.PassedIDs, wantPassed)
	}
	wantFailed := []string{"CAT01-002"}
	if !reflect.DeepEqual(got.FailedIDs, wantFailed) {
		t.Errorf("failed_ids: got %v, want %v", got.FailedIDs, wantFailed)
	}
}
