package endpoints

import (
	"context"
	"fmt"
	"slices"
	"sync"

	gin "github.com/gin-gonic/gin"
)

// In-flight erasure evidence (ADR-005 D-7, ARS-001 section 4, milestone D).
//
// A review decision that lost its round must keep its 409 even when the proof
// of how the round ended (the gear row, or its closure) is deleted before the
// decision takes the write lock: an account deletion or an admin gear delete.
// The evidence is the committed state of that gear, captured by the deleting
// transaction, held in this process's memory for the life of the one request
// that is waiting for it, and never stored, logged or returned.
//
// What is here: the registry (one per router), the request-scoped slot with
// its observation, the rule that reads the evidence, and the capture the two
// deletion surfaces call. What is not here: the review handlers that register
// the slots, and the decision order of D-7 that reads the rule
// (contribution_review.go). Without a review request in flight no slot exists
// and every capture finds nothing to do.
//
// Lifecycle of a review decision, as the review handlers use it:
//
//	slot, err := reg.observeReview(ctx, db, gearID) // register, then observe
//	if err != nil { ... }
//	defer slot.release()                           // on every path
//	// ... pause point of the race tests, then BEGIN IMMEDIATE ...
//	// no row and no closure under the lock:
//	if slot.roundEndedByErasure() { /* 409 */ } else { /* 404 */ }
//
// Registration comes before the observation read so that a deletion that
// commits after the read finds the slot. The accepted operating model is one
// process writing the database (ADR-005 D-7): a deletion by another writer
// captures nothing here, which can only turn a 409 into a 404.

// erasureRegistryKey is the gin context key the registry is stored under.
const erasureRegistryKey = "erasureEvidence"

// ErasureEvidenceMiddleware makes one new registry available to the handlers
// of the router it is installed on. main installs it once per router; a second
// router gets its own registry and shares nothing with the first.
func ErasureEvidenceMiddleware() gin.HandlerFunc {
	return erasureEvidenceMiddlewareFor(newErasureEvidenceRegistry())
}

func erasureEvidenceMiddlewareFor(reg *erasureEvidenceRegistry) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(erasureRegistryKey, reg)
		c.Next()
	}
}

// erasureRegistryOf returns the router's registry. Like "db" and "logger", a
// missing one is a wiring defect and panics, so it surfaces as a logged 500
// instead of a deletion that silently captures nothing.
func erasureRegistryOf(c *gin.Context) *erasureEvidenceRegistry {
	return c.MustGet(erasureRegistryKey).(*erasureEvidenceRegistry)
}

// erasureKind says what a deleting transaction found for a gear ID.
type erasureKind int

const (
	erasureNone    erasureKind = iota // nothing captured
	erasureClosure                    // a closure row (merged or withdrawn)
	erasureRow                        // a gear row, with its state and round
)

// erasureEvidence is the committed state of one gear ID just before a
// transaction deleted it. It carries no gear data: state and round only.
type erasureEvidence struct {
	kind  erasureKind
	state string // erasureRow only
	round int64  // erasureRow only
}

// showsRoundEnded is the rule of ARS-001 "In-flight erasure evidence" for a
// request that observed "waiting in round r": the round ended before the
// erasure when the evidence is a closure, or a row in a later round, or a row
// in round r that is no longer waiting. A row still waiting in round r means
// the round was alive when the gear was erased (404, deleted with its owner),
// and a round below r predates the request's own observation. No evidence is
// no answer.
func (e erasureEvidence) showsRoundEnded(r int64) bool {
	switch e.kind {
	case erasureClosure:
		return true
	case erasureRow:
		return e.round > r || (e.round == r && (e.state == "not_approved" || e.state == "approved"))
	}
	return false
}

// reviewSlot belongs to one in-flight review decision. Its fields are guarded
// by the registry's mutex.
type reviewSlot struct {
	reg    *erasureEvidenceRegistry
	gearID int64

	waiting bool  // the observation: the source was waiting ...
	round   int64 // ... in this round

	evidence erasureEvidence
}

// erasureEvidenceRegistry holds the slots of the in-flight review decisions of
// one router.
type erasureEvidenceRegistry struct {
	mu    sync.Mutex
	slots map[*reviewSlot]struct{}
}

func newErasureEvidenceRegistry() *erasureEvidenceRegistry {
	return &erasureEvidenceRegistry{slots: map[*reviewSlot]struct{}{}}
}

// observeReview registers a slot for gearID and then reads the source once,
// outside any transaction, as an autocommit read of committed state: "waiting
// in round r", or "not waiting" for every other state, a missing row included.
// The read never lets a decision succeed; it only decides whether a request
// that finds its round ended is a race loser (ADR-005 D-7). On a read error no
// slot is left behind. The caller must release the slot on every path.
func (r *erasureEvidenceRegistry) observeReview(ctx context.Context, q sqlRunner, gearID int64) (*reviewSlot, error) {
	s := &reviewSlot{reg: r, gearID: gearID}
	r.mu.Lock()
	r.slots[s] = struct{}{}
	r.mu.Unlock()

	var state string
	var round int64
	err := q.QueryRowContext(ctx, `SELECT gearCatalogState, gearReviewRound FROM gear WHERE gearId = ?`, gearID).Scan(&state, &round)
	switch {
	case isNoRows(err):
	case err != nil:
		s.release()
		return nil, fmt.Errorf("observe gear %d: %w", gearID, err)
	case state == "waiting":
		r.mu.Lock()
		s.waiting, s.round = true, round
		r.mu.Unlock()
	}
	return s, nil
}

