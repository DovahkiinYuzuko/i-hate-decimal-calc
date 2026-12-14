#!/usr/bin/env python3
"""Unit tests for tools/cas-audit/audit_obligations.py."""

from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import audit_obligations as audit  # noqa: E402


def write_min_repo(
    root: Path,
    *,
    doc_funcs: list[dict] | None = None,
    obligations_features: list[dict] | None = None,
    pitfalls: list[dict] | None = None,
    csv_rows: list[str] | None = None,
    go_test_body: str = "package calc\nimport \"testing\"\nfunc TestSample(t *testing.T) {}\n",
    manifest: dict | None = None,
    skill_md_text: str | None = None,
) -> Path | None:
    (root / "go.mod").write_text("module example.com/ihd\n", encoding="utf-8")
    (root / "tools" / "cas-audit").mkdir(parents=True, exist_ok=True)
    (root / "tools" / "e2e" / "test-cases").mkdir(parents=True, exist_ok=True)
    (root / "internal" / "calc").mkdir(parents=True, exist_ok=True)
    (root / "docs" / "references" / "dist").mkdir(parents=True, exist_ok=True)

    if doc_funcs is None:
        doc_funcs = [{"category": "Algebra", "names": ["expand"], "examples": ["expand((x+1)^2)"], "description": "Expand"}]
    (root / "docs" / "references" / "dist" / "doc_specs.json").write_text(
        json.dumps({"version": "1.0", "languages": {"en": {"functions": doc_funcs}}}, indent=2),
        encoding="utf-8",
    )

    if obligations_features is None:
        obligations_features = [
            {
                "feature_id": "expand",
                "aliases": ["expand"],
                "category": "Algebra",
                "obligations": [
                    {
                        "id": "OBL-EXPAND-CORE",
                        "dimension": "mathematical_guarantee",
                        "summary": "Expansion distributive law",
                        "status": "executed",
                        "spec": "expand((x+1)^2) == 1 + 2*x + x^2",
                        "e2e_ids": ["CAT10-001"],
                        "go_tests": [],
                        "mutation_evidence": None,
                    }
                ],
            }
        ]
    (root / "tools" / "cas-audit" / "obligations.json").write_text(
        json.dumps({"schema_version": "1.0", "features": obligations_features}, indent=2),
        encoding="utf-8",
    )

    if pitfalls is None:
        pitfalls = [
            {
                "id": "PIT-TEST-ONE",
                "title": "Sample pitfall",
                "functions": ["expand"],
                "status": "executed",
                "e2e_ids": ["CAT10-001"],
                "go_tests": [],
                "required_pattern": r"expand\s*\(",
                "tracking_issue": None,
                "reason": None,
            }
        ]
    (root / "tools" / "cas-audit" / "pitfalls.json").write_text(
        json.dumps({"schema_version": "1.0", "pitfalls": pitfalls}, indent=2),
        encoding="utf-8",
    )

    if csv_rows is None:
        csv_rows = [
            "id,category,flags,pipe_input,match_mode,expected_stdout,expected_stderr,expected_exit_code,deduction_method,description",
            'CAT10-001,cat_10,"expand((x+1)^2)",,exact,1 + 2*x + x^2,,0,deductive,Expand square',
        ]
    (root / "tools" / "e2e" / "test-cases" / "sample.csv").write_text("\n".join(csv_rows) + "\n", encoding="utf-8")
    (root / "internal" / "calc" / "sample_test.go").write_text(go_test_body, encoding="utf-8")

    if skill_md_text is not None:
        md_dir = root / ".agents" / "skills" / "cas-test-deduction" / "references"
        md_dir.mkdir(parents=True, exist_ok=True)
        (md_dir / "cas-patterns-antipatterns.md").write_text(skill_md_text, encoding="utf-8")

    if manifest is not None:
        mpath = root / "manifest.json"
        mpath.write_text(json.dumps(manifest), encoding="utf-8")
        return mpath
    return None


