package calc

import (
	"fmt"
	"math/big"
	"sort"
	"strings"

	"github.com/DovahkiinYuzuko/i-hate-decimal-calc/internal/i18n"
)

// CadCell represents a decomposed cylindrical cell in R^k.
type CadCell struct {
	Dimension    int
	SamplePoint  []Node
	IsSection    bool
	DefiningPoly Node
	SignVector   map[string]int // string of poly -> sign (-1, 0, 1)
	Satisfied    bool
	Parent       *CadCell // Pointer to parent cell in R^{k-1} (Cylindrical Ancestry)
}

// toRationalSampleNode converts an interval node or irrational node to a rational midpoint sample point.
func toRationalSampleNode(n Node) Node {
	if n == nil {
		return mustRational(0, 1)
	}
	if r, ok := n.(*RationalNode); ok {
		return r
	}
	if list, ok := n.(*ListNode); ok && len(list.Elements) == 2 {
		rLow, okL := list.Elements[0].(*RationalNode)
		rHigh, okH := list.Elements[1].(*RationalNode)
		if okL && okH {
			mid := new(big.Rat).Add(rLow.Val, rHigh.Val)
			mid.Quo(mid, big.NewRat(2, 1))
			return NewRationalFromBigRat(mid)
		}
	}
	low, high, ok := getExactRootBounds(n)
	if ok && low != nil && high != nil {
		mid := new(big.Rat).Add(low, high)
		mid.Quo(mid, big.NewRat(2, 1))
		return NewRationalFromBigRat(mid)
	}
	return n
}

func toRationalSamplePoint(sample []Node) []Node {
	res := make([]Node, len(sample))
	for i, pt := range sample {
		res[i] = toRationalSampleNode(pt)
	}
	return res
}

// CadState refers to the CAD lifecycle phase defined in eval_cad_fsm.go.

// SolveInequality parses a relational inequality (relOp: <, <=, >, >=),
// executes the CAD/1D Fast-Path pipeline, and returns exact solution intervals.
func SolveInequality(relOp *RelOpNode, varName string, env *Env) (Node, error) {
	if relOp == nil {
		return nil, fmt.Errorf("%s", i18n.T("cad.err_cannot_solve_nil_inequality"))
	}

	fsm := NewCadLifecycleFSM()

	// 1. Move all terms to LHS: expr = relOp.LHS - relOp.RHS op 0
	negR, err := simplifyUnaryOp("-", relOp.RHS)
	if err != nil {
		return nil, err
	}
	zeroExpr, err := simplifyAdd([]Node{relOp.LHS, negR})
	if err != nil {
		return nil, err
	}

	// 2. Extract free variables
	vars := ExtractFreeVariables(zeroExpr)
	if len(vars) == 0 {
		// Constant inequality: e.g. 1 < 2, pi < 22/7, sin(1) > 1/2
		if res, decided := EvaluateRelOpWithInterval(relOp); decided {
			if res {
				return &VarNode{Name: "true"}, nil
			}
			return &VarNode{Name: "false"}, nil
		}
		c, err := EvalWithEnv(zeroExpr, env)
		if err != nil {
			return nil, err
		}
		r, ok := c.(*RationalNode)
		if !ok {
			return nil, fmt.Errorf("%s", i18n.T("cad.err_constant_expression_did_not_evaluate", c))
		}
		satisfied := evalRelationalSign(r.Val.Sign(), relOp.Op)
		if satisfied {
			return &VarNode{Name: "true"}, nil
		}
		return &VarNode{Name: "false"}, nil
	}
	if varName == "" {
		varName = vars[0]
	}

	// 3. Check if 1D univariate problem
	if len(vars) <= 1 {
		_ = fsm.TransitionTo(CadStateNormalized)
		return solve1D(zeroExpr, relOp.Op, varName, env, fsm)
	}

	// 4. Multivariate problem: full CAD pipeline
	_ = fsm.TransitionTo(CadStateNormalized)
	return solveMultivariateCAD(zeroExpr, relOp.Op, vars, env, fsm)
}

// solve1D handles single-variable polynomial inequalities via Sturm root isolation & sign tables.
func solve1D(expr Node, op string, varName string, env *Env, fsm *CadLifecycleFSM) (Node, error) {
	expanded := expandNode(expr)
	evaled, err := Eval(expanded)
	if err == nil {
		expanded = evaled
	}

	p, ok := extractPoly(expanded, varName)
	if !ok || !isRationalPoly(p) {
		_ = fsm.TransitionTo(CadStateUnsupported)
		return nil, fmt.Errorf("%s", i18n.T("cad.err_unsupported_inequality", expr))
	}
	p = trimPoly(p)

	// Degree 0 (Constant)
	if p.degree() <= 0 {
		_ = fsm.TransitionTo(CadStateDecided)
		cVal := big.NewRat(0, 1)
		if len(p.coeffs) > 0 {
			if r, ok := p.coeffs[0].(*RationalNode); ok {
				cVal = r.Val
			}
		}
		satisfied := evalRelationalSign(cVal.Sign(), op)
		if satisfied {
			return &VarNode{Name: "true"}, nil
		}
		return &VarNode{Name: "false"}, nil
	}

	// Degree 1: a * x + b op 0 -> x op' -b/a
	if p.degree() == 1 {
		_ = fsm.TransitionTo(CadStateDecided)
		aRat := big.NewRat(0, 1)
		bRat := big.NewRat(0, 1)

		if r, ok := p.coeffs[1].(*RationalNode); ok {
			aRat = r.Val
		}
		if r, ok := p.coeffs[0].(*RationalNode); ok {
			bRat = r.Val
		}

		if aRat.Sign() == 0 {
			satisfied := evalRelationalSign(bRat.Sign(), op)
			if satisfied {
				return &VarNode{Name: "true"}, nil
			}
			return &VarNode{Name: "false"}, nil
		}

		negB := new(big.Rat).Neg(bRat)
		rootVal := new(big.Rat).Quo(negB, aRat)
		rootNode := NewRationalFromBigRat(rootVal)

		return formatLinearInterval(op, aRat.Sign(), rootNode), nil
	}

	// Degree >= 2: True 1D CAD Cell Decomposition
	_ = fsm.TransitionTo(CadStateSampled)

	cells, roots, err := decompose1DCADInternal([]*univariatePoly{p}, varName, env)
	if err != nil {
		_ = fsm.TransitionTo(CadStateUnsupported)
		return nil, err
	}

	_ = fsm.TransitionTo(CadStateDecided)
	return reconstruct1DIntervalsFromCells(cells, roots, p, op)
}

// Decompose1DCAD decomposes R^1 into 2m + 1 sign-invariant CAD cells for the given univariate polynomials.
func Decompose1DCAD(polys []*univariatePoly, varName string, env *Env) ([]CadCell, error) {
	cells, _, err := decompose1DCADInternal(polys, varName, env)
	return cells, err
}

// evalRelationalSign tests if signVal satisfies op relative to 0.
func evalRelationalSign(signVal int, op string) bool {
	switch op {
	case "<":
		return signVal < 0
	case "<=":
		return signVal <= 0
	case ">":
		return signVal > 0
	case ">=":
		return signVal >= 0
	case "==":
		return signVal == 0
	default:
		return false
	}
}

