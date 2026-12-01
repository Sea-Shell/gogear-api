package endpoints

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sea-Shell/gogear-api/pkg/models"
)

// The approve and decline writes of an admin's decision on a waiting
// contribution (BR-033 AC-3, AC-5, AC-6; OC-002 G-1, G-2, G-4; ADR-005 D-1 and
// D-6; ARS-001 section 4, milestone D): approveContribution,
// declineContribution and checkDeclineReason in contribution_decide.go.
//
// What is real and what is not:
//
//   - These tests call the functions directly; the review routes that reach them
//     are tested through HTTP in contribution_review_test.go. Every test calls
//     the function inside the same inTx the routes use, on a file database opened with utils.SQLiteDSN (BEGIN
//     IMMEDIATE, foreign keys on, WAL, every trigger and CHECK of migration
//     000013 in force). The decision order of ADR-005 D-7 (401 and 403, the
//     source's 404, the observation and same-round rule, erasure evidence, the
//     409 body) is not tested here; see contribution_review_test.go. The
//     concurrency test below runs two real transactions against one file; it is
//     not an HTTP race.
//   - The contribution, its registrations, A's loadout, items, bags, ticks and
//     containers are created through the real routes (newCLWorld). Everything
//     read after the call (catalog and maker reads as B and as an admin, the
//     contribution list, the loadout, the public view, a registration by B) goes
//     through the real routes with real tokens. Fixtures written by SQL are
//     named where they appear: one legacy loadout item and the public flag of
//     A's loadout (newCLWorld), and a second, admin-added approved gear row.
//   - Faults are database triggers that abort one statement; they are not real
//     disk or lock failures.

// ---- helpers -----------------------------------------------------------------

func (w *clWorld) decideIn(fn func(tx *sql.Tx) (models.Gear, error)) (models.Gear, error) {
	var g models.Gear
	err := inTx(clCtx, w.env.DB, func(tx *sql.Tx) error {
		var err error
		g, err = fn(tx)
		return err
	})
	return g, err
}

func (w *clWorld) approveIn(id int64) (models.Gear, error) {
	return w.decideIn(func(tx *sql.Tx) (models.Gear, error) { return approveContribution(clCtx, tx, id) })
}

func (w *clWorld) declineIn(id int64, reason string) (models.Gear, error) {
	return w.decideIn(func(tx *sql.Tx) (models.Gear, error) { return declineContribution(clCtx, tx, id, reason) })
}

// decisionSnapshot is every table as stored, with the source gear row and its
// maker taken out and compared apart: a decision may change those two rows and
// only in the columns the caller names.
func (w *clWorld) decisionSnapshot(gearSkip, makerSkip []string) map[string]string {
	e := w.env
	out := e.everyTable()
	out["gear"] = e.dumpTable("gear", fmt.Sprintf("gearId <> %d", w.x))
	out["manufacture"] = e.dumpTable("manufacture", fmt.Sprintf("manufactureId <> %d", w.makerX))
	out["gear:x"] = e.dumpTable("gear", fmt.Sprintf("gearId = %d", w.x), gearSkip...)
	out["manufacture:x"] = e.dumpTable("manufacture", fmt.Sprintf("manufactureId = %d", w.makerX), makerSkip...)
	return out
}

type storedDecision struct {
	State  string
	Reason *string
	Moved  *string
	Round  int
	Maker  string
}

func (w *clWorld) stored(gear, maker int64) storedDecision {
	w.env.T.Helper()
	var s storedDecision
	if err := w.env.DB.QueryRow(
		`SELECT gearCatalogState, gearStateReason, gearStateChangedAt, gearReviewRound FROM gear WHERE gearId = ?`, gear).
		Scan(&s.State, &s.Reason, &s.Moved, &s.Round); err != nil {
		w.env.T.Fatal(err)
	}
	if err := w.env.DB.QueryRow(`SELECT manufactureState FROM manufacture WHERE manufactureId = ?`, maker).Scan(&s.Maker); err != nil {
		w.env.T.Fatal(err)
	}
	return s
}

// oldStamp is written over the contribution's state-change time before a
// decision, so a decision that forgets to write the time cannot pass by
// leaving the time of the earlier send in place. SQL fixture.
const oldStamp = "2020-01-01T00:00:00.000Z"

