package endpoints

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"

	models "github.com/Sea-Shell/gogear-api/pkg/models"

	gin "github.com/gin-gonic/gin"
	zap "go.uber.org/zap"
)

// The admins' review routes: the list of waiting contributions and the three
// decisions on one (approve, merge, decline). BR-033 AC-1 to AC-6, AC-9; BR-018;
// OC-002 G-1 to G-4; ADR-005 D-7; ARS-001 section 4, milestone D, "Review
// decision order". They sit behind RequireAdmin (RegisterContributionRoutes), so
// a handler never sees a non-admin and 401 and 403 are decided before any of
// this runs.
//
// The writes are approveContribution and declineContribution
// (contribution_decide.go) and closeContribution (contribution_close.go); this
// file is the decision order around them:
//
//  1. the path ID (400), and the body read;
//  2. the observation: the slot is registered, then the source is read once
//     outside any transaction (observeReview). It never lets a request
//     succeed; it only decides whether a request that finds its round ended
//     lost a race for it;
//  3. the test seam, then BEGIN IMMEDIATE (inTx);
//  4. under the lock, judgeReviewSource reads the source again and chooses
//     between proceeding, the unknown-ID 404 (the source 404) and a 409;
//  5. the checks between the source's 404 and its 409 (a merge's target, a
//     decline's reason), then the 409, then the write.
//
// The 409 comes last so that the 404s and 400s of a request are the same
// whatever the state of its source, as BR-018 AC-4 and ARS-001 section 1 order
// them. Nothing here returns gear data to a request that is refused, and the
// source's 404 is the same value (errGearNotFound) the contributor routes and
// an unknown ID give.

var (
	// errReviewConflict is the one 409 of the review routes. Its body does not
	// say how the round ended (a decision, a replace, a new round) or whether
	// the contribution is approved, so it conveys a conflict for this request
	// and none of the contributor's data (OC-002 invariant).
	errReviewConflict = &opError{http.StatusConflict, "this contribution is not open for a decision"}
)

// reviewObserved is the test seam of ADR-005 D-7 and the race tests of ARS-001:
// when set, it is called by a review decision after its observation read and
// before it takes the write lock, with the operation ("approve", "merge" or
// "decline"), the source gear ID and the caller. A test blocks in it to commit
// competing operations between the two, which makes an overlap deterministic.
// Production never sets it.
var reviewObserved atomic.Pointer[func(op string, gearID, callerID int64)]

// reviewSource is how the source of a review decision stands under the lock.
type reviewSource int

const (
	// reviewOpen: the decision may be applied (the source is waiting, in the
	// round the request observed if it observed one).
	reviewOpen reviewSource = iota
	// reviewClosed: the decision is refused with 409, after the checks that
	// precede the source's 409.
	reviewClosed
)

// judgeReviewSource is the decision order of ADR-005 D-7 / ARS-001 "Review
// decision order", evaluated on tx, which holds the write lock. It answers
// errGearNotFound for every source 404, and otherwise says whether the decision
// is open or refused with 409; the caller applies the checks between the two
// (a merge's target, a decline's reason) before it acts on a closed source. It
// writes nothing.
//
// slot is the request's observation: "waiting in round r" or "not waiting".
// Only a request that observed "waiting in round r" can lose a race for it, so
// only it reads the evidence of an erasure; a fresh request on another user's
// decided contribution is the unknown-ID 404 (LP9, BR-033 AC-2).
func judgeReviewSource(ctx context.Context, tx sqlRunner, gearID, callerID int64, slot *reviewSlot) (reviewSource, error) {
	observedRound, observedWaiting := slot.observedWaiting()

	var state string
	var round int64
	var creator sql.NullInt64
	err := tx.QueryRowContext(ctx,
		`SELECT gearCatalogState, gearReviewRound, gearCreatorUserId FROM gear WHERE gearId = ?`, gearID).
		Scan(&state, &round, &creator)
	switch {
	case err == nil:
	case isNoRows(err):
		return judgeGoneReviewSource(ctx, tx, gearID, callerID, slot, observedWaiting)
	default:
		return reviewClosed, fmt.Errorf("read review source: %w", err)
	}

	switch {
	case state == "waiting":
		// The same-round rule: a request that observed round r decides only
		// round r. A later round is a new waiting period it never saw.
		if observedWaiting && round != observedRound {
			return reviewClosed, nil
		}
		return reviewOpen, nil
	case state == "approved" && round >= 1:
		// An approved contribution, with or without its creator.
		return reviewClosed, nil
	case state == "not_approved":
		return judgeDecidedContribution(observedWaiting, creator, callerID)
	}
	// A private item, and approved gear that was never a contribution (round
	// 0, added by an admin): not a contribution, so not found (D-1, BR-033 AC-9).
	return reviewClosed, errGearNotFound
}

