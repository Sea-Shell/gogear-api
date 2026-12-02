package endpoints

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	models "github.com/Sea-Shell/gogear-api/pkg/models"

	gin "github.com/gin-gonic/gin"
	zap "go.uber.org/zap"
)

// Contributor routes: list, edit, send and replace (BR-034 AC-1 to AC-6;
// BR-037 AC-4, AC-5; ADR-005 D-1, D-4 and D-7 "Contributor routes"; ARS-001
// section 4, milestone D). Only the creator reaches any of them. For everyone
// else, admins included, another user's gear, an unknown ID and the creator's
// own gear that is not a contribution all answer with the same 404 (OC-002
// G-1, G-2).
//
// The admins' review routes are in contribution_review.go. The write behind replace is
// replaceContribution (contribution_close.go).
//
// The routes decide only from the state under their own transaction lock
// (BR-034 AC-6): they make no observation before the lock and keep no
// evidence of how a round ended.

var (
	// errContributionClosed is the one 409 for the creator's own contribution
	// once it is approved or merged (BR-034 AC-4). Its body does not say which.
	errContributionClosed = &opError{http.StatusConflict, "this contribution is already approved or merged and can no longer be changed"}
	// errContributionWaiting is the 409 for sending a contribution that is
	// already waiting for review (ADR-005 D-1).
	errContributionWaiting = &opError{http.StatusConflict, "this contribution is already waiting for review"}
)

// contributionSource is what a contributor route found under its lock for the
// gear ID in its path.
type contributionSource struct {
	state  string // "private", "waiting", "not_approved" or "approved"; "" for a merged closure
	merged bool   // the caller's own merged closure: no gear row exists any more
}

// closed reports the creator's own approved or merged contribution, which the
// contributor can no longer change (BR-034 AC-4).
func (s contributionSource) closed() bool { return s.merged || s.state == "approved" }

// loadContributionSource finds the gear ID among what the caller may act on,
// and answers errGearNotFound for anything else (ARS-001 "Contributor-route
// order", step 1): another user's gear; the caller's own approved gear that
// was never a contribution (round 0, added as an admin); the caller's own
// withdrawn closure; a closure of someone else; an unknown ID. The same
// answer for all of them is the point, so nothing here tells them apart.
func loadContributionSource(ctx context.Context, q sqlRunner, gearID, caller int64) (contributionSource, error) {
	var s contributionSource
	err := q.QueryRowContext(ctx,
		`SELECT gearCatalogState FROM gear
		 WHERE gearId = ? AND gearCreatorUserId = ? AND (gearReviewRound >= 1 OR gearCatalogState = 'private')`,
		gearID, caller).Scan(&s.state)
	if err == nil {
		return s, nil
	}
	if !isNoRows(err) {
		return s, fmt.Errorf("read contribution source: %w", err)
	}
	err = q.QueryRowContext(ctx,
		`SELECT 1 FROM gear_contribution_closures WHERE sourceGearId = ? AND contributorUserId = ? AND outcome = 'merged'`,
		gearID, caller).Scan(new(int))
	if isNoRows(err) {
		return s, errGearNotFound
	}
	if err != nil {
		return s, fmt.Errorf("read contribution closure: %w", err)
	}
	s.merged = true
	return s, nil
}