func (w *clWorld) ageStateChange() {
	w.env.mustExec(`UPDATE gear SET gearStateChangedAt = ? WHERE gearId = ?`, oldStamp, w.x)
}

// decidedJustNow requires the stored time to be the moment of the decision:
// after oldStamp and not in the future.
func decidedJustNow(t *testing.T, s *string) {
	t.Helper()
	ts := parseStamp(t, s)
	if !ts.After(time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)) || ts.After(time.Now().Add(time.Minute)) {
		t.Errorf("state change time %s is not the time of the decision", *s)
	}
}

func parseStamp(t *testing.T, s *string) time.Time {
	t.Helper()
	if s == nil {
		t.Fatal("gearStateChangedAt is NULL")
	}
	ts, err := time.Parse("2006-01-02T15:04:05.000Z", *s)
	if err != nil {
		t.Fatalf("gearStateChangedAt %q is not the stored timestamp format: %v", *s, err)
	}
	return ts
}

// visibleToOthers reports what B and the admin get for X and for its maker,
// against an ID that was never issued (OC-002 G-2): shown is true when both
// read both rows, hidden is true when every read is exactly the unknown-ID
// answer.
func (w *clWorld) visibleToOthers() (shown, hidden bool) {
	w.env.T.Helper()
	unknownGear, unknownGearBody := w.get(w.tokB, "/api/v1/gear/999999/get")
	unknownMaker, unknownMakerBody := w.get(w.tokB, "/api/v1/manufacture/999999/get")
	shown, hidden = true, true
	for _, tok := range []string{w.tokB, w.tokC} {
		gc, gb := w.get(tok, fmt.Sprintf("/api/v1/gear/%d/get", w.x))
		mc, mb := w.get(tok, fmt.Sprintf("/api/v1/manufacture/%d/get", w.makerX))
		if gc != http.StatusOK || mc != http.StatusOK {
			shown = false
		}
		// The maker's not-found body repeats the ID that was asked for, as it
		// does for any unknown ID; everything else must be the same.
		mb = strings.ReplaceAll(mb, fmt.Sprintf("%q", fmt.Sprint(w.makerX)), `"999999"`)
		if gc != unknownGear || gb != unknownGearBody || mc != unknownMaker || mb != unknownMakerBody {
			hidden = false
		}
	}
	return shown, hidden
}

// aKeeps is what A's loadout reports apart from the gear: every item and place
// value the decision must leave alone.
func (w *clWorld) aKeeps() string {
	items, places := w.keepsOf(w.full(w.tokA, w.lo))
	return strings.Join(items, "\n") + "\n--\n" + strings.Join(places, "\n")
}

// ---- the defining tests --------------------------------------------------------