// judgeGoneReviewSource handles a source that has no gear row: a merged or
// withdrawn contribution leaves a closure, and an erased one leaves nothing.
func judgeGoneReviewSource(ctx context.Context, tx sqlRunner, gearID, callerID int64, slot *reviewSlot, observedWaiting bool) (reviewSource, error) {
	var contributor int64
	err := tx.QueryRowContext(ctx,
		`SELECT contributorUserId FROM gear_contribution_closures WHERE sourceGearId = ?`, gearID).Scan(&contributor)
	switch {
	case err == nil:
		return judgeDecidedContribution(observedWaiting, sql.NullInt64{Int64: contributor, Valid: true}, callerID)
	case !isNoRows(err):
		return reviewClosed, fmt.Errorf("read review closure: %w", err)
	}
	// No row and no closure. Only the evidence of an erasure that came after
	// the end of the round this request observed keeps its 409; deletion while
	// the round was still waiting, and a fresh request, get the unknown-ID 404.
	if slot.roundEndedByErasure() {
		return reviewClosed, nil
	}
	return reviewClosed, errGearNotFound
}

// judgeDecidedContribution answers for a contribution that was declined,
// merged or withdrawn. A request that observed it waiting lost its race: 409.
// A fresh request is 409 only for the contributor's own contribution (an admin
// who sent a private item, BR-033 AC-2); on another user's it is the unknown-ID
// 404, which discloses neither the outcome nor the round (LP9).
func judgeDecidedContribution(observedWaiting bool, contributor sql.NullInt64, callerID int64) (reviewSource, error) {
	if observedWaiting || (contributor.Valid && contributor.Int64 == callerID) {
		return reviewClosed, nil
	}
	return reviewClosed, errGearNotFound
}

// reviewRequest is one review decision between its path check and its
// transaction.
type reviewRequest struct {
	gearID   int64
	callerID int64
	slot     *reviewSlot
	body     []byte
}

// beginReview reads the path ID and the body, registers the slot and makes the
// observation. It answers the response itself and returns false on a path
// error or a failure; otherwise the caller must `defer rq.slot.release()`.
// A body is read for every route (a route that takes none ignores it).
func beginReview(c *gin.Context, log *zap.SugaredLogger, db *sql.DB, op string) (*reviewRequest, bool) {
	callerID, _ := callerIdentity(c)
	gearID, ok := catalogID(c, "gear")
	if !ok {
		return nil, false
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		respondInternal(c, log, "read body", err)
		return nil, false
	}
	slot, err := erasureRegistryOf(c).observeReview(c.Request.Context(), db, gearID)
	if err != nil {
		respondInternal(c, log, "observe "+op, err)
		return nil, false
	}
	if h := reviewObserved.Load(); h != nil {
		(*h)(op, gearID, callerID)
	}
	return &reviewRequest{gearID: gearID, callerID: callerID, slot: slot, body: body}, true
}

// judge is judgeReviewSource for this request.
func (rq *reviewRequest) judge(ctx context.Context, tx *sql.Tx) (reviewSource, error) {
	return judgeReviewSource(ctx, tx, rq.gearID, rq.callerID, rq.slot)
}

// reviewFailed answers an error from a review decision's transaction: a refusal
// keeps its status and a read or write failure is a logged 500 with nothing
// stored.
func reviewFailed(c *gin.Context, log *zap.SugaredLogger, op string, err error) {
	contributionFailed(c, log, "review "+op, err)
}

