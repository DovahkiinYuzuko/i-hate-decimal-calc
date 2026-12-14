#!/usr/bin/env python3
"""
audit_obligations.py - CAS Test Obligations & Pitfalls Cross-Check Auditor

Verifies synchronization between:
  1. docs/references/dist/doc_specs.json (public CAS functions)
  2. tools/cas-audit/obligations.json (feature-level 5-dimension, 5-stage ledger)
  3. tools/cas-audit/pitfalls.json (curated CAS pitfall anti-patterns)
  4. tools/e2e/test-cases/**/*.csv (actual E2E CSV cases)
  5. internal/**/*_test.go & cmd/**/*_test.go (Go unit test references)
  6. Optional E2E executed-manifest JSON (from `go run ./tools/e2e -executed-manifest`)
  7. Optional local .agents/skills/cas-test-deduction/references/cas-patterns-antipatterns.md PIT-ID sync
"""

from __future__ import annotations

import argparse
import csv
import json
import re
import sys
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

VALID_DIMENSIONS = (
    "input_contract",
    "mathematical_guarantee",
    "algorithm_boundary",
    "output_contract",
    "verification_path",
)

VALID_STATUSES = (
    "derived",
    "specified",
    "implemented",
    "executed",
    "mutation_checked",
)

STATUS_RANK = {name: idx for idx, name in enumerate(VALID_STATUSES)}

# Matches knownNonFunctionDocItems in tools/doc-auditor/main.go
KNOWN_NON_FUNCTION_DOC_ITEMS = {
    "\u221a",  # sqrt symbol (txthc-ignore)
    "_var",
    "[unit]",
    "clear",
    "exit",
    "quit",
    "help",
    "highlight",
    "highlight on",
    "off",
    "theme",
    "theme dark",
    "theme light",
    "save",
    "load",
    "similar",
    "vars",
    "whatis",
    "reset",
    "config loop",
    "warn-loop",
    "max-loop",
    "search",
    "ProofTrace",
    "micro-verifier",
    "steps",
    "explain",
    "--verify",
    "--explain",
    "--explain --lean",
    "--explain --typst",
    "--typst",
    "--format typst",
    "--lean",
    "--lean-file",
    "--replay",
    "--certificate",
}
KNOWN_NON_FUNCTION_LOWER = {item.lower() for item in KNOWN_NON_FUNCTION_DOC_ITEMS}

PIT_ID_PATTERN = re.compile(r"\bPIT-[A-Z0-9]+(?:-[A-Z0-9]+)+\b")
GO_TEST_FUNC_PATTERN = re.compile(r"^\s*func\s+(Test[A-Za-z0-9_]+)\s*\(", re.MULTILINE)


@dataclass
class AuditFinding:
    severity: str  # "ERROR" | "WARNING"
    rule_id: str
    message: str
    target: str = ""

    def to_dict(self) -> dict[str, str]:
        return {
            "severity": self.severity,
            "rule_id": self.rule_id,
            "message": self.message,
            "target": self.target,
        }


@dataclass
class AuditReport:
    findings: list[AuditFinding] = field(default_factory=list)
    summary: dict[str, Any] = field(default_factory=dict)

    @property
    def errors(self) -> list[AuditFinding]:
        return [f for f in self.findings if f.severity == "ERROR"]

    @property
    def warnings(self) -> list[AuditFinding]:
        return [f for f in self.findings if f.severity == "WARNING"]

    @property
    def ok(self) -> bool:
        return len(self.errors) == 0


def find_repo_root(start: Path | None = None) -> Path:
    curr = (start or Path.cwd()).resolve()
    for candidate in (curr, *curr.parents):
        if (candidate / "go.mod").is_file():
            return candidate
    return curr


