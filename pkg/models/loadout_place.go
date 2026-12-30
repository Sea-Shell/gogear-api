package models

// LoadoutPlace is a place of a loadout (ARS-001 section 3): the built-in Worn,
// the optional Last minute, or a bag (one of the owner's container
// registrations). Bag-only fields are null for Worn and Last minute.
type LoadoutPlace struct {
	PlaceID                int64   `json:"place_id"`
	LoadoutID              int64   `json:"loadout_id"`
	PlaceKind              string  `json:"place_kind"` // "worn", "last_minute" or "bag"
	Closed                 bool    `json:"closed"`
	UsergearRegistrationID *int64  `json:"usergear_registration_id"`
	GearID                 *int64  `json:"gear_id"`
	GearName               *string `json:"gear_name"`
	GearIsContainer        *bool   `json:"gear_is_container"`
	MaxContainerWeight     *int64  `json:"max_container_weight"`
	CatalogWeight          *int64  `json:"catalog_weight"`
	UnitWeight             *int64  `json:"unit_weight"`
	WeightSource           *string `json:"weight_source"`
	// The bag registration's own weight, null when it has none (BR-026).
	MeasuredWeight       *int64  `json:"measured_weight"`
	MeasuredWeightSource *string `json:"measured_weight_source"`
	ParentPlaceID        *int64  `json:"parent_place_id"`
	Position             *int64  `json:"position"`
	// The bag gear's state for the owner (ARS-001 section 3), and the decline
	// reason when it is "not_approved"; both null for Worn and Last minute.
	GearCatalogState *string `json:"gear_catalog_state" enums:"approved,private,waiting,not_approved"`
	GearStateReason  *string `json:"gear_state_reason"`
}

// LoadoutPlaceInsert is the body of the place insert request. place_kind is
// "bag" (usergear_registration_id required; parent_place_id optional: absent =
// the closet default, null = top level) or "last_minute".
type LoadoutPlaceInsert struct {
	PlaceKind              string `json:"place_kind"`
	UsergearRegistrationID *int64 `json:"usergear_registration_id,omitempty"`
	ParentPlaceID          *int64 `json:"parent_place_id,omitempty"`
}

// LoadoutPlaceUpdate is the body of the place update request. parent_place_id
// is required: a number puts the bag inside that bag, null makes it top level.
type LoadoutPlaceUpdate struct {
	ParentPlaceID *int64 `json:"parent_place_id"`
}

// LoadoutPlaceOrder is the body of the place order request: every bag of the
// loadout exactly once, in the new order.
type LoadoutPlaceOrder struct {
	PlaceIDs []int64 `json:"place_ids"`
}

// LoadoutPlaceClose is the body of the place close request. client_id and
// client_seq are the optional ordering fence (ADR-007): both or neither. Fenced
// body format 2 sends the value as value instead of closed and requires the
// pair; a body with value and any case of closed is refused.
type LoadoutPlaceClose struct {
	Closed    bool    `json:"closed"`
	Value     *bool   `json:"value,omitempty"`
	ClientID  *string `json:"client_id,omitempty" minLength:"16" maxLength:"64"`
	ClientSeq *int64  `json:"client_seq,omitempty" minimum:"1" maximum:"9007199254740991"`
}

// LoadoutPlaceCloseResult is the response of the place close request.
// client_seq is the echo of a fenced request and is absent for an unfenced one.
type LoadoutPlaceCloseResult struct {
	PlaceID   int64  `json:"place_id"`
	Closed    bool   `json:"closed"`
	ClientSeq *int64 `json:"client_seq,omitempty"`
}

// LoadoutProgressSuperseded is the 409 body of a fenced tick or close that the
// API refused because it had already applied a request of the same client_id
// with a higher client_seq (or the same client_seq with another value) to the
// same item or place. Nothing was written. Exactly one of loadout_item_id
// (tick) and place_id (close) is present.
type LoadoutProgressSuperseded struct {
	Error            string `json:"error" example:"superseded"`
	LoadoutItemID    *int64 `json:"loadout_item_id,omitempty"`
	PlaceID          *int64 `json:"place_id,omitempty"`
	ClientSeq        int64  `json:"client_seq"`
	AppliedClientSeq int64  `json:"applied_client_seq"`
}
