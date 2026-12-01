package models

// Store represents a collection of Gear.
type Store []Gear

// Gear is a gear item as the API reports it. GearIsContainer is read-only: it
// is the container status derived from the gear's sub-category (view
// gear_container_capability) and is ignored when sent. GearWeight is nil (JSON
// null) when the catalog has no weight, stored as NULL or 0 (ADR-004 D-1,
// ADR-003 D-7); the same holds for FullGear, GearListItem and UserGear.
type Gear struct {
	GearID             *int64 `json:"gear_id" db:"gear.gearId"`
	GearTopCategoryID  int64  `json:"gear_top_category_id" db:"gear.gearTopCategoryId"`
	GearCategoryID     int64  `json:"gear_category_id" db:"gear.gearCategoryId"`
	GearManufactureID  int64  `json:"gear_manufacture_id" db:"gear.gearManufactureId"`
	GearIsContainer    bool   `json:"gear_is_container" db:"gear_container_capability.isContainer" readonly:"true"`
	GearName           string `json:"gear_name" db:"gear.gearName"`
	GearSizeDefinition string `json:"gear_size_definition" db:"gear.gearSizeDefinition"`
	GearWeight         *int32 `json:"gear_weight" db:"CASE WHEN gear.gearWeight > 0 THEN gear.gearWeight END"`
	GearHeight         *int32 `json:"gear_height" db:"gear.gearHeight"`
	GearLength         *int32 `json:"gear_length" db:"gear.gearLength"`
	GearWidth          *int32 `json:"gear_width" db:"gear.gearWidth"`
	GearStatus         *bool  `json:"gear_status" db:"gear.gearStatus"`
	// GearCatalogState is the gear's state for the caller (ARS-001 section 3):
	// "approved" for catalog gear, or "private", "waiting" or "not_approved"
	// for the caller's own gear. GearStateReason is the decline reason, null
	// unless the state is "not_approved".
	GearCatalogState string  `json:"gear_catalog_state" db:"gear.gearCatalogState" enums:"approved,private,waiting,not_approved"`
	GearStateReason  *string `json:"gear_state_reason" db:"CASE WHEN gear.gearCatalogState = 'not_approved' THEN gear.gearStateReason END"`
}

// GearInput is the request body for creating a gear item. It has no container
// field: the status comes from the sub-category, so a gear_is_container in a
// request body is ignored. An absent or null gear_weight is stored as NULL
// (ADR-003 D-7), never as 0.
type GearInput struct {
	GearID             *int64 `json:"gear_id" db:"gearId"`
	GearTopCategoryID  int64  `json:"gear_top_category_id" db:"gearTopCategoryId"`
	GearCategoryID     int64  `json:"gear_category_id" db:"gearCategoryId"`
	GearManufactureID  int64  `json:"gear_manufacture_id" db:"gearManufactureId"`
	GearName           string `json:"gear_name" db:"gearName"`
	GearSizeDefinition string `json:"gear_size_definition" db:"gearSizeDefinition"`
	GearWeight         *int32 `json:"gear_weight" db:"gearWeight"`
	GearHeight         int32  `json:"gear_height" db:"gearHeight"`
	GearLength         int32  `json:"gear_length" db:"gearLength"`
	GearWidth          int32  `json:"gear_width" db:"gearWidth"`
	GearStatus         bool   `json:"gear_status" db:"gearStatus"`
}

// GearNameList represents a list of gear names.
type GearNameList struct {
	GearID   string `json:"gear_id" db:"gearId"`
	GearName string `json:"gear_name" db:"gearName"`
}