func formatLinearInterval(op string, aSign int, root Node) Node {
	effectiveOp := op
	if aSign < 0 {
		switch op {
		case "<":
			effectiveOp = ">"
		case "<=":
			effectiveOp = ">="
		case ">":
			effectiveOp = "<"
		case ">=":
			effectiveOp = "<="
		}
	}

	negInf := &VarNode{Name: "-inf"}
	posInf := &VarNode{Name: "inf"}

	switch effectiveOp {
	case "<", "<=":
		return &ListNode{Elements: []Node{&ListNode{Elements: []Node{negInf, root}}}}
	case ">", ">=":
		return &ListNode{Elements: []Node{&ListNode{Elements: []Node{root, posInf}}}}
	}
	return &ListNode{Elements: []Node{root}}
}

// solveExactRoots invokes solve equation to see if exact roots (radicals/rationals) exist, filtering out complex roots.
func solveExactRoots(expr Node, varName string) ([]Node, error) {
	sol, err := solveEquation(expr, varName)
	if err != nil {
		return nil, err
	}
	list, ok := sol.(*ListNode)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T("cad.err_no_exact_roots"))
	}
	var realRoots []Node
	for _, r := range list.Elements {
		if isRealNode(r) {
			realRoots = append(realRoots, r)
		}
	}
	return realRoots, nil
}

func isRealNode(n Node) bool {
	if n == nil {
		return false
	}
	if c, ok := n.(*ComplexNode); ok {
		return isZero(c.Imag)
	}
	if containsVar(n, "i") {
		return false
	}
	return true
}

// cad1DRoot represents an exact algebraic root on R^1 with rational isolating intervals.
type cad1DRoot struct {
	node Node
	low  *big.Rat
	high *big.Rat
	poly *univariatePoly
}

// decompose1DCADInternal decomposes R^1 into 2m + 1 sign-invariant CAD cells.
func decompose1DCADInternal(polys []*univariatePoly, varName string, env *Env) ([]CadCell, []cad1DRoot, error) {
	var allRoots []cad1DRoot

	for _, p := range polys {
		if p == nil || p.degree() <= 0 {
			continue
		}
		pTrimmed := trimPoly(p)
		if pTrimmed.degree() <= 0 {
			continue
		}

		// 0. Square-free reduction & exact rational root extraction before degree <= 2 / Sturm fallback
		pWork := pTrimmed
		if dP := polyDeriv1D(pWork); dP != nil {
			if g, gErr := polyGCD1D(pWork, dP); gErr == nil && g != nil && g.degree() > 0 {
				if sqf := polyDivExact1D(pWork, g); sqf != nil && sqf.degree() > 0 {
					pWork = sqf
				}
			}
		}

		var foundExact bool
		var extractedAnyRational bool
		if pWork.degree() > 2 {
			ratRoots := findUnivariatePolyRationalRoots(pWork)
			for _, rr := range ratRoots {
				rCopy := new(big.Rat).Set(rr)
				rNode := &RationalNode{Val: rCopy}
				allRoots = append(allRoots, cad1DRoot{
					node: rNode,
					low:  new(big.Rat).Set(rCopy),
					high: new(big.Rat).Set(rCopy),
					poly: pTrimmed,
				})
				extractedAnyRational = true
				lin := &univariatePoly{
					varName: varName,
					coeffs:  []Node{&RationalNode{Val: new(big.Rat).Neg(rCopy)}, mustRational(1, 1)},
				}
				for {
					q, rem, okDiv := polyDivide(pWork, lin)
					if !okDiv || !isPolyZero(rem) {
						break
					}
					pWork = q
				}
			}
		}

		// 1. Try finding exact symbolic roots for degree <= 2 (rationals, square roots)
		if pWork.degree() <= 0 {
			foundExact = extractedAnyRational
		} else if pWork.degree() <= 2 {
			exactRoots, err := solveExactRoots(pWork.toNode(), varName)
			if err == nil && len(exactRoots) > 0 {
				for _, r := range exactRoots {
					low, high, ok := getExactRootBounds(r)
					if ok {
						allRoots = append(allRoots, cad1DRoot{
							node: r,
							low:  low,
							high: high,
							poly: pTrimmed,
						})
						foundExact = true
					}
				}
			}
		}

		if !foundExact && pWork.degree() > 0 {
			// 2. For degree >= 3 or when exact roots are not cleanly isolated in R,
			// strictly use Sturm real root isolation (Collins 1975, Brown 2001)
			isolations, err := EvalIsolateRoots(pWork.toNode(), varName, nil, nil, env)
			if err == nil {
				if list, ok := isolations.(*ListNode); ok {
					for _, elem := range list.Elements {
						if pair, ok := elem.(*ListNode); ok && len(pair.Elements) == 2 {
							rLow, okL := pair.Elements[0].(*RationalNode)
							rHigh, okH := pair.Elements[1].(*RationalNode)
							if okL && okH {
								var rootNode Node
								if rLow.Val.Cmp(rHigh.Val) == 0 {
									rootNode = rLow
								} else {
									rootNode = pair
								}
								allRoots = append(allRoots, cad1DRoot{
									node: rootNode,
									low:  new(big.Rat).Set(rLow.Val),
									high: new(big.Rat).Set(rHigh.Val),
									poly: pTrimmed,
								})
							}
						}
					}
				}
			}
		}
	}

	// Strictly sort roots without any floating-point numbers
	sortCadRoots(allRoots)

	// Deduplicate identical roots
	dedupRoots := deduplicateCadRoots(allRoots)

	// Ensure adjacent isolating intervals are strictly disjoint: R_i < L_{i+1}
	refineRootIntervals(dedupRoots)

	m := len(dedupRoots)
	if m == 0 {
		zeroRat := big.NewRat(0, 1)
		cell := CadCell{
			Dimension:   1,
			SamplePoint: []Node{NewRationalFromBigRat(zeroRat)},
			IsSection:   false,
			SignVector:  make(map[string]int),
		}
		for _, p := range polys {
			if val, err := evalPolyAtRat(p, zeroRat); err == nil {
				cell.SignVector[polyKey(p)] = val.Sign()
			}
		}
		return []CadCell{cell}, dedupRoots, nil
	}

	numCells := 2*m + 1
	cells := make([]CadCell, numCells)

	// Sector 0: (-inf, alpha_1)
	firstLow := dedupRoots[0].low
	sample0 := floorSubOne(firstLow)
	cells[0] = makeCadSectorCell([]Node{NewRationalFromBigRat(sample0)}, sample0, polys)

	for i := 0; i < m; i++ {
		root := dedupRoots[i]
		// Section i+1: {alpha_{i+1}}
		secCell := makeCadSectionCell([]Node{root.node}, root, polys)
		if root.poly != nil {
			secCell.DefiningPoly = root.poly.toNode()
		}
		cells[2*i+1] = secCell

		// Sector i+1: (alpha_{i+1}, alpha_{i+2}) or (alpha_m, +inf)
		if i+1 < m {
			nextLow := dedupRoots[i+1].low
			currHigh := dedupRoots[i].high
			mid := new(big.Rat).Add(currHigh, nextLow)
			mid.Quo(mid, big.NewRat(2, 1))
			cells[2*i+2] = makeCadSectorCell([]Node{NewRationalFromBigRat(mid)}, mid, polys)
		} else {
			lastHigh := dedupRoots[m-1].high
			sampleLast := ceilAddOne(lastHigh)
			cells[2*m] = makeCadSectorCell([]Node{NewRationalFromBigRat(sampleLast)}, sampleLast, polys)
		}
	}

	return cells, dedupRoots, nil
}

