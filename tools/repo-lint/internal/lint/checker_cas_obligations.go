package lint

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// CASObligationsChecker validates tools/cas-audit/obligations.json and pitfalls.json
// against tools/e2e/test-cases/**/*.csv, Go *_test.go files, optional doc_specs.json,
// and optional local .agents/skills/cas-test-deduction/references/cas-patterns-antipatterns.md.
type CASObligationsChecker struct{}

func NewCASObligationsChecker() *CASObligationsChecker { return &CASObligationsChecker{} }

func (c *CASObligationsChecker) Name() string { return "cas-obligations" }
func (c *CASObligationsChecker) Description() string {
	return "Validates CAS test obligations ledger, curated pitfalls, E2E CSV/Go test references, and doc_specs coverage."
}

var validObligationDimensions = map[string]bool{
	"input_contract":         true,
	"mathematical_guarantee": true,
	"algorithm_boundary":     true,
	"output_contract":        true,
	"verification_path":      true,
}

var obligationStatusRank = map[string]int{
	"derived":          0,
	"specified":        1,
	"implemented":      2,
	"executed":         3,
	"mutation_checked": 4,
}

var casKnownNonFunctions = map[string]bool{
	"\u221a": true, "_var": true, "[unit]": true, // txthc-ignore
	"clear": true, "exit": true, "quit": true, "help": true,
	"highlight": true, "highlight on": true, "off": true,
	"theme": true, "theme dark": true, "theme light": true,
	"save": true, "load": true, "similar": true, "vars": true,
	"whatis": true, "reset": true, "config loop": true,
	"warn-loop": true, "max-loop": true, "search": true,
	"prooftrace": true, "micro-verifier": true, "steps": true, "explain": true,
	"--verify": true, "--explain": true, "--explain --lean": true, "--explain --typst": true,
	"--typst": true, "--format typst": true, "--lean": true, "--lean-file": true,
	"--replay": true, "--certificate": true,
}

var (
	goTestFuncPattern = regexp.MustCompile(`(?m)^\s*func\s+(Test[A-Za-z0-9_]+)\s*\(`)
	pitIDMarkerRegex  = regexp.MustCompile(`\bPIT-[A-Z0-9]+(?:-[A-Z0-9]+)+\b`)
)

type obligationsFile struct {
	SchemaVersion string              `json:"schema_version"`
	Features      []obligationFeature `json:"features"`
}

type obligationFeature struct {
	FeatureID   string            `json:"feature_id"`
	Aliases     []string          `json:"aliases"`
	Category    string            `json:"category"`
	Obligations []obligationEntry `json:"obligations"`
}

type obligationEntry struct {
	ID               string            `json:"id"`
	Dimension        string            `json:"dimension"`
	Summary          string            `json:"summary"`
	Status           string            `json:"status"`
	Spec             string            `json:"spec"`
	E2EIDs           []string          `json:"e2e_ids"`
	GoTests          []string          `json:"go_tests"`
	MutationEvidence *mutationEvidence `json:"mutation_evidence"`
}

type mutationEvidence struct {
	TargetFile    string `json:"target_file"`
	InjectedFault string `json:"injected_fault"`
	CaughtBy      string `json:"caught_by"`
	VerifiedAt    string `json:"verified_at"`
}

type pitfallsFile struct {
	SchemaVersion string         `json:"schema_version"`
	Pitfalls      []pitfallEntry `json:"pitfalls"`
}

type pitfallEntry struct {
	ID               string            `json:"id"`
	Title            string            `json:"title"`
	Functions        []string          `json:"functions"`
	Status           string            `json:"status"`
	E2EIDs           []string          `json:"e2e_ids"`
	GoTests          []string          `json:"go_tests"`
	RequiredPattern  string            `json:"required_pattern"`
	TrackingIssue    string            `json:"tracking_issue"`
	Reason           string            `json:"reason"`
	MutationEvidence *mutationEvidence `json:"mutation_evidence"`
}

