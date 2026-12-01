package endpoints

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"

	models "github.com/Sea-Shell/gogear-api/pkg/models"
	utils "github.com/Sea-Shell/gogear-api/pkg/utils"

	gin "github.com/gin-gonic/gin"
	zap "go.uber.org/zap"
)

// New gear and its registration in one operation (BR-032, BR-037, ADR-005 D-1
// and D-3, ARS-001 section 4, milestone D). The caller adds gear that does not
// exist in the catalog yet, optionally with a new maker, and gets a
// registration of it in their own closet at once. The maker (when new), the
// gear row and the registration are written in one transaction, so a failure
// at any step leaves none of them (BR-032 AC-2, BR-037 AC-1).
//
// What the gear becomes is decided here and nowhere in the request body:
//
//	catalog_state "private"                -> private, for every user, admins included
//	catalog_state "catalog", not an admin  -> waiting for review (round 1)
//	catalog_state "catalog", an admin      -> approved at once, not a contribution
//
// The owner of the registration and the creator of the gear are the caller; no
// identity or state field of the body takes effect (BR-017).

var (
	// errMakerNotFound is the one 404 for a maker the caller cannot use: an
	// unknown one and another user's pending one answer alike (OC-002 G-2).
	errMakerNotFound = &opError{http.StatusNotFound, "Manufacturer not found"}
	// errUnknownSubCategory is the 400 for a gear_category_id that names no
	// sub-category. Sub-categories are shared catalog data every user may
	// read, so a missing one is invalid input, not a hidden target (BR-032
	// AC-1 and its verification, BR-034 AC-2, BR-037 AC-1; ARS-001 section 4).
	errUnknownSubCategory = &opError{http.StatusBadRequest, "gear_category_id must name an existing sub-category"}
)

// newGearFields is a request that passed (or, in err, failed) the field rules.
// The maker ID is filled whenever it could be read, even when another field is
// invalid, so the handler can answer 404 for a hidden or unknown maker before
// it answers 400 (ARS-001 section 1).
type newGearFields struct {
	err error // first field-rule failure, nil when the request is valid

	name         string
	makerID      *int64 // an existing maker, or nil
	newMakerName string // trimmed name of a new maker, "" when none
	categoryID   *int64

	weight       *int64 // catalog weight in grams, at most MaxInt32, or nil
	weightSource string // "maker" or "weighed" when weight is set
	sizeDef      string
	contribution bool // catalog_state "catalog" (false: "private")
	closetCount  *int64
	maxContainer *int32
}

// fieldReader reads the gear fields that PUT /usergear/new-gear and
// POST /contribution/:gear/update share, so the field rules of BR-032 AC-1 have
// one implementation. A null field is the same as an absent one. The first
// failure is kept in err; later reads still run, so a caller can collect the
// reference IDs even when another field is invalid (404 before 400).
type fieldReader struct {
	raw map[string]json.RawMessage
	err error
}

func newFieldReader(data []byte) *fieldReader {
	r := &fieldReader{}
	if err := json.Unmarshal(data, &r.raw); err != nil {
		r.fail("request body must be a JSON object")
	}
	return r
}

func (r *fieldReader) fail(format string, args ...any) {
	if r.err == nil {
		r.err = fmt.Errorf(format, args...)
	}
}

func (r *fieldReader) present(key string) (json.RawMessage, bool) {
	v, ok := r.raw[key]
	return v, ok && !isJSONNull(v)
}

func (r *fieldReader) text(key string) (string, bool) {
	v, ok := r.present(key)
	if !ok {
		return "", false
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		r.fail("%s must be a string", key)
		return "", false
	}
	return s, true
}

func (r *fieldReader) id(key string) *int64 {
	v, ok := r.present(key)
	if !ok {
		return nil
	}
	n, err := strconv.ParseInt(string(v), 10, 64)
	if err != nil {
		r.fail("%s must be a whole number", key)
		return nil
	}
	return &n
}

// weight reads gear_weight and gear_weight_source: a weight is a whole number
// of grams of at least 1 and needs its source, "maker" or "weighed"; a source
// without a weight is refused. The weight is nil when none was given.
func (r *fieldReader) weight() (weight *int64, source string) {
	weightRaw, hasWeight := r.present("gear_weight")
	source, hasSource := r.text("gear_weight_source")
	switch {
	case hasWeight:
		// The catalog readers scan the weight as an int32, so a larger value
		// would break every list that shows this gear.
		n, ok := wholeGrams(weightRaw)
		if !ok || n > math.MaxInt32 {
			r.fail("gear_weight must be a whole number of grams, at least 1 and at most %d", math.MaxInt32)
		} else {
			weight = &n
		}
		if !hasSource {
			r.fail("gear_weight_source is required with gear_weight")
		}
	case hasSource:
		r.fail("gear_weight_source needs a gear_weight")
	}
	if hasSource && source != "maker" && source != "weighed" {
		r.fail(`gear_weight_source must be "maker" or "weighed"`)
	}
	return weight, source
}

