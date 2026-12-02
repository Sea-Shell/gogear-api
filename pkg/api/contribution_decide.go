package endpoints

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	models "github.com/Sea-Shell/gogear-api/pkg/models"
)

// The two writes of an admin's decision that leave the contribution in place:
// approve and decline (BR-033 AC-3, AC-5 and AC-6; ADR-005 D-1 "Admin
// transitions"). The third decision, merge, deletes the source and is
// closeContribution (contribution_close.go), which needs nothing added here.
// The review routes that call these writes are in contribution_review.go.
//
// Like closeContribution, they run inside a transaction the caller already
// holds (BEGIN IMMEDIATE) and only write. They re-check the one precondition of
// the write, that the source is waiting, and report a violation as
// errDecideContract (a defect in the caller, a logged 500 with nothing stored),
// never as a client refusal. The decision order of ADR-005 D-7 (401 and 403,
// the source's 404, the same-round rule against the observation, the erasure
// evidence, the 409 body, the blank-reason 400 between them) is the route's job
// (contribution_review.go) and is not here. Neither write touches the review round: a round names one
// waiting period and only an entry into waiting changes it (D-1), so the round
// survives both decisions, as does everything the contributor or any user
// provided: registrations, loadouts and items, the creator, the weight and its
// source, and the creation time.

// errDecideContract reports that approveContribution or declineContribution
// was called for a source, or with input, that the route must have refused
// first.
var errDecideContract = errors.New("contribution decision contract violated")

// errDeclineReasonBlank is BR-033 AC-5's 400: a reason that is empty or only
// white space. A route checks it with checkDeclineReason at its place in the
// refusal order (after the source's 404, before the source's 409).
var errDeclineReasonBlank = badRequest("a reason is required to decline a contribution")

// checkDeclineReason refuses a blank reason and nothing else: BR-033 AC-5 sets
// no other rule, so the reason is stored exactly as given.
func checkDeclineReason(reason string) error {
	if strings.TrimSpace(reason) == "" {
		return errDeclineReasonBlank
	}
	return nil
}

// leaveWaiting moves the waiting contribution gearID to state, with reason
// (nil unless declining) and the time of the decision. The review round, the
// creator and every other column stay as they are; trg_gear_review_round
// accepts the update because the row does not enter waiting. Zero rows changed
// means the source is not waiting, or does not exist.
func leaveWaiting(ctx context.Context, tx *sql.Tx, gearID int64, state string, reason any) error {
	res, err := tx.ExecContext(ctx,
		`UPDATE gear SET gearCatalogState = ?, gearStateReason = ?,
		                 gearStateChangedAt = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		 WHERE gearId = ? AND gearCatalogState = 'waiting'`, state, reason, gearID)
	if err != nil {
		return fmt.Errorf("write decision: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("count decided gear: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("%w: source gear %d is not a waiting contribution", errDecideContract, gearID)
	}
	return nil
}

// approveContribution makes the waiting contribution gearID ordinary catalog
// gear and its pending maker an ordinary maker, in the caller's transaction
// (BR-033 AC-3, ADR-005 D-1: a maker becomes approved when gear that uses it
// is approved). Both are visible to every user from then on (OC-002). A maker
// that is already approved is left as it is. Nothing a user provided changes:
// the contributor's registrations and loadout items, and the gear's own
// fields, keep their values; only the state, the time and the maker's state
// change. The maker belongs to the same write because approved gear that kept
// a pending maker would be gear the creator's account deletion could not remove
// (ADR-005 D-6, CHECK of migration 000013). It returns the gear as the reply
// reports it.
func approveContribution(ctx context.Context, tx *sql.Tx, gearID int64) (models.Gear, error) {
	if err := leaveWaiting(ctx, tx, gearID, "approved", nil); err != nil {
		return models.Gear{}, err
	}
	// The name the contributor gave, as it stands at the approval, is what the
	// contributor's list keeps showing after an admin renames the gear
	// (BR-034 AC-1). The column is written once; the 000013 trigger refuses a
	// later change.
	if _, err := tx.ExecContext(ctx,
		`UPDATE gear SET gearContributedName = gearName
		 WHERE gearId = ? AND gearCatalogState = 'approved' AND gearContributedName IS NULL`, gearID); err != nil {
		return models.Gear{}, fmt.Errorf("keep contributed name: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE manufacture SET manufactureState = 'approved'
		 WHERE manufactureState = 'pending'
		   AND manufactureId = (SELECT gearManufactureId FROM gear WHERE gearId = ?)`, gearID); err != nil {
		return models.Gear{}, fmt.Errorf("approve maker: %w", err)
	}
	return readGearRow(ctx, tx, gearID)
}

// declineContribution makes the waiting contribution gearID "not approved"
// with the admin's reason, in the caller's transaction (BR-033 AC-5). The
// reason must not be blank and is stored as given. The gear stays invisible to
// other users and usable by its creator, its maker stays pending, and nothing
// else is written; the contributor sends it again to start a new round (D-1).
// It returns the gear as the reply reports it, reason included.
func declineContribution(ctx context.Context, tx *sql.Tx, gearID int64, reason string) (models.Gear, error) {
	if err := checkDeclineReason(reason); err != nil {
		return models.Gear{}, fmt.Errorf("%w: %v", errDecideContract, err)
	}
	if err := leaveWaiting(ctx, tx, gearID, "not_approved", reason); err != nil {
		return models.Gear{}, err
	}
	return readGearRow(ctx, tx, gearID)
}
