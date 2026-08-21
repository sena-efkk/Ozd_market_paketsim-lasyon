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