// BR-033 AC-3 and AC-8's spirit, ADR-005 D-1: the stored rows of every table
// are the same after an approval except the gear row's state, time and
// contributed name (written once, BR-034 AC-1) and the maker's state. The round, creator and weight stay, nothing of A's
// registrations or loadout changes, and the gear and its maker become visible
// to everyone through the ordinary reads.
func TestApproveContribution_RowDiffAndVisibility(t *testing.T) {
	w := newCLWorld(t, "waiting")
	if shown, hidden := w.visibleToOthers(); shown || !hidden {
		t.Fatalf("before the decision the gear and maker are shown=%v hidden=%v, want hidden from B and the admin", shown, hidden)
	}
	if got := w.stored(w.x, w.makerX); got.State != "waiting" || got.Round != 1 || got.Maker != "pending" {
		t.Fatalf("setup: %+v", got)
	}
	w.ageStateChange()
	before := w.decisionSnapshot([]string{"gearCatalogState", "gearStateChangedAt", "gearContributedName"}, []string{"manufactureState"})
	keeps := w.aKeeps()
	publicBefore := w.publicItems()
	regsBefore := w.registrationGears(w.a)

	reply, err := w.approveIn(w.x)
	if err != nil {
		t.Fatal(err)
	}

	sameTables(t, "after the approval", before, w.decisionSnapshot([]string{"gearCatalogState", "gearStateChangedAt", "gearContributedName"}, []string{"manufactureState"}))
	got := w.stored(w.x, w.makerX)
	if got.State != "approved" || got.Reason != nil || got.Round != 1 || got.Maker != "approved" {
		t.Errorf("stored = %+v, want approved, no reason, round 1, maker approved", got)
	}
	decidedJustNow(t, got.Moved)
	var contributed *string
	if err := w.env.DB.QueryRow(`SELECT gearContributedName FROM gear WHERE gearId = ?`, w.x).Scan(&contributed); err != nil {
		t.Fatal(err)
	}
	if contributed == nil || *contributed != "zz-cl-x" {
		t.Errorf("contributed name after the approval = %v, want the name at approval, zz-cl-x", contributed)
	}
	if reply.GearID == nil || *reply.GearID != w.x || reply.GearCatalogState != "approved" || reply.GearStateReason != nil {
		t.Errorf("reply = %+v, want gear %d approved without a reason", reply, w.x)
	}

	if shown, hidden := w.visibleToOthers(); !shown || hidden {
		t.Errorf("after the approval the gear and maker are shown=%v hidden=%v for B and the admin, want shown", shown, hidden)
	}
	if code, body := w.get(w.tokB, "/api/v1/gear/list?limit=100"); code != http.StatusOK || !strings.Contains(body, "zz-cl-x") {
		t.Errorf("B's catalog list = %d, want it to list the approved gear", code)
	}
	if after := w.aKeeps(); after != keeps {
		t.Errorf("A's loadout changed:\n%s\nwas\n%s", after, keeps)
	}
	if after := w.registrationGears(w.a); after != regsBefore {
		t.Errorf("A's registrations changed: %s, was %s", after, regsBefore)
	}
	if after := w.publicItems(); after <= publicBefore {
		t.Errorf("public view items %d -> %d, want the approved gear's items listed (OC-002 G-5)", publicBefore, after)
	}
	// B can now register it like any catalog gear; their registration is B's own.
	w.call(http.MethodPut, "/api/v1/usergear/insert", w.tokB, map[string]any{"usergear_gear_id": w.x}, http.StatusOK)

	list := w.list(w.tokA)
	var found bool
	for _, it := range list {
		if it.GearID != nil && *it.GearID == w.x {
			found = true
			if it.State != "approved" || it.Reason != nil {
				t.Errorf("A's contribution list shows %+v, want approved", it)
			}
		}
	}
	if !found {
		t.Errorf("A's contribution list lost the approved contribution (round >= 1 stays a contribution)")
	}
}