def load_e2e_cases(e2e_dir: Path) -> tuple[dict[str, dict[str, str]], list[AuditFinding]]:
    cases: dict[str, dict[str, str]] = {}
    findings: list[AuditFinding] = []
    if not e2e_dir.is_dir():
        findings.append(
            AuditFinding(
                severity="ERROR",
                rule_id="e2e-dir-missing",
                target=str(e2e_dir),
                message=f"E2E test-cases directory not found: {e2e_dir}",
            )
        )
        return cases, findings

    for csv_path in sorted(e2e_dir.rglob("*.csv")):
        try:
            with csv_path.open("r", encoding="utf-8-sig", newline="") as f:
                reader = csv.DictReader(f)
                for row in reader:
                    cid = (row.get("id") or "").strip()
                    if not cid:
                        continue
                    expr_text = f"{(row.get('flags') or '').strip()}\n{(row.get('pipe_input') or '').strip()}"
                    cases[cid] = {
                        "id": cid,
                        "category": (row.get("category") or "").strip(),
                        "expr_text": expr_text,
                        "file": str(csv_path.relative_to(e2e_dir)).replace("\\", "/"),
                    }
        except Exception as exc:
            findings.append(
                AuditFinding(
                    severity="ERROR",
                    rule_id="e2e-csv-read-error",
                    target=str(csv_path),
                    message=f"Failed to parse CSV {csv_path}: {exc}",
                )
            )
    return cases, findings


def load_go_tests(repo_root: Path) -> dict[str, set[str]]:
    """Returns mapping: relative/path/file_test.go -> set of TestXxx function names."""
    mapping: dict[str, set[str]] = {}
    for base in ("internal", "cmd", "tools"):
        base_dir = repo_root / base
        if not base_dir.is_dir():
            continue
        for test_file in sorted(base_dir.rglob("*_test.go")):
            rel = test_file.relative_to(repo_root).as_posix()
            try:
                content = test_file.read_text(encoding="utf-8", errors="ignore")
            except OSError:
                continue
            funcs = set(GO_TEST_FUNC_PATTERN.findall(content))
            mapping[rel] = funcs
    return mapping


def verify_go_test_ref(ref: str, go_tests: dict[str, set[str]], repo_root: Path) -> tuple[bool, str]:
    if "::" not in ref:
        return False, f"Invalid Go test reference '{ref}' (expected 'relative/path_test.go::TestFuncName')"
    rel_file, func_name = ref.split("::", 1)
    rel_file = rel_file.replace("\\", "/").strip()
    func_name = func_name.strip()
    if not rel_file or not func_name:
        return False, f"Invalid Go test reference '{ref}' (empty file or function name)"
    if rel_file not in go_tests:
        # Check if file exists outside scanned roots
        candidate = repo_root / rel_file
        if not candidate.is_file():
            return False, f"Referenced Go test file does not exist: '{rel_file}'"
        content = candidate.read_text(encoding="utf-8", errors="ignore")
        go_tests[rel_file] = set(GO_TEST_FUNC_PATTERN.findall(content))
    if func_name not in go_tests[rel_file]:
        return False, f"Go test function '{func_name}' not found in '{rel_file}'"
    return True, rel_file


def extract_public_cas_functions(doc_specs_path: Path) -> tuple[dict[str, dict[str, Any]], list[AuditFinding]]:
    findings: list[AuditFinding] = []
    try:
        data = json.loads(doc_specs_path.read_text(encoding="utf-8"))
    except Exception as exc:
        findings.append(
            AuditFinding(
                severity="ERROR",
                rule_id="doc-specs-parse-error",
                target=str(doc_specs_path),
                message=f"Failed to parse doc_specs.json: {exc}",
            )
        )
        return {}, findings

    langs = data.get("languages", {})
    lang_data = langs.get("en") or langs.get("ja")
    if not isinstance(lang_data, dict):
        findings.append(
            AuditFinding(
                severity="ERROR",
                rule_id="doc-specs-schema-error",
                target=str(doc_specs_path),
                message="doc_specs.json missing 'languages.en' or 'languages.ja'",
            )
        )
        return {}, findings

    functions: dict[str, dict[str, Any]] = {}
    for entry in lang_data.get("functions", []):
        raw_names = entry.get("names", [])
        valid_names = []
        for raw in raw_names:
            name = str(raw).strip()
            if not name:
                continue
            if name in KNOWN_NON_FUNCTION_DOC_ITEMS or name.lower() in KNOWN_NON_FUNCTION_LOWER:
                continue
            valid_names.append(name)
        if not valid_names:
            continue
        canon = valid_names[0]
        if canon not in functions:
            functions[canon] = {
                "feature_id": canon,
                "aliases": list(dict.fromkeys(valid_names)),
                "category": str(entry.get("category", "")).strip(),
            }
        else:
            merged = list(dict.fromkeys(functions[canon]["aliases"] + valid_names))
            functions[canon]["aliases"] = merged
    return functions, findings


