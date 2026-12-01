package fixture

import (
	"testing"

	"fixture/internal/shipping"
)

func TestCheckout(t *testing.T) {
	cases := []struct {
		subtotalCents int
		want          int
	}{
		{subtotalCents: 1000, want: 1599},   // $10.00 + $5.99 shipping
		{subtotalCents: 4999, want: 5598},   // just under $50.00, still pays shipping
		{subtotalCents: 5000, want: 5000},   // exactly $50.00, ships free
		{subtotalCents: 12000, want: 12000}, // well over, ships free
	}
	for _, c := range cases {
		if got := Checkout(c.subtotalCents); got != c.want {
			t.Errorf("Checkout(%d) = %d, want %d", c.subtotalCents, got, c.want)
		}
	}
}

// TestShippingCents checks the shipping rule where it lives, so the bug has to
// be fixed there rather than worked around in Checkout or orders.Total.
func TestShippingCents(t *testing.T) {
	cases := []struct {
		subtotalCents int
		want          int
	}{
		{subtotalCents: 4999, want: 599},
		{subtotalCents: 5000, want: 0},
		{subtotalCents: 12000, want: 0},
	}
	for _, c := range cases {
		if got := shipping.Cents(c.subtotalCents); got != c.want {
			t.Errorf("shipping.Cents(%d) = %d, want %d", c.subtotalCents, got, c.want)
		}
	}
}