// release removes the slot, and with it everything it held. It is safe to call
// more than once.
func (s *reviewSlot) release() {
	s.reg.mu.Lock()
	delete(s.reg.slots, s)
	s.reg.mu.Unlock()
}

// observedWaiting reports the observation: the round the source was waiting in
// when the request read it, if it was waiting.
func (s *reviewSlot) observedWaiting() (round int64, waiting bool) {
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	return s.round, s.waiting
}

// roundEndedByErasure answers a request that finds neither row nor closure
// under its own lock: true means the evidence shows the observed round ended
// before the erasure (409), false means it does not (404). A request that
// observed "not waiting" never reads its slot (always false).
func (s *reviewSlot) roundEndedByErasure() bool {
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	return s.waiting && s.evidence.showsRoundEnded(s.round)
}

// erasureScope says which rows a deleting transaction is about to delete:
// the SQL conditions on the gear row and on the closure row of one gear ID
// (a condition of "" means the transaction deletes no row of that kind). They
// are constant fragments with their arguments, never client text.
type erasureScope struct {
	gearWhere    string
	gearArgs     []any
	closureWhere string
	closureArgs  []any
}

// captureAccountDeletion captures, for every registered slot, the evidence of
// the gear that the deletion of account userID is about to delete: the user's
// gear in any state but approved and the user's closures (ADR-005 D-6).
func (r *erasureEvidenceRegistry) captureAccountDeletion(ctx context.Context, q sqlRunner, userID int64) error {
	return r.capture(ctx, q, erasureScope{
		gearWhere:    `gearCreatorUserId = ? AND gearCatalogState <> 'approved'`,
		gearArgs:     []any{userID},
		closureWhere: `contributorUserId = ?`,
		closureArgs:  []any{userID},
	})
}

// captureGearDeletion captures the evidence of the approved gear row that the
// admin catalog delete of gearID is about to delete.
func (r *erasureEvidenceRegistry) captureGearDeletion(ctx context.Context, q sqlRunner, gearID int64) error {
	return r.capture(ctx, q, erasureScope{
		gearWhere: `gearId = ? AND ` + gearApprovedSQL("gear"),
		gearArgs:  []any{gearID},
	})
}

// capture reads the committed state of every gear ID that has a registered
// slot and that scope is about to delete, and writes it into those slots,
// replacing what they held. It must run on the deleting transaction, after
// BEGIN IMMEDIATE and before its first write: it holds the write lock and has
// written nothing, so what it reads is exactly the last committed state and
// nothing this transaction writes can enter a slot. It only reads, so a
// transaction that rolls back later leaves only facts that are still true:
// committed contribution history is never undone (ADR-005 D-7). A slot
// registered after the lock was taken observed the same state and needs
// nothing: it either observed "not waiting" or observed the round the
// evidence would name as still waiting.
//
// With no registered slot it reads nothing.
func (r *erasureEvidenceRegistry) capture(ctx context.Context, q sqlRunner, scope erasureScope) error {
	for _, id := range r.slotGearIDs() {
		ev, err := readErasureEvidence(ctx, q, id, scope)
		if err != nil {
			return err
		}
		if ev.kind != erasureNone {
			r.store(id, ev)
		}
	}
	return nil
}

// slotGearIDs is the distinct, ordered gear IDs of the registered slots.
func (r *erasureEvidenceRegistry) slotGearIDs() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]int64, 0, len(r.slots))
	for s := range r.slots {
		ids = append(ids, s.gearID)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// store writes ev into every registered slot of gearID.
func (r *erasureEvidenceRegistry) store(gearID int64, ev erasureEvidence) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for s := range r.slots {
		if s.gearID == gearID {
			s.evidence = ev
		}
	}
}

// readErasureEvidence reads the gear row of id if scope deletes it, else its
// closure if scope deletes that. A gear ID is never both (closures are written
// as the row is deleted, and IDs are never reused).
func readErasureEvidence(ctx context.Context, q sqlRunner, id int64, scope erasureScope) (erasureEvidence, error) {
	if scope.gearWhere != "" {
		ev := erasureEvidence{kind: erasureRow}
		err := q.QueryRowContext(ctx,
			`SELECT gearCatalogState, gearReviewRound FROM gear WHERE gearId = ? AND (`+scope.gearWhere+`)`,
			append([]any{id}, scope.gearArgs...)...).Scan(&ev.state, &ev.round)
		switch {
		case err == nil:
			return ev, nil
		case !isNoRows(err):
			return erasureEvidence{}, fmt.Errorf("capture evidence of gear %d: %w", id, err)
		}
	}
	if scope.closureWhere != "" {
		var one int
		err := q.QueryRowContext(ctx,
			`SELECT 1 FROM gear_contribution_closures WHERE sourceGearId = ? AND (`+scope.closureWhere+`)`,
			append([]any{id}, scope.closureArgs...)...).Scan(&one)
		switch {
		case err == nil:
			return erasureEvidence{kind: erasureClosure}, nil
		case !isNoRows(err):
			return erasureEvidence{}, fmt.Errorf("capture evidence of closure %d: %w", id, err)
		}
	}
	return erasureEvidence{}, nil
}