// ListContributions lists the caller's own contributions and their outcomes
//
//	@Summary		List my contributions
//	@Description	The caller's own contributions and how each stands: waiting, approved, not approved (with the admin's reason) or merged (with the gear it was merged into, whose name is kept even if that gear is deleted later). A merged contribution has gear_id null and gear_name as contributed. An approved contribution keeps the name it had when it was approved, whatever an admin renames the gear to later. Private items, gear an admin added directly and contributions withdrawn by replacing are not listed. Nobody else's contributions are ever listed, admins included. Newest state change first.
//	@Security		BearerAuth
//	@Tags			Contributions
//	@Produce		json
//	@Success		200	{array}	models.ContributionListItem
//	@Router			/api/v1/contribution/list [get]
func ListContributions(c *gin.Context) {
	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)
	callerID, _ := callerIdentity(c)

	// One statement, so the rows of both sources describe one state of the
	// database. Gear rows: round >= 1 is "was a contribution" (ADR-005 D-1),
	// whatever the creator's role; the name is the one frozen at approval, so a
	// later admin rename does not change it (waiting and declined rows can only
	// be renamed by their creator, so theirs is current). Closures: merged only
	// (BR-034 AC-1 does not list withdrawals). The last column only breaks ties.
	rows, err := db.QueryContext(c.Request.Context(),
		`SELECT g.gearId, COALESCE(g.gearContributedName, g.gearName), g.gearCatalogState,
		        CASE WHEN g.gearCatalogState = 'not_approved' THEN g.gearStateReason END,
		        g.gearStateChangedAt, NULL, NULL, g.gearId
		 FROM gear g WHERE g.gearCreatorUserId = ? AND g.gearReviewRound >= 1
		 UNION ALL
		 SELECT NULL, c.contributedGearName, 'merged', NULL, c.closedAt, c.targetGearId, c.targetGearName, c.sourceGearId
		 FROM gear_contribution_closures c WHERE c.contributorUserId = ? AND c.outcome = 'merged'
		 ORDER BY 5 DESC, 8 DESC`, callerID, callerID)
	if err != nil {
		respondInternal(c, log, "list contributions", err)
		return
	}
	defer rows.Close()

	list := []models.ContributionListItem{}
	for rows.Next() {
		var it models.ContributionListItem
		var tieBreak int64
		if err := rows.Scan(&it.GearID, &it.GearName, &it.GearCatalogState, &it.GearStateReason,
			&it.StateChangedAt, &it.MergedIntoGearID, &it.MergedIntoGearName, &tieBreak); err != nil {
			respondInternal(c, log, "read contribution", err)
			return
		}
		list = append(list, it)
	}
	if err := rows.Err(); err != nil {
		respondInternal(c, log, "list contributions", err)
		return
	}
	c.IndentedJSON(http.StatusOK, list)
}

// contributionUpdate is an edit request that passed (or, in err, failed) the
// field rules. The reference IDs are filled whenever they could be read, so
// the handler can answer 404 for an unknown or hidden maker before it answers
// 400 (ARS-001 section 1); a missing sub-category is one of the 400s.
type contributionUpdate struct {
	err error

	bodyID       *int64
	name         *string
	makerID      *int64
	newMakerName *string
	categoryID   *int64
	weight       *int64
	weightSource string
	sizeDef      *string
}

// parseContributionUpdate applies the field rules of BR-032 AC-1 to the fields
// a body names (BR-034 AC-2). A null field is the same as an absent one and
// keeps the stored value. Fields that belong to the registration or to the
// system (closet_count, max_container_weight, catalog_state, the top category,
// the review state) are not read: they never take effect (BR-017).
func parseContributionUpdate(data []byte) (u contributionUpdate) {
	r := newFieldReader(data)
	if r.err != nil {
		u.err = r.err
		return u
	}
	defer func() { u.err = r.err }()

	u.bodyID = r.id("gear_id")
	u.makerID = r.id("manufacture_id")
	u.categoryID = r.id("gear_category_id")

	if name, ok := r.text("gear_name"); ok {
		if name = strings.TrimSpace(name); name == "" {
			r.fail("gear_name must not be blank")
		} else {
			u.name = &name
		}
	}
	if makerName, ok := r.text("new_manufacture_name"); ok {
		switch {
		case u.makerID != nil:
			r.fail("give either manufacture_id or new_manufacture_name, not both")
		case strings.TrimSpace(makerName) == "":
			r.fail("new_manufacture_name must not be blank")
		default:
			makerName = strings.TrimSpace(makerName)
			u.newMakerName = &makerName
		}
	}
	u.weight, u.weightSource = r.weight()
	if size, ok := r.text("gear_size_definition"); ok {
		u.sizeDef = &size
	}

	if r.err == nil && u.name == nil && u.makerID == nil && u.newMakerName == nil &&
		u.categoryID == nil && u.weight == nil && u.sizeDef == nil {
		r.fail("the request names no field to update")
	}
	return u
}