func getExactRootBounds(r Node) (*big.Rat, *big.Rat, bool) {
	if rat, ok := r.(*RationalNode); ok {
		return new(big.Rat).Set(rat.Val), new(big.Rat).Set(rat.Val), true
	}
	iv, err := EvalNodeInterval(r, 6)
	if err == nil && iv.Low != nil && iv.High != nil {
		return new(big.Rat).Set(iv.Low), new(big.Rat).Set(iv.High), true
	}
	return nil, nil, false
}

func sortCadRoots(roots []cad1DRoot) {
	sort.SliceStable(roots, func(i, j int) bool {
		return compareCadRoots(roots[i], roots[j]) < 0
	})
}

func areRootsIdentical(a, b cad1DRoot) bool {
	if a.node != nil && b.node != nil && a.node.Equal(b.node) {
		return true
	}
	overlapLow := new(big.Rat).Set(a.low)
	if b.low.Cmp(overlapLow) > 0 {
		overlapLow.Set(b.low)
	}
	overlapHigh := new(big.Rat).Set(a.high)
	if b.high.Cmp(overlapHigh) < 0 {
		overlapHigh.Set(b.high)
	}
	if overlapLow.Cmp(overlapHigh) > 0 {
		return false
	}

	if a.poly != nil && b.poly != nil {
		if polyKey(a.poly) == polyKey(b.poly) {
			return true
		}
		gcdPoly, err := polyGCD1D(a.poly, b.poly)
		if err == nil && gcdPoly != nil && gcdPoly.degree() >= 1 {
			sturmChain, errSturm := buildPrimitiveSturmSequence(gcdPoly)
			if errSturm == nil && len(sturmChain) > 0 {
				vL, errL := countSignVariationsAtPoint(sturmChain, overlapLow)
				vH, errH := countSignVariationsAtPoint(sturmChain, overlapHigh)
				if errL == nil && errH == nil && vL > vH {
					return true
				}
				valL, errVL := evalPolyAtRat(gcdPoly, overlapLow)
				if errVL == nil && valL.Sign() == 0 {
					return true
				}
				valH, errVH := evalPolyAtRat(gcdPoly, overlapHigh)
				if errVH == nil && valH.Sign() == 0 {
					return true
				}
			}
		}
	}
	return false
}

func compareCadRoots(a, b cad1DRoot) int {
	if areRootsIdentical(a, b) {
		return 0
	}
	if a.high.Cmp(b.low) < 0 {
		return -1
	}
	if b.high.Cmp(a.low) < 0 {
		return 1
	}
	if a.node != nil && b.node != nil && a.node.Equal(b.node) {
		return 0
	}
	if a.node != nil && b.node != nil {
		if res, decided := EvaluateRelOpWithInterval(&RelOpNode{LHS: a.node, Op: "<", RHS: b.node}); decided {
			if res {
				return -1
			}
			return 1
		}
	}
	// Midpoint comparison as fallback
	midA := new(big.Rat).Add(a.low, a.high)
	midA.Quo(midA, big.NewRat(2, 1))
	midB := new(big.Rat).Add(b.low, b.high)
	midB.Quo(midB, big.NewRat(2, 1))
	return midA.Cmp(midB)
}

func deduplicateCadRoots(roots []cad1DRoot) []cad1DRoot {
	if len(roots) == 0 {
		return nil
	}
	dedup := []cad1DRoot{roots[0]}
	for i := 1; i < len(roots); i++ {
		prev := dedup[len(dedup)-1]
		curr := roots[i]
		if areRootsIdentical(prev, curr) {
			// Merge/tighten isolating bounds to their intersection
			if curr.low.Cmp(dedup[len(dedup)-1].low) > 0 {
				dedup[len(dedup)-1].low.Set(curr.low)
			}
			if curr.high.Cmp(dedup[len(dedup)-1].high) < 0 {
				dedup[len(dedup)-1].high.Set(curr.high)
			}
			continue
		}
		dedup = append(dedup, curr)
	}
	return dedup
}

func refineRootIntervals(roots []cad1DRoot) {
	for i := 0; i+1 < len(roots); i++ {
		// If high[i] >= low[i+1], refine both using their respective Sturm sequences
		for iter := 0; iter < 30 && roots[i].high.Cmp(roots[i+1].low) >= 0; iter++ {
			// Bisect root[i]
			if roots[i].poly != nil {
				chainI, errI := buildPrimitiveSturmSequence(roots[i].poly)
				if errI == nil && len(chainI) > 0 {
					midI := new(big.Rat).Add(roots[i].low, roots[i].high)
					midI.Quo(midI, big.NewRat(2, 1))
					vL, _ := countSignVariationsAtPoint(chainI, roots[i].low)
					vM, _ := countSignVariationsAtPoint(chainI, midI)
					if vL > vM {
						roots[i].high = midI
					} else {
						roots[i].low = midI
					}
				}
			}
			// Bisect root[i+1]
			if roots[i+1].poly != nil {
				chainNext, errNext := buildPrimitiveSturmSequence(roots[i+1].poly)
				if errNext == nil && len(chainNext) > 0 {
					midNext := new(big.Rat).Add(roots[i+1].low, roots[i+1].high)
					midNext.Quo(midNext, big.NewRat(2, 1))
					vL, _ := countSignVariationsAtPoint(chainNext, roots[i+1].low)
					vM, _ := countSignVariationsAtPoint(chainNext, midNext)
					if vL > vM {
						roots[i+1].high = midNext
					} else {
						roots[i+1].low = midNext
					}
				}
			}
		}
	}
}

func floorSubOne(r *big.Rat) *big.Rat {
	intNum := new(big.Int).Quo(r.Num(), r.Denom())
	if r.Sign() < 0 && new(big.Int).Rem(r.Num(), r.Denom()).Sign() != 0 {
		intNum.Sub(intNum, big.NewInt(1))
	}
	intNum.Sub(intNum, big.NewInt(1))
	return new(big.Rat).SetInt(intNum)
}

func ceilAddOne(r *big.Rat) *big.Rat {
	intNum := new(big.Int).Quo(r.Num(), r.Denom())
	if r.Sign() > 0 && new(big.Int).Rem(r.Num(), r.Denom()).Sign() != 0 {
		intNum.Add(intNum, big.NewInt(1))
	}
	intNum.Add(intNum, big.NewInt(1))
	return new(big.Rat).SetInt(intNum)
}

func polyKey(p *univariatePoly) string {
	if p == nil {
		return ""
	}
	return p.toNode().String()
}

func makeCadSectorCell(samplePoint []Node, sampleRat *big.Rat, polys []*univariatePoly) CadCell {
	cell := CadCell{
		Dimension:   1,
		SamplePoint: samplePoint,
		IsSection:   false,
		SignVector:  make(map[string]int),
	}
	for _, p := range polys {
		if p != nil {
			if val, err := evalPolyAtRat(p, sampleRat); err == nil {
				cell.SignVector[polyKey(p)] = val.Sign()
			}
		}
	}
	return cell
}