// BR-033 AC-5: declined, with the reason as the admin gave it. The gear stays
// hidden from B and the admin and usable by A; the maker stays pending; nothing
// else is written. A sends it again and the next round can be decided.
func TestDeclineContribution_RowDiffAndLaterRound(t *testing.T) {
	w := newCLWorld(t, "waiting")
	skipGear := []string{"gearCatalogState", "gearStateReason", "gearStateChangedAt"}
	w.ageStateChange()
	before := w.decisionSnapshot(skipGear, nil)
	keeps := w.aKeeps()
	regsBefore := w.registrationGears(w.a)
	publicBefore := w.publicItems()

	const reason = "  Dupliserer «Nano Puff»; vekt mangler\n"
	reply, err := w.declineIn(w.x, reason)
	if err != nil {
		t.Fatal(err)
	}

	sameTables(t, "after the decline", before, w.decisionSnapshot(skipGear, nil))
	got := w.stored(w.x, w.makerX)
	if got.State != "not_approved" || got.Reason == nil || *got.Reason != reason || got.Round != 1 || got.Maker != "pending" {
		t.Errorf("stored = %+v, want not_approved with the reason verbatim, round 1, maker pending", got)
	}
	decidedJustNow(t, got.Moved)
	if reply.GearCatalogState != "not_approved" || reply.GearStateReason == nil || *reply.GearStateReason != reason {
		t.Errorf("reply = %+v, want not_approved with the reason", reply)
	}

	if shown, hidden := w.visibleToOthers(); shown || !hidden {
		t.Errorf("after the decline the gear and maker are shown=%v hidden=%v, want still hidden from B and the admin", shown, hidden)
	}
	if after := w.aKeeps(); after != keeps {
		t.Errorf("A's loadout changed:\n%s\nwas\n%s", after, keeps)
	}
	if after := w.registrationGears(w.a); after != regsBefore {
		t.Errorf("A's registrations changed: %s, was %s", after, regsBefore)
	}
	if after := w.publicItems(); after != publicBefore {
		t.Errorf("public view items %d -> %d, want unchanged", publicBefore, after)
	}
	// Still usable by A (BR-033 AC-5, DC-1), and A sees the reason.
	w.call(http.MethodPut, "/api/v1/usergear/insert", w.tokA, map[string]any{"usergear_gear_id": w.x}, http.StatusOK)
	var seen *string
	for _, it := range w.list(w.tokA) {
		if it.GearID != nil && *it.GearID == w.x && it.State == "not_approved" {
			seen = it.Reason
		}
	}
	if seen == nil || *seen != reason {
		t.Errorf("A's contribution list shows reason %v, want %q", seen, reason)
	}

	// Decided once: a second decision on the declined round is not a write.
	if _, err := w.approveIn(w.x); !errors.Is(err, errDecideContract) {
		t.Errorf("approve of a declined contribution: err = %v, want the contract error", err)
	}

	// A sends it again through the real route: a new round, the reason is
	// cleared, and that round can be approved.
	w.call(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/submit", w.x), w.tokA, nil, http.StatusOK)
	if got := w.stored(w.x, w.makerX); got.State != "waiting" || got.Round != 2 || got.Reason != nil {
		t.Fatalf("after sending again: %+v, want waiting in round 2 without a reason", got)
	}
	if _, err := w.approveIn(w.x); err != nil {
		t.Fatalf("approve of round 2: %v", err)
	}
	if got := w.stored(w.x, w.makerX); got.State != "approved" || got.Round != 2 || got.Maker != "approved" {
		t.Errorf("after approving round 2: %+v", got)
	}
}

// What the write leaves alone about the maker: an already approved maker is not
// touched, and a pending maker that other, still hidden gear of the creator
// also uses becomes approved with the contribution (ADR-005 D-1) while that
// other gear stays hidden; a decline never approves it.
func TestDecideContribution_MakerRules(t *testing.T) {
	t.Run("approved maker stays as it is", func(t *testing.T) {
		w := newCLWorld(t, "waiting")
		y := w.contribute(w.tokA, "zz-dec-existing-maker", map[string]any{"new_manufacture_name": nil, "manufacture_id": 1})
		makerBefore := w.env.dumpTable("manufacture", "")
		if _, err := w.approveIn(y.Gear.ID); err != nil {
			t.Fatal(err)
		}
		if after := w.env.dumpTable("manufacture", ""); after != makerBefore {
			t.Errorf("manufacture changed:\n%s\nwas\n%s", after, makerBefore)
		}
	})

	t.Run("pending maker shared with hidden gear", func(t *testing.T) {
		w := newCLWorld(t, "waiting")
		// A second item of A that uses the same pending maker and stays private.
		priv := w.private(w.tokA, "zz-dec-private-same-maker", map[string]any{"new_manufacture_name": nil, "manufacture_id": w.makerX})
		if _, err := w.approveIn(w.x); err != nil {
			t.Fatal(err)
		}
		if got := w.stored(w.x, w.makerX); got.Maker != "approved" {
			t.Errorf("maker = %s, want approved", got.Maker)
		}
		wantCode, wantBody := w.get(w.tokB, "/api/v1/gear/999999/get")
		for _, tok := range []string{w.tokB, w.tokC} {
			if code, body := w.get(tok, fmt.Sprintf("/api/v1/gear/%d/get", priv.Gear.ID)); code != wantCode || body != wantBody {
				t.Errorf("a read of A's private item that shares the maker = %d %s, want the unknown-gear answer %d %s", code, body, wantCode, wantBody)
			}
		}
		if got := w.storedGear(priv.Gear.ID); got.State != "private" || got.Round != 0 {
			t.Errorf("A's private item = %+v, want untouched", got)
		}
		if names, _ := w.listNames(w.tokB, "/api/v1/gear/list?limit=100"); strings.Contains(strings.Join(names, ","), "zz-dec-private-same-maker") {
			t.Errorf("B's catalog list shows A's private item: %v", names)
		}
	})

	t.Run("decline keeps the maker pending", func(t *testing.T) {
		w := newCLWorld(t, "waiting")
		if _, err := w.declineIn(w.x, "no"); err != nil {
			t.Fatal(err)
		}
		if got := w.stored(w.x, w.makerX); got.Maker != "pending" {
			t.Errorf("maker = %s, want pending", got.Maker)
		}
	})
}

// The invariant ADR-005 D-6 relies on: approved gear never keeps a pending
// maker, otherwise the creator's account deletion refuses with 500. After an
// approval, A's account deletion succeeds, the approved gear stays with its
// round and no creator, and its maker stays, approved.
func TestApproveContribution_CreatorAccountDeletionStillWorks(t *testing.T) {
	w := newCLWorld(t, "waiting")
	if _, err := w.approveIn(w.x); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, w.env.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil), http.StatusOK)

	var state string
	var creator *int64
	var round int
	if err := w.env.DB.QueryRow(`SELECT gearCatalogState, gearCreatorUserId, gearReviewRound FROM gear WHERE gearId = ?`, w.x).Scan(&state, &creator, &round); err != nil {
		t.Fatal(err)
	}
	if state != "approved" || creator != nil || round != 1 {
		t.Errorf("approved gear after the creator's deletion = %s creator=%v round=%d, want approved, no creator, round 1", state, creator, round)
	}
	if got := w.stored(w.x, w.makerX); got.Maker != "approved" {
		t.Errorf("maker = %s, want approved and kept", got.Maker)
	}
	if shown, _ := w.visibleToOthers(); !shown {
		t.Errorf("the approved gear is no longer visible after its creator left")
	}
}