// UpdateContribution edits one of the caller's own contributions or private items
//
//	@Summary		Edit my contribution or private item
//	@Description	Changes the fields a body names on gear the caller added, while it is private, waiting or not approved: gear_name, a maker (manufacture_id the caller can see, or new_manufacture_name, a maker created with the change and visible only to the caller until an admin approves gear that uses it), gear_category_id (a sub-category; the top category is taken from it), gear_weight with gear_weight_source ("maker" or "weighed"; a changed catalog weight changes no measured weight) and gear_size_definition. An absent or null field keeps its value, so a weight cannot be removed this way. The state, the review round and the creator never change here: an edit keeps a private item private, a waiting contribution waiting and a not-approved one not approved until it is sent again. Registrations and loadouts are not touched. Anyone but the creator, admins included, gets 404, as for an unknown ID; so does the creator's own gear that is not a contribution or private item. The creator's own approved or merged contribution is 409. An unknown or hidden maker is 404 (the same body for both) and a gear_category_id that names no sub-category is 400. A maker or sub-category that differs from the stored one is newly assigned and must not be archived: an archived maker, a sub-category that is archived, or one whose top category is archived is 409 ("an archived maker or category cannot be newly assigned"); keeping the stored maker or sub-category is not an assignment. Order: 404, then 400, then 409 (a closed contribution first, then an archived assignment).
//	@Security		BearerAuth
//	@Tags			Contributions
//	@Accept			json
//	@Produce		json
//	@Param			gear	path		int								true	"ID of the gear"
//	@Param			request	body		models.ContributionUpdateInput	true	"fields to change"
//	@Success		200		{object}	models.Gear
//	@Failure		400		{object}	models.Error
//	@Failure		404		{object}	models.Error
//	@Failure		409		{object}	models.Error
//	@Router			/api/v1/contribution/{gear}/update [post]
func UpdateContribution(c *gin.Context) {
	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)
	callerID, _ := callerIdentity(c)

	gearID, ok := catalogID(c, "gear")
	if !ok {
		return
	}
	data, err := io.ReadAll(c.Request.Body)
	if err != nil {
		respondInternal(c, log, "read body", err)
		return
	}
	u := parseContributionUpdate(data)

	var updated models.Gear
	ctx := c.Request.Context()
	err = inTx(ctx, db, func(tx *sql.Tx) error {
		src, err := loadContributionSource(ctx, tx, gearID, callerID)
		if err != nil {
			return err
		}

		// A hidden target (404), then input errors (400), then state (409).
		// A maker the caller cannot see is a hidden target. A missing
		// sub-category is invalid input, so it is a 400 with the field rules.
		if u.makerID != nil {
			visible, err := makerVisibleTo(ctx, tx, *u.makerID, callerID)
			if err != nil {
				return err
			}
			if !visible {
				return errMakerNotFound
			}
		}
		if u.err != nil {
			return badRequest(u.err.Error())
		}
		if u.bodyID != nil && *u.bodyID != gearID {
			return badRequest("gear_id in the body does not match the path")
		}
		var topCategoryID int64
		if u.categoryID != nil {
			err := tx.QueryRowContext(ctx,
				`SELECT categoryTopCategoryId FROM gear_category WHERE categoryId = ?`, *u.categoryID).Scan(&topCategoryID)
			if isNoRows(err) {
				return errUnknownSubCategory
			}
			if err != nil {
				return fmt.Errorf("read sub-category: %w", err)
			}
		}
		if src.closed() {
			return errContributionClosed
		}

		// A changed maker, sub-category or top category is a new assignment
		// and must not be archived (ADR-005 D-8); keeping a stored one is not.
		// The top category follows the sub-category, so it is compared too.
		assigned := catalogReferences{maker: u.makerID}
		if u.categoryID != nil {
			assigned.category, assigned.topCategory = u.categoryID, &topCategoryID
		}
		if assigned.maker != nil || assigned.category != nil {
			stored, err := storedGearReferences(ctx, tx, gearID)
			if err != nil {
				return err
			}
			if err := refuseArchivedAssignment(ctx, tx, assigned.changedFrom(&stored)); err != nil {
				return err
			}
		}

		set, args := []string{}, []any{}
		add := func(column string, value any) {
			set = append(set, column+" = ?")
			args = append(args, value)
		}
		if u.name != nil {
			add("gearName", *u.name)
		}
		if u.sizeDef != nil {
			add("gearSizeDefinition", *u.sizeDef)
		}
		if u.categoryID != nil {
			add("gearCategoryId", *u.categoryID)
			add("gearTopCategoryId", topCategoryID)
		}
		if u.weight != nil {
			add("gearWeight", *u.weight)
			add("gearWeightSource", u.weightSource)
		}
		makerID := u.makerID
		if u.newMakerName != nil {
			// A new maker of an unapproved contribution or private item is
			// pending and visible only to its creator (ADR-005 D-1).
			res, err := tx.ExecContext(ctx,
				`INSERT INTO manufacture (manufactureName, manufactureCreatorUserId, manufactureState) VALUES (?, ?, 'pending')`,
				*u.newMakerName, callerID)
			if err != nil {
				return fmt.Errorf("insert maker: %w", err)
			}
			id, err := res.LastInsertId()
			if err != nil {
				return fmt.Errorf("new maker id: %w", err)
			}
			makerID = &id
		}
		if makerID != nil {
			add("gearManufactureId", *makerID)
		}

		// The creator test repeats the one in loadContributionSource: the
		// write never reaches a row of someone else, whatever the caller above did.
		res, err := tx.ExecContext(ctx,
			`UPDATE gear SET `+strings.Join(set, ", ")+` WHERE gearId = ? AND gearCreatorUserId = ?`,
			append(args, gearID, callerID)...)
		if err != nil {
			return fmt.Errorf("update contribution: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("update contribution: %d rows changed, want 1 (%v)", n, err)
		}
		updated, err = readGearRow(ctx, tx, gearID)
		return err
	})
	if err != nil {
		contributionFailed(c, log, "edit", err)
		return
	}
	log.Infow("contribution edited", "gear_id", gearID, "catalog_state", updated.GearCatalogState, "user_id", callerID)
	c.IndentedJSON(http.StatusOK, updated)
}