// FullGear represents a complete gear object.
type FullGear struct {
	GearID             int64  `json:"gear_id" db:"gear.gearId"`
	GearTopCategoryID  int64  `json:"gear_top_category_id" db:"gear.gearTopCategoryId"`
	GearCategoryID     int64  `json:"gear_category_id" db:"gear.gearCategoryId"`
	GearManufactureID  int64  `json:"gear_manufacture_id" db:"gear.gearManufactureId"`
	GearIsContainer    bool   `json:"gear_is_container" db:"gear_container_capability.isContainer" readonly:"true"`
	GearName           string `json:"gear_name" db:"gear.gearName"`
	GearSizeDefinition string `json:"gear_size_definition" db:"gearSizeDefinition"`
	GearWeight         *int32 `json:"gear_weight" db:"CASE WHEN gear.gearWeight > 0 THEN gear.gearWeight END"`
	GearHeight         *int32 `json:"gear_height" db:"gear.gearHeight"`
	GearLength         *int32 `json:"gear_length" db:"gear.gearLength"`
	GearWidth          *int32 `json:"gear_width" db:"gear.gearWidth"`
	GearStatus         *bool  `json:"gear_status" db:"gear.gearStatus"`

	ManufactureID   int64  `json:"manufacture_id" db:"manufacture.manufactureId"`
	ManufactureName string `json:"manufacture_name" db:"manufacture.manufactureName"`

	TopCategoryID   int64  `json:"top_category_id" db:"gear_top_category.topCategoryId"`
	TopCategoryName string `json:"top_category_name" db:"gear_top_category.topCategoryName"`
	TopCategoryIcon string `json:"top_category_icon" db:"gear_top_category.topCategoryIcon"`

	CategoryID            int64  `json:"category_id" db:"gear_category.categoryId"`
	CategoryName          string `json:"category_name" db:"gear_category.categoryName"`
	CategoryTopCategoryID int64  `json:"category_top_category_id" db:"gear_category.categoryTopCategoryId"`

	// The gear's state for the caller; see Gear.
	GearCatalogState string  `json:"gear_catalog_state" db:"gear.gearCatalogState" enums:"approved,private,waiting,not_approved"`
	GearStateReason  *string `json:"gear_state_reason" db:"CASE WHEN gear.gearCatalogState = 'not_approved' THEN gear.gearStateReason END"`
}

// GearListItem represents a gear list item. GearCatalogState is "approved" for
// every item except the caller's own unapproved gear (ARS-001 section 3), and
// GearStateReason is the decline reason of that gear, null unless the state is
// "not_approved" (BR-002 AC-3, BR-034 AC-1).
type GearListItem struct {
	GearID                int64  `json:"gear_id" db:"gear.gearId"`
	GearTopCategoryID     int64  `json:"gear_top_category_id" db:"gear.gearTopCategoryId"`
	GearCategoryID        int64  `json:"gear_category_id" db:"gear.gearCategoryId"`
	GearManufactureID     int64  `json:"gear_manufacture_id" db:"gear.gearManufactureId"`
	GearIsContainer       bool   `json:"gear_is_container" db:"gear_container_capability.isContainer" readonly:"true"`
	GearName              string `json:"gear_name" db:"gear.gearName"`
	GearSizeDefinition    string `json:"gear_size_definition" db:"gearSizeDefinition"`
	GearWeight            *int32 `json:"gear_weight" db:"CASE WHEN gear.gearWeight > 0 THEN gear.gearWeight END"`
	ManufactureID         int64  `json:"manufacture_id" db:"manufacture.manufactureId"`
	ManufactureName       string `json:"manufacture_name" db:"manufacture.manufactureName"`
	TopCategoryID         int64  `json:"top_category_id" db:"gear_top_category.topCategoryId"`
	TopCategoryName       string `json:"top_category_name" db:"gear_top_category.topCategoryName"`
	TopCategoryIcon       string `json:"top_category_icon" db:"gear_top_category.topCategoryIcon"`
	CategoryID            int64  `json:"category_id" db:"gear_category.categoryId"`
	CategoryName          string `json:"category_name" db:"gear_category.categoryName"`
	CategoryTopCategoryID int64  `json:"category_top_category_id" db:"gear_category.categoryTopCategoryId"`

	GearCatalogState string  `json:"gear_catalog_state" db:"gear.gearCatalogState" enums:"approved,private,waiting,not_approved"`
	GearStateReason  *string `json:"gear_state_reason" db:"CASE WHEN gear.gearCatalogState = 'not_approved' THEN gear.gearStateReason END"`
}

// Measurement represents a measurement value with its unit.
type Measurement struct {
	Value int16 `json:"value" db:"value"`
	Unit  bool  `json:"unit" db:"unit" validate:"oneof=inches feet centimeter meter grams kilos pounds"`
}
