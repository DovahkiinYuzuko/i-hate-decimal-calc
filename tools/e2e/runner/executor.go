package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/DovahkiinYuzuko/i-hate-decimal-calc/internal/calc"
)

var (
	i18nKeyInitOnce sync.Once
	rawI18nKeyRegex *regexp.Regexp
)

func getRawI18nKeyRegex() *regexp.Regexp {
	i18nKeyInitOnce.Do(func() {
		namespaces := loadI18nNamespaces()
		sort.Strings(namespaces)
		pattern := `\b(?:` + strings.Join(namespaces, "|") + `)\.[a-z][a-z0-9_]+\b`
		rawI18nKeyRegex = regexp.MustCompile(pattern)
	})
	return rawI18nKeyRegex
}

func loadI18nNamespaces() []string {
	fallback := []string{
		"algebra", "approx", "arena", "ast", "cad", "calculus", "cfrac", "cli",
		"coding", "complex", "concurrent", "cubic", "diophantine", "domain",
		"eigen", "elliptic", "errors", "explain", "fn", "fourier", "fps", "galois",
		"game", "geometry", "gosper", "graph", "handlers", "hensel", "integral",
		"interval", "iztrans", "kovacic", "laplace", "lean", "lll", "lp", "matrix",
		"matrix_integer", "meta", "ode", "padic", "parser", "piecewise", "plot",
		"plot3d", "poly", "primitive_element", "prob", "proof_trace", "puiseux",
		"qe", "quartic", "rational", "registry", "resultant", "rewrite", "rsolve",
		"simplify", "sturm", "trace", "transcendental", "updater", "vector",
		"verify", "warnings", "ztrans",
	}
	dir, err := os.Getwd()
	if err != nil {
		return fallback
	}
	for {
		locPath := filepath.Join(dir, "internal", "i18n", "locales", "en.json")
		if data, err := os.ReadFile(locPath); err == nil {
			var m map[string]any
			if json.Unmarshal(data, &m) == nil && len(m) > 0 {
				ns := make([]string, 0, len(m))
				for k := range m {
					ns = append(ns, regexp.QuoteMeta(k))
				}
				return ns
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return fallback
}

// ExecuteCase executes a single test case against the given target binary.
func ExecuteCase(ctx context.Context, defaultBinary string, verifierBinary string, tc TestCase) TestResult {
	start := time.Now()
	timeout := tc.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}

	caseCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	binPath := defaultBinary
	var actualFlags []string

	for _, f := range tc.Flags {
		if strings.HasPrefix(f, "--target-bin=") {
			target := strings.TrimPrefix(f, "--target-bin=")
			if target == "$tmpVerifierBin" || strings.Contains(target, "verifier") {
				binPath = verifierBinary
			} else {
				binPath = target
			}
		} else {
			actualFlags = append(actualFlags, f)
		}
	}

	cmd := exec.CommandContext(caseCtx, binPath, actualFlags...)
	cmd.Env = append(os.Environ(),
		"IHD_LANG=en",
		"IHD_NO_UPDATE_CHECK=1",
	)

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	if tc.PipeInput != "" {
		cmd.Stdin = strings.NewReader(tc.PipeInput)
	}

	runErr := cmd.Run()
	duration := time.Since(start)

	actualExit := 0
	if runErr != nil {
		if exitErr, ok := runErr.(*exec.ExitError); ok {
			actualExit = exitErr.ExitCode()
		} else if caseCtx.Err() == context.DeadlineExceeded {
			return TestResult{
				Case:       tc,
				Passed:     false,
				ActualOut:  stdoutBuf.String(),
				ActualErr:  stderrBuf.String(),
				ActualExit: -1,
				Duration:   duration,
				ErrorMsg:   fmt.Sprintf("Execution timed out after %v", timeout),
			}
		} else {
			actualExit = -1
		}
	}

	actualOut := strings.TrimSpace(normalizeNewlines(stdoutBuf.String()))
	actualErr := strings.TrimSpace(normalizeNewlines(stderrBuf.String()))

	passed, failMsg := evaluateMatch(tc, actualOut, actualErr, actualExit)

	if passed && binPath == defaultBinary {
		if leak := detectRawI18nKey(actualOut, actualErr, actualFlags, tc.ExpectedStdout); leak != "" {
			passed = false
			failMsg = fmt.Sprintf("Raw i18n key leaked in output: %q", leak)
		}
	}

	if passed && binPath == defaultBinary && shouldRoundTripCheck(tc, actualFlags, actualOut) {
		if rtErr := verifyRoundTripParseEval(actualOut, actualFlags); rtErr != nil {
			passed = false
			failMsg = fmt.Sprintf("Round-trip Format->Parse->Eval failed: %v", rtErr)
		}
	}

	return TestResult{
		Case:       tc,
		Passed:     passed,
		ActualOut:  actualOut,
		ActualErr:  actualErr,
		ActualExit: actualExit,
		Duration:   duration,
		ErrorMsg:   failMsg,
	}
}

func evaluateMatch(tc TestCase, actualOut string, actualErr string, actualExit int) (bool, string) {
	// 1. Verify Exit Code
	if tc.ExpectedExit != actualExit {
		return false, fmt.Sprintf("Exit code mismatch: expected %d, got %d", tc.ExpectedExit, actualExit)
	}

	// 2. Evaluate according to MatchMode
	switch tc.MatchMode {
	case MatchError:
		if tc.ExpectedStderr != "" {
			if !matchWildcardOrContains(tc.ExpectedStderr, actualErr) && !matchWildcardOrContains(tc.ExpectedStderr, actualOut) {
				return false, fmt.Sprintf("Expected error substring %q not found in stderr (%q) or stdout (%q)",
					tc.ExpectedStderr, actualErr, actualOut)
			}
		}
		return true, ""

	case MatchContains:
		if !matchWildcardOrContains(tc.ExpectedStdout, actualOut) {
			return false, fmt.Sprintf("Expected substring %q not found in stdout (%q)", tc.ExpectedStdout, actualOut)
		}
		return true, ""

	case MatchRegex:
		matched, err := regexp.MatchString(tc.ExpectedStdout, actualOut)
		if err != nil {
			return false, fmt.Sprintf("Invalid regex %q: %v", tc.ExpectedStdout, err)
		}
		if !matched {
			return false, fmt.Sprintf("Output %q did not match regex %q", actualOut, tc.ExpectedStdout)
		}
		return true, ""

	case MatchExact:
		fallthrough
	default:
		if actualOut != tc.ExpectedStdout {
			return false, fmt.Sprintf("Output mismatch:\nExpected: %q\nActual:   %q", tc.ExpectedStdout, actualOut)
		}
		return true, ""
	}
}

func matchWildcardOrContains(pattern string, text string) bool {
	if pattern == "" {
		return true
	}
	if strings.Contains(pattern, "*") {
		// Convert wildcard pattern to regex
		regexPat := "(?s)^.*" + strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, `.*`) + ".*$"
		matched, err := regexp.MatchString(regexPat, text)
		if err == nil && matched {
			return true
		}
	}
	return strings.Contains(text, pattern)
}

func detectRawI18nKey(stdout, stderr string, flags []string, expectedOut string) string {
	isTypst := false
	isTrace := false
	for _, f := range flags {
		low := strings.ToLower(strings.TrimSpace(f))
		if low == "--typst" || low == "--format=typst" || low == "typst" {
			isTypst = true
		}
		if low == "--trace" {
			isTrace = true
		}
	}
	re := getRawI18nKeyRegex()
	for _, text := range []string{stdout, stderr} {
		for _, loc := range re.FindAllStringIndex(text, -1) {
			match := text[loc[0]:loc[1]]
			if expectedOut != "" && strings.Contains(expectedOut, match) {
				continue
			}
			// Exclude legitimate Typst CeTZ module calls like plot.plot( or plot.add(
			if isTypst && strings.HasPrefix(match, "plot.") && loc[1] < len(text) && text[loc[1]] == '(' {
				continue
			}
			// Exclude legitimate structured rule_id in --trace JSON output
			if isTrace && loc[0] >= 12 && strings.Contains(text[loc[0]-12:loc[0]], `"rule_id"`) {
				continue
			}
			return match
		}
	}
	return ""
}

func shouldRoundTripCheck(tc TestCase, actualFlags []string, actualOut string) bool {
	if tc.ExpectedExit != 0 || tc.MatchMode == MatchError || tc.PipeInput != "" {
		return false
	}
	if actualOut == "" || strings.Contains(actualOut, "\n") {
		return false
	}
	if strings.HasPrefix(actualOut, `"`) || strings.Contains(actualOut, "O(") ||
		strings.HasPrefix(actualOut, "Proof ") || strings.HasPrefix(actualOut, "[VERIFIED:") ||
		strings.HasPrefix(actualOut, "[FAILED VERIFICATION:") {
		return false
	}
	if strings.Contains(actualOut, ")_") || strings.Contains(actualOut, "√") || // txthc-ignore
		strings.Contains(actualOut, "(width:") || strings.Contains(actualOut, "|") ||
		strings.Contains(actualOut, "AlgNum(") || strings.Contains(actualOut, "Z_") ||
		strings.Contains(actualOut, "and(") {
		return false
	}

	nonMathFlags := map[string]bool{
		"--latex": true, "--typst": true, "--pretty": true, "--format": true,
		"--approx": true, "-a": true, "--explain": true, "--step": true,
		"--trace": true, "--verify": true, "--lean": true, "--lean-file": true,
		"--certificate": true, "--replay": true, "--help": true, "-h": true,
		"--version": true, "-v": true, "--out": true, "--interval": true,
		"-i": true, "--deg": true, "--trust": true,
	}
	nonMathSubcommands := map[string]bool{
		"completion": true, "diff": true, "run": true, "update": true,
	}

	for _, f := range actualFlags {
		low := strings.ToLower(strings.TrimSpace(f))
		if nonMathFlags[low] || nonMathSubcommands[low] {
			return false
		}
		if strings.HasPrefix(low, "--format=") || strings.HasPrefix(low, "--certificate=") ||
			strings.HasPrefix(low, "--lean-file=") || strings.HasPrefix(low, "--out=") ||
			strings.HasPrefix(low, "--approx-digits=") || strings.HasPrefix(low, "--digits=") ||
			strings.HasPrefix(low, "--interval-eps=") {
			return false
		}
		if strings.Contains(low, "plot(") || strings.Contains(low, "plot3d(") ||
			strings.Contains(low, "plot_svg(") || strings.Contains(low, "to_base(") ||
			strings.HasPrefix(low, "bin(") || strings.HasPrefix(low, "oct(") ||
			strings.HasPrefix(low, "hex(") || strings.Contains(low, "from_base(") {
			return false
		}
	}
	return true
}

func verifyRoundTripParseEval(actualOut string, flags []string) error {
	asciiOnly := false
	for _, f := range flags {
		low := strings.ToLower(strings.TrimSpace(f))
		if low == "--ascii" || low == "--format=ascii" {
			asciiOnly = true
			break
		}
	}

	parsed, err := calc.Parse(actualOut)
	if err != nil {
		return fmt.Errorf("re-parse failed for %q: %w", actualOut, err) // txthc-ignore
	}
	reEvaled, err := calc.EvalWithEnv(parsed, calc.NewEnv())
	if err != nil {
		return fmt.Errorf("re-eval failed for %q: %w", actualOut, err) // txthc-ignore
	}
	reFormatted := strings.TrimSpace(calc.FormatWithOptions(reEvaled, calc.FormatOptions{AsciiOnly: asciiOnly}))
	if reFormatted == actualOut {
		return nil
	}
	// Check algebraic equivalence via RelOpNode ("=="), matrix/list elementwise check, and subtractive zero check
	env := calc.NewEnv()
	if nodesAlgebraicallyEqual(parsed, reEvaled, env) {
		return nil
	}
	return fmt.Errorf("semantic drift: original=%q, re-evaluated=%q", actualOut, reFormatted) // txthc-ignore
}

func nodesAlgebraicallyEqual(a, b calc.Node, env *calc.Env) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Equal(b) {
		return true
	}
	if mA, okA := a.(*calc.MatrixNode); okA {
		if mB, okB := b.(*calc.MatrixNode); okB {
			if mA.Rows != mB.Rows || mA.Cols != mB.Cols {
				return false
			}
			for r := 0; r < mA.Rows; r++ {
				for c := 0; c < mA.Cols; c++ {
					if !nodesAlgebraicallyEqual(mA.Data[r][c], mB.Data[r][c], env) {
						return false
					}
				}
			}
			return true
		}
		return false
	}
	if lA, okA := a.(*calc.ListNode); okA {
		if lB, okB := b.(*calc.ListNode); okB {
			if len(lA.Elements) != len(lB.Elements) {
				return false
			}
			for i := range lA.Elements {
				if !nodesAlgebraicallyEqual(lA.Elements[i], lB.Elements[i], env) {
					return false
				}
			}
			return true
		}
		return false
	}
	if eqRes, eqErr := calc.EvalWithEnv(&calc.RelOpNode{LHS: a, Op: "==", RHS: b}, env); eqErr == nil {
		if v, ok := eqRes.(*calc.VarNode); ok && v.Name == "true" {
			return true
		}
		if r, ok := eqRes.(*calc.RationalNode); ok && r.Val.Cmp(big.NewRat(1, 1)) == 0 {
			return true
		}
	}
	diffNode := calc.NewAdd([]calc.Node{a, &calc.UnaryOpNode{Op: "-", Expr: b}})
	if diffRes, diffErr := calc.EvalWithEnv(diffNode, env); diffErr == nil {
		if r, ok := diffRes.(*calc.RationalNode); ok && r.Val.Sign() == 0 {
			return true
		}
	}
	return false
}