// parseNewGearFields applies the field rules of BR-032 AC-1 and BR-037 AC-1 to a
// request body. A null field is the same as an absent one.
func parseNewGearFields(data []byte) (f newGearFields) {
	r := newFieldReader(data)
	if r.err != nil {
		f.err = r.err
		return f
	}
	fail, present, text, id := r.fail, r.present, r.text, r.id
	raw := r.raw
	defer func() { f.err = r.err }()

	f.makerID = id("manufacture_id")
	f.categoryID = id("gear_category_id")

	if name, ok := text("gear_name"); !ok || strings.TrimSpace(name) == "" {
		fail("gear_name is required and must not be blank")
	} else {
		f.name = strings.TrimSpace(name)
	}

	makerName, hasMakerName := text("new_manufacture_name")
	switch {
	case f.makerID != nil && hasMakerName:
		fail("give either manufacture_id or new_manufacture_name, not both")
	case f.makerID == nil && !hasMakerName:
		fail("manufacture_id or new_manufacture_name is required")
	case hasMakerName && strings.TrimSpace(makerName) == "":
		fail("new_manufacture_name must not be blank")
	default:
		f.newMakerName = strings.TrimSpace(makerName)
	}

	if f.categoryID == nil {
		fail("gear_category_id is required")
	}

	f.weight, f.weightSource = r.weight()

	f.sizeDef, _ = text("gear_size_definition")

	switch state, _ := text("catalog_state"); state {
	case "catalog":
		f.contribution = true
	case "private":
	default:
		fail(`catalog_state is required and must be "catalog" or "private"`)
	}

	count, err := parseClosetCount(raw)
	if err != nil {
		fail("%s", err)
	}
	f.closetCount = count

	if v, ok := present("max_container_weight"); ok {
		var w int32
		if err := json.Unmarshal(v, &w); err != nil {
			fail("max_container_weight must be a whole number")
		}
		f.maxContainer = &w
	}
	return f
}

