package models

// Manufacture represents a gear manufacture.
type Manufacture struct {
	ManufactureID   *int64 `json:"manufacture_id" db:"manufactureId"`
	ManufactureName string `json:"manufacture_name" db:"manufactureName"`
	// ManufactureIsArchived is read-only: an archived maker keeps its gear but
	// cannot be newly assigned and is left out of the list. No body field sets
	// or clears it; the archive route does (ADR-005 D-8).
	ManufactureIsArchived bool `json:"manufacture_is_archived" db:"manufactureArchived" readonly:"true"`
}
