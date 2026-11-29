package models

import (
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
)

// Qty is a stock quantity with exactly three decimal places, held as a count of
// thousandths so that sums stay exact. 1.5 kg is Qty(1500). The database
// column type is NUMERIC(14,3). Never convert with Qty(n); use WholeQty or
// ParseQty.
type Qty int64

const (
	qtyScale = 1000
	// qtyLimit is the largest value NUMERIC(14,3) holds, in thousandths.
	qtyLimit = 99_999_999_999_999
)

// WholeQty returns n whole units.
func WholeQty(n int) Qty { return Qty(n) * qtyScale }

// ParseQty reads a decimal such as "12", "-3", "1.5" or "1,5". More than three
// significant decimal places is an error, so stock is never silently rounded.
func ParseQty(s string) (Qty, error) {
	s = strings.TrimSpace(s)
	bad := fmt.Errorf("invalid quantity %q: use a number with at most 3 decimals", s)
	t := strings.Replace(s, ",", ".", 1)
	negative := strings.HasPrefix(t, "-")
	t = strings.TrimPrefix(strings.TrimPrefix(t, "-"), "+")
	whole, frac, _ := strings.Cut(t, ".")
	frac = strings.TrimRight(frac, "0")
	if whole+frac == "" && !strings.Contains(t, "0") {
		return 0, bad
	}
	if len(frac) > 3 || len(whole) > 11 || !digitsOnly(whole) || !digitsOnly(frac) {
		return 0, bad
	}
	n, err := strconv.ParseInt("0"+whole+frac+strings.Repeat("0", 3-len(frac)), 10, 64)
	if err != nil || n > qtyLimit {
		return 0, bad
	}
	if negative {
		n = -n
	}
	return Qty(n), nil
}

func digitsOnly(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) < 0
}

// String formats without trailing zeros: "12", "1.5", "-0.125".
func (q Qty) String() string {
	sign, n := "", int64(q)
	if n < 0 {
		sign, n = "-", -n
	}
	s := sign + strconv.FormatInt(n/qtyScale, 10)
	if f := n % qtyScale; f != 0 {
		s += "." + strings.TrimRight(fmt.Sprintf("%03d", f), "0")
	}
	return s
}

// Times multiplies two quantities (for example units scanned by units per
// pack), rounding half away from zero to three decimals.
func (q Qty) Times(other Qty) Qty {
	p := new(big.Int).Mul(big.NewInt(int64(q)), big.NewInt(int64(other)))
	half := big.NewInt(qtyScale / 2)
	if p.Sign() < 0 {
		half.Neg(half)
	}
	return Qty(p.Add(p, half).Quo(p, big.NewInt(qtyScale)).Int64())
}

// Float returns the quantity in units, for money arithmetic only.
func (q Qty) Float() float64 { return float64(q) / qtyScale }

// MarshalJSON writes a JSON number.
func (q Qty) MarshalJSON() ([]byte, error) { return []byte(q.String()), nil }

// UnmarshalJSON accepts a JSON number or a numeric string.
func (q *Qty) UnmarshalJSON(b []byte) error {
	s := string(b)
	if s == "null" {
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	v, err := ParseQty(s)
	if err != nil {
		return err
	}
	*q = v
	return nil
}

// NumericValue implements pgtype.NumericValuer.
func (q Qty) NumericValue() (pgtype.Numeric, error) {
	return pgtype.Numeric{Int: big.NewInt(int64(q)), Exp: -3, Valid: true}, nil
}

// ScanNumeric implements pgtype.NumericScanner.
func (q *Qty) ScanNumeric(v pgtype.Numeric) error {
	if !v.Valid {
		*q = 0
		return nil
	}
	if v.NaN || v.InfinityModifier != pgtype.Finite {
		return errors.New("quantity is not a finite number")
	}
	n := new(big.Int)
	if v.Int != nil {
		n.Set(v.Int)
	}
	if shift := int(v.Exp) + 3; shift >= 0 {
		n.Mul(n, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(shift)), nil))
	} else {
		var rem big.Int
		n.QuoRem(n, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-shift)), nil), &rem)
		if rem.Sign() != 0 {
			return errors.New("quantity has more than 3 decimals")
		}
	}
	if !n.IsInt64() {
		return errors.New("quantity out of range")
	}
	*q = Qty(n.Int64())
	return nil
}

// ScanInt64 implements pgtype.Int64Scanner, so a query that still returns an
// integer is read as whole units and not as thousandths.
func (q *Qty) ScanInt64(v pgtype.Int8) error {
	*q = Qty(v.Int64) * qtyScale
	return nil
}
