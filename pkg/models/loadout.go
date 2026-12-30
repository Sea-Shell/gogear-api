package models

// ClosedPlace names a closed place of a loadout for the loadout summary. Name
// is the bag's gear name, "Worn" or "Last minute".
type ClosedPlace struct {
	PlaceID   int64  `json:"place_id"`
	PlaceKind string `json:"place_kind"`
	Name      string `json:"name"`
}

// Loadout represents a user gear grouping. TotalWeight is the on-your-back
// weight in grams, an exact integer that can exceed 64 bits (see WeightTotal);
// the counts and closed places summarize the loadout without
// reading its items (BR-029 AC-4). ItemCount counts item rows, not quantities.
type Loadout struct {
	LoadoutID          *int64 `json:"loadout_id" db:"loadoutId"`
	UserID             int64  `json:"user_id" db:"userId"`
	LoadoutName        string `json:"loadout_name" db:"loadoutName"`
	LoadoutDescription string `json:"loadout_description" db:"loadoutDescription"`
	LoadoutIsPublic    bool   `json:"loadout_is_public" db:"loadoutIsPublic"`
	LoadoutSlug        string `json:"loadout_slug" db:"loadoutSlug"`
	// TotalWeight is the on-your-back weight in grams: an exact JSON integer
	// that can exceed 2^63-1, never quoted or fractional. JavaScript's
	// JSON.parse rounds an integer above 2^53.
	TotalWeight WeightTotal `json:"total_weight" swaggertype:"integer"`
	ItemCount   int64       `json:"item_count"`
	TickedCount int64       `json:"ticked_count"`
	BagCount    int64       `json:"bag_count"`
	// ClosedPlaces is never nil: it encodes as [] when no place is closed.
	ClosedPlaces []ClosedPlace `json:"closed_places"`
	// Stage is "planning", "packing" or "done" (BR-028). DoneAt is when the
	// loadout was last set to done, and null unless Stage is "done". StartDate
	// and EndDate are calendar dates (YYYY-MM-DD) and WeightGoal is the target
	// on-your-back weight in grams; each is null when not set.
	Stage      string  `json:"stage" enums:"planning,packing,done"`
	DoneAt     *string `json:"done_at"`
	StartDate  *string `json:"start_date"`
	EndDate    *string `json:"end_date"`
	WeightGoal *int64  `json:"weight_goal"`
	CreatedAt  string  `json:"created_at" db:"createdAt"`
	UpdatedAt  string  `json:"updated_at" db:"updatedAt"`
}

// LoadoutFull is the whole board of one loadout, read from one transaction
// (ARS-001 section 3). Places are ordered Worn, Last minute, then bags by
// position; items by loadout_item_id.
type LoadoutFull struct {
	Loadout Loadout        `json:"loadout"`
	Places  []LoadoutPlace `json:"places"`
	Items   []LoadoutItem  `json:"items"`
	// ProgressFence is 1 when this build enforces the ordering fence on the tick
	// and close routes (ADR-007). A client uses the fence only for exactly 1.
	ProgressFence int `json:"progress_fence" example:"1"`
	// ProgressFenceFormats lists the fenced body formats this build accepts
	// (ascending): 1 is ticked/closed with client_id and client_seq, 2 is value
	// with client_id and client_seq. A client sends format 2 only when it lists 2.
	ProgressFenceFormats []int `json:"progress_fence_formats" example:"1,2"`
}

// LoadoutNoID is used for creating new loadouts. A new loadout is always in
// stage planning, so the body has no stage (one named "planning" is accepted,
// any other is 400). The optional dates and goal follow BR-028 AC-4.
type LoadoutNoID struct {
	UserID             int64   `json:"user_id" db:"userId"`
	LoadoutName        string  `json:"loadout_name" db:"loadoutName"`
	LoadoutDescription string  `json:"loadout_description" db:"loadoutDescription"`
	LoadoutIsPublic    bool    `json:"loadout_is_public" db:"loadoutIsPublic"`
	LoadoutSlug        string  `json:"loadout_slug" db:"loadoutSlug"`
	StartDate          *string `json:"start_date,omitempty" format:"date"`
	EndDate            *string `json:"end_date,omitempty" format:"date"`
	WeightGoal         *int64  `json:"weight_goal,omitempty" minimum:"1"`
}

