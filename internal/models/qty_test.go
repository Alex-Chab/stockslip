package models

import (
	"encoding/json"
	"math/big"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestQtyParseAndFormat(t *testing.T) {
	for in, want := range map[string]string{
		"0": "0", "12": "12", "-3": "-3", "1.5": "1.5", "1,5": "1.5", ".25": "0.25", "7.": "7",
		"0.001": "0.001", "-0.125": "-0.125", "2.500000": "2.5", " 4 ": "4", "0.000": "0", "99999999999.999": "99999999999.999",
	} {
		q, err := ParseQty(in)
		if err != nil || q.String() != want {
			t.Errorf("ParseQty(%q) = %v, %v; want %s", in, q, err, want)
		}
	}
	for _, in := range []string{"", "-", ".", "abc", "1.2345", "1e3", "1.2.3", "1 000", "100000000000", "NaN", "--1"} {
		if q, err := ParseQty(in); err == nil {
			t.Errorf("ParseQty(%q) = %v, want an error", in, q)
		}
	}
}

func TestQtyArithmeticAndJSON(t *testing.T) {
	// Exact: 0.1 + 0.2 is 0.3.
	a, _ := ParseQty("0.1")
	b, _ := ParseQty("0.2")
	if (a + b).String() != "0.3" {
		t.Errorf("0.1+0.2 = %v", a+b)
	}
	half, _ := ParseQty("0.5")
	if half.Float() != 0.5 {
		t.Errorf("Float = %v", half.Float())
	}
	if got := WholeQty(3).Times(half).String(); got != "1.5" {
		t.Errorf("3 x 0.5 = %s", got)
	}
	if got := Qty(1).Times(half); got != 1 {
		t.Errorf("rounding half up: %d", got)
	}
	var v struct {
		A Qty  `json:"a"`
		B Qty  `json:"b"`
		C *Qty `json:"c"`
	}
	if err := json.Unmarshal([]byte(`{"a":1.25,"b":"3"}`), &v); err != nil || v.A != 1250 || v.B != WholeQty(3) || v.C != nil {
		t.Fatalf("unmarshal: %+v %v", v, err)
	}
	out, _ := json.Marshal(v)
	if string(out) != `{"a":1.25,"b":3,"c":null}` {
		t.Errorf("marshal = %s", out)
	}
	if err := json.Unmarshal([]byte(`{"a":1.23456}`), &v); err == nil {
		t.Error("too many decimals must be rejected")
	}
}

func TestQtyDatabaseConversion(t *testing.T) {
	var q Qty
	for _, c := range []struct {
		n    pgtype.Numeric
		want string
	}{
		{pgtype.Numeric{Int: big.NewInt(1500), Exp: -3, Valid: true}, "1.5"},
		{pgtype.Numeric{Int: big.NewInt(12), Exp: 0, Valid: true}, "12"},
		{pgtype.Numeric{Int: big.NewInt(4), Exp: 2, Valid: true}, "400"},
		{pgtype.Numeric{Int: big.NewInt(25000), Exp: -4, Valid: true}, "2.5"},
		{pgtype.Numeric{}, "0"},
	} {
		if err := q.ScanNumeric(c.n); err != nil || q.String() != c.want {
			t.Errorf("ScanNumeric(%+v) = %v %v, want %s", c.n, q, err, c.want)
		}
	}
	if err := q.ScanNumeric(pgtype.Numeric{Int: big.NewInt(1), Exp: -4, Valid: true}); err == nil {
		t.Error("0.0001 must not be truncated")
	}
	if err := q.ScanInt64(pgtype.Int8{Int64: 5, Valid: true}); err != nil || q != WholeQty(5) {
		t.Errorf("an integer column must read as whole units, got %v", q)
	}
	n, _ := Qty(-125).NumericValue()
	if n.Int.Int64() != -125 || n.Exp != -3 || !n.Valid {
		t.Errorf("NumericValue = %+v", n)
	}
}
