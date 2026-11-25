package endpoints

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	models "github.com/Sea-Shell/gogear-api/pkg/models"
)

// The one write that ends a contribution by pointing its registrations at
// approved gear: an admin's merge and a contributor's replace (ADR-005 D-4
// steps 2, 3, 5 and 6; ARS-001 section 4, milestone D; BR-033 AC-4 and AC-8;
// BR-034 AC-3). The contributor's replace route (ReplaceContribution in
// contribution.go) is registered and calls replaceContribution; the admin merge
// route is not registered yet. This file holds the part that is settled and
// shared, so the routes stay thin.
//
// What is here, and what is deliberately not:
//
//   - closeContribution is the write. It runs inside a transaction the caller
//     already holds (BEGIN IMMEDIATE), and it only repoints: it writes
//     user_gear_registrations.gearId and loadout_items.detachedGearId of the
//     user's rows and nothing else of theirs (the OC-001 admin exception, and
//     BR-033 AC-8's "nothing is lost", by construction). It re-checks its own
//     preconditions and reports a violation as errCloseContract, never as a
//     client refusal: the routes decide 404, 400 and 409 before they call it.
//   - mergeTarget, replaceTarget and replaceContribution carry the refusal
//     rules that do not depend on a review observation (BR-033 AC-4, ARS-001
//     "Contributor-route order").
//   - Not here: the review decision order of ADR-005 D-7 (it needs the
//     observation, the round comparison and the erasure-evidence slots, which
//     are not built), the route handlers, and anything that follows the open
//     owner questions (Loom 26789a61 on a fresh admin decision, 8b62ea71 on
//     deleting makers and categories used only by hidden gear).
//   - Step 4 of D-4 (a product code passes to G when G has none, BR-035 AC-6)
//     belongs to milestone E: gear.gearProductCode does not exist before
//     migration 000014, so there is nothing to copy yet. It must be added to
//     closeContribution, between steps 3 and 5, when 000014 lands.

// The two outcomes a closure row records (migration 000013).
const (
	closureMerged    = "merged"
	closureWithdrawn = "withdrawn"
)

var (
	// errCloseContract reports that closeContribution was called for a source
	// or a target that the routes must have refused first. It is a defect in
	// the caller, not a client error, so it surfaces as a logged 500 with
	// nothing written (the transaction rolls back).
	errCloseContract = errors.New("contribution close contract violated")

	// errMergeIntoSelf is BR-033 AC-4's 400; errReplaceWithSelf is its
	// contributor-route counterpart. Only the creator's own approved
	// contribution can reach the second one (ARS-001 contributor-route order).
	errMergeIntoSelf   = badRequest("a contribution cannot be merged into itself")
	errReplaceWithSelf = badRequest("a contribution cannot be replaced by itself")
	// errContributionPrivate is the 409 for replacing a private item: BR-037
	// defines no replace, and sending it to the catalog is its only way out
	// (ADR-005 D-1).
	errContributionPrivate = &opError{http.StatusConflict, "a private item cannot be replaced; send it to the catalog first"}
)

// approvedTargetName is the name of gear G when G exists and is approved. A
// missing and a non-approved G both answer errGearNotFound, with the body of an
// unknown gear ID, so a caller cannot tell a waiting contribution from no gear
// (OC-002 G-1, G-2; BR-033 AC-4, BR-034 AC-3). Approved means visible to
// everyone, so no caller is needed.
func approvedTargetName(ctx context.Context, q sqlRunner, targetID int64) (string, error) {
	var name string
	err := q.QueryRowContext(ctx,
		`SELECT gearName FROM gear WHERE gearId = ? AND `+gearApprovedSQL("gear"), targetID).Scan(&name)
	if isNoRows(err) {
		return "", errGearNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read target gear: %w", err)
	}
	return name, nil
}

// mergeTarget applies the merge's target rules in the order BR-033 AC-4's
// verification fixes: naming the source itself is 400, decided before the
// target's 404 ("Merge into a waiting contribution: 404; into Y itself: 400"),
// then a G that is missing or not approved is 404.
func mergeTarget(ctx context.Context, q sqlRunner, sourceID, targetID int64) error {
	if targetID == sourceID {
		return errMergeIntoSelf
	}
	_, err := approvedTargetName(ctx, q, targetID)
	return err
}

// replaceTarget applies the replace's target rules in the contributor-route
// order of ARS-001: a G that is missing or not approved is 404 first, then the
// source itself is 400. Only an approved source reaches the second rule, since
// any other source is not approved and has already answered 404.
func replaceTarget(ctx context.Context, q sqlRunner, sourceID, targetID int64) error {
	if _, err := approvedTargetName(ctx, q, targetID); err != nil {
		return err
	}
	if targetID == sourceID {
		return errReplaceWithSelf
	}
	return nil
}

