package main

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DovahkiinYuzuko/i-hate-decimal-calc/internal/i18n"
)

// TestProjectionMatrix_FourProjections verifies certified functions across
// --certificate -> micro-verifier, --lean, --latex, and --typst projections.
func TestProjectionMatrix_FourProjections(t *testing.T) {
	origLocale := i18n.CurrentLocale()
	_ = i18n.Init("en")
	t.Cleanup(func() {
		_ = i18n.Init(origLocale)
	})

	tmpDir := t.TempDir()
	mvBin := filepath.Join(tmpDir, "micro-verifier")
	if runtime.GOOS == "windows" {
		mvBin += ".exe"
	}

	buildCmd := exec.Command("go", "build", "-buildvcs=false", "-o", mvBin, "../../tools/micro-verifier")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to build micro-verifier: %v\n%s", err, string(out))
	}

	cases := []struct {
		name              string
		expr              string
		requireCert       bool
		requireLean       bool
		forbidRawLatex    string
		forbidRawTypst    string
	}{
		{
			name:        "factor_poly",
			expr:        "factor(x^2 - 1)",
			requireCert: true,
			requireLean: true,
		},
		{
			name:        "matrix_inv_scalar",
			expr:        "inv([[1, 2], [3, 4]])",
			requireCert: true,
			requireLean: true,
		},
		{
			name:        "integrate_rational",
			expr:        "integrate(x^2, x)",
			requireCert: true,
			requireLean: true,
		},
		{
			name:        "lp_maximize",
			expr:        "lp_maximize(3*x + 2*y, [x + y <= 4, 2*x + y <= 5, x >= 0, y >= 0], [x, y])",
			requireCert: true,
			requireLean: true,
		},
		{
			name:        "rsolve_linear",
			expr:        "rsolve(a(n+1) - 2*a(n) == 0, a(n), [a(0) == 1])",
			requireCert: true,
			requireLean: true,
		},
		{
			name:           "piecewise_abs",
			expr:           "piecewise([[x, x > 0], [-x, x <= 0]])",
			requireCert:    false,
			requireLean:    false,
			forbidRawLatex: "piecewise(",
			forbidRawTypst: "piecewise(",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.requireCert {
				certPath := filepath.Join(tmpDir, tc.name+"_cert.json")
				out := new(bytes.Buffer)
				errOut := new(bytes.Buffer)
				code := run([]string{"--no-update-check", "--certificate=" + certPath, tc.expr}, strings.NewReader(""), out, errOut)
				if code != 0 {
					t.Fatalf("--certificate failed (code=%d): stderr=%s", code, errOut.String())
				}
				mvOut, mvErr := exec.Command(mvBin, certPath).CombinedOutput()
				if mvErr != nil {
					t.Errorf("micro-verifier failed for %s: %v\n%s", tc.name, mvErr, string(mvOut))
				}
			}

			if tc.requireLean {
				out := new(bytes.Buffer)
				errOut := new(bytes.Buffer)
				code := run([]string{"--no-update-check", "--lean", tc.expr}, strings.NewReader(""), out, errOut)
				if code != 0 {
					t.Errorf("--lean failed (code=%d): stderr=%s", code, errOut.String())
				} else if !strings.Contains(out.String(), "theorem ") && !strings.Contains(out.String(), "example ") {
					t.Errorf("--lean output missing theorem/example declaration: %q", out.String())
				}
			}

			// --latex projection
			{
				out := new(bytes.Buffer)
				errOut := new(bytes.Buffer)
				code := run([]string{"--no-update-check", "--latex", tc.expr}, strings.NewReader(""), out, errOut)
				if code != 0 {
					t.Errorf("--latex failed (code=%d): stderr=%s", code, errOut.String())
				} else if tc.forbidRawLatex != "" && strings.Contains(out.String(), tc.forbidRawLatex) {
					t.Errorf("--latex output leaked raw syntax %q: %s", tc.forbidRawLatex, out.String())
				}
			}

			// --typst projection
			{
				out := new(bytes.Buffer)
				errOut := new(bytes.Buffer)
				code := run([]string{"--no-update-check", "--typst", tc.expr}, strings.NewReader(""), out, errOut)
				if code != 0 {
					t.Errorf("--typst failed (code=%d): stderr=%s", code, errOut.String())
				} else if tc.forbidRawTypst != "" && strings.Contains(out.String(), tc.forbidRawTypst) {
					t.Errorf("--typst output leaked raw syntax %q: %s", tc.forbidRawTypst, out.String())
				}
			}
		})
	}
}
