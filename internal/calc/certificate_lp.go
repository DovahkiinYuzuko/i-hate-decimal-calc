package calc

import (
	"fmt"
	"math/big"
)

// CertDomainLP identifies linear programming optimization certificates.
const CertDomainLP CertificateDomain = "lp"

// LPCertificate represents a formal Farkas / strong-duality certificate for LP optimization.
type LPCertificate struct {
	BaseCertificate
	OriginalExpr   Node
	SolutionNode   Node
	ObjectiveSense string
	OptimalValue   *big.Rat
	DualObjValue   *big.Rat
	Status         string
	PrimalVarNames []string
	PrimalVals     []*big.Rat
}

// NewLPCertificate constructs a verified LP certificate with non-empty EquationStr and ResidualNode.
func NewLPCertificate(
	origExpr Node,
	solNode Node,
	sense string,
	optVal *big.Rat,
	dualVal *big.Rat,
	status string,
	varNames []string,
	primalVals []*big.Rat,
	isVerified bool,
	details string,
) *LPCertificate {
	eqStr := "LP optimality holds"
	if origExpr != nil && solNode != nil {
		eqStr = fmt.Sprintf("%s == %s", origExpr.String(), solNode.String())
	}
	resNode := Node(mustRational(0, 1))
	if optVal != nil && dualVal != nil {
		diff := new(big.Rat).Sub(optVal, dualVal)
		resNode = &RationalNode{Val: diff}
	}
	return &LPCertificate{
		BaseCertificate: BaseCertificate{
			DomainVal:    CertDomainLP,
			Verified:     isVerified,
			ResidualNode: resNode,
			DetailsMsg:   details,
			EquationStr:  eqStr,
		},
		OriginalExpr:   origExpr,
		SolutionNode:   solNode,
		ObjectiveSense: sense,
		OptimalValue:   optVal,
		DualObjValue:   dualVal,
		Status:         status,
		PrimalVarNames: varNames,
		PrimalVals:     primalVals,
	}
}