// ListContributionReview lists the waiting contributions for the admins
//
//	@Summary		List the waiting contributions
//	@Description	Admin only. Every contribution that is waiting for a decision, oldest first: its fields, whether its maker is new, who added it and when it was sent. Private items, declined, approved, merged and withdrawn contributions are never listed, and nothing of the contributor's registrations, measured weights or loadouts is shown. The product code is not listed yet.
//	@Security		BearerAuth
//	@Tags			Contributions
//	@Produce		json
//	@Success		200	{array}		models.ContributionReviewItem
//	@Failure		401	{object}	models.Error
//	@Failure		403	{object}	models.Error
//	@Router			/api/v1/contribution/review/list [get]
func ListContributionReview(c *gin.Context) {
	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)

	// One statement, so the rows describe one state of the database. Only
	// waiting gear (BR-033 AC-9: a private item is not in the list).
	rows, err := db.QueryContext(c.Request.Context(),
		`SELECT g.gearId, g.gearName, m.manufactureName, m.manufactureState = 'pending', cat.categoryName,
		        CASE WHEN g.gearWeight > 0 THEN g.gearWeight END, g.gearWeightSource,
		        COALESCE(g.gearSizeDefinition, ''), u.userUsername, g.gearStateChangedAt
		 FROM gear g
		 JOIN manufacture m ON m.manufactureId = g.gearManufactureId
		 JOIN gear_category cat ON cat.categoryId = g.gearCategoryId
		 JOIN users u ON u.userId = g.gearCreatorUserId
		 WHERE g.gearCatalogState = 'waiting'
		 ORDER BY g.gearStateChangedAt, g.gearId`)
	if err != nil {
		respondInternal(c, log, "list review", err)
		return
	}
	defer rows.Close()

	list := []models.ContributionReviewItem{}
	for rows.Next() {
		var it models.ContributionReviewItem
		if err := rows.Scan(&it.GearID, &it.GearName, &it.ManufactureName, &it.ManufactureIsNew, &it.CategoryName,
			&it.GearWeight, &it.GearWeightSource, &it.GearSizeDefinition, &it.ContributorUsername, &it.SubmittedAt); err != nil {
			respondInternal(c, log, "read review item", err)
			return
		}
		list = append(list, it)
	}
	if err := rows.Err(); err != nil {
		respondInternal(c, log, "list review", err)
		return
	}
	c.IndentedJSON(http.StatusOK, list)
}

// ApproveContribution approves a waiting contribution
//
//	@Summary		Approve a contribution
//	@Description	Admin only. Makes the waiting contribution ordinary catalog gear, and its new maker an ordinary maker; both are visible to every user from then on. The contributor's registrations and loadouts are unchanged. Refusals, in this order: 404 for an unknown ID, a private item, gear an admin added directly, another user's declined, merged or withdrawn contribution that this request did not find waiting, and a contribution deleted while it was still waiting (one body for all of them); 409 for an approved contribution, the admin's own declined, merged or withdrawn contribution, and a decision that lost its review round to a competing decision, a replace or a new round (one fixed body that does not say which). A refused request changes nothing. The request body is not read.
//	@Security		BearerAuth
//	@Tags			Contributions
//	@Produce		json
//	@Param			gear	path		int	true	"ID of the contribution"
//	@Success		200		{object}	models.Gear
//	@Failure		400		{object}	models.Error
//	@Failure		401		{object}	models.Error
//	@Failure		403		{object}	models.Error
//	@Failure		404		{object}	models.Error
//	@Failure		409		{object}	models.Error
//	@Router			/api/v1/contribution/review/{gear}/approve [post]
func ApproveContribution(c *gin.Context) {
	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)
	rq, ok := beginReview(c, log, db, "approve")
	if !ok {
		return
	}
	defer rq.slot.release()

	var approved models.Gear
	ctx := c.Request.Context()
	err := inTx(ctx, db, func(tx *sql.Tx) error {
		src, err := rq.judge(ctx, tx)
		if err != nil {
			return err
		}
		if src == reviewClosed {
			return errReviewConflict
		}
		approved, err = approveContribution(ctx, tx, rq.gearID)
		return err
	})
	if err != nil {
		reviewFailed(c, log, "approve", err)
		return
	}
	log.Infow("contribution approved", "gear_id", rq.gearID, "admin_user_id", rq.callerID)
	c.IndentedJSON(http.StatusOK, approved)
}

