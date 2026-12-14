package calc

import (
	"testing"
)

func TestIssue205_HiddenZeroPivotTrigIdentity(t *testing.T) {
	// rank([[sin(x)^2 + cos(x)^2 - 1, 1], [0, 1]]) == 1
	rankRes := evalTestExpr(t, "rank([[sin(x)^2 + cos(x)^2 - 1, 1], [0, 1]])")
	if Format(rankRes) != "1" {
		t.Errorf("rank([[sin(x)^2 + cos(x)^2 - 1, 1], [0, 1]]): got %s, want 1", Format(rankRes))
	}

	// rank([[sin(pi/6) - 1/2, 1], [0, 1]]) == 1
	rankSpecRes := evalTestExpr(t, "rank([[sin(pi/6) - 1/2, 1], [0, 1]])")
	if Format(rankSpecRes) != "1" {
		t.Errorf("rank([[sin(pi/6) - 1/2, 1], [0, 1]]): got %s, want 1", Format(rankSpecRes))
	}

	// det([[sin(x)^2 + cos(x)^2 - 1, 1], [0, 1]]) == 0
	detRes := evalTestExpr(t, "det([[sin(x)^2 + cos(x)^2 - 1, 1], [0, 1]])")
	if Format(detRes) != "0" {
		t.Errorf("det([[sin(x)^2 + cos(x)^2 - 1, 1], [0, 1]]): got %s, want 0", Format(detRes))
	}

	// inv([[sin(x)^2 + cos(x)^2 - 1, 1], [0, 1]]) must return singular matrix error
	invNode, err := Parse("inv([[sin(x)^2 + cos(x)^2 - 1, 1], [0, 1]])")
	if err != nil {
		t.Fatalf("Parse(inv) failed: %v", err)
	}
	if res, err := Eval(invNode); err == nil {
		t.Errorf("inv([[sin(x)^2 + cos(x)^2 - 1, 1], [0, 1]]): expected singular matrix error, got %s", Format(res))
	}
}

func evalTestExprWithRelOp(t *testing.T, expr string) Node {
	t.Helper()
	res, err := EvalString(expr)
	if err != nil {
		t.Fatalf("EvalString(%q) failed: %v", expr, err)
	}
	return res
}

func TestIssue205_ComplexSqrtPrincipalValue(t *testing.T) {
	// Wester K10: sqrt(1/i) - 1/sqrt(i) == 0
	k10Diff := evalTestExprWithRelOp(t, "sqrt(1/i) - 1/sqrt(i)")
	if Format(k10Diff) != "0" {
		t.Errorf("sqrt(1/i) - 1/sqrt(i): got %s, want 0", Format(k10Diff))
	}

	k10Eq := evalTestExprWithRelOp(t, "sqrt(1/i) - 1/sqrt(i) == 0")
	if Format(k10Eq) != "true" {
		t.Errorf("sqrt(1/i) - 1/sqrt(i) == 0: got %s, want true", Format(k10Eq))
	}

	// Verify principal branch squares back to radicand
	sqI := evalTestExprWithRelOp(t, "sqrt(i)^2 == i")
	if Format(sqI) != "true" {
		t.Errorf("sqrt(i)^2 == i: got %s, want true", Format(sqI))
	}
	sqNegI := evalTestExprWithRelOp(t, "sqrt(-i)^2 == -i")
	if Format(sqNegI) != "true" {
		t.Errorf("sqrt(-i)^2 == -i: got %s, want true", Format(sqNegI))
	}

	// Pythagorean Gaussian rationals: sqrt(3 + 4*i) == 2 + i, sqrt(3 - 4*i) == 2 - i
	g1 := evalTestExprWithRelOp(t, "sqrt(3 + 4*i) == 2 + i")
	if Format(g1) != "true" {
		t.Errorf("sqrt(3 + 4*i) == 2 + i: got %s, want true", Format(g1))
	}
	g2 := evalTestExprWithRelOp(t, "sqrt(3 - 4*i) == 2 - i")
	if Format(g2) != "true" {
		t.Errorf("sqrt(3 - 4*i) == 2 - i: got %s, want true", Format(g2))
	}

	// Non-regression for Wester K8 / K9 / sqrt(-4)
	k8 := evalTestExprWithRelOp(t, "sqrt(1/(-4)) - 1/sqrt(-4)")
	if Format(k8) != "i" {
		t.Errorf("sqrt(1/(-4)) - 1/sqrt(-4): got %s, want i", Format(k8))
	}
	sqNeg4 := evalTestExprWithRelOp(t, "sqrt(-4)")
	if Format(sqNeg4) != "2*i" {
		t.Errorf("sqrt(-4): got %s, want 2*i", Format(sqNeg4))
	}
}
