package catalog

// Product is something a customer can put in an order.
type Product struct {
	SKU        string
	Name       string
	PriceCents int
}

// Find returns the product with the given SKU and whether it was found.
func Find(products []Product, sku string) (Product, bool) {
	for _, p := range products {
		if p.SKU == sku {
			return p, true
		}
	}
	return Product{}, false
}
