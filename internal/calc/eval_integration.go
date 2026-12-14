package calc

import (
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/DovahkiinYuzuko/i-hate-decimal-calc/internal/i18n"
)

// normalizeLogToLn converts common logarithm log(u) -> ln(u)/ln(10) and arbitrary-base
// logarithm log(b, u) -> ln(u)/ln(b) so symbolic integration and Risch towers operate
// strictly on natural logarithms.
func normalizeLogToLn(expr Node) (Node, bool) {
	if expr == nil {
		return nil, false
	}
	changed := false
	res := Transform(expr, func(curr Node) Node {
		fn, ok := curr.(*FuncNode)
		if !ok || strings.ToLower(fn.Name) != "log" {
			return curr
		}
		if len(fn.Args) == 1 {
			changed = true
			lnU := &FuncNode{Name: "ln", Args: []Node{fn.Args[0]}}
			ln10 := &FuncNode{Name: "ln", Args: []Node{mustRational(10, 1)}}
			invLn10 := &PowNode{Base: ln10, Exp: mustRational(-1, 1)}
			return NewMul([]Node{lnU, invLn10})
		}
		if len(fn.Args) == 2 {
			changed = true
			lnU := &FuncNode{Name: "ln", Args: []Node{fn.Args[1]}}
			lnB := &FuncNode{Name: "ln", Args: []Node{fn.Args[0]}}
			invLnB := &PowNode{Base: lnB, Exp: mustRational(-1, 1)}
			return NewMul([]Node{lnU, invLnB})
		}
		return curr
	})
	return res, changed
}

// -------------------------------------------------------------------------
// Symbolic Integration (Indefinite & Definite Integration)
// -------------------------------------------------------------------------

// evalIndefiniteIntegral computes the symbolic indefinite integral of expr with respect to varName.
func evalIndefiniteIntegral(expr Node, varName string) (Node, error) {
	if expr == nil {
		return nil, fmt.Errorf("%s", i18n.T("integral.err_cannot_integrate_nil_expression"))
	}
	F, err := integrateCore(expr, varName)
	if err != nil {
		return nil, err
	}
	res, err := Eval(F)
	if err != nil {
		return nil, err
	}
	RecordTraceRewrite(RuleIntegrate, expr, res, i18n.T("trace.indefinite_integral", expr.String(), varName, res.String()))
	return res, nil
}

// evalDefiniteIntegral computes the symbolic definite integral of expr from a to b with respect to varName.
func evalDefiniteIntegral(expr Node, varName string, a, b Node) (Node, error) {
	if expr == nil {
		return nil, fmt.Errorf("%s", i18n.T("integral.err_cannot_integrate_nil_expression"))
	}

	// Check if expression is a piecewise function
	evaledExpr, _ := Eval(expr)
	if evaledExpr == nil {
		evaledExpr = expr
	}
	if pw, ok := evaledExpr.(*PiecewiseNode); ok {
		return evalPiecewiseDefiniteIntegral(pw, varName, a, b)
	}

	// 0. Detect non-integrable poles / singularities inside [min(a,b), max(a,b)]
	if err := checkDefiniteIntegralSingularities(evaledExpr, varName, a, b); err != nil {
		return nil, err
	}

	// 1. Compute indefinite integral F(x)
	F, err := integrateCore(expr, varName)
	if err != nil {
		return nil, err
	}

	// 2. Evaluate F(b)
	subB := Substitute(F, varName, b)
	valB, err := Eval(subB)
	if err != nil {
		return nil, fmt.Errorf("%s", i18n.T("integral.err_integrate_failed_to_evaluate_upper", b.String(), err))
	}

	// 3. Evaluate F(a)
	subA := Substitute(F, varName, a)
	valA, err := Eval(subA)
	if err != nil {
		return nil, fmt.Errorf("%s", i18n.T("integral.err_integrate_failed_to_evaluate_lower", a.String(), err))
	}

	// 4. Compute F(b) - F(a)
	negValA, err := simplifyUnaryOp("-", valA)
	if err != nil {
		return nil, err
	}
	res, err := Eval(NewAdd([]Node{valB, negValA}))
	if err != nil {
		return nil, err
	}
	RecordTraceRewrite(RuleIntegrate, expr, res, i18n.T("trace.definite_integral", a.String(), b.String(), expr.String(), varName, varName, a.String(), b.String(), res.String()))
	return res, nil
}