def load_executed_manifest(manifest_path: Path) -> tuple[set[str] | None, set[str], list[AuditFinding]]:
    findings: list[AuditFinding] = []
    try:
        data = json.loads(manifest_path.read_text(encoding="utf-8"))
    except Exception as exc:
        findings.append(
            AuditFinding(
                severity="ERROR",
                rule_id="executed-manifest-parse-error",
                target=str(manifest_path),
                message=f"Failed to parse executed manifest '{manifest_path}': {exc}",
            )
        )
        return None, set(), findings

    passed = data.get("passed_ids")
    failed = data.get("failed_ids", [])
    if not isinstance(passed, list) or not isinstance(failed, list):
        findings.append(
            AuditFinding(
                severity="ERROR",
                rule_id="executed-manifest-schema-error",
                target=str(manifest_path),
                message="Executed manifest must contain 'passed_ids' and 'failed_ids' arrays",
            )
        )
        return None, set(), findings
    return {str(x).strip() for x in passed}, {str(x).strip() for x in failed}, findings


def validate_mutation_evidence(ev: Any, owner_id: str) -> list[AuditFinding]:
    findings: list[AuditFinding] = []
    required_keys = ("target_file", "injected_fault", "caught_by", "verified_at")
    if not isinstance(ev, dict):
        findings.append(
            AuditFinding(
                severity="ERROR",
                rule_id="invalid-mutation-evidence",
                target=owner_id,
                message=f"'{owner_id}' has status 'mutation_checked' but 'mutation_evidence' is missing or not an object",
            )
        )
        return findings
    missing = [k for k in required_keys if not str(ev.get(k) or "").strip()]
    if missing:
        findings.append(
            AuditFinding(
                severity="ERROR",
                rule_id="invalid-mutation-evidence",
                target=owner_id,
                message=f"'{owner_id}' has status 'mutation_checked' but mutation_evidence is missing fields: {missing}",
            )
        )
    return findings