// evaluatePolySignAtSection determines the exact algebraic sign of poly q at the real algebraic root defined by root (poly p in [low, high]).
func evaluatePolySignAtSection(root cad1DRoot, q *univariatePoly) int {
	if q == nil || len(q.coeffs) == 0 {
		return 0
	}
	p := root.poly
	if p == nil {
		mid := new(big.Rat).Add(root.low, root.high)
		mid.Quo(mid, big.NewRat(2, 1))
		if val, err := evalPolyAtRat(q, mid); err == nil {
			return val.Sign()
		}
		return 0
	}

	if polyKey(p) == polyKey(q) {
		return 0
	}

	// 1. Compute algebraic GCD(P, Q)
	gcdPoly, err := polyGCD1D(p, q)
	if err == nil && gcdPoly != nil && gcdPoly.degree() >= 1 {
		sturmChain, errSturm := buildPrimitiveSturmSequence(gcdPoly)
		if errSturm == nil && len(sturmChain) > 0 {
			vLow, errL := countSignVariationsAtPoint(sturmChain, root.low)
			vHigh, errH := countSignVariationsAtPoint(sturmChain, root.high)
			if errL == nil && errH == nil && vLow > vHigh {
				// GCD vanishes at the root alpha: sign is strictly 0!
				return 0
			}
			valL, errVL := evalPolyAtRat(gcdPoly, root.low)
			if errVL == nil && valL.Sign() == 0 {
				return 0
			}
			valH, errVH := evalPolyAtRat(gcdPoly, root.high)
			if errVH == nil && valH.Sign() == 0 {
				return 0
			}
		}
	}

	// 2. Q does not vanish at alpha. Refine [low, high] via Sturm bisection on P
	// until Q has constant non-zero sign on the isolating interval.
	curLow := new(big.Rat).Set(root.low)
	curHigh := new(big.Rat).Set(root.high)

	pChain, errPChain := buildPrimitiveSturmSequence(p)
	for iter := 0; iter < 30; iter++ {
		valL, errL := evalPolyAtRat(q, curLow)
		valH, errH := evalPolyAtRat(q, curHigh)
		if errL == nil && errH == nil && valL.Sign() != 0 && valL.Sign() == valH.Sign() {
			return valL.Sign()
		}

		if errPChain != nil || len(pChain) == 0 {
			break
		}

		// Bisect [curLow, curHigh] using P's Sturm chain to keep alpha inside
		mid := new(big.Rat).Add(curLow, curHigh)
		mid.Quo(mid, big.NewRat(2, 1))

		vCurLow, errVL := countSignVariationsAtPoint(pChain, curLow)
		vMid, errVM := countSignVariationsAtPoint(pChain, mid)
		if errVL == nil && errVM == nil && vCurLow > vMid {
			curHigh = mid
		} else {
			curLow = mid
		}
	}

	// Fallback to midpoint evaluation if interval is already ultra-tight
	mid := new(big.Rat).Add(curLow, curHigh)
	mid.Quo(mid, big.NewRat(2, 1))
	if val, err := evalPolyAtRat(q, mid); err == nil {
		return val.Sign()
	}
	return 0
}

func makeCadSectionCell(samplePoint []Node, root cad1DRoot, polys []*univariatePoly) CadCell {
	cell := CadCell{
		Dimension:   0,
		SamplePoint: samplePoint,
		IsSection:   true,
		SignVector:  make(map[string]int),
	}
	for _, p := range polys {
		if p == nil {
			continue
		}
		cell.SignVector[polyKey(p)] = evaluatePolySignAtSection(root, p)
	}
	return cell
}

func reconstruct1DIntervalsFromCells(cells []CadCell, roots []cad1DRoot, p *univariatePoly, op string) (Node, error) {
	pKey := polyKey(p)

	allSatisfied := true
	noneSatisfied := true

	for i := range cells {
		sign := cells[i].SignVector[pKey]
		satisfied := evalRelationalSign(sign, op)
		cells[i].Satisfied = satisfied
		if satisfied {
			noneSatisfied = false
		} else {
			allSatisfied = false
		}
	}

	if allSatisfied {
		return &VarNode{Name: "true"}, nil
	}
	if noneSatisfied {
		return &VarNode{Name: "false"}, nil
	}

	negInf := &VarNode{Name: "-inf"}
	posInf := &VarNode{Name: "inf"}

	var satisfyingIntervals []Node

	m := len(roots)
	i := 0
	for i < len(cells) {
		if !cells[i].Satisfied {
			i++
			continue
		}

		start := i
		for i < len(cells) && cells[i].Satisfied {
			i++
		}
		end := i - 1

		// Determine left endpoint
		var leftNode Node
		if start == 0 {
			leftNode = negInf
		} else if start%2 == 1 {
			// Section (start - 1)/2
			rootIdx := (start - 1) / 2
			leftNode = roots[rootIdx].node
		} else {
			// Sector start/2 - 1 -> starts from rootIdx = start/2 - 1
			rootIdx := start/2 - 1
			leftNode = roots[rootIdx].node
		}

		// Determine right endpoint
		var rightNode Node
		if end == 2*m {
			rightNode = posInf
		} else if end%2 == 1 {
			// Section (end - 1)/2
			rootIdx := (end - 1) / 2
			rightNode = roots[rootIdx].node
		} else {
			// Sector end/2 -> ends at rootIdx = end/2
			rootIdx := end / 2
			rightNode = roots[rootIdx].node
		}

		satisfyingIntervals = append(satisfyingIntervals, &ListNode{Elements: []Node{leftNode, rightNode}})
	}

	if len(satisfyingIntervals) == 0 {
		return &VarNode{Name: "false"}, nil
	}
	return &ListNode{Elements: satisfyingIntervals}, nil
}

// solveMultivariateCAD executes Brown-McCallum projection and lifting for multi-variable formulas.
func solveMultivariateCAD(expr Node, op string, vars []string, env *Env, fsm *CadLifecycleFSM) (Node, error) {
	relOp := &RelOpNode{LHS: expr, Op: op, RHS: mustRational(0, 1)}
	sol, err := CADSolveFormula(relOp, vars, env)
	if err != nil {
		_ = fsm.TransitionTo(CadStateUnsupported)
		return nil, err
	}
	_ = fsm.TransitionTo(CadStateDecided)
	return sol, nil
}

// extractAtomicRelationsAndPolys traverses formula to collect all zero-equated polynomials (LHS - RHS).
func extractAtomicRelationsAndPolys(formula Node, env *Env) ([]*RelOpNode, []Node, error) {
	var relOps []*RelOpNode
	var polys []Node
	seen := make(map[string]bool)

	var walkErr error
	var traverse func(curr Node)
	traverse = func(curr Node) {
		if curr == nil || walkErr != nil {
			return
		}
		switch node := curr.(type) {
		case *RelOpNode:
			negR, err := simplifyUnaryOp("-", node.RHS)
			if err != nil {
				walkErr = err
				return
			}
			zeroExpr, err := simplifyAdd([]Node{node.LHS, negR})
			if err != nil {
				walkErr = err
				return
			}
			evaled, err := EvalWithEnv(zeroExpr, env)
			if err == nil {
				zeroExpr = evaled
			}
			relOps = append(relOps, node)
			factors := extractFactors(zeroExpr)
			if len(factors) == 0 {
				factors = []Node{zeroExpr}
			}
			for _, factor := range factors {
				sFactor := factor.String()
				if !seen[sFactor] && !isConstantNode(factor) {
					seen[sFactor] = true
					polys = append(polys, factor)
				}
			}
			sExpr := zeroExpr.String()
			if !seen[sExpr] && !isConstantNode(zeroExpr) {
				seen[sExpr] = true
				polys = append(polys, zeroExpr)
			}
		case *ListNode:
			for _, elem := range node.Elements {
				traverse(elem)
			}
		case *FuncNode:
			name := strings.ToLower(node.Name)
			if name == "and" || name == "or" || name == "not" {
				for _, arg := range node.Args {
					traverse(arg)
				}
			}
		case *UnaryOpNode:
			if node.Op == "!" || node.Op == "not" {
				traverse(node.Expr)
			}
		}
	}
	traverse(formula)
	if walkErr != nil {
		return nil, nil, walkErr
	}
	return relOps, polys, nil
}