// checkDefiniteIntegralSingularities checks if expr has poles/singularities in [min(a,b), max(a,b)].
func checkDefiniteIntegralSingularities(expr Node, varName string, a, b Node) error {
	evalA, errA := Eval(a)
	evalB, errB := Eval(b)
	if errA != nil || errB != nil || evalA == nil || evalB == nil {
		return nil
	}
	ratA, okA := evalA.(*RationalNode)
	ratB, okB := evalB.(*RationalNode)
	if !okA || !okB {
		return nil
	}
	lo := new(big.Rat).Set(ratA.Val)
	hi := new(big.Rat).Set(ratB.Val)
	if lo.Cmp(hi) == 0 {
		return nil
	}
	if lo.Cmp(hi) > 0 {
		lo, hi = hi, lo
	}

	// Collect denominator-like subexpressions (negative powers) in expr
	var denomNodes []Node
	Walk(expr, func(n Node) bool {
		if p, ok := n.(*PowNode); ok {
			if rExp, okR := p.Exp.(*RationalNode); okR && rExp.Val.Sign() < 0 {
				denomNodes = append(denomNodes, p.Base)
			} else if uop, okU := p.Exp.(*UnaryOpNode); okU && uop.Op == "-" {
				denomNodes = append(denomNodes, p.Base)
			}
		}
		return true
	})

	for _, d := range denomNodes {
		if !containsVar(d, varName) {
			continue
		}
		// Check endpoint zeroes directly
		for _, ep := range []*big.Rat{lo, hi} {
			epVal, err := Eval(Substitute(d, varName, &RationalNode{Val: new(big.Rat).Set(ep)}))
			if err == nil && isZero(epVal) {
				return NewDomainError("integral.err_divergent_integral", "")
			}
		}
		// Check polynomial real roots in [lo, hi] via Sturm isolation
		if poly, ok := extractPoly(d, varName); ok && poly.degree() > 0 {
			isolations, err := EvalIsolateRoots(poly.toNode(), varName, nil, nil, NewEnv())
			if err == nil {
				if list, okL := isolations.(*ListNode); okL {
					for _, elem := range list.Elements {
						if pair, okP := elem.(*ListNode); okP && len(pair.Elements) == 2 {
							rLow, ok1 := pair.Elements[0].(*RationalNode)
							rHigh, ok2 := pair.Elements[1].(*RationalNode)
							if ok1 && ok2 {
								// Root interval [rLow, rHigh] overlaps [lo, hi]
								if rHigh.Val.Cmp(lo) >= 0 && rLow.Val.Cmp(hi) <= 0 {
									// If strict overlap or verified inside [lo, hi]
									if rLow.Val.Cmp(lo) >= 0 && rHigh.Val.Cmp(hi) <= 0 {
										return NewDomainError("integral.err_divergent_integral", "")
									}
									// Boundary overlap: check rational roots
									for _, rr := range findUnivariatePolyRationalRoots(poly) {
										if rr.Cmp(lo) >= 0 && rr.Cmp(hi) <= 0 {
											return NewDomainError("integral.err_divergent_integral", "")
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	return nil
}

// evalPiecewiseDefiniteIntegral splits integration interval [a, b] at piecewise boundaries and integrates each sub-interval.
func evalPiecewiseDefiniteIntegral(pw *PiecewiseNode, varName string, a, b Node) (Node, error) {
	evalA, err := Eval(a)
	if err != nil {
		return nil, err
	}
	evalB, err := Eval(b)
	if err != nil {
		return nil, err
	}
	ratA, okA := evalA.(*RationalNode)
	ratB, okB := evalB.(*RationalNode)

	if !okA || !okB || ratA.Val == nil || ratB.Val == nil {
		// Non-constant boundaries: integrate case-by-case symbolically
		F, err := integrateCore(pw, varName)
		if err != nil {
			return nil, err
		}
		subB := Substitute(F, varName, b)
		valB, err := Eval(subB)
		if err != nil {
			return nil, err
		}
		subA := Substitute(F, varName, a)
		valA, err := Eval(subA)
		if err != nil {
			return nil, err
		}
		negValA, err := simplifyUnaryOp("-", valA)
		if err != nil {
			return nil, err
		}
		return Eval(NewAdd([]Node{valB, negValA}))
	}

	// Extract boundary points from conditions
	var cutPoints []*big.Rat
	for _, c := range pw.Cases {
		if rel, ok := c.Condition.(*RelOpNode); ok {
			// Find boundary of rel
			negR, err := simplifyUnaryOp("-", rel.RHS)
			if err == nil {
				diff, err := simplifyAdd([]Node{rel.LHS, negR})
				if err == nil {
					roots, err := solveEquation(diff, varName)
					if err == nil {
						var rootList []Node
						if l, ok := roots.(*ListNode); ok {
							rootList = l.Elements
						} else {
							rootList = []Node{roots}
						}
						for _, rNode := range rootList {
							if rRat, ok := rNode.(*RationalNode); ok && rRat.Val != nil {
								// Check if root lies strictly inside (min(a, b), max(a, b))
								minVal := ratA.Val
								maxVal := ratB.Val
								if minVal.Cmp(maxVal) > 0 {
									minVal, maxVal = maxVal, minVal
								}
								if rRat.Val.Cmp(minVal) > 0 && rRat.Val.Cmp(maxVal) < 0 {
									// Add to cutPoints if unique
									exists := false
									for _, cp := range cutPoints {
										if cp.Cmp(rRat.Val) == 0 {
											exists = true
											break
										}
									}
									if !exists {
										cutPoints = append(cutPoints, new(big.Rat).Set(rRat.Val))
									}
								}
							}
						}
					}
				}
			}
		}
	}

	// Sort cut points
	for i := 0; i < len(cutPoints); i++ {
		for j := i + 1; j < len(cutPoints); j++ {
			cmp := cutPoints[i].Cmp(cutPoints[j])
			if (ratA.Val.Cmp(ratB.Val) < 0 && cmp > 0) || (ratA.Val.Cmp(ratB.Val) > 0 && cmp < 0) {
				cutPoints[i], cutPoints[j] = cutPoints[j], cutPoints[i]
			}
		}
	}

	// Build intervals
	var intervalBounds []*big.Rat
	intervalBounds = append(intervalBounds, ratA.Val)
	intervalBounds = append(intervalBounds, cutPoints...)
	intervalBounds = append(intervalBounds, ratB.Val)

	var subIntegrals []Node
	for i := 0; i < len(intervalBounds)-1; i++ {
		u := intervalBounds[i]
		v := intervalBounds[i+1]
		if u.Cmp(v) == 0 {
			continue
		}

		// Midpoint test value
		mid := new(big.Rat).Add(u, v)
		mid.Mul(mid, big.NewRat(1, 2))
		midNode := NewRationalFromBigRat(mid)

		// Determine active expression at mid
		var activeExpr Node = pw.Otherwise
		for _, c := range pw.Cases {
			if sat, decided := evalConditionAt(c.Condition, varName, midNode, nil); decided && sat {
				activeExpr = c.Expr
				break
			}
		}
		if activeExpr == nil {
			activeExpr = mustRational(0, 1)
		}

		subRes, err := evalDefiniteIntegral(activeExpr, varName, NewRationalFromBigRat(u), NewRationalFromBigRat(v))
		if err != nil {
			return nil, err
		}
		subIntegrals = append(subIntegrals, subRes)
	}

	if len(subIntegrals) == 0 {
		return mustRational(0, 1), nil
	}
	sumNode, err := simplifyAdd(subIntegrals)
	if err != nil {
		return nil, err
	}
	return Eval(sumNode)
}

// isLinear checks if n is of the form a*varName + b with a != 0.
func isLinear(n Node, varName string) (a Node, b Node, ok bool) {
	if !containsVar(n, varName) {
		return nil, nil, false
	}
	coeffs, err := extractPolyCoeffs(expandNode(n), varName)
	if err != nil {
		return nil, nil, false
	}
	maxDeg := 0
	for d := range coeffs {
		if d > maxDeg {
			maxDeg = d
		}
	}
	if maxDeg > 1 {
		return nil, nil, false
	}
	a = coeffs[1]
	if a == nil || isZero(a) {
		return nil, nil, false
	}
	b = coeffs[0]
	if b == nil {
		b = mustRational(0, 1)
	}
	return a, b, true
}

// integrateCore is the recursive symbolic integration engine.
func integrateCore(expr Node, varName string) (Node, error) {
	if expr == nil {
		return nil, fmt.Errorf("%s", i18n.T("integral.err_cannot_integrate_nil_expression"))
	}

	if normLog, changed := normalizeLogToLn(expr); changed {
		if ev, err := Eval(normLog); err == nil && ev != nil {
			expr = ev
		} else {
			expr = normLog
		}
	}

	// 0. Piecewise function integration
	if pw, ok := expr.(*PiecewiseNode); ok {
		newCases := make([]PiecewiseCase, len(pw.Cases))
		for i, c := range pw.Cases {
			intExpr, err := integrateCore(c.Expr, varName)
			if err != nil {
				return nil, err
			}
			newCases[i] = PiecewiseCase{
				Expr:      intExpr,
				Condition: c.Condition,
			}
		}
		var newOtherwise Node
		if pw.Otherwise != nil {
			intOtherwise, err := integrateCore(pw.Otherwise, varName)
			if err != nil {
				return nil, err
			}
			newOtherwise = intOtherwise
		}
		return NormalizePiecewise(NewPiecewiseNode(newCases, newOtherwise), nil)
	}

	// 1. Constant with respect to varName: int(c, x) = c * x
	if !containsVar(expr, varName) {
		return simplifyMul([]Node{expr, &VarNode{Name: varName}})
	}

	// 2. Deterministic Risch algorithm (transcendental & rational field)
	if rischRes, rischErr := RischIntegrate(expr, varName); rischErr == nil && rischRes != nil {
		return rischRes, nil
	} else if rischErr != nil {
		// If Risch algorithm definitively proved that the integral is non-elementary,
		// check if special functions like erf(x) can express it in closed form!
		var nonElemErr *NonelementaryIntegralError
		if errors.As(rischErr, &nonElemErr) {
			if gaussRes, ok := TryIntegrateGaussian(expr, varName); ok {
				return gaussRes, nil
			}
			return nil, nonElemErr
		}
	}

	// 3. Check if expression is a pure polynomial in varName
	expanded := expandNode(expr)
	if coeffs, err := extractPolyCoeffs(expanded, varName); err == nil {
		var integratedTerms []Node
		for deg, coeff := range coeffs {
			if isZero(coeff) {
				continue
			}
			newDeg := deg + 1
			// coeff / (deg + 1) * x^(deg + 1)
			invNewDeg := mustRational(1, int64(newDeg))
			termCoeff, err := simplifyMul([]Node{coeff, invNewDeg})
			if err != nil {
				return nil, err
			}
			var termPower Node
			if newDeg == 1 {
				termPower = &VarNode{Name: varName}
			} else {
				termPower = &PowNode{Base: &VarNode{Name: varName}, Exp: mustRational(int64(newDeg), 1)}
			}
			term, err := simplifyMul([]Node{termCoeff, termPower})
			if err != nil {
				return nil, err
			}
			integratedTerms = append(integratedTerms, term)
		}
		if len(integratedTerms) == 0 {
			return mustRational(0, 1), nil
		}
		if len(integratedTerms) == 1 {
			return integratedTerms[0], nil
		}
		return simplifyAdd(integratedTerms)
	}

	// 3. Special function patterns: Gaussian (erf) & Lambert W
	if gaussRes, ok := TryIntegrateGaussian(expr, varName); ok {
		return gaussRes, nil
	}
	if lambertRes, ok := TryIntegrateLambertW(expr, varName); ok {
		return lambertRes, nil
	}

	// 4. Pattern match by AST node type
	switch v := expr.(type) {
	case *UnaryOpNode:
		if v.Op == "-" {
			inner, err := integrateCore(v.Expr, varName)
			if err != nil {
				return nil, err
			}
			return simplifyUnaryOp("-", inner)
		}
		return nil, fmt.Errorf("%s", i18n.T("integral.err_integrate_unsupported_unary_operator", v.Op))

	case *AddNode:
		// Linearity of integration: int(f + g) = int(f) + int(g)
		var terms []Node
		for _, t := range v.Terms {
			it, err := integrateCore(t, varName)
			if err != nil {
				return nil, err
			}
			terms = append(terms, it)
		}
		return simplifyAdd(terms)

	case *PowNode:
		// Power rule: int((ax+b)^n) dx
		// Case A: (ax + b)^n where n is constant
		if !containsVar(v.Exp, varName) {
			if a, _, ok := isLinear(v.Base, varName); ok {
				invA, err := simplifyPow(a, mustRational(-1, 1))
				if err != nil {
					return nil, err
				}
				// If n == -1 => (1/a) * ln(|ax+b|)
				if rExp, ok := v.Exp.(*RationalNode); ok && rExp.Val.Cmp(big.NewRat(-1, 1)) == 0 {
					lnNode := &FuncNode{Name: "ln", Args: []Node{v.Base}}
					return simplifyMul([]Node{invA, lnNode})
				}
				// Otherwise: (1 / (a * (n + 1))) * (ax + b)^(n + 1)
				newExp, err := simplifyAdd([]Node{v.Exp, mustRational(1, 1)})
				if err != nil {
					return nil, err
				}
				if isZero(newExp) {
					lnNode := &FuncNode{Name: "ln", Args: []Node{v.Base}}
					return simplifyMul([]Node{invA, lnNode})
				}
				invNewExp, err := simplifyPow(newExp, mustRational(-1, 1))
				if err != nil {
					return nil, err
				}
				powNode, err := simplifyPow(v.Base, newExp)
				if err != nil {
					return nil, err
				}
				return simplifyMul([]Node{invA, invNewExp, powNode})
			}
		}

		// Case B: Exponential base^exp: int(e^(ax+b)) dx or int(k^(ax+b)) dx
		if !containsVar(v.Base, varName) {
			if a, _, ok := isLinear(v.Exp, varName); ok {
				invA, err := simplifyPow(a, mustRational(-1, 1))
				if err != nil {
					return nil, err
				}
				// Check if base is 'e'
				isE := false
				if cNode, ok := v.Base.(*ConstNode); ok && cNode.Name == "e" {
					isE = true
				} else if vNode, ok := v.Base.(*VarNode); ok && vNode.Name == "e" {
					isE = true
				}

				if isE {
					// int(e^(ax+b)) dx = (1/a) * e^(ax+b)
					return simplifyMul([]Node{invA, v})
				}
				// int(k^(ax+b)) dx = (1 / (a * ln(k))) * k^(ax+b)
				lnBase := &FuncNode{Name: "ln", Args: []Node{v.Base}}
				invLn, err := simplifyPow(lnBase, mustRational(-1, 1))
				if err != nil {
					return nil, err
				}
				return simplifyMul([]Node{invA, invLn, v})
			}
		}

	case *FuncNode:
		// Standard single-argument elementary functions
		if len(v.Args) == 1 {
			arg := v.Args[0]
			if a, _, ok := isLinear(arg, varName); ok {
				invA, err := simplifyPow(a, mustRational(-1, 1))
				if err != nil {
					return nil, err
				}

				switch v.Name {
				case "sin":
					// int(sin(ax+b)) dx = -1/a * cos(ax+b)
					cosNode := &FuncNode{Name: "cos", Args: []Node{arg}}
					negCos, err := simplifyUnaryOp("-", cosNode)
					if err != nil {
						return nil, err
					}
					return simplifyMul([]Node{invA, negCos})

				case "cos":
					// int(cos(ax+b)) dx = 1/a * sin(ax+b)
					sinNode := &FuncNode{Name: "sin", Args: []Node{arg}}
					return simplifyMul([]Node{invA, sinNode})

				case "tan":
					// int(tan(ax+b)) dx = -1/a * ln(cos(ax+b))
					cosNode := &FuncNode{Name: "cos", Args: []Node{arg}}
					lnNode := &FuncNode{Name: "ln", Args: []Node{cosNode}}
					negLn, err := simplifyUnaryOp("-", lnNode)
					if err != nil {
						return nil, err
					}
					return simplifyMul([]Node{invA, negLn})

				case "exp":
					// int(exp(ax+b)) dx = 1/a * exp(ax+b)
					return simplifyMul([]Node{invA, v})

				case "ln":
					// int(ln(ax+b)) dx = 1/a * ((ax+b)*ln(ax+b) - (ax+b))
					lnNode := &FuncNode{Name: "ln", Args: []Node{arg}}
					prod, err := simplifyMul([]Node{arg, lnNode})
					if err != nil {
						return nil, err
					}
					negArg, err := simplifyUnaryOp("-", arg)
					if err != nil {
						return nil, err
					}
					inner, err := simplifyAdd([]Node{prod, negArg})
					if err != nil {
						return nil, err
					}
					return simplifyMul([]Node{invA, inner})
				}
			}
		}

	case *MulNode:
		// 1. Separate constant factors from variable factors
		var constFactors []Node
		var varFactors []Node
		for _, f := range v.Factors {
			if containsVar(f, varName) {
				varFactors = append(varFactors, f)
			} else {
				constFactors = append(constFactors, f)
			}
		}

		if len(constFactors) > 0 {
			cNode, err := simplifyMul(constFactors)
			if err != nil {
				return nil, err
			}
			var remaining Node
			if len(varFactors) == 0 {
				remaining = mustRational(1, 1)
			} else if len(varFactors) == 1 {
				remaining = varFactors[0]
			} else {
				remaining = NewMul(varFactors)
			}
			res, err := integrateCore(remaining, varName)
			if err != nil {
				return nil, err
			}
			return simplifyMul([]Node{cNode, res})
		}

		// 2. Check for polynomial * elementary function (Integration by Parts)
		// int(u * v') dx = u * v - int(u' * v) dx
		if len(varFactors) == 2 {
			// Try both permutations (f0 as polynomial u, f1 as v', and vice versa)
			f0, f1 := varFactors[0], varFactors[1]
			if res, ok := tryIntegrationByParts(f0, f1, varName); ok {
				return res, nil
			}
			if res, ok := tryIntegrationByParts(f1, f0, varName); ok {
				return res, nil
			}
		}
	}

	return nil, fmt.Errorf("%s", i18n.T("integral.err_integrate_symbolic_integration_not_supported", expr.String()))
}

// tryIntegrationByParts attempts integration by parts with u = poly, and vPrime = elementary func.
func tryIntegrationByParts(uCandidate, vPrimeCandidate Node, varName string) (Node, bool) {
	// uCandidate must be a polynomial of degree >= 1
	coeffs, err := extractPolyCoeffs(expandNode(uCandidate), varName)
	if err != nil {
		return nil, false
	}
	maxDeg := 0
	for d := range coeffs {
		if d > maxDeg {
			maxDeg = d
		}
	}
	if maxDeg < 1 {
		return nil, false
	}

	u := uCandidate

	// vPrimeCandidate must be integrable without triggering an infinite loop
	// It should be sin, cos, exp, or pow (like e^(ax+b))
	var v Node
	switch vp := vPrimeCandidate.(type) {
	case *FuncNode:
		switch vp.Name {
		case "sin", "cos", "exp":
			v, err = integrateCore(vp, varName)
			if err != nil {
				return nil, false
			}
		case "ln":
			// For ln: choose u = ln, v' = poly!
			// This case is handled when candidates are swapped, but let's be explicit:
			return nil, false
		}
	case *PowNode:
		if !containsVar(vp.Base, varName) {
			v, err = integrateCore(vp, varName)
			if err != nil {
				return nil, false
			}
		}
	default:
		return nil, false
	}

	if v == nil {
		return nil, false
	}

	// 1. u * v
	uv, err := simplifyMul([]Node{u, v})
	if err != nil {
		return nil, false
	}

	// 2. u' = d(u)/dx
	uPrime, err := differentiate(u, varName)
	if err != nil {
		return nil, false
	}

	// 3. int(u' * v) dx
	uPrimeV, err := simplifyMul([]Node{uPrime, v})
	if err != nil {
		return nil, false
	}

	intUPrimeV, err := integrateCore(uPrimeV, varName)
	if err != nil {
		return nil, false
	}

	// 4. u * v - int(u' * v)
	negInt, err := simplifyUnaryOp("-", intUPrimeV)
	if err != nil {
		return nil, false
	}

	res, err := simplifyAdd([]Node{uv, negInt})
	if err != nil {
		return nil, false
	}
	return res, true
}