// InsertNewGear adds new gear and a registration of it for the caller
//
//	@Summary		Add new gear and put it in my closet
//	@Description	Creates gear that is not in the catalog yet (with a new maker if needed) and one registration of it owned by the caller, both or neither. catalog_state is required: "catalog" adds a contribution that only the caller sees until an admin approves it (an admin's own catalog gear is approved at once), "private" adds a private item that only the caller sees, admins included. Give exactly one of manufacture_id (an existing maker the caller can see) and new_manufacture_name (a maker created with the gear; it is visible only to the caller until an admin approves gear that uses it). gear_category_id is a sub-category; the top category is taken from it. gear_weight (whole grams, 1 to 2147483647) is optional and needs gear_weight_source ("maker" or "weighed"); "weighed" also becomes the registration's measured weight. closet_count (default 1) and max_container_weight are registration fields. The request never decides the owner or the state. An unknown maker, or another user's hidden one, is 404 (the same body for both), before a field error is 400; a gear_category_id that names no sub-category is 400, with the other field errors. The new gear newly assigns its maker, sub-category and top category: an archived maker, a sub-category that is archived, or one whose top category is archived is 409 ("an archived maker or category cannot be newly assigned"), after the 404 and 400 checks and before anything is created. A name that looks like existing gear is not refused. The product code and own code fields of milestone E are not read yet.
//	@Security		BearerAuth
//	@Tags			User gear
//	@Accept			json
//	@Produce		json
//	@Param			request	body		models.NewGearInput		true	"query params"
//	@Success		201		{object}	models.NewGearResult	"the gear and the caller's registration"
//	@Failure		400		{object}	models.Error
//	@Failure		404		{object}	models.Error
//	@Failure		409		{object}	models.Error	"an archived maker or category cannot be newly assigned"
//	@Router			/api/v1/usergear/new-gear [put]
func InsertNewGear(c *gin.Context) {
	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)
	callerID, isAdmin := callerIdentity(c)

	data, err := io.ReadAll(c.Request.Body)
	if err != nil {
		respondInternal(c, log, "read body", err)
		return
	}
	f := parseNewGearFields(data)

	var result models.NewGearResult
	ctx := c.Request.Context()
	err = inTx(ctx, db, func(tx *sql.Tx) error {
		// A maker the caller cannot see is a hidden target: 404, before any
		// field rule (ARS-001 section 1), and the same 404 as an unknown one.
		// A missing sub-category is invalid input: 400, with the field rules.
		if f.makerID != nil {
			visible, err := makerVisibleTo(ctx, tx, *f.makerID, callerID)
			if err != nil {
				return err
			}
			if !visible {
				return errMakerNotFound
			}
		}
		if f.err != nil {
			return badRequest(f.err.Error())
		}
		var topCategoryID int64
		err := tx.QueryRowContext(ctx,
			`SELECT categoryTopCategoryId FROM gear_category WHERE categoryId = ?`, *f.categoryID).Scan(&topCategoryID)
		if isNoRows(err) {
			return errUnknownSubCategory
		}
		if err != nil {
			return fmt.Errorf("read sub-category: %w", err)
		}
		// A new gear row newly assigns its maker, sub-category and top
		// category; none may be archived (ADR-005 D-8). A new maker is pending
		// and cannot be archived. Nothing is created before this passes.
		if err := refuseArchivedAssignment(ctx, tx, catalogReferences{maker: f.makerID, category: f.categoryID, topCategory: &topCategoryID}); err != nil {
			return err
		}

		// What the gear becomes (ADR-005 D-1), from the caller's role and the
		// explicit choice only.
		state, round := "private", int64(0)
		if f.contribution {
			state, round = "waiting", 1
			if isAdmin {
				state, round = "approved", 0
			}
		}
		makerState := "pending"
		if state == "approved" {
			makerState = "approved"
		}

		makerID := f.makerID
		if makerID != nil && state == "approved" {
			// Approved gear must not name a maker that is not approved: that
			// would publish its name (OC-002 G-3), as the admin catalog
			// insert also refuses.
			approved, err := makerApproved(ctx, tx, *makerID)
			if err != nil {
				return err
			}
			if !approved {
				return badRequest("catalog gear added by an admin needs an approved maker")
			}
		}
		if makerID == nil {
			res, err := tx.ExecContext(ctx,
				`INSERT INTO manufacture (manufactureName, manufactureCreatorUserId, manufactureState) VALUES (?, ?, ?)`,
				f.newMakerName, callerID, makerState)
			if err != nil {
				return fmt.Errorf("insert maker: %w", err)
			}
			id, err := res.LastInsertId()
			if err != nil {
				return fmt.Errorf("new maker id: %w", err)
			}
			makerID = &id
		}

		var weight, weightSource any // NULL when no catalog weight was given
		var measured, measuredSource any
		if f.weight != nil {
			weight, weightSource = *f.weight, f.weightSource
			if f.weightSource == "weighed" {
				measured, measuredSource = *f.weight, "weighed"
			}
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearSizeDefinition, gearName, gearWeight,
			                   gearCreatorUserId, gearCatalogState, gearReviewRound, gearWeightSource, gearCreatedAt, gearStateChangedAt)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))`,
			topCategoryID, *f.categoryID, *makerID, f.sizeDef, f.name, weight, callerID, state, round, weightSource)
		if err != nil {
			return fmt.Errorf("insert gear: %w", err)
		}
		gearID, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("new gear id: %w", err)
		}

		closetCount := int64(1)
		if f.closetCount != nil {
			closetCount = *f.closetCount
		}
		res, err = tx.ExecContext(ctx,
			`INSERT INTO user_gear_registrations (gearId, userId, maxContainerWeight, closetCount, measuredWeight, measuredWeightSource)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			gearID, callerID, f.maxContainer, closetCount, measured, measuredSource)
		if err != nil {
			return fmt.Errorf("insert registration: %w", err)
		}
		registrationID, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("new registration id: %w", err)
		}

		// Read both back inside the transaction, so the response is what was
		// stored and a failed read cannot leave a created pair behind a 500.
		if result.Gear, err = readGearRow(ctx, tx, gearID); err != nil {
			return err
		}
		result.Registration, err = scanUserGear(tx.QueryRowContext(ctx,
			`SELECT `+userGearColumns+` FROM user_gear_registrations ugr`+userGearCatalogJoins+userGearOwnLinkJoin+
				` WHERE ugr.userGearRegistrationId = ? AND ugr.userId = ?`, registrationID, callerID))
		if err != nil {
			return fmt.Errorf("read new registration: %w", err)
		}
		return nil
	})
	if err != nil {
		var oe *opError
		if !errors.As(err, &oe) {
			log.Errorf("new gear failed, nothing was stored: %v", err)
		}
		respondUserGearError(c, log, err)
		return
	}

	log.Infow("new gear added with a registration",
		"gear_id", result.Gear.GearID, "registration_id", result.Registration.UserGearRegistrationID,
		"catalog_state", result.Gear.GearCatalogState, "user_id", callerID)
	c.IndentedJSON(http.StatusCreated, result)
}

// readGearRow reads one gear row as the gear responses report it (state and
// reason included).
func readGearRow(ctx context.Context, q sqlRunner, gearID int64) (models.Gear, error) {
	var g models.Gear
	fields := utils.GetDBFieldNames(reflect.TypeOf(g))
	dest, err := utils.GetScanFields(g)
	if err != nil {
		return g, err
	}
	err = q.QueryRowContext(ctx,
		"SELECT "+strings.Join(fields, ", ")+" FROM gear"+gearCapabilityJoin+" WHERE gear.gearId = ?", gearID).Scan(dest...)
	if err != nil {
		return g, fmt.Errorf("read new gear: %w", err)
	}
	for i := 0; i < reflect.TypeOf(g).NumField(); i++ {
		reflect.ValueOf(&g).Elem().Field(i).Set(reflect.ValueOf(dest[i]).Elem())
	}
	return g, nil
}
