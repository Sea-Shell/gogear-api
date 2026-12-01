package endpoints

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// In-flight erasure evidence (ADR-005 D-7; ARS-001 section 4, milestone D).
//
// What these tests are, and are not. The review routes do not exist, so no
// request registers a slot by itself and none of T-D1 to T-D8, T-D13 and T-D15
// to T-D23 can run end to end yet. Here:
//
//   - Helper level: the slot rule (T-D24), the observation read, the slot
//     lifecycle, isolation between slots and routers, and concurrent use.
//   - The two deleting handlers, DELETE /users/:user/delete and DELETE
//     /gear/:gear/delete, are the real ones, reached through the real router,
//     JWT middleware and route registration. The review side is the stand-in:
//     a slot registered by observeReview, the same call the review handlers
//     make (the whole request is tested in contribution_review_test.go), and the rule read from it afterwards. The competing
//     operations are real where a route or function exists (new-gear, submit,
//     registration delete, closeContribution and replaceContribution called in
//     inTx) and SQL where none exists (approve and decline).
//   - The 409/404 answers themselves, the pause seam between observation and
//     lock, and T-D1 to T-D8, T-D15 to T-D23 through HTTP are in
//     contribution_review_test.go. T-D25 below is the structural inventory only.

func (r *erasureEvidenceRegistry) evidenceOf(s *reviewSlot) erasureEvidence {
	r.mu.Lock()
	defer r.mu.Unlock()
	return s.evidence
}

func (r *erasureEvidenceRegistry) registered() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.slots)
}

// observe registers and observes like a review handler, and releases the slot
// when the test ends.
func observe(t *testing.T, reg *erasureEvidenceRegistry, q sqlRunner, gearID int64) *reviewSlot {
	t.Helper()
	s, err := reg.observeReview(context.Background(), q, gearID)
	if err != nil {
		t.Fatalf("observe gear %d: %v", gearID, err)
	}
	t.Cleanup(s.release)
	return s
}

// T-D24: the slot rule on its own.
func TestErasureEvidence_SlotRule(t *testing.T) {
	const r = 3
	for _, tc := range []struct {
		name string
		ev   erasureEvidence
		want bool
	}{
		{"closure", erasureEvidence{kind: erasureClosure}, true},
		{"waiting in a later round", erasureEvidence{kind: erasureRow, state: "waiting", round: r + 1}, true},
		{"declined in the observed round", erasureEvidence{kind: erasureRow, state: "not_approved", round: r}, true},
		{"approved in the observed round", erasureEvidence{kind: erasureRow, state: "approved", round: r}, true},
		{"declined in a later round", erasureEvidence{kind: erasureRow, state: "not_approved", round: r + 2}, true},
		{"still waiting in the observed round", erasureEvidence{kind: erasureRow, state: "waiting", round: r}, false},
		{"declined in an earlier round", erasureEvidence{kind: erasureRow, state: "not_approved", round: r - 1}, false},
		{"no evidence", erasureEvidence{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ev.showsRoundEnded(r); got != tc.want {
				t.Errorf("showsRoundEnded(%d) = %v, want %v", r, got, tc.want)
			}
		})
	}
}

// A slot that observed "not waiting" never reads its evidence, even when it
// holds one (ADR-005 D-7 "Use"): a request whose observation ran after the
// deletion, or after a decline, is judged by the state under its own lock.
func TestErasureEvidence_NotWaitingObservationNeverReadsTheSlot(t *testing.T) {
	e := newAuthzEnv(t)
	s := observe(t, e.Evidence, e.DB, 424242) // unknown ID: not waiting
	e.Evidence.store(424242, erasureEvidence{kind: erasureClosure})
	if s.roundEndedByErasure() {
		t.Error("a request that observed \"not waiting\" read its slot")
	}
}