// MergeContribution merges a waiting contribution into approved gear
//
//	@Summary		Merge a contribution into existing gear
//	@Description	Admin only. Makes every registration of the waiting contribution refer to the approved gear in gear_id. Everything the contributor provided is kept: each registration with its measured weight, closet count, container links and own code, and every loadout item and bag with its place, quantity, notes, tick and role. Items whose registration was deleted keep their snapshot and name the new gear. The contribution is deleted, with its new maker when no other gear uses it, and its ID is unknown to everyone but its contributor's merged listing. Replies with the approved gear and the number of registrations moved. Refusals, in this order: 404 for the source as for approve; 400 when the body has no whole-number gear_id; 400 when gear_id is the contribution itself; 404 when gear_id is not approved gear (unknown, private or unapproved); 409 as for approve. A refused request changes nothing.
//	@Security		BearerAuth
//	@Tags			Contributions
//	@Accept			json
//	@Produce		json
//	@Param			gear	path		int								true	"ID of the contribution"
//	@Param			request	body		models.ContributionMergeInput	true	"the approved gear to merge into"
//	@Success		200		{object}	models.ContributionMergeResult
//	@Failure		400		{object}	models.Error
//	@Failure		401		{object}	models.Error
//	@Failure		403		{object}	models.Error
//	@Failure		404		{object}	models.Error
//	@Failure		409		{object}	models.Error
//	@Router			/api/v1/contribution/review/{gear}/merge [post]
func MergeContribution(c *gin.Context) {
	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)
	rq, ok := beginReview(c, log, db, "merge")
	if !ok {
		return
	}
	defer rq.slot.release()

	// The merge body has the shape of the replace body (a whole-number gear_id).
	targetID, bodyErr := parseReplaceTarget(rq.body)

	var result models.ContributionMergeResult
	ctx := c.Request.Context()
	err := inTx(ctx, db, func(tx *sql.Tx) error {
		src, err := rq.judge(ctx, tx) // the source's 404 comes first
		if err != nil {
			return err
		}
		if bodyErr != nil {
			return badRequest(bodyErr.Error())
		}
		// Naming the source itself is 400 and comes before the target's 404
		// (BR-033 AC-4), and both before the source's 409.
		if err := mergeTarget(ctx, tx, rq.gearID, targetID); err != nil {
			return err
		}
		if src == reviewClosed {
			return errReviewConflict
		}
		moved, err := closeContribution(ctx, tx, closureMerged, rq.gearID, targetID)
		if err != nil {
			return err
		}
		mergedInto, err := readGearRow(ctx, tx, targetID)
		if err != nil {
			return err
		}
		result = models.ContributionMergeResult{MergedInto: mergedInto, Registrations: moved}
		return nil
	})
	if err != nil {
		reviewFailed(c, log, "merge", err)
		return
	}
	log.Infow("contribution merged", "gear_id", rq.gearID, "merged_into_gear_id", targetID,
		"registrations", result.Registrations, "admin_user_id", rq.callerID)
	c.IndentedJSON(http.StatusOK, result)
}

// parseDeclineReason reads the reason of a decline. A body that is not a JSON
// object, or a reason that is not a string, is malformed; a missing or blank
// reason is errDeclineReasonBlank.
func parseDeclineReason(data []byte) (string, error) {
	r := newFieldReader(data)
	reason, _ := r.text("reason")
	if r.err != nil {
		return "", badRequest(r.err.Error())
	}
	return reason, checkDeclineReason(reason)
}

// DeclineContribution declines a waiting contribution with a reason
//
//	@Summary		Decline a contribution
//	@Description	Admin only. Makes the waiting contribution "not approved" with the given reason, which the contributor sees. It stays invisible to other users and stays usable by the contributor, who can send it again to start a new review round. Refusals, in this order: 404 for the source as for approve; 400 when the reason is missing or blank; 409 as for approve. A refused request changes nothing.
//	@Security		BearerAuth
//	@Tags			Contributions
//	@Accept			json
//	@Produce		json
//	@Param			gear	path		int								true	"ID of the contribution"
//	@Param			request	body		models.ContributionDeclineInput	true	"the reason, not blank"
//	@Success		200		{object}	models.Gear
//	@Failure		400		{object}	models.Error
//	@Failure		401		{object}	models.Error
//	@Failure		403		{object}	models.Error
//	@Failure		404		{object}	models.Error
//	@Failure		409		{object}	models.Error
//	@Router			/api/v1/contribution/review/{gear}/decline [post]
func DeclineContribution(c *gin.Context) {
	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)
	rq, ok := beginReview(c, log, db, "decline")
	if !ok {
		return
	}
	defer rq.slot.release()

	reason, reasonErr := parseDeclineReason(rq.body)

	var declined models.Gear
	ctx := c.Request.Context()
	err := inTx(ctx, db, func(tx *sql.Tx) error {
		src, err := rq.judge(ctx, tx) // the source's 404 comes first
		if err != nil {
			return err
		}
		if reasonErr != nil {
			return reasonErr
		}
		if src == reviewClosed {
			return errReviewConflict
		}
		declined, err = declineContribution(ctx, tx, rq.gearID, reason)
		return err
	})
	if err != nil {
		reviewFailed(c, log, "decline", err)
		return
	}
	log.Infow("contribution declined", "gear_id", rq.gearID, "admin_user_id", rq.callerID)
	c.IndentedJSON(http.StatusOK, declined)
}