// The test fixtures of the contributor-route tests write an approval and a
// decline by SQL (coWorld.approve, coWorld.decline) because no review write
// existed. The real writes must produce the same gear and maker rows, so those
// tests stood in for the real thing; only the time differs.
func TestDecideContribution_MatchesTheSQLStandIns(t *testing.T) {
	for _, tc := range []struct {
		name  string
		real  func(w *clWorld) error
		stand func(w *coWorld, id int64)
	}{
		{"approve",
			func(w *clWorld) error { _, err := w.approveIn(w.x); return err },
			func(w *coWorld, id int64) {
				w.approve(id, coT11)
				w.env.mustExec(`UPDATE manufacture SET manufactureState = 'approved' WHERE manufactureId = (SELECT gearManufactureId FROM gear WHERE gearId = ?)`, id)
			}},
		{"decline",
			func(w *clWorld) error { _, err := w.declineIn(w.x, "zz-reason"); return err },
			func(w *coWorld, id int64) { w.decline(id, "zz-reason", coT11) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			realWorld := newCLWorld(t, "waiting")
			standWorld := newCLWorld(t, "waiting")
			if err := tc.real(realWorld); err != nil {
				t.Fatal(err)
			}
			tc.stand(standWorld.coWorld, standWorld.x)
			for _, table := range []string{"gear", "manufacture"} {
				got := realWorld.env.dumpTable(table, "", "gearStateChangedAt", "gearCreatedAt")
				want := standWorld.env.dumpTable(table, "", "gearStateChangedAt", "gearCreatedAt")
				if got != want {
					t.Errorf("table %s differs from the stand-in:\n%s\nstand-in:\n%s", table, got, want)
				}
			}
		})
	}
}

// ---- refusals ---------------------------------------------------------------------

// Both writes act only on a waiting contribution. Every other source, and a
// blank reason, is the contract error (a defect in the caller, never a client
// refusal) and writes nothing.
func TestDecideContribution_RefusesWhatTheRoutesMustHaveRefused(t *testing.T) {
	w := newCLWorld(t, "waiting")
	declined := w.contribute(w.tokA, "zz-dec-declined", nil).Gear.ID
	w.decline(declined, "zz-r", coT11)
	approvedC := w.contribute(w.tokA, "zz-dec-approved", nil).Gear.ID
	w.approve(approvedC, coT11)
	private := w.private(w.tokA, "zz-dec-private", nil).Gear.ID
	merged := w.merged(w.a, "zz-dec-merged", w.g, "zz-g", coT11)

	sources := map[string]int64{
		"declined":              declined,
		"approved contribution": approvedC,
		"private item":          private,
		"admin-added approved":  w.approved,
		"merged closure only":   merged,
		"unknown":               987654,
		"zero":                  0,
		"negative":              -3,
	}
	before := w.env.everyTable()
	for name, id := range sources {
		t.Run(name, func(t *testing.T) {
			for what, call := range map[string]func() (models.Gear, error){
				"approve": func() (models.Gear, error) { return w.approveIn(id) },
				"decline": func() (models.Gear, error) { return w.declineIn(id, "a reason") },
			} {
				g, err := call()
				var oe *opError
				if !errors.Is(err, errDecideContract) || errors.As(err, &oe) {
					t.Errorf("%s: err = %v, want the contract error and no client refusal", what, err)
				}
				if g.GearID != nil {
					t.Errorf("%s: returned gear %+v with the error", what, g)
				}
			}
			sameTables(t, "after the refused decisions", before, w.env.everyTable())
		})
	}

	t.Run("blank reason", func(t *testing.T) {
		for _, reason := range []string{"", " ", "\t", "\n \r\n", " ", " "} {
			err := checkDeclineReason(reason)
			var oe *opError
			if !errors.As(err, &oe) || oe.status != http.StatusBadRequest || err != errDeclineReasonBlank {
				t.Errorf("checkDeclineReason(%q) = %v, want the 400 for a blank reason", reason, err)
			}
			if _, err := w.declineIn(w.x, reason); !errors.Is(err, errDecideContract) || errors.As(err, &oe) {
				t.Errorf("declineContribution(%q) = %v, want the contract error", reason, err)
			}
		}
		sameTables(t, "after the blank reasons", before, w.env.everyTable())
		for _, reason := range []string{"x", " x ", "ø", "a\nb"} {
			if err := checkDeclineReason(reason); err != nil {
				t.Errorf("checkDeclineReason(%q) = %v, want nil", reason, err)
			}
		}
	})
}