type docSpecsPayload struct {
	Languages map[string]struct {
		Functions []struct {
			Category string   `json:"category"`
			Names    []string `json:"names"`
		} `json:"functions"`
	} `json:"languages"`
}

func (c *CASObligationsChecker) Run(ctx *LintContext) ([]Diagnostic, error) {
	obligationsRel := "tools/cas-audit/obligations.json"
	pitfallsRel := "tools/cas-audit/pitfalls.json"
	obligationsAbs := filepath.Join(ctx.RepoRoot, filepath.FromSlash(obligationsRel))
	pitfallsAbs := filepath.Join(ctx.RepoRoot, filepath.FromSlash(pitfallsRel))

	if _, err := os.Stat(obligationsAbs); os.IsNotExist(err) {
		if _, err2 := os.Stat(pitfallsAbs); os.IsNotExist(err2) {
			return nil, nil
		}
	}

	if ctx.Mode == ModeStaged && !hasRelevantCASStage(ctx.StagedFiles) {
		return nil, nil
	}

	var diags []Diagnostic

	e2eCases, csvErrs := loadE2EExprMap(ctx.RepoRoot)
	diags = append(diags, csvErrs...)
	goTests := indexGoTestFuncs(ctx.RepoRoot)

	// 1. Validate obligations.json
	aliasToFeature := make(map[string]string)
	obBytes, err := os.ReadFile(obligationsAbs)
	if err != nil {
		diags = append(diags, Diagnostic{
			RuleID:      "cas-obligations-parse",
			Checker:     c.Name(),
			Severity:    SeverityError,
			File:        obligationsRel,
			Message:     "Failed to read obligations.json: " + err.Error(),
			Reason:      "CAS test obligations ledger must be readable JSON.",
			Remediation: "Ensure `" + obligationsRel + "` exists and is readable UTF-8 JSON.",
		})
	} else {
		var obFile obligationsFile
		if err := json.Unmarshal(obBytes, &obFile); err != nil {
			diags = append(diags, Diagnostic{
				RuleID:      "cas-obligations-parse",
				Checker:     c.Name(),
				Severity:    SeverityError,
				File:        obligationsRel,
				Message:     "Failed to parse obligations.json: " + err.Error(),
				Reason:      "Invalid JSON breaks CAS test obligation auditing.",
				Remediation: "Fix JSON syntax in `" + obligationsRel + "`.",
			})
		} else {
			seenFeatures := make(map[string]bool)
			seenOblIDs := make(map[string]bool)

			for _, feat := range obFile.Features {
				fid := strings.TrimSpace(feat.FeatureID)
				if fid == "" {
					diags = append(diags, Diagnostic{
						RuleID:      "cas-obligations-schema",
						Checker:     c.Name(),
						Severity:    SeverityError,
						File:        obligationsRel,
						Message:     "Feature entry has empty `feature_id`",
						Reason:      "Every feature in obligations.json must identify a public CAS function.",
						Remediation: "Set a non-empty `feature_id` in `" + obligationsRel + "`.",
					})
					continue
				}
				if seenFeatures[fid] {
					diags = append(diags, Diagnostic{
						RuleID:      "cas-obligations-schema",
						Checker:     c.Name(),
						Severity:    SeverityError,
						File:        obligationsRel,
						Message:     "Duplicate `feature_id`: `" + fid + "`",
						Reason:      "Feature IDs must be unique in obligations.json.",
						Remediation: "Merge or remove the duplicate `" + fid + "` entry.",
					})
					continue
				}
				seenFeatures[fid] = true
				aliasToFeature[fid] = fid
				aliasToFeature[strings.ToLower(fid)] = fid
				for _, al := range feat.Aliases {
					a := strings.TrimSpace(al)
					if a != "" {
						aliasToFeature[a] = fid
						aliasToFeature[strings.ToLower(a)] = fid
					}
				}

				if len(feat.Obligations) == 0 {
					diags = append(diags, Diagnostic{
						RuleID:      "cas-obligations-schema",
						Checker:     c.Name(),
						Severity:    SeverityError,
						File:        obligationsRel,
						Message:     "Feature `" + fid + "` has no obligations",
						Reason:      "Every registered CAS feature must declare at least one obligation.",
						Remediation: "Add at least one obligation object for `" + fid + "` in `" + obligationsRel + "`.",
					})
					continue
				}

				for _, obl := range feat.Obligations {
					oid := strings.TrimSpace(obl.ID)
					dim := strings.TrimSpace(obl.Dimension)
					summary := strings.TrimSpace(obl.Summary)
					status := strings.TrimSpace(obl.Status)
					spec := strings.TrimSpace(obl.Spec)

					if oid == "" || summary == "" {
						diags = append(diags, Diagnostic{
							RuleID:      "cas-obligations-schema",
							Checker:     c.Name(),
							Severity:    SeverityError,
							File:        obligationsRel,
							Message:     "Obligation under `" + fid + "` missing `id` or `summary`",
							Reason:      "Every obligation requires a unique `id` and plain-language `summary`.",
							Remediation: "Populate `id` and `summary` for all obligations under `" + fid + "`.",
						})
						continue
					}
					if seenOblIDs[oid] {
						diags = append(diags, Diagnostic{
							RuleID:      "cas-obligations-schema",
							Checker:     c.Name(),
							Severity:    SeverityError,
							File:        obligationsRel,
							Message:     "Duplicate obligation id `" + oid + "`",
							Reason:      "Obligation IDs must be globally unique.",
							Remediation: "Rename duplicate obligation `" + oid + "`.",
						})
						continue
					}
					seenOblIDs[oid] = true

					if !validObligationDimensions[dim] {
						diags = append(diags, Diagnostic{
							RuleID:      "cas-obligations-schema",
							Checker:     c.Name(),
							Severity:    SeverityError,
							File:        obligationsRel,
							Message:     "Obligation `" + oid + "` has invalid `dimension`: `" + dim + "`",
							Reason:      "Dimensions must be one of input_contract, mathematical_guarantee, algorithm_boundary, output_contract, verification_path.",
							Remediation: "Set a valid 5-aspect dimension on `" + oid + "`.",
						})
					}

					rank, okStatus := obligationStatusRank[status]
					if !okStatus {
						diags = append(diags, Diagnostic{
							RuleID:      "cas-obligations-schema",
							Checker:     c.Name(),
							Severity:    SeverityError,
							File:        obligationsRel,
							Message:     "Obligation `" + oid + "` has invalid `status`: `" + status + "`",
							Reason:      "Status must be one of derived, specified, implemented, executed, mutation_checked.",
							Remediation: "Set a valid 5-stage status on `" + oid + "`.",
						})
						continue
					}

					if rank >= obligationStatusRank["specified"] && spec == "" {
						diags = append(diags, Diagnostic{
							RuleID:      "cas-obligations-invalid-promotion",
							Checker:     c.Name(),
							Severity:    SeverityError,
							File:        obligationsRel,
							Message:     "Obligation `" + oid + "` claims status `" + status + "` but `spec` is empty",
							Reason:      "Specified and higher obligations must record concrete input/expected specifications.",
							Remediation: "Fill in `spec` for `" + oid + "` or demote its status to `derived`.",
						})
					}

					if rank >= obligationStatusRank["implemented"] {
						if len(obl.E2EIDs) == 0 && len(obl.GoTests) == 0 {
							diags = append(diags, Diagnostic{
								RuleID:      "cas-obligations-invalid-promotion",
								Checker:     c.Name(),
								Severity:    SeverityError,
								File:        obligationsRel,
								Message:     "Obligation `" + oid + "` claims `" + status + "` without any `e2e_ids` or `go_tests`",
								Reason:      "Implemented obligations must link to real automated tests.",
								Remediation: "Add valid `e2e_ids` or `go_tests` to `" + oid + "` or demote status.",
							})
						}
						for _, eid := range obl.E2EIDs {
							e := strings.TrimSpace(eid)
							if _, exists := e2eCases[e]; !exists {
								diags = append(diags, Diagnostic{
									RuleID:      "cas-obligations-broken-ref",
									Checker:     c.Name(),
									Severity:    SeverityError,
									File:        obligationsRel,
									Message:     "Obligation `" + oid + "` references missing E2E case ID `" + e + "`",
									Reason:      "Every referenced E2E ID must exist in `tools/e2e/test-cases/**/*.csv`.",
									Remediation: "Add `" + e + "` to E2E CSV or fix the ID in `" + obligationsRel + "`.",
								})
							}
						}
						for _, gref := range obl.GoTests {
							if errMsg := validateGoTestRef(ctx.RepoRoot, gref, goTests); errMsg != "" {
								diags = append(diags, Diagnostic{
									RuleID:      "cas-obligations-broken-ref",
									Checker:     c.Name(),
									Severity:    SeverityError,
									File:        obligationsRel,
									Message:     "Obligation `" + oid + "`: " + errMsg,
									Reason:      "Every referenced Go unit test must exist in `*_test.go`.",
									Remediation: "Fix `go_tests` entry `" + gref + "` in `" + obligationsRel + "`.",
								})
							}
						}
					}

					if rank >= obligationStatusRank["executed"] && len(obl.E2EIDs) == 0 {
						diags = append(diags, Diagnostic{
							RuleID:      "cas-obligations-invalid-promotion",
							Checker:     c.Name(),
							Severity:    SeverityError,
							File:        obligationsRel,
							Message:     "Obligation `" + oid + "` claims `executed` without any `e2e_ids`",
							Reason:      "Go-only obligations stay `implemented` until covered by E2E CSV execution.",
							Remediation: "Demote `" + oid + "` to `implemented` or add E2E CSV cases.",
						})
					}

					if rank >= obligationStatusRank["mutation_checked"] {
						if errMsg := validateMutationEvidenceGo(obl.MutationEvidence); errMsg != "" {
							diags = append(diags, Diagnostic{
								RuleID:      "cas-obligations-invalid-promotion",
								Checker:     c.Name(),
								Severity:    SeverityError,
								File:        obligationsRel,
								Message:     "Obligation `" + oid + "` claims `mutation_checked` but " + errMsg,
								Reason:      "Mutation-checked obligations must record target_file, injected_fault, caught_by, and verified_at.",
								Remediation: "Populate `mutation_evidence` on `" + oid + "` or demote status.",
							})
						}
					}
				}
			}
		}
	}

	// 2. Cross-check against doc_specs.json when present
	docSpecsAbs := filepath.Join(ctx.RepoRoot, "docs", "references", "dist", "doc_specs.json")
	if docBytes, err := os.ReadFile(docSpecsAbs); err == nil {
		var specs docSpecsPayload
		if err := json.Unmarshal(docBytes, &specs); err == nil {
			langSpec, ok := specs.Languages["en"]
			if !ok {
				langSpec = specs.Languages["ja"]
			}
			for _, fn := range langSpec.Functions {
				var validNames []string
				for _, raw := range fn.Names {
					name := strings.TrimSpace(raw)
					if name == "" || casKnownNonFunctions[name] || casKnownNonFunctions[strings.ToLower(name)] {
						continue
					}
					validNames = append(validNames, name)
				}
				if len(validNames) == 0 {
					continue
				}
				matched := false
				for _, n := range validNames {
					if _, ok := aliasToFeature[n]; ok {
						matched = true
						break
					}
					if _, ok := aliasToFeature[strings.ToLower(n)]; ok {
						matched = true
						break
					}
				}
				if !matched {
					diags = append(diags, Diagnostic{
						RuleID:      "cas-obligations-missing-function",
						Checker:     c.Name(),
						Severity:    SeverityError,
						File:        obligationsRel,
						Message:     "Public CAS function `" + validNames[0] + "` (category: " + fn.Category + ") in `doc_specs.json` is missing from `obligations.json`",
						Reason:      "All public CAS functions documented in reference must have declared test obligations.",
						Remediation: "Register `" + validNames[0] + "` in `" + obligationsRel + "` with its test obligations.",
					})
				}
			}
		}
	}

	// 3. Validate pitfalls.json
	pitfallIDs := make(map[string]bool)
	pitBytes, err := os.ReadFile(pitfallsAbs)
	if err != nil {
		diags = append(diags, Diagnostic{
			RuleID:      "cas-obligations-parse",
			Checker:     c.Name(),
			Severity:    SeverityError,
			File:        pitfallsRel,
			Message:     "Failed to read pitfalls.json: " + err.Error(),
			Reason:      "Curated CAS pitfalls catalog must be readable JSON.",
			Remediation: "Ensure `" + pitfallsRel + "` exists and is readable UTF-8 JSON.",
		})
	} else {
		var pf pitfallsFile
		if err := json.Unmarshal(pitBytes, &pf); err != nil {
			diags = append(diags, Diagnostic{
				RuleID:      "cas-obligations-parse",
				Checker:     c.Name(),
				Severity:    SeverityError,
				File:        pitfallsRel,
				Message:     "Failed to parse pitfalls.json: " + err.Error(),
				Reason:      "Invalid JSON breaks pitfall synchronization auditing.",
				Remediation: "Fix JSON syntax in `" + pitfallsRel + "`.",
			})
		} else {
			for _, pit := range pf.Pitfalls {
				pid := strings.TrimSpace(pit.ID)
				title := strings.TrimSpace(pit.Title)
				status := strings.TrimSpace(pit.Status)
				if pid == "" || title == "" {
					diags = append(diags, Diagnostic{
						RuleID:      "cas-obligations-schema",
						Checker:     c.Name(),
						Severity:    SeverityError,
						File:        pitfallsRel,
						Message:     "Pitfall entry missing `id` or `title`",
						Reason:      "Every pitfall must have a unique `id` and `title`.",
						Remediation: "Populate `id` and `title` in `" + pitfallsRel + "`.",
					})
					continue
				}
				if pitfallIDs[pid] {
					diags = append(diags, Diagnostic{
						RuleID:      "cas-obligations-schema",
						Checker:     c.Name(),
						Severity:    SeverityError,
						File:        pitfallsRel,
						Message:     "Duplicate pitfall id `" + pid + "`",
						Reason:      "Pitfall IDs must be unique.",
						Remediation: "Rename duplicate pitfall `" + pid + "`.",
					})
					continue
				}
				pitfallIDs[pid] = true

				rank, okStatus := obligationStatusRank[status]
				if !okStatus {
					diags = append(diags, Diagnostic{
						RuleID:      "cas-obligations-schema",
						Checker:     c.Name(),
						Severity:    SeverityError,
						File:        pitfallsRel,
						Message:     "Pitfall `" + pid + "` has invalid `status`: `" + status + "`",
						Reason:      "Pitfall status must be one of derived, specified, implemented, executed, mutation_checked.",
						Remediation: "Set a valid status on `" + pid + "`.",
					})
					continue
				}

				if rank < obligationStatusRank["implemented"] {
					if strings.TrimSpace(pit.TrackingIssue) == "" || strings.TrimSpace(pit.Reason) == "" {
						diags = append(diags, Diagnostic{
							RuleID:      "cas-obligations-invalid-promotion",
							Checker:     c.Name(),
							Severity:    SeverityError,
							File:        pitfallsRel,
							Message:     "Unimplemented pitfall `" + pid + "` must specify both `tracking_issue` and `reason`",
							Reason:      "Pending pitfall gaps cannot be left untracked.",
							Remediation: "Add `tracking_issue` and `reason` to `" + pid + "` or implement its E2E test.",
						})
					}
					continue
				}

				if len(pit.E2EIDs) == 0 && len(pit.GoTests) == 0 {
					diags = append(diags, Diagnostic{
						RuleID:      "cas-obligations-invalid-promotion",
						Checker:     c.Name(),
						Severity:    SeverityError,
						File:        pitfallsRel,
						Message:     "Pitfall `" + pid + "` claims `" + status + "` without any `e2e_ids` or `go_tests`",
						Reason:      "Implemented pitfalls must link to real automated tests.",
						Remediation: "Add `e2e_ids` or `go_tests` to `" + pid + "`.",
					})
					continue
				}

				var candidateTexts []string
				for _, eid := range pit.E2EIDs {
					e := strings.TrimSpace(eid)
					if exprText, exists := e2eCases[e]; !exists {
						diags = append(diags, Diagnostic{
							RuleID:      "cas-obligations-broken-ref",
							Checker:     c.Name(),
							Severity:    SeverityError,
							File:        pitfallsRel,
							Message:     "Pitfall `" + pid + "` references missing E2E case ID `" + e + "`",
							Reason:      "Every pitfall E2E ID must exist in `tools/e2e/test-cases/**/*.csv`.",
							Remediation: "Add `" + e + "` to E2E CSV or fix `" + pitfallsRel + "`.",
						})
					} else {
						candidateTexts = append(candidateTexts, exprText)
					}
				}
				for _, gref := range pit.GoTests {
					if errMsg := validateGoTestRef(ctx.RepoRoot, gref, goTests); errMsg != "" {
						diags = append(diags, Diagnostic{
							RuleID:      "cas-obligations-broken-ref",
							Checker:     c.Name(),
							Severity:    SeverityError,
							File:        pitfallsRel,
							Message:     "Pitfall `" + pid + "`: " + errMsg,
							Reason:      "Every referenced Go unit test must exist.",
							Remediation: "Fix `go_tests` on `" + pid + "` in `" + pitfallsRel + "`.",
						})
					} else {
						relFile := strings.TrimSpace(strings.SplitN(gref, "::", 2)[0])
						if raw, err := os.ReadFile(filepath.Join(ctx.RepoRoot, filepath.FromSlash(relFile))); err == nil {
							candidateTexts = append(candidateTexts, string(raw))
						}
					}
				}

				reqPat := strings.TrimSpace(pit.RequiredPattern)
				if reqPat == "" {
					diags = append(diags, Diagnostic{
						RuleID:      "cas-obligations-pitfall-pattern",
						Checker:     c.Name(),
						Severity:    SeverityError,
						File:        pitfallsRel,
						Message:     "Pitfall `" + pid + "` has empty `required_pattern`",
						Reason:      "Implemented pitfalls must verify expression pattern presence in linked tests.",
						Remediation: "Set `required_pattern` regex on `" + pid + "`.",
					})
				} else if re, err := regexp.Compile("(?is)" + reqPat); err != nil {
					diags = append(diags, Diagnostic{
						RuleID:      "cas-obligations-pitfall-pattern",
						Checker:     c.Name(),
						Severity:    SeverityError,
						File:        pitfallsRel,
						Message:     "Pitfall `" + pid + "` has invalid regex in `required_pattern`: " + err.Error(),
						Reason:      "Invalid regex cannot verify pitfall test expression.",
						Remediation: "Fix `required_pattern` on `" + pid + "`.",
					})
				} else if len(candidateTexts) > 0 {
					matched := false
					for _, txt := range candidateTexts {
						if re.MatchString(txt) {
							matched = true
							break
						}
					}
					if !matched {
						diags = append(diags, Diagnostic{
							RuleID:      "cas-obligations-pitfall-pattern",
							Checker:     c.Name(),
							Severity:    SeverityError,
							File:        pitfallsRel,
							Message:     fmt.Sprintf("Pitfall `%s` `required_pattern` /%s/ did not match any referenced test", pid, reqPat),
							Reason:      "Prevents linking unrelated tests to satisfy a pitfall entry.",
							Remediation: "Ensure linked E2E CSV or Go test actually exercises the pitfall expression.",
						})
					}
				}

				if rank >= obligationStatusRank["mutation_checked"] {
					if errMsg := validateMutationEvidenceGo(pit.MutationEvidence); errMsg != "" {
						diags = append(diags, Diagnostic{
							RuleID:      "cas-obligations-invalid-promotion",
							Checker:     c.Name(),
							Severity:    SeverityError,
							File:        pitfallsRel,
							Message:     "Pitfall `" + pid + "` claims `mutation_checked` but " + errMsg,
							Reason:      "Mutation-checked pitfalls require full mutation_evidence.",
							Remediation: "Populate `mutation_evidence` on `" + pid + "` or demote status.",
						})
					}
				}
			}
		}
	}

	// 4. Optional local skill Markdown PIT-ID sync check
	mdRel := ".agents/skills/cas-test-deduction/references/cas-patterns-antipatterns.md"
	mdAbs := filepath.Join(ctx.RepoRoot, filepath.FromSlash(mdRel))
	if mdBytes, err := os.ReadFile(mdAbs); err == nil {
		mdIDs := make(map[string]bool)
		for _, m := range pitIDMarkerRegex.FindAllString(string(mdBytes), -1) {
			mdIDs[m] = true
		}
		var sortedMD, sortedJSON []string
		for k := range mdIDs {
			sortedMD = append(sortedMD, k)
		}
		for k := range pitfallIDs {
			sortedJSON = append(sortedJSON, k)
		}
		sort.Strings(sortedMD)
		sort.Strings(sortedJSON)

		for _, id := range sortedMD {
			if !pitfallIDs[id] {
				diags = append(diags, Diagnostic{
					RuleID:      "cas-obligations-doc-sync",
					Checker:     c.Name(),
					Severity:    SeverityError,
					File:        mdRel,
					Message:     "Pitfall ID `" + id + "` in `cas-patterns-antipatterns.md` is missing from `tools/cas-audit/pitfalls.json`",
					Reason:      "Skill documentation pitfalls and machine-checked pitfalls.json must stay synchronized.",
					Remediation: "Register `" + id + "` in `" + pitfallsRel + "`.",
				})
			}
		}
		for _, id := range sortedJSON {
			if !mdIDs[id] {
				diags = append(diags, Diagnostic{
					RuleID:      "cas-obligations-doc-sync",
					Checker:     c.Name(),
					Severity:    SeverityError,
					File:        pitfallsRel,
					Message:     "Pitfall ID `" + id + "` in `tools/cas-audit/pitfalls.json` is missing from `" + mdRel + "`",
					Reason:      "Skill documentation pitfalls and machine-checked pitfalls.json must stay synchronized.",
					Remediation: "Add `" + id + "` marker to `" + mdRel + "`.",
				})
			}
		}
	}

	return diags, nil
}

