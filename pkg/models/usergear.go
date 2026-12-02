package models

// UserGear represents the user's gear information.
type UserGear struct {
	UserGearRegistrationID *int64 `json:"usergear_registration_id" db:"user_gear_registrations.userGearRegistrationId"`
	UserGearGearID         int64  `json:"usergear_gear_id" db:"user_gear_registrations.gearId"`
	UserGearUserID         int64  `json:"usergear_user_id" db:"user_gear_registrations.userId"`
	MaxContainerWeight     *int32 `json:"max_container_weight" db:"user_gear_registrations.maxContainerWeight"`

	UserID       int64  `json:"user_id" db:"users.userId"`
	UserUsername string `json:"user_username" db:"users.userUsername"`
	UserName     string `json:"user_name" db:"users.userName"`

	GearID            int64  `json:"gear_id" db:"gear.gearId"`
	GearTopCategoryID int64  `json:"gear_top_category_id" db:"gear.gearTopCategoryId"`
	GearCategoryID    int64  `json:"gear_category_id" db:"gear.gearCategoryId"`
	GearManufactureID int64  `json:"gear_manufacture_id" db:"gear.gearManufactureId"`
	GearName          string `json:"gear_name" db:"gear.gearName"`
	GearWeight        *int32 `json:"gear_weight" db:"gear.gearWeight"`
	GearHeight        int32  `json:"gear_height" db:"gear.gearHeight"`
	GearLength        int32  `json:"gear_length" db:"gear.gearLength"`
	GearWidth         int32  `json:"gear_width" db:"gear.gearWidth"`
	GearStatus        bool   `json:"gear_status" db:"gear.gearStatus"`
	GearIsContainer   bool   `json:"gear_is_container" db:"gear_container_capability.isContainer" readonly:"true"`
	ContainerLinkID   *int64 `json:"container_link_id" db:"user_container_registration.containerRegistrationId"`
	ContainerID       *int64 `json:"container_registration_id" db:"user_container_registration.userContainerId"`

	ManufactureID   int64  `json:"manufacture_id" db:"manufacture.manufactureId"`
	ManufactureName string `json:"manufacture_name" db:"manufacture.manufactureName"`

	TopCategoryID   int64  `json:"top_category_id" db:"gear_top_category.topCategoryId"`
	TopCategoryName string `json:"top_category_name" db:"gear_top_category.topCategoryName"`
	TopCategoryIcon string `json:"top_category_icon" db:"gear_top_category.topCategoryIcon"`

	CategoryID            int64  `json:"category_id" db:"gear_category.categoryId"`
	CategoryName          string `json:"category_name" db:"gear_category.categoryName"`
	CategoryTopCategoryID int64  `json:"category_top_category_id" db:"gear_category.categoryTopCategoryId"`

	// The owner's own weight with its source ("weighed" or "guess"), both null
	// when none (BR-026). UnitWeight and WeightSource are the effective values
	// every loadout uses: the measured weight, else the catalog weight with
	// source "catalog", else null with source "none". ClosetCount is how many
	// identical items the registration stands for (BR-036); it never multiplies
	// a weight.
	MeasuredWeight       *int64  `json:"measured_weight"`
	MeasuredWeightSource *string `json:"measured_weight_source"`
	UnitWeight           *int64  `json:"unit_weight"`
	WeightSource         string  `json:"weight_source"`
	ClosetCount          int64   `json:"closet_count"`

	// The gear's state for its owner (ARS-001 section 3): "approved", or
	// "private", "waiting" or "not_approved" for the owner's own gear. A legacy
	// registration whose gear row no longer exists (the registration is kept,
	// and has no gear to have a state) leaves the field out of the response:
	// omitted, never "" or null, so the response validates against the four
	// values in a strict OpenAPI 2 client, which has no null (gear_id is then
	// 0 and the gear fields are empty). GearStateReason is the decline reason,
	// null unless "not_approved".
	GearCatalogState *string `json:"gear_catalog_state,omitempty" enums:"approved,private,waiting,not_approved"`
	GearStateReason  *string `json:"gear_state_reason"`
}

// UserGearLink represents the link between a user and their gear. On update
// every field but the two IDs is optional. max_container_weight, and
// measured_weight with measured_weight_source (together), are clearable: absent
// keeps the stored value, null removes it. closet_count is never cleared.
type UserGearLink struct {
	UserGearRegistrationID *int64  `json:"usergear_registration_id" db:"userGearRegistrationId"`
	UserGearGearID         int64   `json:"usergear_gear_id" db:"gearId"`
	UserGearUserID         int64   `json:"usergear_user_id" db:"userId"`
	MaxContainerWeight     *int32  `json:"max_container_weight" db:"maxContainerWeight"`
	MeasuredWeight         *int64  `json:"measured_weight,omitempty" db:"measuredWeight"`
	MeasuredWeightSource   *string `json:"measured_weight_source,omitempty" db:"measuredWeightSource" enums:"weighed,guess"`
	ClosetCount            *int64  `json:"closet_count,omitempty" db:"closetCount"`
}

// UserGearLinkNoID represents the link between a user and their gear without an
// ID. closet_count defaults to 1; measured_weight and measured_weight_source
// are given together or not at all.
type UserGearLinkNoID struct {
	UserGearGearID       int64   `json:"usergear_gear_id" db:"gearId"`
	UserGearUserID       int64   `json:"usergear_user_id" db:"userId"`
	MaxContainerWeight   *int32  `json:"max_container_weight" db:"maxContainerWeight"`
	MeasuredWeight       *int64  `json:"measured_weight,omitempty" db:"measuredWeight"`
	MeasuredWeightSource *string `json:"measured_weight_source,omitempty" db:"measuredWeightSource" enums:"weighed,guess"`
	ClosetCount          *int64  `json:"closet_count,omitempty" db:"closetCount"`
}

// NewGearInput is the request body of PUT /usergear/new-gear (ARS-001 section 4,
// milestone D; BR-032 AC-1, BR-037 AC-1). Exactly one of ManufactureID and
// NewManufactureName is given. CatalogState is required and has no default:
// "catalog" adds a contribution that waits for an admin (an admin's own gear
// is approved at once), "private" adds a private item only the caller sees.
// A weight needs its source; a source without a weight is refused. The owner
// of the new registration is always the caller. The product code and own code
// fields of milestone E are not part of this request yet.
type NewGearInput struct {
	GearName           string  `json:"gear_name"`
	ManufactureID      *int64  `json:"manufacture_id,omitempty"`
	NewManufactureName *string `json:"new_manufacture_name,omitempty"`
	GearCategoryID     int64   `json:"gear_category_id"`
	GearWeight         *int32  `json:"gear_weight,omitempty"`
	GearWeightSource   *string `json:"gear_weight_source,omitempty" enums:"maker,weighed"`
	GearSizeDefinition *string `json:"gear_size_definition,omitempty"`
	CatalogState       string  `json:"catalog_state" enums:"catalog,private"`
	ClosetCount        *int64  `json:"closet_count,omitempty"`
	MaxContainerWeight *int32  `json:"max_container_weight,omitempty"`
}

// NewGearResult is the response of PUT /usergear/new-gear: the gear created and
// the caller's registration of it.
type NewGearResult struct {
	Gear         Gear     `json:"gear"`
	Registration UserGear `json:"registration"`
}
