package fixture

import "fixture/internal/orders"

// Checkout returns what the customer pays for an order, in cents.
func Checkout(subtotalCents int) int {
	return orders.Total(subtotalCents)
}