func validateMutationEvidenceGo(ev *mutationEvidence) string {
	if ev == nil {
		return "`mutation_evidence` is missing"
	}
	var missing []string
	if strings.TrimSpace(ev.TargetFile) == "" {
		missing = append(missing, "target_file")
	}
	if strings.TrimSpace(ev.InjectedFault) == "" {
		missing = append(missing, "injected_fault")
	}
	if strings.TrimSpace(ev.CaughtBy) == "" {
		missing = append(missing, "caught_by")
	}
	if strings.TrimSpace(ev.VerifiedAt) == "" {
		missing = append(missing, "verified_at")
	}
	if len(missing) > 0 {
		return "`mutation_evidence` is missing fields: " + strings.Join(missing, ", ")
	}
	return ""
}

func loadE2EExprMap(repoRoot string) (map[string]string, []Diagnostic) {
	out := make(map[string]string)
	casesDir := filepath.Join(repoRoot, "tools", "e2e", "test-cases")
	if _, err := os.Stat(casesDir); os.IsNotExist(err) {
		return out, nil
	}
	var diags []Diagnostic
	_ = filepath.WalkDir(casesDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(strings.ToLower(d.Name()), ".csv") {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()

		r := csv.NewReader(f)
		r.FieldsPerRecord = -1
		r.LazyQuotes = true
		header, err := r.Read()
		if err != nil {
			return nil
		}
		hmap := make(map[string]int, len(header))
		for i, h := range header {
			clean := strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF"))
			hmap[strings.ToLower(clean)] = i
		}
		idIdx, okID := hmap["id"]
		if !okID {
			return nil
		}
		flagsIdx, okFlags := hmap["flags"]
		pipeIdx, okPipe := hmap["pipe_input"]
		for {
			rec, err := r.Read()
			if err == io.EOF {
				break
			}
			if err != nil || idIdx >= len(rec) {
				continue
			}
			cid := strings.TrimSpace(rec[idIdx])
			if cid == "" {
				continue
			}
			var flags, pipeIn string
			if okFlags && flagsIdx < len(rec) {
				flags = strings.TrimSpace(rec[flagsIdx])
			}
			if okPipe && pipeIdx < len(rec) {
				pipeIn = strings.TrimSpace(rec[pipeIdx])
			}
			out[cid] = flags + "\n" + pipeIn
		}
		return nil
	})
	return out, diags
}

