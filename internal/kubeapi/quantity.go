package kubeapi

import (
	"fmt"
	"math/big"
	"strings"
)

// quantitySuffixes are the suffixes a Kubernetes quantity may carry, as the
// multiplier each stands for: binary (Ki to Ei) and decimal (n to E).
var quantitySuffixes = map[string]*big.Rat{
	"n": big.NewRat(1, 1_000_000_000), "u": big.NewRat(1, 1_000_000), "m": big.NewRat(1, 1000), "": big.NewRat(1, 1),
	"k": pow(10, 3), "M": pow(10, 6), "G": pow(10, 9), "T": pow(10, 12), "P": pow(10, 15), "E": pow(10, 18),
	"Ki": pow(2, 10), "Mi": pow(2, 20), "Gi": pow(2, 30), "Ti": pow(2, 40), "Pi": pow(2, 50), "Ei": pow(2, 60),
}

func pow(base, exp int64) *big.Rat {
	return new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(base), big.NewInt(exp), nil))
}

// ParseQuantity reads a Kubernetes quantity ("250m", "1200000n", "300Mi",
// "1.5", "2e3") times scale, rounded down: scale 1000 reads CPU in millicores,
// scale 1 memory in bytes. A negative quantity, or one past an int64 once
// scaled, is refused.
func ParseQuantity(q string, scale int64) (int64, error) {
	number, suffix := q, ""
	if i := strings.IndexFunc(q, func(r rune) bool {
		return (r < '0' || r > '9') && r != '.' && r != '+'
	}); i >= 0 {
		number, suffix = q[:i], q[i:]
	}
	multiplier, ok := quantitySuffixes[suffix]
	if !ok && (strings.HasPrefix(suffix, "e") || strings.HasPrefix(suffix, "E")) {
		exp, valid := new(big.Int).SetString(strings.TrimPrefix(suffix[1:], "+"), 10)
		if valid && exp.IsInt64() && exp.Int64() >= -18 && exp.Int64() <= 18 {
			multiplier, ok = pow(10, exp.Int64()), true
			if exp.Int64() < 0 {
				multiplier = new(big.Rat).Inv(pow(10, -exp.Int64()))
			}
		}
	}
	value, valid := new(big.Rat).SetString(number)
	if !ok || !valid || number == "" || value.Sign() < 0 {
		return 0, fmt.Errorf("kubeapi: %q is not a quantity this client reads", q)
	}
	value.Mul(value, multiplier).Mul(value, big.NewRat(scale, 1))
	floor := new(big.Int).Quo(value.Num(), value.Denom())
	if !floor.IsInt64() {
		return 0, fmt.Errorf("kubeapi: the quantity %q is past what this client counts", q)
	}
	return floor.Int64(), nil
}