def run_audit(
    repo_root: Path,
    doc_specs_path: Path | None = None,
    require_doc_specs: bool = False,
    executed_manifest_path: Path | None = None,
    strict_implemented: bool = False,
    strict_pitfalls: bool = False,
) -> AuditReport:
    report = AuditReport()
    audit_dir = repo_root / "tools" / "cas-audit"
    obligations_path = audit_dir / "obligations.json"
    pitfalls_path = audit_dir / "pitfalls.json"
    e2e_dir = repo_root / "tools" / "e2e" / "test-cases"

    if doc_specs_path is None:
        doc_specs_path = repo_root / "docs" / "references" / "dist" / "doc_specs.json"

    # 1. Load E2E CSVs and Go *_test.go index
    e2e_cases, e2e_findings = load_e2e_cases(e2e_dir)
    report.findings.extend(e2e_findings)
    go_tests = load_go_tests(repo_root)

    # 2. Load optional executed manifest
    passed_manifest_ids: set[str] | None = None
    failed_manifest_ids: set[str] = set()
    if executed_manifest_path is not None:
        passed_manifest_ids, failed_manifest_ids, man_findings = load_executed_manifest(executed_manifest_path)
        report.findings.extend(man_findings)

    # 3. Load and validate obligations.json
    if not obligations_path.is_file():
        report.findings.append(
            AuditFinding(
                severity="ERROR",
                rule_id="obligations-missing",
                target=str(obligations_path),
                message=f"Obligations ledger not found: {obligations_path}",
            )
        )
        return report

    try:
        obligations_data = json.loads(obligations_path.read_text(encoding="utf-8"))
    except Exception as exc:
        report.findings.append(
            AuditFinding(
                severity="ERROR",
                rule_id="obligations-parse-error",
                target=str(obligations_path),
                message=f"Failed to parse obligations.json: {exc}",
            )
        )
        return report

    features = obligations_data.get("features")
    if not isinstance(features, list):
        report.findings.append(
            AuditFinding(
                severity="ERROR",
                rule_id="obligations-schema-error",
                target=str(obligations_path),
                message="obligations.json must contain a 'features' list",
            )
        )
        return report

    seen_features: set[str] = set()
    seen_alias_to_feature: dict[str, str] = {}
    seen_obl_ids: set[str] = set()
    status_counts = {s: 0 for s in VALID_STATUSES}
    dimension_counts = {d: 0 for d in VALID_DIMENSIONS}
    total_obligations = 0

    for feat in features:
        if not isinstance(feat, dict):
            report.findings.append(
                AuditFinding(
                    severity="ERROR",
                    rule_id="obligations-schema-error",
                    target="features[]",
                    message="Feature entry must be an object",
                )
            )
            continue

        fid = str(feat.get("feature_id") or "").strip()
        if not fid:
            report.findings.append(
                AuditFinding(
                    severity="ERROR",
                    rule_id="obligations-schema-error",
                    target="features[].feature_id",
                    message="Feature entry missing non-empty 'feature_id'",
                )
            )
            continue
        if fid in seen_features:
            report.findings.append(
                AuditFinding(
                    severity="ERROR",
                    rule_id="duplicate-feature-id",
                    target=fid,
                    message=f"Duplicate feature_id in obligations.json: '{fid}'",
                )
            )
            continue
        seen_features.add(fid)

        aliases = feat.get("aliases") or [fid]
        for al in aliases:
            al_s = str(al).strip()
            if al_s:
                seen_alias_to_feature[al_s] = fid
                seen_alias_to_feature[al_s.lower()] = fid
        seen_alias_to_feature[fid] = fid
        seen_alias_to_feature[fid.lower()] = fid

        obls = feat.get("obligations")
        if not isinstance(obls, list) or len(obls) == 0:
            report.findings.append(
                AuditFinding(
                    severity="ERROR",
                    rule_id="feature-empty-obligations",
                    target=fid,
                    message=f"Feature '{fid}' must declare at least one test obligation",
                )
            )
            continue

        for obl in obls:
            total_obligations += 1
            if not isinstance(obl, dict):
                report.findings.append(
                    AuditFinding(
                        severity="ERROR",
                        rule_id="obligations-schema-error",
                        target=fid,
                        message=f"Obligation entry under '{fid}' must be an object",
                    )
                )
                continue

            oid = str(obl.get("id") or "").strip()
            dim = str(obl.get("dimension") or "").strip()
            summary = str(obl.get("summary") or "").strip()
            status = str(obl.get("status") or "").strip()
            spec = str(obl.get("spec") or "").strip()
            e2e_ids = obl.get("e2e_ids") or []
            go_test_refs = obl.get("go_tests") or []

            if not oid:
                report.findings.append(
                    AuditFinding(
                        severity="ERROR",
                        rule_id="obligations-schema-error",
                        target=fid,
                        message=f"Obligation under '{fid}' missing 'id'",
                    )
                )
                continue
            if oid in seen_obl_ids:
                report.findings.append(
                    AuditFinding(
                        severity="ERROR",
                        rule_id="duplicate-obligation-id",
                        target=oid,
                        message=f"Duplicate obligation id '{oid}'",
                    )
                )
                continue
            seen_obl_ids.add(oid)

            if dim not in VALID_DIMENSIONS:
                report.findings.append(
                    AuditFinding(
                        severity="ERROR",
                        rule_id="invalid-dimension",
                        target=oid,
                        message=f"Obligation '{oid}' has invalid dimension '{dim}' (valid: {VALID_DIMENSIONS})",
                    )
                )
            else:
                dimension_counts[dim] += 1

            if not summary:
                report.findings.append(
                    AuditFinding(
                        severity="ERROR",
                        rule_id="obligations-schema-error",
                        target=oid,
                        message=f"Obligation '{oid}' missing 'summary'",
                    )
                )

            if status not in STATUS_RANK:
                report.findings.append(
                    AuditFinding(
                        severity="ERROR",
                        rule_id="invalid-status",
                        target=oid,
                        message=f"Obligation '{oid}' has invalid status '{status}' (valid: {VALID_STATUSES})",
                    )
                )
                continue

            status_counts[status] += 1
            rank = STATUS_RANK[status]

            if rank >= STATUS_RANK["specified"] and not spec:
                report.findings.append(
                    AuditFinding(
                        severity="ERROR",
                        rule_id="invalid-status-promotion",
                        target=oid,
                        message=f"Obligation '{oid}' has status '{status}' but 'spec' is empty",
                    )
                )

            if rank < STATUS_RANK["implemented"] and strict_implemented:
                report.findings.append(
                    AuditFinding(
                        severity="ERROR",
                        rule_id="unimplemented-obligation",
                        target=oid,
                        message=f"Obligation '{oid}' ({fid}) is '{status}' (< implemented) under --strict-implemented",
                    )
                )

            if rank >= STATUS_RANK["implemented"]:
                if not isinstance(e2e_ids, list) or not isinstance(go_test_refs, list):
                    report.findings.append(
                        AuditFinding(
                            severity="ERROR",
                            rule_id="obligations-schema-error",
                            target=oid,
                            message=f"Obligation '{oid}' 'e2e_ids' and 'go_tests' must be lists",
                        )
                    )
                elif len(e2e_ids) == 0 and len(go_test_refs) == 0:
                    report.findings.append(
                        AuditFinding(
                            severity="ERROR",
                            rule_id="invalid-status-promotion",
                            target=oid,
                            message=f"Obligation '{oid}' has status '{status}' but has neither 'e2e_ids' nor 'go_tests'",
                        )
                    )
                else:
                    for eid in e2e_ids:
                        eid_s = str(eid).strip()
                        if eid_s not in e2e_cases:
                            report.findings.append(
                                AuditFinding(
                                    severity="ERROR",
                                    rule_id="broken-e2e-ref",
                                    target=oid,
                                    message=f"Obligation '{oid}' references missing E2E case ID '{eid_s}'",
                                )
                            )
                    for gref in go_test_refs:
                        ok, detail = verify_go_test_ref(str(gref), go_tests, repo_root)
                        if not ok:
                            report.findings.append(
                                AuditFinding(
                                    severity="ERROR",
                                    rule_id="broken-go-test-ref",
                                    target=oid,
                                    message=f"Obligation '{oid}': {detail}",
                                )
                            )

            if rank >= STATUS_RANK["executed"]:
                if len(e2e_ids) == 0:
                    report.findings.append(
                        AuditFinding(
                            severity="ERROR",
                            rule_id="invalid-status-promotion",
                            target=oid,
                            message=f"Obligation '{oid}' has status '{status}' without any E2E IDs (Go-only obligations must stay 'implemented' until E2E executed)",
                        )
                    )
                elif passed_manifest_ids is not None:
                    for eid in e2e_ids:
                        eid_s = str(eid).strip()
                        if eid_s in failed_manifest_ids:
                            report.findings.append(
                                AuditFinding(
                                    severity="ERROR",
                                    rule_id="executed-case-failed",
                                    target=oid,
                                    message=f"Obligation '{oid}' references E2E case '{eid_s}' which FAILED in executed manifest",
                                )
                            )
                        elif eid_s not in passed_manifest_ids:
                            report.findings.append(
                                AuditFinding(
                                    severity="ERROR",
                                    rule_id="executed-case-not-run",
                                    target=oid,
                                    message=f"Obligation '{oid}' claims status '{status}' but E2E case '{eid_s}' was not in executed manifest",
                                )
                            )

            if rank >= STATUS_RANK["mutation_checked"]:
                report.findings.extend(validate_mutation_evidence(obl.get("mutation_evidence"), oid))

    # 4. Cross-check against doc_specs.json
    doc_func_count = 0
    if doc_specs_path.is_file():
        doc_funcs, doc_findings = extract_public_cas_functions(doc_specs_path)
        report.findings.extend(doc_findings)
        doc_func_count = len(doc_funcs)
        for fname, finfo in sorted(doc_funcs.items()):
            aliases = finfo["aliases"]
            matched = any(
                a in seen_alias_to_feature or a.lower() in seen_alias_to_feature for a in aliases
            )
            if not matched:
                report.findings.append(
                    AuditFinding(
                        severity="ERROR",
                        rule_id="missing-public-function",
                        target=fname,
                        message=f"Public CAS function '{fname}' (category: {finfo['category']}) in doc_specs.json is missing from obligations.json",
                    )
                )
    elif require_doc_specs:
        report.findings.append(
            AuditFinding(
                severity="ERROR",
                rule_id="doc-specs-missing",
                target=str(doc_specs_path),
                message=f"--require-doc-specs specified, but file not found: {doc_specs_path}",
            )
        )

    # 5. Load and validate pitfalls.json
    pitfall_status_counts = {s: 0 for s in VALID_STATUSES}
    pitfall_ids: set[str] = set()
    pending_pitfalls: list[str] = []

    if not pitfalls_path.is_file():
        report.findings.append(
            AuditFinding(
                severity="ERROR",
                rule_id="pitfalls-missing",
                target=str(pitfalls_path),
                message=f"Pitfalls manifest not found: {pitfalls_path}",
            )
        )
    else:
        try:
            pit_data = json.loads(pitfalls_path.read_text(encoding="utf-8"))
        except Exception as exc:
            report.findings.append(
                AuditFinding(
                    severity="ERROR",
                    rule_id="pitfalls-parse-error",
                    target=str(pitfalls_path),
                    message=f"Failed to parse pitfalls.json: {exc}",
                )
            )
            pit_data = {}

        pitfalls = pit_data.get("pitfalls")
        if not isinstance(pitfalls, list):
            report.findings.append(
                AuditFinding(
                    severity="ERROR",
                    rule_id="pitfalls-schema-error",
                    target=str(pitfalls_path),
                    message="pitfalls.json must contain a 'pitfalls' list",
                )
            )
        else:
            for pit in pitfalls:
                if not isinstance(pit, dict):
                    continue
                pid = str(pit.get("id") or "").strip()
                title = str(pit.get("title") or "").strip()
                status = str(pit.get("status") or "").strip()
                e2e_ids = pit.get("e2e_ids") or []
                go_test_refs = pit.get("go_tests") or []
                req_pattern = str(pit.get("required_pattern") or "").strip()
                tracking_issue = str(pit.get("tracking_issue") or "").strip()
                reason = str(pit.get("reason") or "").strip()

                if not pid or not title:
                    report.findings.append(
                        AuditFinding(
                            severity="ERROR",
                            rule_id="pitfalls-schema-error",
                            target=pid or "pitfalls[]",
                            message="Pitfall entry must have non-empty 'id' and 'title'",
                        )
                    )
                    continue
                if pid in pitfall_ids:
                    report.findings.append(
                        AuditFinding(
                            severity="ERROR",
                            rule_id="duplicate-pitfall-id",
                            target=pid,
                            message=f"Duplicate pitfall id '{pid}'",
                        )
                    )
                    continue
                pitfall_ids.add(pid)

                if status not in STATUS_RANK:
                    report.findings.append(
                        AuditFinding(
                            severity="ERROR",
                            rule_id="invalid-pitfall-status",
                            target=pid,
                            message=f"Pitfall '{pid}' has invalid status '{status}'",
                        )
                    )
                    continue
                pitfall_status_counts[status] += 1
                rank = STATUS_RANK[status]

                if rank < STATUS_RANK["implemented"]:
                    pending_pitfalls.append(pid)
                    if not tracking_issue or not reason:
                        report.findings.append(
                            AuditFinding(
                                severity="ERROR",
                                rule_id="pitfall-missing-tracking",
                                target=pid,
                                message=f"Unimplemented pitfall '{pid}' (status '{status}') must specify both 'tracking_issue' and 'reason'",
                            )
                        )
                    elif strict_pitfalls:
                        report.findings.append(
                            AuditFinding(
                                severity="ERROR",
                                rule_id="pitfall-unimplemented-strict",
                                target=pid,
                                message=f"Pitfall '{pid}' is '{status}' (< implemented) under --strict-pitfalls",
                            )
                        )
                    else:
                        report.findings.append(
                            AuditFinding(
                                severity="WARNING",
                                rule_id="pitfall-pending-gap",
                                target=pid,
                                message=f"[PENDING GAP] Pitfall '{pid}' is '{status}' (tracked by {tracking_issue}: {reason})",
                            )
                        )
                    continue

                # Implemented or above
                if len(e2e_ids) == 0 and len(go_test_refs) == 0:
                    report.findings.append(
                        AuditFinding(
                            severity="ERROR",
                            rule_id="pitfall-missing-refs",
                            target=pid,
                            message=f"Pitfall '{pid}' has status '{status}' but no 'e2e_ids' or 'go_tests'",
                        )
                    )
                    continue

                candidate_texts: list[str] = []
                for eid in e2e_ids:
                    eid_s = str(eid).strip()
                    if eid_s not in e2e_cases:
                        report.findings.append(
                            AuditFinding(
                                severity="ERROR",
                                rule_id="pitfall-broken-e2e-ref",
                                target=pid,
                                message=f"Pitfall '{pid}' references missing E2E case ID '{eid_s}'",
                            )
                        )
                    else:
                        candidate_texts.append(e2e_cases[eid_s]["expr_text"])

                for gref in go_test_refs:
                    ok, detail = verify_go_test_ref(str(gref), go_tests, repo_root)
                    if not ok:
                        report.findings.append(
                            AuditFinding(
                                severity="ERROR",
                                rule_id="pitfall-broken-go-ref",
                                target=pid,
                                message=f"Pitfall '{pid}': {detail}",
                            )
                        )
                    else:
                        candidate_texts.append((repo_root / detail).read_text(encoding="utf-8", errors="ignore"))

                if not req_pattern:
                    report.findings.append(
                        AuditFinding(
                            severity="ERROR",
                            rule_id="pitfall-missing-pattern",
                            target=pid,
                            message=f"Pitfall '{pid}' is '{status}' but 'required_pattern' is empty",
                        )
                    )
                else:
                    try:
                        pat = re.compile(req_pattern, re.IGNORECASE | re.MULTILINE)
                    except re.error as exc:
                        report.findings.append(
                            AuditFinding(
                                severity="ERROR",
                                rule_id="pitfall-invalid-regex",
                                target=pid,
                                message=f"Pitfall '{pid}' has invalid 'required_pattern' regex: {exc}",
                            )
                        )
                    else:
                        if candidate_texts and not any(pat.search(txt) for txt in candidate_texts):
                            report.findings.append(
                                AuditFinding(
                                    severity="ERROR",
                                    rule_id="pitfall-pattern-not-found",
                                    target=pid,
                                    message=f"Pitfall '{pid}' required_pattern /{req_pattern}/ did not match any referenced test case",
                                )
                            )

                if rank >= STATUS_RANK["executed"] and passed_manifest_ids is not None:
                    for eid in e2e_ids:
                        eid_s = str(eid).strip()
                        if eid_s in failed_manifest_ids or eid_s not in passed_manifest_ids:
                            report.findings.append(
                                AuditFinding(
                                    severity="ERROR",
                                    rule_id="pitfall-executed-not-passed",
                                    target=pid,
                                    message=f"Pitfall '{pid}' claims '{status}' but E2E ID '{eid_s}' did not pass in executed manifest",
                                )
                            )

                if rank >= STATUS_RANK["mutation_checked"]:
                    report.findings.extend(validate_mutation_evidence(pit.get("mutation_evidence"), pid))

    # 6. Local skill Markdown sync check (when .agents/skills/cas-test-deduction exists)
    antipatterns_md = (
        repo_root
        / ".agents"
        / "skills"
        / "cas-test-deduction"
        / "references"
        / "cas-patterns-antipatterns.md"
    )
    skill_sync_checked = False
    if antipatterns_md.is_file():
        skill_sync_checked = True
        md_text = antipatterns_md.read_text(encoding="utf-8", errors="ignore")
        md_pit_ids = set(PIT_ID_PATTERN.findall(md_text))
        missing_in_json = sorted(md_pit_ids - pitfall_ids)
        missing_in_md = sorted(pitfall_ids - md_pit_ids)
        for pid in missing_in_json:
            report.findings.append(
                AuditFinding(
                    severity="ERROR",
                    rule_id="skill-doc-pitfall-unsynced",
                    target=pid,
                    message=f"Pitfall ID '{pid}' appears in cas-patterns-antipatterns.md but is missing from tools/cas-audit/pitfalls.json",
                )
            )
        for pid in missing_in_md:
            report.findings.append(
                AuditFinding(
                    severity="ERROR",
                    rule_id="skill-doc-pitfall-unsynced",
                    target=pid,
                    message=f"Pitfall ID '{pid}' in tools/cas-audit/pitfalls.json is missing from cas-patterns-antipatterns.md",
                )
            )

    report.summary = {
        "doc_specs_functions": doc_func_count,
        "registered_features": len(seen_features),
        "total_obligations": total_obligations,
        "status_counts": status_counts,
        "dimension_counts": dimension_counts,
        "e2e_csv_cases": len(e2e_cases),
        "pitfalls_total": len(pitfall_ids),
        "pitfall_status_counts": pitfall_status_counts,
        "pending_pitfalls": pending_pitfalls,
        "executed_manifest_checked": passed_manifest_ids is not None,
        "skill_doc_sync_checked": skill_sync_checked,
        "errors": len(report.errors),
        "warnings": len(report.warnings),
    }
    return report