// closeContribution repoints every registration of the contribution sourceID,
// and every detached loadout item that names it, to the approved gear targetID,
// writes the closure row under the source's gear ID, and deletes the source
// gear and its new maker when nothing else uses it. It returns the number of
// registrations repointed (the "registrations" of the replies).
//
// outcome decides which source states may be closed: a merge ("merged") only a
// waiting contribution, a replace ("withdrawn") a waiting or not-approved one
// (ADR-005 D-1). tx must be a transaction opened with BEGIN IMMEDIATE (inTx);
// a failure at any step returns an error and the caller's rollback leaves
// nothing behind.
//
// What the user provided is kept because only two columns are written: a
// registration's gearId and a detached item's detachedGearId. Registration ID,
// measured weight and source, closet count, maximum container weight, container
// links, every item's place, quantity, notes, tick and consumable role, and
// every bag's parent, order and closed state belong to rows that are not
// touched. The order matters: both repointing steps run before the delete,
// because user_gear_registrations.gearId and loadout_items.detachedGearId have
// no ON DELETE action and would otherwise refuse it.
func closeContribution(ctx context.Context, tx *sql.Tx, outcome string, sourceID, targetID int64) (int64, error) {
	var from []string
	switch outcome {
	case closureMerged:
		from = []string{"waiting"}
	case closureWithdrawn:
		from = []string{"waiting", "not_approved"}
	default:
		return 0, fmt.Errorf("%w: unknown outcome %q", errCloseContract, outcome)
	}

	// The source, read under the lock. The creator is the contributor the
	// closure row names; the CHECK of migration 000013 makes a non-approved row
	// without one impossible, so a NULL here is a broken invariant.
	var state, sourceName string
	var creator sql.NullInt64
	var makerID int64
	err := tx.QueryRowContext(ctx,
		`SELECT gearCatalogState, gearName, gearCreatorUserId, gearManufactureId FROM gear WHERE gearId = ?`, sourceID).
		Scan(&state, &sourceName, &creator, &makerID)
	if isNoRows(err) {
		return 0, fmt.Errorf("%w: source gear %d does not exist", errCloseContract, sourceID)
	}
	if err != nil {
		return 0, fmt.Errorf("read source gear: %w", err)
	}
	if !creator.Valid {
		return 0, fmt.Errorf("%w: source gear %d has no creator", errCloseContract, sourceID)
	}
	allowed := false
	for _, s := range from {
		allowed = allowed || state == s
	}
	if !allowed {
		return 0, fmt.Errorf("%w: source gear %d is %s, a %s needs %v", errCloseContract, sourceID, state, outcome, from)
	}

	targetName, err := approvedTargetName(ctx, tx, targetID)
	if errors.Is(err, errGearNotFound) {
		return 0, fmt.Errorf("%w: target gear %d is not approved gear", errCloseContract, targetID)
	}
	if err != nil {
		return 0, err
	}

	// D-4 step 2. The visibility trigger on registrations accepts the update
	// because the target is approved.
	res, err := tx.ExecContext(ctx, `UPDATE user_gear_registrations SET gearId = ? WHERE gearId = ?`, targetID, sourceID)
	if err != nil {
		return 0, fmt.Errorf("repoint registrations: %w", err)
	}
	registrations, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count repointed registrations: %w", err)
	}

	// D-4 step 3: items whose registration was deleted, and legacy items, keep
	// their snapshot and now name the target. Must precede the delete.
	if _, err := tx.ExecContext(ctx, `UPDATE loadout_items SET detachedGearId = ? WHERE detachedGearId = ?`, targetID, sourceID); err != nil {
		return 0, fmt.Errorf("repoint detached items: %w", err)
	}

	// D-4 step 5: the closure that lets a later request be answered 409 instead
	// of the unknown-ID 404, and lets the contributor's list say "merged into".
	// A replace stores no names (CHECK).
	if outcome == closureMerged {
		_, err = tx.ExecContext(ctx,
			`INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, contributedGearName, targetGearId, targetGearName, closedAt)
			 VALUES (?, ?, 'merged', ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))`,
			sourceID, creator.Int64, sourceName, targetID, targetName)
	} else {
		_, err = tx.ExecContext(ctx,
			`INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, closedAt)
			 VALUES (?, ?, 'withdrawn', strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))`,
			sourceID, creator.Int64)
	}
	if err != nil {
		return 0, fmt.Errorf("write closure: %w", err)
	}

	// D-4 step 6. A reference left behind (a registration or a detached item
	// that the steps above did not reach) makes this fail on the foreign key
	// instead of losing the row.
	if _, err := tx.ExecContext(ctx, `DELETE FROM gear WHERE gearId = ?`, sourceID); err != nil {
		return 0, fmt.Errorf("delete source gear: %w", err)
	}
	// The source's maker goes with it only while it is pending and no other
	// gear (the creator's other private items, for one) still uses it.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM manufacture WHERE manufactureId = ? AND manufactureState = 'pending'
		   AND NOT EXISTS (SELECT 1 FROM gear WHERE gearManufactureId = manufactureId)`, makerID); err != nil {
		return 0, fmt.Errorf("delete unused pending maker: %w", err)
	}
	return registrations, nil
}

// replaceContribution is the whole contributor replace inside the caller's
// transaction: the refusal order of ARS-001 "Contributor-route order" (BR-034
// AC-3 to AC-5, BR-018 AC-4, BR-037) judged only against the state under the
// lock, then closeContribution with the "withdrawn" outcome. It makes no
// observation and keeps no erasure evidence, as the contributor routes do not.
//
// Order: source 404 (not the creator's, not a contribution, an unknown ID, the
// creator's own withdrawn closure), target 404, target is the source 400, then
// 409 for the creator's own approved or merged contribution and for a private
// item. It returns the target gear as the reply reports it and the number of
// registrations repointed.
func replaceContribution(ctx context.Context, tx *sql.Tx, gearID, targetID, callerID int64) (models.Gear, int64, error) {
	src, err := loadContributionSource(ctx, tx, gearID, callerID)
	if err != nil {
		return models.Gear{}, 0, err
	}
	if err := replaceTarget(ctx, tx, gearID, targetID); err != nil {
		return models.Gear{}, 0, err
	}
	if src.closed() {
		return models.Gear{}, 0, errContributionClosed
	}
	if src.state == "private" {
		return models.Gear{}, 0, errContributionPrivate
	}
	n, err := closeContribution(ctx, tx, closureWithdrawn, gearID, targetID)
	if err != nil {
		return models.Gear{}, 0, err
	}
	replacedBy, err := readGearRow(ctx, tx, targetID)
	if err != nil {
		return models.Gear{}, 0, err
	}
	return replacedBy, n, nil
}