// LoadoutUpdate carries updatable fields with the ID for WHERE clause. Absent
// fields keep their value. start_date, end_date and weight_goal are clearable:
// null removes the stored value. stage is one of planning, packing and done
// and can change from any value to any other (BR-028 AC-2).
type LoadoutUpdate struct {
	LoadoutID          int64   `json:"loadout_id" db:"loadoutId"`
	LoadoutName        string  `json:"loadout_name" db:"loadoutName"`
	LoadoutDescription string  `json:"loadout_description" db:"loadoutDescription"`
	LoadoutIsPublic    bool    `json:"loadout_is_public" db:"loadoutIsPublic"`
	LoadoutSlug        string  `json:"loadout_slug" db:"loadoutSlug"`
	Stage              *string `json:"stage,omitempty" enums:"planning,packing,done"`
	StartDate          *string `json:"start_date,omitempty" format:"date"`
	EndDate            *string `json:"end_date,omitempty" format:"date"`
	WeightGoal         *int64  `json:"weight_goal,omitempty" minimum:"1"`
}

// LoadoutCopyRequest is the body of the copy request (BR-031). All three
// fields are required: the caller states each option, and an absent or null
// one is refused with 400. The name follows the same rules as loadout insert.
type LoadoutCopyRequest struct {
	LoadoutName string `json:"loadout_name" validate:"required"`
	// CopyPlaces copies Last minute, the bags with their nesting and order, and
	// each item's place. Off: the copy has no bags, no Last minute and no item
	// has a place.
	CopyPlaces bool `json:"copy_places" validate:"required"`
	// CopyNotesAndGoal copies the loadout description, the weight goal and each
	// item's notes. Off: none of them.
	CopyNotesAndGoal bool `json:"copy_notes_and_goal" validate:"required"`
}

// LoadoutLeftOutItem names a source item the copy did not take because its
// registration no longer exists (BR-031 AC-2).
type LoadoutLeftOutItem struct {
	LoadoutItemID int64  `json:"loadout_item_id"`
	GearName      string `json:"gear_name"`
}

// LoadoutCopyResult is the response of a successful copy: the new loadout and
// the source items it left out. LeftOut is never nil: it encodes as [] when
// nothing was left out.
type LoadoutCopyResult struct {
	Loadout Loadout              `json:"loadout"`
	LeftOut []LoadoutLeftOutItem `json:"left_out"`
}

// LoadoutPublic is the public-facing response (no userId).
type LoadoutPublic struct {
	LoadoutID          int64  `json:"loadout_id" db:"loadoutId"`
	LoadoutName        string `json:"loadout_name" db:"loadoutName"`
	LoadoutDescription string `json:"loadout_description" db:"loadoutDescription"`
	LoadoutSlug        string `json:"loadout_slug" db:"loadoutSlug"`
	// TotalWeight is the on-your-back weight in grams: an exact JSON integer
	// that can exceed 2^63-1, never quoted or fractional. JavaScript's
	// JSON.parse rounds an integer above 2^53.
	TotalWeight WeightTotal `json:"total_weight" swaggertype:"integer"`
	CreatedAt   string      `json:"created_at" db:"createdAt"`
	UpdatedAt   string      `json:"updated_at" db:"updatedAt"`
}

