package domain

import "testing"

func TestNetworkPrices(t *testing.T) {
	for _, tc := range []struct {
		washes int
		month  int
		year   int
	}{
		{1, 1490, 14900},
		{2, 2280, 22800},
		{4, 3860, 38600},
	} {
		if got := NetworkPrice(tc.washes); got != tc.month {
			t.Fatalf("monthly price for %d washes: %d, want %d", tc.washes, got, tc.month)
		}
		month, err := NetworkInvoicePrice(tc.washes, NetworkMonth)
		if err != nil || month != tc.month {
			t.Fatalf("month invoice: %d %v", month, err)
		}
		year, err := NetworkInvoicePrice(tc.washes, NetworkYear)
		if err != nil || year != tc.year {
			t.Fatalf("year invoice: %d %v", year, err)
		}
	}
	if _, err := NetworkInvoicePrice(2, "ONE_TIME"); err == nil {
		t.Fatal("one-time payment period must be rejected")
	}
}

func TestNetworkActiveAt(t *testing.T) {
	legacy := WashNetwork{Active: true}
	if !legacy.ActiveAt(now) {
		t.Fatal("legacy network must remain active")
	}
	trial := WashNetwork{Active: true, ValidUntil: now + 30*DayMillis, BillingPeriod: NetworkTrial}
	if !trial.ActiveAt(now) || trial.ActiveAt(now+31*DayMillis) {
		t.Fatal("trial must be active only before its deadline")
	}
	cancelled := WashNetwork{Active: false, ValidUntil: now + 30*DayMillis}
	if cancelled.ActiveAt(now) {
		t.Fatal("cancelled network must be inactive")
	}
}
