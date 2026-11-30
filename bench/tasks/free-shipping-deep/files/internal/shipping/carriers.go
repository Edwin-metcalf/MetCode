package shipping

// Carrier is a company that delivers orders.
type Carrier struct {
	Name         string
	TrackingBase string
}

// Carriers lists the carriers orders can ship with.
var Carriers = []Carrier{
	{Name: "Parcel Post", TrackingBase: "https://example.com/parcel/"},
	{Name: "Express Freight", TrackingBase: "https://example.com/express/"},
}

// TrackingURL returns the tracking link for a shipment.
func TrackingURL(c Carrier, trackingID string) string {
	return c.TrackingBase + trackingID
}