class TestAuditObligations(unittest.TestCase):
    def test_valid_repo_passes(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            mpath = write_min_repo(
                root,
                manifest={"passed_ids": ["CAT10-001"], "failed_ids": []},
                skill_md_text="# Pitfalls\n- PIT-TEST-ONE\n",
            )
            rep = audit.run_audit(root, require_doc_specs=True, executed_manifest_path=mpath)
            self.assertTrue(rep.ok, f"Expected OK, got errors: {rep.errors}")

    def test_missing_public_function_fails(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            write_min_repo(
                root,
                doc_funcs=[
                    {"category": "Algebra", "names": ["expand"], "examples": [], "description": ""},
                    {"category": "Algebra", "names": ["new_cas_func"], "examples": [], "description": ""},
                ],
            )
            rep = audit.run_audit(root, require_doc_specs=True)
            self.assertFalse(rep.ok)
            self.assertTrue(any(e.rule_id == "missing-public-function" and e.target == "new_cas_func" for e in rep.errors))

    def test_broken_e2e_and_go_ref_fail(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            write_min_repo(
                root,
                obligations_features=[
                    {
                        "feature_id": "expand",
                        "aliases": ["expand"],
                        "category": "Algebra",
                        "obligations": [
                            {
                                "id": "OBL-EXPAND-CORE",
                                "dimension": "mathematical_guarantee",
                                "summary": "Broken refs",
                                "status": "implemented",
                                "spec": "must exist",
                                "e2e_ids": ["NO-SUCH-ID"],
                                "go_tests": ["internal/calc/sample_test.go::TestDoesNotExist"],
                            }
                        ],
                    }
                ],
            )
            rep = audit.run_audit(root, require_doc_specs=True)
            self.assertFalse(rep.ok)
            rule_ids = {e.rule_id for e in rep.errors}
            self.assertIn("broken-e2e-ref", rule_ids)
            self.assertIn("broken-go-test-ref", rule_ids)

    def test_executed_without_manifest_pass_fails(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            mpath = write_min_repo(root, manifest={"passed_ids": [], "failed_ids": ["CAT10-001"]})
            rep = audit.run_audit(root, require_doc_specs=True, executed_manifest_path=mpath)
            self.assertFalse(rep.ok)
            self.assertTrue(any(e.rule_id == "executed-case-failed" for e in rep.errors))

    def test_mutation_checked_requires_evidence(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            write_min_repo(
                root,
                obligations_features=[
                    {
                        "feature_id": "expand",
                        "aliases": ["expand"],
                        "category": "Algebra",
                        "obligations": [
                            {
                                "id": "OBL-EXPAND-CORE",
                                "dimension": "mathematical_guarantee",
                                "summary": "Missing mutation evidence",
                                "status": "mutation_checked",
                                "spec": "expand works",
                                "e2e_ids": ["CAT10-001"],
                                "go_tests": [],
                                "mutation_evidence": {"target_file": "internal/calc/eval.go"},
                            }
                        ],
                    }
                ],
            )
            rep = audit.run_audit(root, require_doc_specs=True)
            self.assertFalse(rep.ok)
            self.assertTrue(any(e.rule_id == "invalid-mutation-evidence" for e in rep.errors))

    def test_pitfall_pattern_mismatch_and_missing_tracking_fail(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            write_min_repo(
                root,
                pitfalls=[
                    {
                        "id": "PIT-BAD-PATTERN",
                        "title": "Pattern not present",
                        "functions": ["expand"],
                        "status": "executed",
                        "e2e_ids": ["CAT10-001"],
                        "go_tests": [],
                        "required_pattern": r"integrate\s*\(",
                    },
                    {
                        "id": "PIT-UNTRACKED",
                        "title": "Missing tracking",
                        "functions": ["expand"],
                        "status": "specified",
                        "e2e_ids": [],
                        "go_tests": [],
                        "required_pattern": r"expand",
                    },
                ],
            )
            rep = audit.run_audit(root, require_doc_specs=True)
            self.assertFalse(rep.ok)
            rule_ids = {e.rule_id for e in rep.errors}
            self.assertIn("pitfall-pattern-not-found", rule_ids)
            self.assertIn("pitfall-missing-tracking", rule_ids)

    def test_skill_markdown_unsynced_pit_id_fails(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            write_min_repo(
                root,
                skill_md_text="# Pitfalls\n- PIT-TEST-ONE\n- PIT-NEW-UNREGISTERED\n",
            )
            rep = audit.run_audit(root, require_doc_specs=True)
            self.assertFalse(rep.ok)
            self.assertTrue(any(e.rule_id == "skill-doc-pitfall-unsynced" and e.target == "PIT-NEW-UNREGISTERED" for e in rep.errors))


if __name__ == "__main__":
    unittest.main()