def print_human_report(report: AuditReport) -> None:
    s = report.summary
    print("[cas-audit] START: CAS Test Obligations & Pitfalls Cross-Check")
    print(
        f"[cas-audit] Summary: features={s.get('registered_features', 0)} "
        f"(doc_specs={s.get('doc_specs_functions', 0)}), "
        f"obligations={s.get('total_obligations', 0)}, "
        f"e2e_csv_cases={s.get('e2e_csv_cases', 0)}, "
        f"pitfalls={s.get('pitfalls_total', 0)}, "
        f"executed_manifest={s.get('executed_manifest_checked', False)}, "
        f"skill_doc_sync={s.get('skill_doc_sync_checked', False)}"
    )
    print(f"[cas-audit] Obligations by status: {s.get('status_counts', {})}")
    print(f"[cas-audit] Obligations by dimension: {s.get('dimension_counts', {})}")
    print(f"[cas-audit] Pitfalls by status: {s.get('pitfall_status_counts', {})}")

    for w in report.warnings:
        print(f"  [WARN] [{w.rule_id}] {w.target}: {w.message}")
    for e in report.errors:
        print(f"  [ERROR] [{e.rule_id}] {e.target}: {e.message}", file=sys.stderr)

    if report.ok:
        print(f"[cas-audit] SUCCESS: 0 errors, {len(report.warnings)} warning(s)")
    else:
        print(
            f"[cas-audit] FAILURE: {len(report.errors)} error(s), {len(report.warnings)} warning(s)",
            file=sys.stderr,
        )


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="Audit CAS feature test obligations, curated pitfalls, doc_specs.json, and E2E CSV cases."
    )
    parser.add_argument("--repo-root", type=Path, default=None, help="Repository root path (auto-detected via go.mod)")
    parser.add_argument("--doc-specs", type=Path, default=None, help="Path to doc_specs.json")
    parser.add_argument("--require-doc-specs", action="store_true", help="Fail if doc_specs.json is missing")
    parser.add_argument("--executed-manifest", type=Path, default=None, help="Path to tools/e2e -executed-manifest JSON")
    parser.add_argument("--strict-implemented", action="store_true", help="Fail on any obligation below 'implemented'")
    parser.add_argument("--strict-pitfalls", action="store_true", help="Fail on any pitfall below 'implemented'")
    parser.add_argument("--json", action="store_true", help="Emit machine-readable JSON report")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    repo_root = args.repo_root.resolve() if args.repo_root else find_repo_root()
    report = run_audit(
        repo_root=repo_root,
        doc_specs_path=args.doc_specs,
        require_doc_specs=args.require_doc_specs,
        executed_manifest_path=args.executed_manifest,
        strict_implemented=args.strict_implemented,
        strict_pitfalls=args.strict_pitfalls,
    )
    if args.json:
        payload = {
            "status": "SUCCESS" if report.ok else "FAILURE",
            "summary": report.summary,
            "errors": [e.to_dict() for e in report.errors],
            "warnings": [w.to_dict() for w in report.warnings],
        }
        print(json.dumps(payload, ensure_ascii=False, indent=2))
    else:
        print_human_report(report)
    return 0 if report.ok else 1


if __name__ == "__main__":
    sys.exit(main())