// SubmitContribution sends a private item or a not-approved contribution for review
//
//	@Summary		Send my gear to the catalog (or send it again)
//	@Description	Makes the caller's private item or not-approved contribution a waiting contribution: its review round goes up by one and an earlier decline reason is cleared. Registrations, loadouts and the gear's maker are not changed; sending a private item is one way and cannot be undone. Anyone but the creator, admins included, gets 404, as for an unknown ID. 409 when the gear is already waiting, or is the creator's approved or merged contribution. The request body is not read.
//	@Security		BearerAuth
//	@Tags			Contributions
//	@Produce		json
//	@Param			gear	path		int	true	"ID of the gear"
//	@Success		200		{object}	models.Gear
//	@Failure		404		{object}	models.Error
//	@Failure		409		{object}	models.Error
//	@Router			/api/v1/contribution/{gear}/submit [post]
func SubmitContribution(c *gin.Context) {
	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)
	callerID, _ := callerIdentity(c)

	gearID, ok := catalogID(c, "gear")
	if !ok {
		return
	}

	var sent models.Gear
	var from string
	ctx := c.Request.Context()
	err := inTx(ctx, db, func(tx *sql.Tx) error {
		src, err := loadContributionSource(ctx, tx, gearID, callerID)
		if err != nil {
			return err
		}
		if src.closed() {
			return errContributionClosed
		}
		if src.state == "waiting" {
			return errContributionWaiting
		}
		from = src.state // private or not_approved: the only states that enter waiting

		// trg_gear_review_round requires exactly this step of the round on
		// entry into waiting.
		res, err := tx.ExecContext(ctx,
			`UPDATE gear SET gearCatalogState = 'waiting', gearReviewRound = gearReviewRound + 1, gearStateReason = NULL,
			                 gearStateChangedAt = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
			 WHERE gearId = ? AND gearCreatorUserId = ? AND gearCatalogState = ?`, gearID, callerID, from)
		if err != nil {
			return fmt.Errorf("send contribution: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("send contribution: %d rows changed, want 1 (%v)", n, err)
		}
		sent, err = readGearRow(ctx, tx, gearID)
		return err
	})
	if err != nil {
		contributionFailed(c, log, "send", err)
		return
	}
	log.Infow("contribution sent for review", "gear_id", gearID, "from_state", from, "user_id", callerID)
	c.IndentedJSON(http.StatusOK, sent)
}