func indexGoTestFuncs(repoRoot string) map[string]map[string]bool {
	res := make(map[string]map[string]bool)
	for _, base := range []string{"internal", "cmd", "tools"} {
		baseDir := filepath.Join(repoRoot, base)
		if _, err := os.Stat(baseDir); os.IsNotExist(err) {
			continue
		}
		_ = filepath.WalkDir(baseDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel, relErr := filepath.Rel(repoRoot, p)
			if relErr != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			raw, err := os.ReadFile(p)
			if err != nil {
				return nil
			}
			funcs := make(map[string]bool)
			for _, m := range goTestFuncPattern.FindAllStringSubmatch(string(raw), -1) {
				if len(m) >= 2 {
					funcs[m[1]] = true
				}
			}
			res[relSlash] = funcs
			return nil
		})
	}
	return res
}

func validateGoTestRef(repoRoot, ref string, goTests map[string]map[string]bool) string {
	parts := strings.SplitN(ref, "::", 2)
	if len(parts) != 2 {
		return "Invalid Go test reference `" + ref + "` (expected `relative/path_test.go::TestFuncName`)"
	}
	relFile := strings.ReplaceAll(strings.TrimSpace(parts[0]), "\\", "/")
	funcName := strings.TrimSpace(parts[1])
	if relFile == "" || funcName == "" {
		return "Invalid Go test reference `" + ref + "` (empty file or function name)"
	}
	funcs, ok := goTests[relFile]
	if !ok {
		abs := filepath.Join(repoRoot, filepath.FromSlash(relFile))
		raw, err := os.ReadFile(abs)
		if err != nil {
			return "Referenced Go test file does not exist: `" + relFile + "`"
		}
		funcs = make(map[string]bool)
		for _, m := range goTestFuncPattern.FindAllStringSubmatch(string(raw), -1) {
			if len(m) >= 2 {
				funcs[m[1]] = true
			}
		}
		goTests[relFile] = funcs
	}
	if !funcs[funcName] {
		return "Go test function `" + funcName + "` not found in `" + relFile + "`"
	}
	return ""
}

func hasRelevantCASStage(staged []string) bool {
	for _, f := range staged {
		if strings.HasPrefix(f, "tools/cas-audit/") ||
			strings.HasPrefix(f, "tools/e2e/test-cases/") ||
			strings.HasPrefix(f, "docs/references/") {
			return true
		}
	}
	return false
}