// evaluateFormulaOnCell evaluates a relational or boolean formula over a sign-invariant CAD cell.
func evaluateFormulaOnCell(formula Node, cell *CadCell, vars []string, env *Env) (bool, error) {
	if formula == nil {
		return false, nil
	}
	switch node := formula.(type) {
	case *RelOpNode:
		negR, err := simplifyUnaryOp("-", node.RHS)
		if err != nil {
			return false, err
		}
		zeroExpr, err := simplifyAdd([]Node{node.LHS, negR})
		if err != nil {
			return false, err
		}
		evaled, err := EvalWithEnv(zeroExpr, env)
		if err == nil {
			zeroExpr = evaled
		}
		if isConstantNode(zeroExpr) {
			if r, ok := zeroExpr.(*RationalNode); ok {
				return evalRelationalSign(r.Val.Sign(), node.Op), nil
			}
		}
		key := zeroExpr.String()
		sign, ok := cell.SignVector[key]
		if !ok && len(vars) > 0 {
			if p, okP := extractPoly(zeroExpr, vars[0]); okP && isRationalPoly(p) {
				uKey := polyKey(trimPoly(p))
				sign, ok = cell.SignVector[uKey]
			}
		}
		if !ok {
			for k, s := range cell.SignVector {
				if kNode, errK := Parse(k); errK == nil {
					diff, _ := simplifyAdd([]Node{zeroExpr, &UnaryOpNode{Op: "-", Expr: kNode}})
					if checkIsZeroAlgebraically(diff, env) {
						sign = s
						ok = true
						break
					}
				}
			}
		}
		if !ok {
			isZeroPoly := false
			for curr := cell; curr != nil; curr = curr.Parent {
				if curr.IsSection && curr.DefiningPoly != nil {
					if curr.DefiningPoly.String() == key || curr.DefiningPoly.Equal(zeroExpr) {
						isZeroPoly = true
						break
					}
					// Exact algebraic GCD vanishing check on Section
					if len(vars) > 0 {
						if pDef, okDef := extractPoly(curr.DefiningPoly, vars[0]); okDef && isRationalPoly(pDef) {
							if pZero, okZ := extractPoly(zeroExpr, vars[0]); okZ && isRationalPoly(pZero) {
								if gcdP, errG := polyGCD1D(trimPoly(pDef), trimPoly(pZero)); errG == nil && gcdP != nil && gcdP.degree() >= 1 {
									isZeroPoly = true
									break
								}
							}
						}
					}
				}
			}
			if isZeroPoly {
				sign = 0
			} else {
				ratSample := toRationalSamplePoint(cell.SamplePoint)
				curr := zeroExpr
				for i, v := range vars {
					if i < len(ratSample) {
						curr = Substitute(curr, v, ratSample[i])
					}
				}
				val, err := EvalWithEnv(curr, env)
				if err != nil {
					val = curr
				}
				if r, ok := val.(*RationalNode); ok {
					sign = r.Val.Sign()
				} else {
					sign = int(exactSignEval(val, 0))
				}
			}
		}
		return evalRelationalSign(sign, node.Op), nil

	case *ListNode:
		for _, elem := range node.Elements {
			sat, err := evaluateFormulaOnCell(elem, cell, vars, env)
			if err != nil || !sat {
				return false, err
			}
		}
		return true, nil

	case *FuncNode:
		switch strings.ToLower(node.Name) {
		case "and":
			for _, arg := range node.Args {
				sat, err := evaluateFormulaOnCell(arg, cell, vars, env)
				if err != nil || !sat {
					return false, err
				}
			}
			return true, nil
		case "or":
			for _, arg := range node.Args {
				sat, err := evaluateFormulaOnCell(arg, cell, vars, env)
				if err == nil && sat {
					return true, nil
				}
			}
			return false, nil
		case "not":
			if len(node.Args) != 1 {
				return false, fmt.Errorf("%s", i18n.T("cad.err_not_expects_1_argument"))
			}
			sat, err := evaluateFormulaOnCell(node.Args[0], cell, vars, env)
			if err != nil {
				return false, err
			}
			return !sat, nil
		}

	case *UnaryOpNode:
		if node.Op == "!" || node.Op == "not" {
			sat, err := evaluateFormulaOnCell(node.Expr, cell, vars, env)
			if err != nil {
				return false, err
			}
			return !sat, nil
		}

	case *VarNode:
		if node.Name == "true" {
			return true, nil
		}
		if node.Name == "false" {
			return false, nil
		}
	}
	return false, fmt.Errorf("%s", i18n.T("cad.err_unsupported_formula", formula.String()))
}

// extractFactors flattens MulNode and PowNode with positive integer exponents into individual factors.
func extractFactors(n Node) []Node {
	if n == nil {
		return nil
	}
	switch node := n.(type) {
	case *MulNode:
		var res []Node
		for _, f := range node.Factors {
			res = append(res, extractFactors(f)...)
		}
		return res
	case *PowNode:
		if r, ok := node.Exp.(*RationalNode); ok && r.Val.IsInt() && r.Val.Sign() > 0 {
			return extractFactors(node.Base)
		}
		return []Node{n}
	default:
		return []Node{n}
	}
}

// specializePolyForCAD substitutes sample coordinates into polynomial p,
// simplifies it, and extracts a univariate polynomial in targetVar.
// If the polynomial vanishes identically (isZero), it returns a degree-0 zero polynomial.
func specializePolyForCAD(p Node, vars []string, samplePoint []Node, targetVar string, env *Env) (*univariatePoly, bool, error) {
	curr := p
	ratSample := toRationalSamplePoint(samplePoint)
	for i := 0; i < len(ratSample); i++ {
		curr = Substitute(curr, vars[i], ratSample[i])
	}
	simplified, err := EvalWithEnv(curr, env)
	if err == nil {
		curr = simplified
	}

	// Nullification Check: if curr vanishes identically, treat as constant zero (no roots).
	if isZero(curr) {
		return &univariatePoly{coeffs: []Node{mustRational(0, 1)}}, true, nil
	}

	uPoly, ok := extractPoly(curr, targetVar)
	if !ok {
		return nil, false, fmt.Errorf("%s", i18n.T("cad.err_failed_to_extract_univariate_polynomial", targetVar, curr.String()))
	}
	uPoly = trimPoly(uPoly)

	if uPoly.degree() <= 0 {
		return uPoly, true, nil // constant
	}
	return uPoly, false, nil
}

