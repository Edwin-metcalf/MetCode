package fixture

import "testing"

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