// parseReplaceTarget reads gear_id, the approved gear that replaces the
// contribution. A body that is not a JSON object, or has no whole-number
// gear_id, is a malformed request. A well-formed ID that names no approved gear
// (zero and negative numbers included) is not malformed: it is the 404 of
// replaceTarget.
func parseReplaceTarget(data []byte) (int64, error) {
	r := newFieldReader(data)
	id := r.id("gear_id")
	if r.err != nil {
		return 0, r.err
	}
	if id == nil {
		return 0, errors.New("gear_id is required")
	}
	return *id, nil
}

// ReplaceContribution swaps the caller's unapproved contribution for approved catalog gear
//
//	@Summary		Replace my contribution with approved catalog gear
//	@Description	Withdraws the caller's waiting or not-approved contribution and makes every one of the caller's registrations of it refer to the approved gear in gear_id. Everything the caller provided is kept: each registration with its measured weight, closet count, container links and own code, and every loadout item and bag with its place, quantity, notes, tick and role. Items whose registration was deleted keep their snapshot and name the new gear. The contribution is deleted (with its new maker, when no other gear uses it) and leaves the admins' list; it is not listed among the caller's contributions afterwards, and its ID is unknown to everyone from then on. Replies with the approved gear and the number of registrations moved. Refusals, in this order: 404 when the contribution is not the caller's (admins included), is gear the caller added directly, is already withdrawn, or is unknown (one body for all of them); 400 when the body has no whole-number gear_id; 404 when gear_id is not approved gear (unknown, private or unapproved); 400 when gear_id is the contribution itself (only the caller's own approved contribution gets this far); 409 for the caller's own approved or merged contribution, and for a private item (send it to the catalog instead). A refused request changes nothing.
//	@Security		BearerAuth
//	@Tags			Contributions
//	@Accept			json
//	@Produce		json
//	@Param			gear	path		int								true	"ID of the contribution"
//	@Param			request	body		models.ContributionReplaceInput	true	"the approved gear to use instead"
//	@Success		200		{object}	models.ContributionReplaceResult
//	@Failure		400		{object}	models.Error
//	@Failure		404		{object}	models.Error
//	@Failure		409		{object}	models.Error
//	@Router			/api/v1/contribution/{gear}/replace [post]
func ReplaceContribution(c *gin.Context) {
	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)
	callerID, _ := callerIdentity(c)

	gearID, ok := catalogID(c, "gear")
	if !ok {
		return
	}
	data, err := io.ReadAll(c.Request.Body)
	if err != nil {
		respondInternal(c, log, "read body", err)
		return
	}
	targetID, bodyErr := parseReplaceTarget(data)

	var result models.ContributionReplaceResult
	ctx := c.Request.Context()
	err = inTx(ctx, db, func(tx *sql.Tx) error {
		if bodyErr != nil {
			// Without a target there is nothing for replaceContribution to
			// check, but the source's 404 still comes before any 400
			// (ARS-001 section 1), so a caller who may not act on this gear
			// learns nothing from the shape of the body.
			if _, err := loadContributionSource(ctx, tx, gearID, callerID); err != nil {
				return err
			}
			return badRequest(bodyErr.Error())
		}
		replacedBy, moved, err := replaceContribution(ctx, tx, gearID, targetID, callerID)
		if err != nil {
			return err
		}
		result = models.ContributionReplaceResult{ReplacedBy: replacedBy, Registrations: moved}
		return nil
	})
	if err != nil {
		contributionFailed(c, log, "replace", err)
		return
	}
	log.Infow("contribution replaced", "gear_id", gearID, "replaced_by_gear_id", targetID,
		"registrations", result.Registrations, "user_id", callerID)
	c.IndentedJSON(http.StatusOK, result)
}

// contributionFailed answers an error from a contributor route's transaction: a
// refusal keeps its status, anything else is a logged 500 with a generic body
// and the transaction has stored nothing.
func contributionFailed(c *gin.Context, log *zap.SugaredLogger, what string, err error) {
	var oe *opError
	if !errors.As(err, &oe) {
		log.Errorf("contribution %s failed, nothing was stored: %v", what, err)
	}
	respondUserGearError(c, log, err)
}
