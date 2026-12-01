package models

// ContributionListItem is one entry of the caller's own contribution list
// (GET /contribution/list; ARS-001 section 4, milestone D; BR-034 AC-1).
//
// A contribution that still exists as gear has its GearID, and
// GearCatalogState is "waiting", "not_approved" or "approved". A contribution
// an admin merged into other gear no longer exists as gear: GearID is null,
// GearCatalogState is "merged", GearName is the name as contributed, and
// MergedIntoGearName (kept even if that gear is deleted later) names the gear it
// was merged into. MergedIntoGearID is null once that gear is gone.
// GearStateReason is the decline reason, null unless "not_approved".
// StateChangedAt is when the state was reached.
type ContributionListItem struct {
	GearID             *int64  `json:"gear_id"`
	GearName           string  `json:"gear_name"`
	GearCatalogState   string  `json:"gear_catalog_state" enums:"waiting,not_approved,approved,merged"`
	GearStateReason    *string `json:"gear_state_reason"`
	StateChangedAt     *string `json:"state_changed_at"`
	MergedIntoGearID   *int64  `json:"merged_into_gear_id"`
	MergedIntoGearName *string `json:"merged_into_gear_name"`
}

// ContributionReplaceInput is the request body of POST /contribution/:gear/replace
// (BR-034 AC-3). GearID is the approved gear that takes the contribution's place.
type ContributionReplaceInput struct {
	GearID int64 `json:"gear_id"`
}

// ContributionReplaceResult is the reply of POST /contribution/:gear/replace:
// the approved gear the caller's registrations now refer to, and how many
// registrations were moved. The replaced contribution no longer exists.
type ContributionReplaceResult struct {
	ReplacedBy    Gear  `json:"replaced_by"`
	Registrations int64 `json:"registrations"`
}

// ContributionReviewItem is one waiting contribution in the admins' review list
// (GET /contribution/review/list; BR-033 AC-1). It shows the contribution's own
// fields, whether its maker is new (a pending maker no one has approved yet),
// who added it and when it was sent (the start of its current review round). It
// carries nothing of the contributor's registrations, measured weights, own
// codes or loadouts. GearWeight is null when the contribution has none.
// GearProductCode is not listed yet: gear has no product code before milestone E.
type ContributionReviewItem struct {
	GearID              int64   `json:"gear_id"`
	GearName            string  `json:"gear_name"`
	ManufactureName     string  `json:"manufacture_name"`
	ManufactureIsNew    bool    `json:"manufacture_is_new"`
	CategoryName        string  `json:"category_name"`
	GearWeight          *int32  `json:"gear_weight"`
	GearWeightSource    *string `json:"gear_weight_source" enums:"maker,weighed"`
	GearSizeDefinition  string  `json:"gear_size_definition"`
	ContributorUsername string  `json:"contributor_username"`
	SubmittedAt         *string `json:"submitted_at"`
}

// ContributionDeclineInput is the request body of
// POST /contribution/review/:gear/decline (BR-033 AC-5). The reason must not be
// blank and is stored as given.
type ContributionDeclineInput struct {
	Reason string `json:"reason"`
}

// ContributionMergeInput is the request body of
// POST /contribution/review/:gear/merge (BR-033 AC-4). GearID is the approved
// gear the contribution is merged into; it is not the contribution itself.
type ContributionMergeInput struct {
	GearID int64 `json:"gear_id"`
}

// ContributionMergeResult is the reply of POST /contribution/review/:gear/merge:
// the approved gear the contributor's registrations now refer to, and how many
// registrations were moved. The merged contribution no longer exists as gear.
type ContributionMergeResult struct {
	MergedInto    Gear  `json:"merged_into"`
	Registrations int64 `json:"registrations"`
}

// ContributionUpdateInput is the request body of POST /contribution/:gear/update
// (BR-034 AC-2, BR-037 AC-4). Every field is optional and an absent or null
// field keeps the stored value; the body must name at least one. A weight needs
// its source and a source needs a weight. Give at most one of ManufactureID and
// NewManufactureName. The state, the review round, the creator and the
// registrations are never taken from the body, and a changed catalog weight
// changes no measured weight.
type ContributionUpdateInput struct {
	GearName           *string `json:"gear_name,omitempty"`
	ManufactureID      *int64  `json:"manufacture_id,omitempty"`
	NewManufactureName *string `json:"new_manufacture_name,omitempty"`
	GearCategoryID     *int64  `json:"gear_category_id,omitempty"`
	GearWeight         *int32  `json:"gear_weight,omitempty"`
	GearWeightSource   *string `json:"gear_weight_source,omitempty" enums:"maker,weighed"`
	GearSizeDefinition *string `json:"gear_size_definition,omitempty"`
}
