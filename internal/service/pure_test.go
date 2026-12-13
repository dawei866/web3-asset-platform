package service

import (
	"testing"

	"github.com/shopspring/decimal"

	"web3-asset-platform/internal/model"
)

// reconciliation result determination: equal / one-sided / amounts not match
func TestCompareBalance(t *testing.T) {
	cases := []struct {
		chain, ledger decimal.Decimal
		want          string
	}{
		{decimal.NewFromInt(100), decimal.NewFromInt(100), model.CheckResultEqual},
		{decimal.Zero, decimal.Zero, model.CheckResultEqual},
		{decimal.Zero, decimal.NewFromInt(100), model.CheckResultSideAccount},
		{decimal.NewFromInt(100), decimal.Zero, model.CheckResultSideAccount},
		{decimal.NewFromInt(100), decimal.NewFromInt(90), model.CheckResultAmountNotMatch},
		{decimal.NewFromFloat(0.1), decimal.NewFromFloat(0.100), model.CheckResultEqual}, // precision independent
	}
	for _, c := range cases {
		if got := compareBalance(c.chain, c.ledger); got != c.want {
			t.Errorf("compare(%s,%s) expected %s, got %s", c.chain, c.ledger, c.want, got)
		}
	}
}

// business amount → smallest on-chain unit (6 decimals)
func TestToRawAmount(t *testing.T) {
	w := NewWithdrawService(nil, nil, nil, nil, nil, 1, 6)
	cases := []struct {
		in   string
		want string
	}{
		{"1", "1000000"},
		{"1.5", "1500000"},
		{"123456.789456", "123456789456"},
		{"0.000001", "1"},
	}
	for _, c := range cases {
		v, _ := decimal.NewFromString(c.in)
		if got := w.ToRawAmount(v).String(); got != c.want {
			t.Errorf("ToRawAmount(%s) expected %s, got %s", c.in, c.want, got)
		}
	}
}