// LoadoutItem represents a single item within a loadout (ARS-001 section 3,
// milestone A). A registration-backed item names the owner's registration; a
// detached item (registration_exists = false) is a legacy item that reads its
// gear live, or a snapshot kept after its registration was deleted.
type LoadoutItem struct {
	LoadoutItemID *int64 `json:"loadout_item_id" db:"loadoutItemId"`
	LoadoutID     int64  `json:"loadout_id" db:"loadoutId"`
	// GearID is read-only: the registration's gear, else the detached gear. It
	// is null only for a deleted registration whose gear was already missing.
	GearID                 *int64  `json:"gear_id" db:"gearId"`
	Quantity               int64   `json:"quantity" db:"quantity"`
	Notes                  string  `json:"notes" db:"notes"`
	UsergearRegistrationID *int64  `json:"usergear_registration_id" db:"registrationId"`
	RegistrationExists     bool    `json:"registration_exists"`
	DetachedReason         *string `json:"detached_reason" db:"detachedReason"`
	// Names are read live from the current gear, except for an item whose
	// registration was deleted: its gear_name is the snapshot and the other
	// names are null.
	GearName        string  `json:"gear_name"`
	ManufactureName *string `json:"manufacture_name"`
	CategoryName    *string `json:"category_name"`
	TopCategoryName *string `json:"top_category_name"`
	PlaceID         *int64  `json:"place_id" db:"placeId"`
	Ticked          bool    `json:"ticked" db:"ticked"`
	CatalogWeight   *int64  `json:"catalog_weight"`
	UnitWeight      *int64  `json:"unit_weight"`
	WeightSource    string  `json:"weight_source"`
	// The registration's own weight and count, read live (BR-026, BR-036). All
	// three are null for an item with no registration (legacy or deleted): it
	// reports only unit_weight and weight_source, as they were or as the
	// catalog has them.
	MeasuredWeight       *int64  `json:"measured_weight"`
	MeasuredWeightSource *string `json:"measured_weight_source"`
	ClosetCount          *int64  `json:"closet_count"`
	// The gear's state for the owner (ARS-001 section 3), read live. It is
	// null for an item whose registration was deleted when the gear it names
	// no longer exists or is not the owner's to see (a historical snapshot);
	// an item that still names the owner's visible gear reports it.
	// GearStateReason is the decline reason, null unless the state is
	// "not_approved".
	GearCatalogState *string `json:"gear_catalog_state" enums:"approved,private,waiting,not_approved"`
	GearStateReason  *string `json:"gear_state_reason"`
	// Consumable is this item's role in this loadout (food, water or fuel,
	// BR-027). It belongs to the item, not to its registration.
	Consumable bool `json:"consumable" db:"consumable"`
}

// LoadoutItemNoID is used for adding an item to a loadout. Send
// usergear_registration_id; gear_id alone is the deprecated legacy path
// (ADR-004 D-2) and is refused together with usergear_registration_id.
type LoadoutItemNoID struct {
	LoadoutID              int64  `json:"loadout_id,omitempty" db:"loadoutId"`
	UsergearRegistrationID *int64 `json:"usergear_registration_id,omitempty"`
	GearID                 *int64 `json:"gear_id,omitempty" db:"gearId"`
	Quantity               int64  `json:"quantity" db:"quantity"`
	Notes                  string `json:"notes" db:"notes"`
	PlaceID                *int64 `json:"place_id,omitempty"`
	Consumable             *bool  `json:"consumable,omitempty"`
}

// LoadoutItemUpdate carries updatable fields with the ID for WHERE clause.
// place_id is clearable: absent keeps the place, null removes it. consumable
// is true or false; absent or null keeps it.
type LoadoutItemUpdate struct {
	LoadoutItemID int64  `json:"loadout_item_id" db:"loadoutItemId"`
	Quantity      int64  `json:"quantity" db:"quantity"`
	Notes         string `json:"notes" db:"notes"`
	PlaceID       *int64 `json:"place_id,omitempty"`
	Consumable    *bool  `json:"consumable,omitempty"`
}

// LoadoutItemTick is the body of the tick request. client_id and client_seq
// are the optional ordering fence (ADR-007): both or neither. Fenced body
// format 2 sends the value as value instead of ticked and requires the pair;
// a body with value and any case of ticked is refused.
type LoadoutItemTick struct {
	Ticked    bool    `json:"ticked"`
	Value     *bool   `json:"value,omitempty"`
	ClientID  *string `json:"client_id,omitempty" minLength:"16" maxLength:"64"`
	ClientSeq *int64  `json:"client_seq,omitempty" minimum:"1" maximum:"9007199254740991"`
}

// LoadoutItemTickResult is the response of the tick request. client_seq is the
// echo of a fenced request and is absent for an unfenced one.
type LoadoutItemTickResult struct {
	LoadoutItemID int64  `json:"loadout_item_id"`
	Ticked        bool   `json:"ticked"`
	ClientSeq     *int64 `json:"client_seq,omitempty"`
}

// LoadoutItemPublic is an item of a public loadout.
type LoadoutItemPublic struct {
	LoadoutItemID *int64 `json:"loadout_item_id"`
	LoadoutID     int64  `json:"loadout_id"`
	GearID        int64  `json:"gear_id"`
	Quantity      int64  `json:"quantity"`
	Notes         string `json:"notes"`
	GearName      string `json:"gear_name"`
}