// computeBrownMcCallumProjection constructs projection factor sets P_1, P_2, ..., P_n
// where P_k contains polynomials in vars[0..k-1].
// vars is ordered [x1, x2, ..., xn].
// Elimination proceeds in reverse: xn, x_{n-1}, ..., x2.
// Returned slice projSets has length len(vars), where projSets[k-1] corresponds to Level k (in vars[0..k-1]).
func computeBrownMcCallumProjection(polys []Node, vars []string, env *Env) ([][]Node, error) {
	n := len(vars)
	projSets := make([][]Node, n)
	projSets[n-1] = polys

	currentSet := polys
	for k := n - 1; k >= 1; k-- {
		elimVar := vars[k]
		var nextSet []Node
		seen := make(map[string]bool)

		for i, p := range currentSet {
			polyObj, ok := extractPoly(p, elimVar)
			if !ok || polyObj.degree() <= 0 {
				if !isConstantNode(p) {
					sP := p.String()
					if !seen[sP] {
						seen[sP] = true
						nextSet = append(nextSet, p)
					}
				}
				continue
			}

			// 1. Leading coefficient lc(p)
			lcNode := polyObj.leadCoeff()
			if !isConstantNode(lcNode) {
				sLC := lcNode.String()
				if !seen[sLC] {
					seen[sLC] = true
					nextSet = append(nextSet, lcNode)
				}
			}

			// 2. Discriminant via resultant with derivative (use pure polyDeriv1D to avoid leaking internal diff steps to --explain)
			if polyObj.degree() > 1 {
				dp := polyDeriv1D(polyObj).toNode()
				res, err := EvalResultant(p, dp, elimVar, env)
				if err == nil && !isConstantNode(res) {
					sRes := res.String()
					if !seen[sRes] {
						seen[sRes] = true
						nextSet = append(nextSet, res)
					}
				}
			}

			// 3. Pairwise resultants res(p, q)
			for j := i + 1; j < len(currentSet); j++ {
				q := currentSet[j]
				res, err := EvalResultant(p, q, elimVar, env)
				if err == nil && !isConstantNode(res) {
					if isZero(res) {
						g, err := EvalPolyGCD(p, q, elimVar, env)
						if err == nil && !isConstantNode(g) {
							sG := g.String()
							if !seen[sG] {
								seen[sG] = true
								nextSet = append(nextSet, g)
							}
						}
						continue
					}
					sRes := res.String()
					if !seen[sRes] {
						seen[sRes] = true
						nextSet = append(nextSet, res)
					}
				}
			}
		}

		if len(nextSet) == 0 {
			nextSet = append(nextSet, mustRational(1, 1))
		}
		projSets[k-1] = nextSet
		currentSet = nextSet
	}

	return projSets, nil
}

// WellOrientednessViolationError indicates that a polynomial violated McCallum's well-orientedness condition.
type WellOrientednessViolationError struct {
	Poly  Node
	Cell  *CadCell
	Level int
}

func (e *WellOrientednessViolationError) Error() string {
	return fmt.Sprintf("McCallum well-orientedness violation at level %d for poly %s", e.Level, e.Poly)
}

// checkCellWellOrientedness inspects whether polynomial p satisfies McCallum's well-orientedness condition
// over cell (i.e. neither vanishes identically nor suffers leading coefficient vanishing that violates delineability).
func checkCellWellOrientedness(p Node, cell *CadCell, vars []string, targetVar string, env *Env) (bool, error) {
	if p == nil || cell == nil {
		return true, nil
	}
	polyObj, ok := extractPoly(p, targetVar)
	if !ok || polyObj.degree() <= 0 {
		return true, nil
	}

	// 1. Check if leading coefficient vanishes on cell
	lc := polyObj.leadCoeff()
	if !isConstantNode(lc) {
		curr := lc
		ratSample := toRationalSamplePoint(cell.SamplePoint)
		for i := 0; i < len(ratSample) && i < len(vars); i++ {
			curr = Substitute(curr, vars[i], ratSample[i])
		}
		val, err := EvalWithEnv(curr, env)
		if err == nil {
			curr = val
		}
		if isZero(curr) {
			return false, nil
		}

		// Also check algebraically if cell is a section defined by polynomial
		if cell.IsSection && cell.DefiningPoly != nil && len(vars) > 0 {
			lastVar := vars[len(vars)-1]
			if pDef, okDef := extractPoly(cell.DefiningPoly, lastVar); okDef && isRationalPoly(pDef) {
				if pLC, okLC := extractPoly(lc, lastVar); okLC && isRationalPoly(pLC) {
					gcdP, errG := polyGCD1D(trimPoly(pDef), trimPoly(pLC))
					if errG == nil && gcdP != nil && gcdP.degree() >= 1 {
						return false, nil
					}
				}
			}
		}
	}

	// 2. Check if all coefficients vanish (complete nullification)
	allZero := true
	for _, coeff := range polyObj.coeffs {
		curr := coeff
		ratSample := toRationalSamplePoint(cell.SamplePoint)
		for i := 0; i < len(ratSample) && i < len(vars); i++ {
			curr = Substitute(curr, vars[i], ratSample[i])
		}
		val, err := EvalWithEnv(curr, env)
		if err == nil {
			curr = val
		}
		if !isZero(curr) {
			allZero = false
			break
		}
	}
	if allZero {
		return false, nil
	}

	return true, nil
}

// computeCollinsHongProjection constructs complete projection factor sets P_1, P_2, ..., P_n
// per Collins (1975) and Hong (1990) by including ALL coefficients coeff(p), discriminants disc(p),
// and pairwise resultants res(p, q), guaranteeing order- and sign-invariance even on singular varieties.
func computeCollinsHongProjection(polys []Node, vars []string, env *Env) ([][]Node, error) {
	n := len(vars)
	projSets := make([][]Node, n)
	projSets[n-1] = polys

	currentSet := polys
	for k := n - 1; k >= 1; k-- {
		elimVar := vars[k]
		var nextSet []Node
		seen := make(map[string]bool)

		for i, p := range currentSet {
			polyObj, ok := extractPoly(p, elimVar)
			if !ok || polyObj.degree() <= 0 {
				if !isConstantNode(p) {
					sP := p.String()
					if !seen[sP] {
						seen[sP] = true
						nextSet = append(nextSet, p)
					}
				}
				continue
			}

			// 1. ALL coefficients coeff(p, elimVar)
			for _, coeff := range polyObj.coeffs {
				if !isConstantNode(coeff) && !isZero(coeff) {
					sC := coeff.String()
					if !seen[sC] {
						seen[sC] = true
						nextSet = append(nextSet, coeff)
					}
				}
			}

			// 2. Discriminant via resultant with derivative (use pure polyDeriv1D to avoid leaking internal diff steps to --explain)
			if polyObj.degree() > 1 {
				dp := polyDeriv1D(polyObj).toNode()
				res, err := EvalResultant(p, dp, elimVar, env)
				if err == nil && !isConstantNode(res) && !isZero(res) {
					sRes := res.String()
					if !seen[sRes] {
						seen[sRes] = true
						nextSet = append(nextSet, res)
					}
				}
			}

			// 3. Pairwise resultants res(p, q)
			for j := i + 1; j < len(currentSet); j++ {
				q := currentSet[j]
				res, err := EvalResultant(p, q, elimVar, env)
				if err == nil && !isConstantNode(res) {
					if isZero(res) {
						g, err := EvalPolyGCD(p, q, elimVar, env)
						if err == nil && !isConstantNode(g) && !isZero(g) {
							sG := g.String()
							if !seen[sG] {
								seen[sG] = true
								nextSet = append(nextSet, g)
							}
						}
						continue
					}
					sRes := res.String()
					if !seen[sRes] {
						seen[sRes] = true
						nextSet = append(nextSet, res)
					}
				}
			}
		}

		if len(nextSet) == 0 {
			nextSet = append(nextSet, mustRational(1, 1))
		}
		projSets[k-1] = nextSet
		currentSet = nextSet
	}

	return projSets, nil
}