// The observation is one autocommit read of committed state: "waiting in round
// r" or "not waiting" (every other state, and no row).
func TestObserveReview_ReadsCommittedState(t *testing.T) {
	w := newVisWorldApprovedOnly(t)
	e := w.env
	mk := e.seedPendingMaker("ZzObsMaker", w.a)
	waiting3 := e.seedVisGear("zz-obs-waiting", 10, w.a, "waiting", 3, nil, mk)
	declined := e.seedVisGear("zz-obs-declined", 10, w.a, "not_approved", 2, "zz-reason", mk)
	private := e.seedVisGear("zz-obs-private", 10, w.a, "private", 0, nil, mk)

	for _, tc := range []struct {
		name        string
		gear        int64
		wantWaiting bool
		wantRound   int64
	}{
		{"waiting in round 3", waiting3, true, 3},
		{"declined", declined, false, 0},
		{"private", private, false, 0},
		{"approved", w.approved, false, 0},
		{"no such gear", 777777, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := observe(t, e.Evidence, e.DB, tc.gear)
			round, waiting := s.observedWaiting()
			if waiting != tc.wantWaiting || round != tc.wantRound {
				t.Errorf("observation = (round %d, waiting %v), want (round %d, waiting %v)", round, waiting, tc.wantRound, tc.wantWaiting)
			}
		})
	}

	// A decision that has not committed is not observed: another connection
	// reads the last committed state, not the writer's pending one.
	tx, err := e.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE gear SET gearCatalogState = 'approved' WHERE gearId = ?`, waiting3); err != nil {
		t.Fatal(err)
	}
	s := observe(t, e.Evidence, e.DB, waiting3)
	if round, waiting := s.observedWaiting(); !waiting || round != 3 {
		t.Errorf("observed uncommitted state: (round %d, waiting %v)", round, waiting)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
}

// Lifecycle: registered before the read, gone when released, on every path;
// a failed observation leaves no slot; releasing twice is harmless.
func TestReviewSlot_Lifecycle(t *testing.T) {
	e := newAuthzEnv(t)
	reg := e.Evidence

	s1, err := reg.observeReview(context.Background(), e.DB, 1)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := reg.observeReview(context.Background(), e.DB, 1) // a second decision on the same gear
	if err != nil {
		t.Fatal(err)
	}
	if got := reg.registered(); got != 2 {
		t.Fatalf("registered slots = %d, want 2", got)
	}
	if ids := reg.slotGearIDs(); len(ids) != 1 || ids[0] != 1 {
		t.Errorf("slot gear IDs = %v, want [1]", ids)
	}
	s1.release()
	s1.release()
	if got := reg.registered(); got != 1 {
		t.Errorf("after releasing one slot twice, registered = %d, want 1", got)
	}
	s2.release()
	if got := reg.registered(); got != 0 {
		t.Errorf("after releasing both, registered = %d, want 0", got)
	}

	// The slot is registered before the observation read: at the moment the
	// source row is read, the slot is already there.
	var during int
	onFirstRead(t, "gear", "gearReviewRound", func() { during = reg.registered() })
	s3, err := reg.observeReview(context.Background(), e.DB, 1)
	if err != nil {
		t.Fatal(err)
	}
	readHook.Store(nil)
	s3.release()
	if during != 1 {
		t.Errorf("slots registered while the observation was read = %d, want 1", during)
	}

	// A failed observation read leaves nothing behind.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := reg.observeReview(ctx, e.DB, 1); err == nil {
		t.Fatal("observeReview with a cancelled context succeeded")
	}
	if got := reg.registered(); got != 0 {
		t.Errorf("a failed observation left %d slots", got)
	}

	// A handler that panics still releases (the deferred release runs).
	func() {
		defer func() { _ = recover() }()
		s, err := reg.observeReview(context.Background(), e.DB, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer s.release()
		panic("handler failure")
	}()
	if got := reg.registered(); got != 0 {
		t.Errorf("a panicking request left %d slots", got)
	}
}

// Isolation: evidence goes only to slots of the gear ID that was deleted, only
// in the registry of the router that deleted it, and a slot registered after
// the deletion starts empty.
func TestErasureEvidence_IsolatedBetweenSlotsAndRegistries(t *testing.T) {
	w := newDelWorld(t)
	e := w.env
	other := newErasureEvidenceRegistry() // another router's registry

	onWaiting := observe(t, e.Evidence, e.DB, w.waiting.Gear.ID)
	onWaitingToo := observe(t, e.Evidence, e.DB, w.waiting.Gear.ID)
	onOthersGear := observe(t, e.Evidence, e.DB, w.bWaiting.Gear.ID)
	elsewhere := observe(t, other, e.DB, w.waiting.Gear.ID)

	expectStatus(t, e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil), http.StatusOK)

	want := erasureEvidence{kind: erasureRow, state: "waiting", round: 1}
	for name, s := range map[string]*reviewSlot{"first": onWaiting, "second": onWaitingToo} {
		if got := e.Evidence.evidenceOf(s); got != want {
			t.Errorf("%s slot of the deleted gear holds %+v, want %+v", name, got, want)
		}
	}
	if got := e.Evidence.evidenceOf(onOthersGear); got.kind != erasureNone {
		t.Errorf("a slot on another user's gear holds %+v", got)
	}
	if got := other.evidenceOf(elsewhere); got.kind != erasureNone {
		t.Errorf("another router's slot holds %+v", got)
	}

	// A request that starts after the deletion inherits nothing: its
	// observation is "not waiting" and its slot is empty.
	late := observe(t, e.Evidence, e.DB, w.waiting.Gear.ID)
	if _, waiting := late.observedWaiting(); waiting || e.Evidence.evidenceOf(late).kind != erasureNone || late.roundEndedByErasure() {
		t.Error("a slot registered after the deletion holds an observation or evidence")
	}
}

// Capture with no slot registered reads no gear row at all: the deletion
// handlers keep their behavior, and ordinary traffic pays nothing.
func TestCapture_WithoutSlotsReadsNoGearState(t *testing.T) {
	w := newDelWorld(t)
	e := w.env
	var reads atomic.Int32
	h := func(table, column string) {
		if table == "gear" && column == "gearReviewRound" {
			reads.Add(1)
		}
	}
	readHook.Store(&h)
	t.Cleanup(func() { readHook.Store(nil) })

	expectStatus(t, e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil), http.StatusOK)
	if n := reads.Load(); n != 0 {
		t.Errorf("account deletion read gear review rounds %d times with no slot registered", n)
	}
	if e.Evidence.registered() != 0 {
		t.Error("the deletion registered a slot")
	}
}

// ADR-005 D-6 and D-7: the account deletion captures, for every registered
// slot, the committed state of what it deletes and nothing else.
func TestAccountDeletion_CapturesTheStateOfWhatItDeletes(t *testing.T) {
	w := newDelWorld(t)
	e := w.env

	slots := map[string]*reviewSlot{}
	for name, id := range map[string]int64{
		"private":               w.private.Gear.ID,
		"private bag":           w.privateBag.Gear.ID,
		"waiting":               w.waiting.Gear.ID,
		"declined":              w.declined,
		"closure merged":        w.closureMerged,
		"closure withdrawn":     w.closureWd,
		"approved contribution": w.approvedContribution, // stays
		"catalog gear":          w.approved,             // stays
		"B's waiting":           w.bWaiting.Gear.ID,
		"B's closure":           w.bClosure,
		"admin's waiting":       w.adminGear.Gear.ID,
		"unknown":               987654,
	} {
		slots[name] = observe(t, e.Evidence, e.DB, id)
	}
	if round, waiting := slots["waiting"].observedWaiting(); !waiting || round != 1 {
		t.Fatalf("seed: A's waiting gear observed as (%d, %v)", round, waiting)
	}

	expectStatus(t, e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil), http.StatusOK)

	row := func(state string, round int64) erasureEvidence {
		return erasureEvidence{kind: erasureRow, state: state, round: round}
	}
	for name, want := range map[string]erasureEvidence{
		"private":               row("private", 0),
		"private bag":           row("private", 0),
		"waiting":               row("waiting", 1),
		"declined":              row("not_approved", 1),
		"closure merged":        {kind: erasureClosure},
		"closure withdrawn":     {kind: erasureClosure},
		"approved contribution": {}, // kept: nothing was erased
		"catalog gear":          {},
		"B's waiting":           {},
		"B's closure":           {},
		"admin's waiting":       {},
		"unknown":               {},
	} {
		if got := e.Evidence.evidenceOf(slots[name]); got != want {
			t.Errorf("slot on %s holds %+v, want %+v", name, got, want)
		}
	}
	if left := e.Count("gear", "gearId = ?", w.waiting.Gear.ID); left != 0 {
		t.Error("the gear was not deleted")
	}

	// Cleanup: the slots go with their requests, and nothing else holds them.
	for _, s := range slots {
		s.release()
	}
	if got := e.Evidence.registered(); got != 0 {
		t.Errorf("%d slots left after every request ended", got)
	}
}

// The gear row of a contribution is deleted together with its owner's account
// after a round-ending operation: the slot keeps the committed state that the
// deletion erased, and the rule reads it (ADR-005 D-7; the review side is
// emulated, see the file comment). One case per way a round ends.
func TestAccountDeletion_EvidenceAfterEachWayARoundEnds(t *testing.T) {
	ctx := context.Background()
	type step struct {
		w *delWorld
		t *testing.T
	}
	decline := func(s step, id int64) {
		s.w.env.mustExec(`UPDATE gear SET gearCatalogState = 'not_approved', gearStateReason = 'zz' WHERE gearId = ?`, id)
	}
	resubmit := func(s step, id int64) {
		expectStatus(s.t, s.w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/submit", id), s.w.tokA, nil), http.StatusOK)
	}
	inTxOrFail := func(s step, fn func(tx *sql.Tx) error) {
		if err := inTx(ctx, s.w.env.DB, fn); err != nil {
			s.t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name   string
		end    func(s step, id int64)
		erased bool // the gear row is deleted with the account (an approved contribution is kept)
		ended  bool // the rule's answer for a request that observed "waiting in round 1"
	}{
		{"nothing ends the round (T-D7, T-D21)", func(step, int64) {}, true, false},
		{"declined (T-D17)", decline, true, true},
		{"declined and sent again (T-D18)", func(s step, id int64) { decline(s, id); resubmit(s, id) }, true, true},
		{"approved: the contribution is kept", func(s step, id int64) {
			s.w.env.mustExec(`UPDATE gear SET gearCatalogState = 'approved' WHERE gearId = ?`, id)
			s.w.env.mustExec(`UPDATE manufacture SET manufactureState = 'approved' WHERE manufactureId = (SELECT gearManufactureId FROM gear WHERE gearId = ?)`, id)
		}, false, false},
		{"merged by an admin (T-D15)", func(s step, id int64) {
			inTxOrFail(s, func(tx *sql.Tx) error {
				_, err := closeContribution(ctx, tx, closureMerged, id, s.w.approved)
				return err
			})
		}, true, true},
		{"replaced by the contributor (T-D16)", func(s step, id int64) {
			inTxOrFail(s, func(tx *sql.Tx) error { _, _, err := replaceContribution(ctx, tx, id, s.w.approved, s.w.a); return err })
		}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDelWorld(t) // each case deletes the account, so each has its own world
			e := w.env
			id := w.create(w.tokA, w.body(map[string]any{"gear_name": "zz-ev-gear", "new_manufacture_name": "ZzEvMaker", "catalog_state": "catalog"})).Gear.ID
			s := observe(t, e.Evidence, e.DB, id)
			if round, waiting := s.observedWaiting(); !waiting || round != 1 {
				t.Fatalf("observation = (%d, %v), want waiting in round 1", round, waiting)
			}
			tc.end(step{w, t}, id)
			expectStatus(t, e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil), http.StatusOK)

			if gone := e.Count("gear", "gearId = ?", id) == 0; gone != tc.erased {
				t.Fatalf("gear row erased = %v, want %v", gone, tc.erased)
			}
			if e.Count("gear_contribution_closures", "sourceGearId = ?", id) != 0 {
				t.Fatal("the closure was not erased")
			}
			if got := s.roundEndedByErasure(); got != tc.ended {
				t.Errorf("roundEndedByErasure = %v (evidence %+v), want %v", got, e.Evidence.evidenceOf(s), tc.ended)
			}
		})
	}
}

// All or nothing, with a slot in place (T-D22, T-D23 at helper level): a
// deletion that fails after its capture rolls back; the slot holds only
// committed state, which is still true; the retry captures again and replaces
// it with the state committed in between.
func TestAccountDeletion_RollbackLeavesOnlyCommittedFacts(t *testing.T) {
	for _, tc := range []struct{ name, table string }{
		{"closure step", "gear_contribution_closures"},
		{"gear step", "gear"},
		{"maker step", "manufacture"},
		{"final user delete", "users"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDelWorld(t)
			e := w.env
			s := observe(t, e.Evidence, e.DB, w.waiting.Gear.ID)
			sc := observe(t, e.Evidence, e.DB, w.closureMerged)
			before := e.dump("users", "") + e.dump("gear", "") + e.dump("manufacture", "") + e.dump("gear_contribution_closures", "") +
				e.dump("user_gear_registrations", "") + e.dump("loadouts", "") + e.dump("loadout_items", "")
			e.mustExec(`CREATE TRIGGER zz_fail_step BEFORE DELETE ON ` + tc.table + ` BEGIN SELECT RAISE(ABORT, 'injected failure'); END`)

			expectStatus(t, e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil), http.StatusInternalServerError)
			after := e.dump("users", "") + e.dump("gear", "") + e.dump("manufacture", "") + e.dump("gear_contribution_closures", "") +
				e.dump("user_gear_registrations", "") + e.dump("loadouts", "") + e.dump("loadout_items", "")
			if after != before {
				t.Fatal("a failed deletion changed stored rows")
			}
			// Captured before the first write: the committed state, not a
			// state the failed transaction wrote.
			if got, want := e.Evidence.evidenceOf(s), (erasureEvidence{kind: erasureRow, state: "waiting", round: 1}); got != want {
				t.Errorf("after the rollback the slot holds %+v, want the committed %+v", got, want)
			}
			if got := e.Evidence.evidenceOf(sc); got.kind != erasureClosure {
				t.Errorf("after the rollback the closure slot holds %+v", got)
			}
			if s.roundEndedByErasure() {
				t.Error("a rolled-back deletion made a request that observed round 1 a race loser (false 409)")
			}

			// Committed history moves on (a decline, as the review route will
			// write it), the fault goes, and the retry commits: the evidence
			// is replaced by the later committed state.
			e.mustExec(`UPDATE gear SET gearCatalogState = 'not_approved', gearStateReason = 'zz' WHERE gearId = ?`, w.waiting.Gear.ID)
			e.mustExec(`DROP TRIGGER zz_fail_step`)
			expectStatus(t, e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil), http.StatusOK)
			if got, want := e.Evidence.evidenceOf(s), (erasureEvidence{kind: erasureRow, state: "not_approved", round: 1}); got != want {
				t.Errorf("after the retry the slot holds %+v, want %+v", got, want)
			}
			if !s.roundEndedByErasure() {
				t.Error("the decline that committed before the erasure was not seen")
			}
		})
	}
}

// Deletions that are refused, or that delete nothing, capture nothing.
func TestAccountDeletion_RefusedRequestsCaptureNothing(t *testing.T) {
	w := newDelWorld(t)
	e := w.env
	root := e.permanentAdmin()
	rootTok := e.Token(root, true)
	rootGear := w.create(rootTok, w.body(map[string]any{"gear_name": "zz-ev-root-private", "new_manufacture_name": "ZzEvRootMaker"}))

	onA := observe(t, e.Evidence, e.DB, w.waiting.Gear.ID)
	onRoot := observe(t, e.Evidence, e.DB, rootGear.Gear.ID)

	// Another user's account, an admin's too: 403 before the transaction.
	expectStatus(t, e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokB, nil), http.StatusForbidden)
	expectStatus(t, e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokC, nil), http.StatusForbidden)
	// The permanent admin: refused inside the transaction, before the capture.
	expectStatus(t, e.Do(http.MethodDelete, userPath(root, "delete"), rootTok, nil), http.StatusForbidden)
	// Another user's deletion does not reach A's slot.
	expectStatus(t, e.Do(http.MethodDelete, userPath(w.b, "delete"), w.tokB, nil), http.StatusOK)

	for name, s := range map[string]*reviewSlot{"A's gear": onA, "the permanent admin's gear": onRoot} {
		if got := e.Evidence.evidenceOf(s); got.kind != erasureNone {
			t.Errorf("%s: slot holds %+v after requests that deleted nothing of it", name, got)
		}
	}
}

// DELETE /gear/:gear/delete (admin catalog, approved gear only under D-2)
// captures the approved row it deletes (T-D19 at helper level), and only that.
func TestGearDelete_CapturesTheApprovedRowItDeletes(t *testing.T) {
	w := newDelWorld(t)
	e := w.env
	del := func(tok string, id int64) int {
		return e.Do(http.MethodDelete, fmt.Sprintf("/api/v1/gear/%d/delete", id), tok, nil).Code
	}

	// An approved contribution (round 1) with no registration left: an admin
	// deletes it after a decision approved it (T-D19).
	contribution := w.create(w.tokB, w.body(map[string]any{"gear_name": "zz-ev-contrib", "new_manufacture_name": "ZzEvContribMaker", "catalog_state": "catalog"}))
	cid := contribution.Gear.ID
	s := observe(t, e.Evidence, e.DB, cid)
	e.mustExec(`UPDATE gear SET gearCatalogState = 'approved' WHERE gearId = ?`, cid)
	e.mustExec(`UPDATE manufacture SET manufactureState = 'approved' WHERE manufactureId = ?`, contribution.Gear.Maker)
	expectStatus(t, e.Do(http.MethodDelete, fmt.Sprintf("/api/v1/usergear/registration/%d/delete", contribution.Registration.ID), w.tokB, nil), http.StatusOK)

	// Not an admin, and hidden gear (404 to an admin): nothing is captured.
	if code := del(w.tokB, cid); code != http.StatusForbidden {
		t.Fatalf("non-admin delete = %d, want 403", code)
	}
	hidden := observe(t, e.Evidence, e.DB, w.waiting.Gear.ID)
	if code := del(w.tokC, w.waiting.Gear.ID); code != http.StatusNotFound {
		t.Fatalf("admin delete of a waiting contribution = %d, want 404", code)
	}
	if code := del(w.tokC, 987654); code != http.StatusNotFound {
		t.Fatalf("admin delete of an unknown ID = %d, want 404", code)
	}
	if got := e.Evidence.evidenceOf(s); got.kind != erasureNone {
		t.Fatalf("a refused request captured %+v", got)
	}
	if got := e.Evidence.evidenceOf(hidden); got.kind != erasureNone {
		t.Fatalf("a delete of hidden gear (404) captured %+v", got)
	}

	// Makers and categories are not gear: deleting the maker or the category
	// whose number equals a watched approved gear ID captures nothing. (Both
	// base rows are ID 1, as is the first approved gear; both are referenced,
	// so both deletes are 409 and change nothing.)
	if w.approved != 1 {
		t.Fatalf("fixture: the first approved gear has ID %d, the base maker and category have ID 1", w.approved)
	}
	byTable := observe(t, e.Evidence, e.DB, w.approved)
	expectStatus(t, e.Do(http.MethodDelete, "/api/v1/category/1/delete", w.tokC, nil), http.StatusConflict)
	expectStatus(t, e.Do(http.MethodDelete, "/api/v1/manufacture/1/delete", w.tokC, nil), http.StatusConflict)
	if got := e.Evidence.evidenceOf(byTable); got.kind != erasureNone {
		t.Errorf("a maker or category delete captured gear evidence %+v", got)
	}

	// The real delete, as admin.
	expectStatus(t, e.Do(http.MethodDelete, fmt.Sprintf("/api/v1/gear/%d/delete", cid), w.tokC, nil), http.StatusOK)
	if e.Count("gear", "gearId = ?", cid) != 0 {
		t.Fatal("the gear was not deleted")
	}
	if got, want := e.Evidence.evidenceOf(s), (erasureEvidence{kind: erasureRow, state: "approved", round: 1}); got != want {
		t.Errorf("slot holds %+v, want %+v", got, want)
	}
	if round, waiting := s.observedWaiting(); !waiting || round != 1 || !s.roundEndedByErasure() {
		t.Errorf("a request that observed round 1 before the approval is not a race loser: observation (%d, %v)", round, waiting)
	}
}

// A gear delete the database refuses (still referenced: 409) has captured the
// committed state first, and the row is untouched: the evidence is a true fact
// about a row that still exists, and it is only read after a later deletion.
func TestGearDelete_RefusedByReferencesKeepsRowAndCapturesCommittedState(t *testing.T) {
	w := newDelWorld(t)
	e := w.env
	s := observe(t, e.Evidence, e.DB, w.approved)
	reg := e.SeedRegistration(w.b, w.approved) // a registration references the gear
	before := e.dump("gear", "")

	expectStatus(t, e.Do(http.MethodDelete, fmt.Sprintf("/api/v1/gear/%d/delete", w.approved), w.tokC, nil), http.StatusConflict)
	if e.dump("gear", "") != before || e.Count("user_gear_registrations", "userGearRegistrationId = ?", reg) != 1 {
		t.Fatal("a refused delete changed stored rows")
	}
	if got, want := e.Evidence.evidenceOf(s), (erasureEvidence{kind: erasureRow, state: "approved", round: 0}); got != want {
		t.Errorf("slot holds %+v, want %+v", got, want)
	}
}

// Many requests and deletions at once, for the race detector: slots are
// registered, observed, captured into and released concurrently, and nothing
// is left registered.
func TestErasureEvidence_ConcurrentUse(t *testing.T) {
	e := newAuthzEnv(t)
	reg := e.Evidence
	mk := e.seedPendingMaker("ZzConcMaker", e.SeedUser("conc", "conc@example.com", false))
	waiting := e.seedVisGear("zz-conc", 5, nil, "approved", 0, nil, mk)

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 25 {
				s, err := reg.observeReview(context.Background(), e.DB, waiting)
				if err != nil {
					t.Error(err)
					return
				}
				_ = s.roundEndedByErasure()
				s.release()
			}
		}()
		go func() {
			defer wg.Done()
			for range 25 {
				if err := reg.captureGearDeletion(context.Background(), e.DB, waiting); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if got := reg.registered(); got != 0 {
		t.Errorf("%d slots left", got)
	}
}

// A failing capture read is an error, not a silent skip: the handlers turn it
// into a 500 and the transaction rolls back with nothing written.
func TestCapture_ReadErrorIsReturned(t *testing.T) {
	e := newAuthzEnv(t)
	observe(t, e.Evidence, e.DB, 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := e.Evidence.captureGearDeletion(ctx, e.DB, 1)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Errorf("capture with a cancelled context = %v, want an error wrapping context.Canceled", err)
	}
}

// T-D25 (structural, not behavioral proof): every statement in pkg/api that
// deletes from gear or gear_contribution_closures sits in a function that
// captures first, or is on the short list of the accepted exception. A new
// deleting statement fails here until its author lists it, with the reason.
func TestDeletingStatementsCaptureFirst(t *testing.T) {
	// function name -> why it needs no capture of its own ("" = it captures)
	known := map[string]string{
		"DeleteUser":        "",
		"deleteCatalogRow":  "",
		"closeContribution": "ADR-005 D-4: writes the closure in the transaction that deletes the source, so a later request finds the closure",
	}
	captureCalls := map[string]bool{"captureAccountDeletion": true, "captureGearDeletion": true}
	deleting := func(s string) bool {
		up := strings.ToUpper(s)
		for _, table := range []string{"GEAR", "GEAR_CONTRIBUTION_CLOSURES", "%S"} {
			// "DELETE FROM %s" is a generic delete: it may reach gear.
			if i := strings.Index(up, "DELETE FROM "+table); i >= 0 {
				rest := up[i+len("DELETE FROM "+table):]
				if rest == "" || !(rest[0] == '_' || rest[0] >= 'A' && rest[0] <= 'Z' || rest[0] >= '0' && rest[0] <= '9') {
					return true
				}
			}
		}
		return false
	}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var firstCapture, firstDelete token.Pos
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if sel, ok := n.Fun.(*ast.SelectorExpr); ok && captureCalls[sel.Sel.Name] && (firstCapture == 0 || n.Pos() < firstCapture) {
						firstCapture = n.Pos()
					}
				case *ast.BasicLit:
					if n.Kind == token.STRING && deleting(n.Value) && (firstDelete == 0 || n.Pos() < firstDelete) {
						firstDelete = n.Pos()
					}
				}
				return true
			})
			if firstDelete == 0 {
				continue
			}
			found[fn.Name.Name] = true
			reason, listed := known[fn.Name.Name]
			switch {
			case !listed:
				t.Errorf("%s (%s) deletes from gear or its closures and is not on the capture list: capture first, or list it with the reason", fn.Name.Name, file)
			case reason == "" && (firstCapture == 0 || firstCapture > firstDelete):
				t.Errorf("%s (%s) deletes before it captures the in-flight erasure evidence", fn.Name.Name, file)
			}
		}
	}
	var missing []string
	for name := range known {
		if !found[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("listed functions no longer delete gear or closures (update the list): %v", missing)
	}
}
