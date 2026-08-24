package domain

import "time"

// OrderStatus tracks an order through fulfilment.
type OrderStatus int

const (
	OrderPending OrderStatus = iota // awaiting assignment
	OrderAssigned
	OrderPicking
	OrderInTransit
	OrderDelivered
	OrderDropped // no feasible candidate before the deadline
)

var orderStatusNames = map[OrderStatus]string{
	OrderPending:   "pending",
	OrderAssigned:  "assigned",
	OrderPicking:   "picking",
	OrderInTransit: "in_transit",
	OrderDelivered: "delivered",
	OrderDropped:   "dropped",
}

func (s OrderStatus) String() string {
	if n, ok := orderStatusNames[s]; ok {
		return n
	}
	return "unknown"
}

func (s OrderStatus) MarshalJSON() ([]byte, error) {
	return []byte(`"` + s.String() + `"`), nil
}

// Category groups SKUs. Only Ambient is enforced today; the cold classes exist
// so the cold-chain constraint can be added without reshaping the model.
type Category string

const (
	CatAmbient Category = "ambient"
	CatChilled Category = "chilled"
	CatFrozen  Category = "frozen"
)

// OrderLine is one SKU and quantity in a basket.
type OrderLine struct {
	SKU      string   `json:"sku"`
	Qty      int      `json:"qty"`
	Category Category `json:"category"`
}

// Payment method labels for Order.PaymentMethod.
const (
	PaymentOnlinePaid = "online_paid" // already paid, courier collects nothing
	PaymentCODCard    = "cod_card"    // courier must bring a POS terminal
	PaymentCODCash    = "cod_cash"    // courier must bring change
)

// Order is a customer basket to be picked at a branch and delivered.
type Order struct {
	ID     string      `json:"id"`
	Dest   Point       `json:"dest"`
	Lines  []OrderLine `json:"lines"`
	Status OrderStatus `json:"status"`

	PlacedAt time.Time `json:"placedAt"`

	// PromiseBy is the SLA shown to the customer. Every penalty term is
	// measured against it, so it must be set at creation.
	PromiseBy time.Time `json:"promiseBy"`

	// Filled in as fulfilment progresses; zero until then.
	AssignedAt  time.Time `json:"assignedAt,omitempty"`
	PickedUpAt  time.Time `json:"pickedUpAt,omitempty"`
	DeliveredAt time.Time `json:"deliveredAt,omitempty"`

	BranchID  string `json:"branchId,omitempty"`
	CourierID string `json:"courierId,omitempty"`

	// DropReason distinguishes an order no branch could ever fulfil from one the
	// dispatcher simply failed to reach in time. Without the distinction a data
	// limitation reads as a policy failure.
	DropReason string `json:"dropReason,omitempty"`

	// --- courier-panel flavour fields ---------------------------------------
	//
	// These four exist purely so the courier-facing panel has something
	// concrete to show for "what does a real delivery brief look like" -- none
	// of them are measured, none feed the cost model, and no dispatch decision
	// reads them. They are drawn from an INDEPENDENT random stream (see
	// sim.Demand's flavor field), deliberately separate from the stream that
	// drives Dest/Lines/PromiseBy: mixing them would perturb the order stream
	// every measured finding in this project is computed against, for a purely
	// cosmetic reason. See TestPolicyDoesNotPerturbDemand for the existing
	// version of that guarantee this follows the same reasoning as.

	// DeliveryNote is a courier instruction like "zili çalmayın, bebek uyuyor" --
	// synthetic flavour text, not a real customer's request.
	DeliveryNote string `json:"deliveryNote,omitempty"`

	// AddressDetail is synthetic floor/apartment/doorbell/site-entry-code text.
	// It has NO connection to any real geocoded address: Dest is a randomly
	// sampled point inside a demand zone (see data/demand_zones.json), not a
	// real street address, and this field must never be read as one.
	AddressDetail string `json:"addressDetail,omitempty"`

	// PaymentMethod is how the order is settled: "online_paid", "cod_card", or
	// "cod_cash". TotalTRY is the basket total behind it, priced from
	// data/skus.json's synthetic priceTry field (see that file's _priceNote).
	PaymentMethod string  `json:"paymentMethod,omitempty"`
	TotalTRY      float64 `json:"totalTry,omitempty"`
}

// ItemCount is the total units in the basket; it drives picking time.
func (o Order) ItemCount() int {
	n := 0
	for _, l := range o.Lines {
		n += l.Qty
	}
	return n
}

// ColdTier is how strict a basket's temperature handling must be.
//
// Chilled and frozen are kept apart deliberately. Milk and eggs are in most
// grocery baskets and tolerate a long ride; ice cream is in a minority of them
// and does not. Collapsing the two would make a cold-chain constraint bind on
// nearly every order, which is both unrealistic and useless as a constraint.
type ColdTier int

const (
	ColdNone ColdTier = iota
	ColdChilled
	ColdFrozen
)

var coldTierNames = map[ColdTier]string{
	ColdNone: "none", ColdChilled: "chilled", ColdFrozen: "frozen",
}

func (c ColdTier) String() string { return coldTierNames[c] }

func (c ColdTier) MarshalJSON() ([]byte, error) {
	return []byte(`"` + c.String() + `"`), nil
}

// CanHold reports whether a branch with this capability can handle a basket of
// tier want. The constants are ordered none < chilled < frozen, so a freezer
// branch also handles chilled and ambient.
func (c ColdTier) CanHold(want ColdTier) bool { return c >= want }

// coldTierFromString parses a seed-file value. Unknown values are rejected
// rather than defaulted, because silently defaulting to ColdNone would strip
// every branch of its freezers and make the constraint reject everything.
func ColdTierFromString(s string) (ColdTier, bool) {
	switch s {
	case "none", "ambient":
		return ColdNone, true
	case "chilled":
		return ColdChilled, true
	case "frozen":
		return ColdFrozen, true
	}
	return ColdNone, false
}

// ColdTier returns the strictest temperature class in the basket.
func (o Order) ColdTier() ColdTier {
	tier := ColdNone
	for _, l := range o.Lines {
		switch l.Category {
		case CatFrozen:
			return ColdFrozen // strictest, cannot be beaten
		case CatChilled:
			tier = ColdChilled
		}
	}
	return tier
}

// SKUs returns the distinct SKUs in the basket.
func (o Order) SKUs() []string {
	seen := make(map[string]struct{}, len(o.Lines))
	out := make([]string, 0, len(o.Lines))
	for _, l := range o.Lines {
		if _, ok := seen[l.SKU]; ok {
			continue
		}
		seen[l.SKU] = struct{}{}
		out = append(out, l.SKU)
	}
	return out
}

// OnTime reports whether a delivered order met its promise.
func (o Order) OnTime() bool {
	return o.Status == OrderDelivered && !o.DeliveredAt.After(o.PromiseBy)
}