func isConstantNode(n Node) bool {
	if _, ok := n.(*RationalNode); ok {
		return true
	}
	return len(ExtractFreeVariables(n)) == 0
}

// liftCADCells recursively lifts cells from R^1 up to R^n over projection factor sets.
func liftCADCells(projSets [][]Node, vars []string, env *Env, fsm *CadLifecycleFSM) ([]CadCell, error) {
	return liftCADCellsOpt(projSets, vars, env, fsm, false)
}

func liftCADCellsOpt(projSets [][]Node, vars []string, env *Env, fsm *CadLifecycleFSM, isFallback bool) ([]CadCell, error) {
	n := len(vars)
	if n == 0 {
		return nil, fmt.Errorf("%s", i18n.T("cad.err_no_variables_specified"))
	}

	// 1. Base decomposition at Level 1 (vars[0])
	baseVar := vars[0]
	basePolys := projSets[0]
	var nonConstBase []*univariatePoly
	for _, bp := range basePolys {
		if uPoly, ok := extractPoly(bp, baseVar); ok {
			uPoly = trimPoly(uPoly)
			if uPoly.degree() > 0 {
				nonConstBase = append(nonConstBase, uPoly)
			}
		}
	}

	var currentLevelCells []*CadCell
	if len(nonConstBase) > 0 {
		base1DCells, _, err := decompose1DCADInternal(nonConstBase, baseVar, env)
		if err != nil {
			return nil, err
		}
		for _, bc := range base1DCells {
			c := bc
			currentLevelCells = append(currentLevelCells, &c)
		}
	} else {
		// Entire R^1 is a single sector
		currentLevelCells = append(currentLevelCells, &CadCell{
			Dimension:   1,
			SamplePoint: []Node{mustRational(0, 1)},
			IsSection:   false,
			SignVector:  make(map[string]int),
		})
	}

	_ = fsm.TransitionTo(CadStateSampled)

	// 2. Recursive Lifting for levels 2..n
	for level := 2; level <= n; level++ {
		targetVar := vars[level-1]
		levelPolys := projSets[level-1]
		var nextLevelCells []*CadCell

		cutoff := GetCadLiftingCutoff()
		cellBatches, err := ParallelBatchMap(currentLevelCells, func(parent *CadCell) ([]*CadCell, error) {
			localEnv := env.Clone()
			var specializedPolys []*univariatePoly
			polySourceMap := make(map[*univariatePoly]Node)
			for _, p := range levelPolys {
				// Only consider polynomials containing targetVar for real root isolation in this level
				if !containsVar(p, targetVar) {
					continue
				}
				if !isFallback {
					if isOriented, _ := checkCellWellOrientedness(p, parent, vars[:level-1], targetVar, localEnv); !isOriented {
						return nil, &WellOrientednessViolationError{Poly: p, Cell: parent, Level: level}
					}
				}
				uPoly, isConst, err := specializePolyForCAD(p, vars[:level-1], parent.SamplePoint, targetVar, localEnv)
				if err != nil {
					return nil, err
				}
				if !isConst && uPoly != nil && uPoly.degree() > 0 {
					specializedPolys = append(specializedPolys, uPoly)
					polySourceMap[uPoly] = p
				}
			}

			var liftedCells []*CadCell
			if len(specializedPolys) == 0 {
				// No roots in this cylinder: entire line is a single sector over parent
				liftedSample := make([]Node, len(parent.SamplePoint)+1)
				copy(liftedSample, parent.SamplePoint)
				liftedSample[len(parent.SamplePoint)] = mustRational(0, 1)

				liftedCells = append(liftedCells, &CadCell{
					Dimension:   parent.Dimension + 1,
					SamplePoint: liftedSample,
					IsSection:   false,
					SignVector:  make(map[string]int),
					Parent:      parent,
				})
			} else {
				stack1D, roots1D, err := decompose1DCADInternal(specializedPolys, targetVar, localEnv)
				if err != nil {
					return nil, err
				}
				secIdx := 0
				for _, c1D := range stack1D {
					liftedSample := make([]Node, len(parent.SamplePoint)+len(c1D.SamplePoint))
					copy(liftedSample, parent.SamplePoint)
					copy(liftedSample[len(parent.SamplePoint):], c1D.SamplePoint)

					dim := parent.Dimension
					var defPoly Node
					if !c1D.IsSection {
						dim++
					} else {
						if secIdx < len(roots1D) {
							defPoly = polySourceMap[roots1D[secIdx].poly]
							secIdx++
						}
					}

					liftedCells = append(liftedCells, &CadCell{
						Dimension:    dim,
						SamplePoint:  liftedSample,
						IsSection:    c1D.IsSection,
						DefiningPoly: defPoly,
						SignVector:   make(map[string]int),
						Parent:       parent,
					})
				}
			}
			return liftedCells, nil
		}, cutoff)
		if err != nil {
			return nil, err
		}

		for _, batch := range cellBatches {
			nextLevelCells = append(nextLevelCells, batch...)
		}

		currentLevelCells = nextLevelCells
	}

	_ = fsm.TransitionTo(CadStateLifted)

	// 3. Evaluate SignVector for original polynomials on all cells
	originalPolys := projSets[n-1]
	cutoff := GetCadLiftingCutoff()
	_, err := ParallelBatchMap(currentLevelCells, func(cell *CadCell) (struct{}, error) {
		localEnv := env.Clone()
		existingSignVector := cell.SignVector
		cell.SignVector = make(map[string]int)

		// Check if polynomial is defining zero polynomial on this section or any cylindrical ancestor
		isZeroOnCell := func(target Node) bool {
			targetStr := target.String()
			for curr := cell; curr != nil; curr = curr.Parent {
				if curr.IsSection && curr.DefiningPoly != nil {
					if curr.DefiningPoly.String() == targetStr || curr.DefiningPoly.Equal(target) {
						return true
					}
					// Exact algebraic GCD vanishing check on Section
					if len(vars) > 0 {
						if pDef, okDef := extractPoly(curr.DefiningPoly, vars[0]); okDef && isRationalPoly(pDef) {
							if pZero, okZ := extractPoly(target, vars[0]); okZ && isRationalPoly(pZero) {
								if gcdP, errG := polyGCD1D(trimPoly(pDef), trimPoly(pZero)); errG == nil && gcdP != nil && gcdP.degree() >= 1 {
									return true
								}
							}
						}
					}
				}
			}
			return false
		}

		ratSample := toRationalSamplePoint(cell.SamplePoint)

		for _, p := range originalPolys {
			pStr := p.String()
			if isZeroOnCell(p) {
				cell.SignVector[pStr] = 0
				continue
			}

			// If existing sign vector already has exact sign (e.g. from 1D section root evaluation)
			if existingSignVector != nil {
				if s, ok := existingSignVector[pStr]; ok {
					cell.SignVector[pStr] = s
					continue
				}
				if len(vars) > 0 {
					if uP, okU := extractPoly(p, vars[0]); okU && isRationalPoly(uP) {
						if s, ok := existingSignVector[polyKey(trimPoly(uP))]; ok {
							cell.SignVector[pStr] = s
							continue
						}
					}
				}
			}

			curr := p
			for i, v := range vars {
				if i < len(ratSample) {
					curr = Substitute(curr, v, ratSample[i])
				}
			}
			val, err := EvalWithEnv(curr, localEnv)
			if err != nil {
				val = curr
			}
			if r, ok := val.(*RationalNode); ok {
				cell.SignVector[pStr] = r.Val.Sign()
			} else {
				sign := exactSignEval(val, 0)
				cell.SignVector[pStr] = int(sign)
			}
		}
		return struct{}{}, nil
	}, cutoff)
	if err != nil {
		return nil, err
	}

	res := make([]CadCell, len(currentLevelCells))
	for i, c := range currentLevelCells {
		res[i] = *c
	}
	return res, nil
}

