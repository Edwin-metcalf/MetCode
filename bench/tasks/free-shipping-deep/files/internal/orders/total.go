package orders

import "fixture/internal/shipping"

// Total is the subtotal plus shipping, in cents.
func Total(subtotalCents int) int {
	return subtotalCents + shipping.Cents(subtotalCents)
}