// The same source decided twice, in either order: the second write is refused
// and the first one stands (BR-033 AC-2's "decide each once" at the write).
func TestDecideContribution_DecidedOnceInEitherOrder(t *testing.T) {
	for _, tc := range []struct {
		name         string
		first, again func(w *clWorld) error
		wantState    string
	}{
		{"approve then approve", func(w *clWorld) error { _, e := w.approveIn(w.x); return e }, func(w *clWorld) error { _, e := w.approveIn(w.x); return e }, "approved"},
		{"approve then decline", func(w *clWorld) error { _, e := w.approveIn(w.x); return e }, func(w *clWorld) error { _, e := w.declineIn(w.x, "late"); return e }, "approved"},
		{"decline then decline", func(w *clWorld) error { _, e := w.declineIn(w.x, "one"); return e }, func(w *clWorld) error { _, e := w.declineIn(w.x, "two"); return e }, "not_approved"},
		{"decline then approve", func(w *clWorld) error { _, e := w.declineIn(w.x, "one"); return e }, func(w *clWorld) error { _, e := w.approveIn(w.x); return e }, "not_approved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCLWorld(t, "waiting")
			if err := tc.first(w); err != nil {
				t.Fatal(err)
			}
			before := w.env.everyTable()
			if err := tc.again(w); !errors.Is(err, errDecideContract) {
				t.Fatalf("second decision: err = %v, want the contract error", err)
			}
			sameTables(t, "after the second decision", before, w.env.everyTable())
			if got := w.stored(w.x, w.makerX); got.State != tc.wantState {
				t.Errorf("state = %s, want %s", got.State, tc.wantState)
			}
		})
	}
}

// ---- atomicity ----------------------------------------------------------------------

// BR-033 AC-6: a failure at any statement of a decision leaves every table as
// it was, and the same decision succeeds once the fault is gone.
func TestDecideContribution_FailureAtEachStepRollsBackEverything(t *testing.T) {
	steps := []struct {
		name, op, trigger string
	}{
		{"approve: gear row", "approve", `CREATE TRIGGER zz_fault BEFORE UPDATE OF gearCatalogState ON gear WHEN NEW.gearId = {x} BEGIN SELECT RAISE(ABORT, 'zz fault: gear'); END`},
		{"approve: maker", "approve", `CREATE TRIGGER zz_fault BEFORE UPDATE OF manufactureState ON manufacture BEGIN SELECT RAISE(ABORT, 'zz fault: maker'); END`},
		{"decline: gear row", "decline", `CREATE TRIGGER zz_fault BEFORE UPDATE OF gearCatalogState ON gear WHEN NEW.gearId = {x} BEGIN SELECT RAISE(ABORT, 'zz fault: gear'); END`},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			w := newCLWorld(t, "waiting")
			before := w.env.everyTable()
			w.env.mustExec(strings.ReplaceAll(step.trigger, "{x}", fmt.Sprint(w.x)))

			run := func() error {
				var err error
				if step.op == "approve" {
					_, err = w.approveIn(w.x)
				} else {
					_, err = w.declineIn(w.x, "zz-reason")
				}
				return err
			}
			err := run()
			var oe *opError
			if err == nil || !strings.Contains(err.Error(), "zz fault") || errors.Is(err, errDecideContract) || errors.As(err, &oe) {
				t.Fatalf("err = %v, want the injected fault and no client refusal", err)
			}
			sameTables(t, "after the failed "+step.name, before, w.env.everyTable())

			w.env.mustExec(`DROP TRIGGER zz_fault`)
			if err := run(); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if got := w.stored(w.x, w.makerX); got.State == "waiting" {
				t.Errorf("the retry did not decide: %+v", got)
			}
		})
	}
}

