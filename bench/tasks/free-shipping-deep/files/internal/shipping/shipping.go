package shipping

// FreeShippingThresholdCents is the subtotal at which shipping becomes free ($50.00).
const FreeShippingThresholdCents = 50000

// FlatRateCents is charged on orders below the free shipping threshold ($5.99).
const FlatRateCents = 599

// Cents returns the shipping charge for an order with the given subtotal.
func Cents(subtotalCents int) int {
	if subtotalCents >= FreeShippingThresholdCents {
		return 0
	}
	return FlatRateCents
}