// CADDecomposeCells decomposes R^n into sign-invariant CAD cells for the given polynomials.
func CADDecomposeCells(polys []Node, vars []string, env *Env) ([]CadCell, error) {
	if len(polys) == 0 {
		return nil, fmt.Errorf("%s", i18n.T("cad.err_poly_required"))
	}
	if len(vars) == 0 {
		return nil, fmt.Errorf("%s", i18n.T("cad.err_var_required"))
	}

	fsm := NewCadLifecycleFSM()
	_ = fsm.TransitionTo(CadStateNormalized)

	// 1. Primary path: Brown-McCallum projection
	projSets, err := computeBrownMcCallumProjection(polys, vars, env)
	if err == nil {
		_ = fsm.TransitionTo(CadStateProjected)
		_ = fsm.TransitionTo(CadStateValidated)
		cells, errLift := liftCADCellsOpt(projSets, vars, env, fsm, false)
		if errLift == nil {
			_ = fsm.TransitionTo(CadStateDecided)
			return cells, nil
		}
		// If well-orientedness violated, fall back to Collins/Hong complete projection
		if _, ok := errLift.(*WellOrientednessViolationError); !ok {
			return nil, errLift
		}
	}

	// 2. Fallback path: Collins/Hong complete projection
	_ = fsm.TransitionTo(CadStateProjected)
	chProjSets, errCH := computeCollinsHongProjection(polys, vars, env)
	if errCH != nil {
		_ = fsm.TransitionTo(CadStateUnsupported)
		return nil, errCH
	}
	_ = fsm.TransitionTo(CadStateValidated)
	cells, errLift := liftCADCellsOpt(chProjSets, vars, env, fsm, true)
	if errLift != nil {
		_ = fsm.TransitionTo(CadStateUnsupported)
		return nil, errLift
	}

	_ = fsm.TransitionTo(CadStateDecided)
	return cells, nil
}

// CADDecompose performs full Cylindrical Algebraic Decomposition and returns cell sample points.
func CADDecompose(polys []Node, vars []string, env *Env) (*ListNode, error) {
	cells, err := CADDecomposeCells(polys, vars, env)
	if err != nil {
		return nil, err
	}

	var sampleNodes []Node
	for _, cell := range cells {
		sampleNodes = append(sampleNodes, &ListNode{Elements: cell.SamplePoint})
	}
	return &ListNode{Elements: sampleNodes}, nil
}

// CADSolveFormula solves a semialgebraic system or boolean formula over R^n using sign-invariant CAD cells.
func CADSolveFormula(formula Node, vars []string, env *Env) (Node, error) {
	sol, _, err := CADSolveFormulaCells(formula, vars, env)
	return sol, err
}

// CADSolveFormulaCells solves formula over R^n and returns both the reconstructed solution Node and satisfied CadCells.
func CADSolveFormulaCells(formula Node, vars []string, env *Env) (Node, []CadCell, error) {
	if formula == nil {
		return nil, nil, fmt.Errorf("%s", i18n.T("cad.err_cannot_solve_nil_formula"))
	}

	// 1. Extract free variables if vars not provided
	if len(vars) == 0 {
		vars = ExtractFreeVariables(formula)
	}

	// Fast-path: constant formula with no variables
	if len(vars) == 0 {
		evaled, err := EvalWithEnv(formula, env)
		if err == nil {
			if b, ok := evaled.(*VarNode); ok && (b.Name == "true" || b.Name == "false") {
				return b, nil, nil
			}
		}
	}

	// 2. Extract atomic polynomials
	_, polys, err := extractAtomicRelationsAndPolys(formula, env)
	if err != nil {
		return nil, nil, err
	}

	if len(polys) == 0 {
		sat, err := evaluateFormulaOnCell(formula, &CadCell{}, vars, env)
		if err != nil {
			return nil, nil, err
		}
		if sat {
			return &VarNode{Name: "true"}, nil, nil
		}
		return &VarNode{Name: "false"}, nil, nil
	}

	// 3. Decompose R^n into sign-invariant CAD cells
	cells, err := CADDecomposeCells(polys, vars, env)
	if err != nil {
		return nil, nil, err
	}

	// 4. Evaluate formula truth on every cell
	var satisfiedCells []CadCell
	allSatisfied := true

	for i := range cells {
		sat, err := evaluateFormulaOnCell(formula, &cells[i], vars, env)
		if err != nil {
			return nil, nil, err
		}
		cells[i].Satisfied = sat
		if sat {
			satisfiedCells = append(satisfiedCells, cells[i])
		} else {
			allSatisfied = false
		}
	}

	// 5. Solution Reconstruction
	// Case A: UNSAT (Empty solution set)
	if len(satisfiedCells) == 0 {
		return &VarNode{Name: "false"}, satisfiedCells, nil
	}

	// Case B: TAUTOLOGY (Entire space R^n satisfies formula)
	if allSatisfied {
		return &VarNode{Name: "true"}, satisfiedCells, nil
	}

	// Case C: 1D Univariate RelOp interval reconstruction
	if len(vars) == 1 {
		if relOp, ok := formula.(*RelOpNode); ok && len(polys) == 1 {
			if p, ok := extractPoly(polys[0], vars[0]); ok && isRationalPoly(p) {
				_, roots, err := decompose1DCADInternal([]*univariatePoly{trimPoly(p)}, vars[0], env)
				if err == nil {
					intervals, err := reconstruct1DIntervalsFromCells(cells, roots, trimPoly(p), relOp.Op)
					if err == nil {
						return intervals, satisfiedCells, nil
					}
				}
			}
		}
	}

	// Case D: Multivariate Solution Boundary Formula Reconstruction (Phase 3)
	caf, err := ConstructCylindricalAlgebraicFormula(satisfiedCells, vars)
	if err == nil && caf != nil {
		simplified, errSimp := SimplifyCylindricalFormula(caf)
		if errSimp == nil && simplified != nil {
			return simplified, satisfiedCells, nil
		}
		return caf, satisfiedCells, nil
	}

	var samples []Node
	for _, sc := range satisfiedCells {
		samples = append(samples, &ListNode{Elements: sc.SamplePoint})
	}
	return &ListNode{Elements: samples}, satisfiedCells, nil
}