// A failure of the caller after the write (here, as if the reply could not be
// built) rolls the whole decision back: the functions do not commit.
func TestDecideContribution_CallerFailureAfterTheWriteRollsBack(t *testing.T) {
	boom := errors.New("zz caller failed")
	for name, write := range map[string]func(tx *sql.Tx, w *clWorld) error{
		"approve": func(tx *sql.Tx, w *clWorld) error { _, err := approveContribution(clCtx, tx, w.x); return err },
		"decline": func(tx *sql.Tx, w *clWorld) error { _, err := declineContribution(clCtx, tx, w.x, "zz"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			w := newCLWorld(t, "waiting")
			before := w.env.everyTable()
			err := inTx(clCtx, w.env.DB, func(tx *sql.Tx) error {
				if err := write(tx, w); err != nil {
					return err
				}
				return boom
			})
			if !errors.Is(err, boom) {
				t.Fatalf("err = %v", err)
			}
			sameTables(t, "after the caller's failure", before, w.env.everyTable())
		})
	}
}

// Two real transactions on one database file decide the same waiting
// contribution at once, many times: exactly one takes effect, the other is
// refused by the write, and the stored state is the winner's, including the
// maker (approved only when the approval won). This is the write's own
// guarantee under BEGIN IMMEDIATE; it is not the HTTP race of ADR-005 D-7,
// which needs the review routes and the observation.
func TestDecideContribution_ConcurrentDecisionsTakeEffectOnce(t *testing.T) {
	for i := 0; i < 15; i++ {
		w := newCOWorld(t)
		c := w.contribute(w.tokA, "zz-dec-race", nil)
		id, maker := c.Gear.ID, w.storedGear(c.Gear.ID).Maker
		before := w.env.dumpTable("gear", fmt.Sprintf("gearId <> %d", id))

		var wg sync.WaitGroup
		errs := make([]error, 2)
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			errs[0] = inTx(clCtx, w.env.DB, func(tx *sql.Tx) error { _, err := approveContribution(clCtx, tx, id); return err })
		}()
		go func() {
			defer wg.Done()
			<-start
			errs[1] = inTx(clCtx, w.env.DB, func(tx *sql.Tx) error { _, err := declineContribution(clCtx, tx, id, "zz-race"); return err })
		}()
		close(start)
		wg.Wait()

		var state, makerState string
		var reason *string
		if err := w.env.DB.QueryRow(`SELECT gearCatalogState, gearStateReason FROM gear WHERE gearId = ?`, id).Scan(&state, &reason); err != nil {
			t.Fatal(err)
		}
		if err := w.env.DB.QueryRow(`SELECT manufactureState FROM manufacture WHERE manufactureId = ?`, maker).Scan(&makerState); err != nil {
			t.Fatal(err)
		}
		switch {
		case errs[0] == nil && errors.Is(errs[1], errDecideContract):
			if state != "approved" || reason != nil || makerState != "approved" {
				t.Fatalf("run %d: approval won but stored %s reason=%v maker=%s", i, state, reason, makerState)
			}
		case errs[1] == nil && errors.Is(errs[0], errDecideContract):
			if state != "not_approved" || reason == nil || *reason != "zz-race" || makerState != "pending" {
				t.Fatalf("run %d: decline won but stored %s reason=%v maker=%s", i, state, reason, makerState)
			}
		default:
			t.Fatalf("run %d: approve err = %v, decline err = %v, want exactly one winner and one contract refusal", i, errs[0], errs[1])
		}
		if after := w.env.dumpTable("gear", fmt.Sprintf("gearId <> %d", id)); after != before {
			t.Fatalf("run %d: other gear changed", i)
		}
	}
}
