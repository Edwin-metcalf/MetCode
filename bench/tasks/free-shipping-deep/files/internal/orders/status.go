package orders

// Status is where an order is in fulfillment.
type Status int

const (
	Pending Status = iota
	Packed
	Shipped
	Delivered
)

func (s Status) String() string {
	switch s {
	case Pending:
		return "pending"
	case Packed:
		return "packed"
	case Shipped:
		return "shipped"
	case Delivered:
		return "delivered"
	}
	return "unknown"
}
