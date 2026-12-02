package endpoints

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Account deletion and the user's unapproved catalog data (BR-009 AC-8,
// ADR-005 D-6; ARS-001 section 4, milestone D). The private and waiting gear
// and their makers are created through PUT /usergear/new-gear. The outcome of a
// review (approved, declined) and the closure of a merge or a replace are
// written by SQL fixtures here; the same deletion after real review and merge
// requests is in milestone_d_composed_test.go. The in-flight erasure evidence
// of ADR-005 D-7 is tested in contribution_review_test.go (T-D15 to T-D23).

// delWorld is a visWorld in which A also holds API-created hidden gear.
type delWorld struct {
	*ngWorld

	private, waiting         ngResult // A's, created through the API
	privateBag               ngResult // A's private container, with a loadout item
	private2                 int64    // a second private item that reuses the maker of the first
	privateMaker, waitMaker  int64    // new pending makers of A, created with the gear
	sharedMaker              int64    // A's pending maker that two of A's hidden gear use
	declined                 int64    // A's declined contribution (SQL fixture)
	approvedContribution     int64    // A's waiting contribution after a review approved it (SQL)
	approvedMaker            int64    // its maker, approved with it
	approvedUnusedMaker      int64    // an approved maker created by A that no gear uses
	closureMerged, closureWd int64    // A's closure rows (SQL: no merge or replace route yet)

	// B's hidden data, A's approved catalog data and an admin's, that deletion must not touch.
	bPrivate, bWaiting ngResult
	bClosure, bLoadout int64
	adminGear          ngResult
}

func newDelWorld(t *testing.T) *delWorld {
	t.Helper()
	w := &delWorld{ngWorld: newNGWorld(t)}
	e := w.env

	w.private = w.create(w.tokA, w.body(map[string]any{"gear_name": "zz-del-private", "new_manufacture_name": "ZzDelPrivMaker", "gear_weight": 120, "gear_weight_source": "weighed"}))
	w.waiting = w.create(w.tokA, w.body(map[string]any{"gear_name": "zz-del-waiting", "new_manufacture_name": "ZzDelWaitMaker", "catalog_state": "catalog", "gear_weight": 300, "gear_weight_source": "maker"}))
	w.privateBag = w.create(w.tokA, w.body(map[string]any{"gear_name": "zz-del-bag", "new_manufacture_name": "ZzDelBagMaker", "gear_category_id": w.box, "gear_weight": 400, "gear_weight_source": "weighed"}))
	w.privateMaker = w.storedGear(w.private.Gear.ID).Maker
	w.waitMaker = w.storedGear(w.waiting.Gear.ID).Maker

	// A second private item of A that reuses A's own pending maker: the maker
	// stays in use until both are gone.
	again := w.create(w.tokA, w.body(map[string]any{"gear_name": "zz-del-private-2", "manufacture_id": w.privateMaker, "new_manufacture_name": nil}))
	w.private2 = again.Gear.ID
	w.sharedMaker = w.storedGear(again.Gear.ID).Maker
	if w.sharedMaker != w.privateMaker {
		t.Fatalf("the second private item did not reuse the maker: %d vs %d", w.sharedMaker, w.privateMaker)
	}

	// A uses the hidden gear in a public loadout of A.
	lo := e.seedLO(w.a, true, "zz-del-pub")
	e.seedRegItem(lo, w.private.Registration.ID, 0, 1)
	e.seedRegItem(lo, w.privateBag.Registration.ID, 0, 1)

	// An approved contribution: waiting through the API, approved by an SQL
	// fixture (state and maker only; the round and creator stay).
	appr := w.create(w.tokA, w.body(map[string]any{"gear_name": "zz-del-approved-contribution", "new_manufacture_name": "ZzDelApprMaker", "catalog_state": "catalog", "gear_weight": 250, "gear_weight_source": "maker"}))
	w.approvedContribution = appr.Gear.ID
	w.approvedMaker = w.storedGear(appr.Gear.ID).Maker
	e.mustExec(`UPDATE gear SET gearCatalogState = 'approved' WHERE gearId = ?`, appr.Gear.ID)
	e.mustExec(`UPDATE manufacture SET manufactureState = 'approved' WHERE manufactureId = ?`, w.approvedMaker)

	// An approved maker that A created and no gear uses: catalog data, not a pending maker.
	w.approvedUnusedMaker = e.seedPendingMaker("ZzDelApprovedUnusedMaker", w.a)
	e.mustExec(`UPDATE manufacture SET manufactureState = 'approved' WHERE manufactureId = ?`, w.approvedUnusedMaker)

	// A declined contribution, and the closures of a merge and of a replace.
	w.declined = e.seedVisGear("zz-del-declined", 80, w.a, "not_approved", 1, "zz-del-reason", 1)
	w.closureMerged, w.closureWd = 900001, 900002
	e.mustExec(`INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, contributedGearName, targetGearId, targetGearName, closedAt)
	            VALUES (?, ?, 'merged', 'zz-del-merged-src', ?, 'zz-approved-tent', '2026-11-25T10:00:00Z')`, w.closureMerged, w.a, w.approved)
	e.mustExec(`INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, closedAt)
	            VALUES (?, ?, 'withdrawn', '2026-11-25T11:00:00Z')`, w.closureWd, w.a)

	// What belongs to others: B's hidden gear and closure, an admin's approved gear
	// (creator recorded), and B's own registration and loadout of approved gear.
	w.bPrivate = w.create(w.tokB, w.body(map[string]any{"gear_name": "zz-del-b-private", "new_manufacture_name": "ZzDelBMaker"}))
	w.bWaiting = w.create(w.tokB, w.body(map[string]any{"gear_name": "zz-del-b-waiting", "new_manufacture_name": "ZzDelBWaitMaker", "catalog_state": "catalog"}))
	w.adminGear = w.create(w.tokC, w.body(map[string]any{"gear_name": "zz-del-admin-gear", "new_manufacture_name": "ZzDelAdminMaker", "catalog_state": "catalog"}))
	w.bClosure = 900003
	e.mustExec(`INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, closedAt)
	            VALUES (?, ?, 'withdrawn', '2026-11-25T12:00:00Z')`, w.bClosure, w.b)
	regB := e.SeedRegistration(w.b, w.approved)
	w.bLoadout = e.seedLO(w.b, true, "zz-del-b-pub")
	e.seedRegItem(w.bLoadout, regB, 0, 2)
	e.seedRegItem(w.bLoadout, w.bPrivate.Registration.ID, 0, 1)
	e.seedItem(w.bLoadout, w.approvedContribution, 1) // B's legacy item uses A's approved contribution
	return w
}

func (e *authzEnv) mustExec(q string, args ...any) {
	e.T.Helper()
	if _, err := e.DB.Exec(q, args...); err != nil {
		e.T.Fatalf("%s: %v", strings.Join(strings.Fields(q), " "), err)
	}
}

// dump is every stored row of the query, one line per row, all columns quoted.
func (e *authzEnv) dump(table, where string, args ...any) string {
	e.T.Helper()
	cols, err := e.DB.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		e.T.Fatal(err)
	}
	var parts []string
	for cols.Next() {
		var n string
		if err := cols.Scan(&n); err != nil {
			e.T.Fatal(err)
		}
		parts = append(parts, "quote("+n+")")
	}
	cols.Close()
	q := `SELECT ` + strings.Join(parts, "||'|'||") + ` FROM ` + table
	if where != "" {
		q += ` WHERE ` + where
	}
	rows, err := e.DB.Query(q+` ORDER BY 1`, args...)
	if err != nil {
		e.T.Fatal(err)
	}
	defer rows.Close()
	var sb strings.Builder
	sb.WriteString("[" + table + "]\n")
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			e.T.Fatal(err)
		}
		sb.WriteString(s + "\n")
	}
	return sb.String()
}

// hiddenOfA lists every row that must go with A's account.
func (w *delWorld) hiddenGearOfA() []int64 {
	return []int64{w.private.Gear.ID, w.waiting.Gear.ID, w.privateBag.Gear.ID, w.declined, w.private2}
}

func (w *delWorld) pendingMakersOfA() []int64 {
	var ids []int64
	rows, err := w.env.DB.Query(`SELECT manufactureId FROM manufacture WHERE manufactureCreatorUserId = ? AND manufactureState = 'pending' ORDER BY manufactureId`, w.a)
	if err != nil {
		w.env.T.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			w.env.T.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// everythingExceptA is the stored state that account deletion must leave exactly
// as it is: other users' accounts and data, B's and the admin's hidden gear and
// makers, the closure of B, the approved catalog and every loadout of B.
// It leaves out only what is A's to lose and the one field that must change.
func (w *delWorld) everythingExceptA() string {
	e := w.env
	notA := fmt.Sprintf("(gearCreatorUserId IS NOT %d OR gearCatalogState = 'approved')", w.a)
	var sb strings.Builder
	sb.WriteString(e.dump("users", "userId <> ?", w.a))
	// A's approved gear stays, but its creator becomes NULL: compare it separately.
	sb.WriteString(e.dump("gear", notA+" AND gearId <> ?", w.approvedContribution))
	sb.WriteString(e.dump("manufacture", "manufactureId NOT IN (?, ?) AND manufactureCreatorUserId IS NOT ?", w.approvedMaker, w.approvedUnusedMaker, w.a))
	sb.WriteString(e.dump("gear_contribution_closures", "contributorUserId <> ?", w.a))
	sb.WriteString(e.dump("user_gear_registrations", "userId <> ?", w.a))
	sb.WriteString(e.dump("loadouts", "userId <> ?", w.a))
	sb.WriteString(e.dump("loadout_items", "loadoutId IN (SELECT loadoutId FROM loadouts WHERE userId <> ?)", w.a))
	sb.WriteString(e.dump("user_container_registration", "userContainerId IN (SELECT userGearRegistrationId FROM user_gear_registrations WHERE userId <> ?)", w.a))
	fmt.Fprintf(&sb, "weight of B's loadout: %d\n", e.weight(w.bLoadout))
	return sb.String()
}

func (w *delWorld) deleteAccountOfA() int {
	w.env.T.Helper()
	return w.env.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil).Code
}

// BR-009 AC-8 and ADR-005 D-6: A deletes their account. Their private items,
// waiting and declined contributions, closures and pending makers go; A's
// approved contribution stays as catalog data with its creator cleared and its
// review round intact; nothing of anybody else changes.
func TestDeleteUser_RemovesUnapprovedCatalogDataAndKeepsApprovedGear(t *testing.T) {
	w := newDelWorld(t)
	e := w.env

	// Before: the hidden data exists, as the owner sees it, and A's items are in use.
	if got := len(w.hiddenGearOfA()); e.Count("gear", "gearCreatorUserId = ? AND gearCatalogState <> 'approved'", w.a) != got || got != 5 {
		t.Fatalf("seed: hidden gear of A = %d, want 5", e.Count("gear", "gearCreatorUserId = ? AND gearCatalogState <> 'approved'", w.a))
	}
	// ZzDelPrivMaker (used by two items), ZzDelWaitMaker and ZzDelBagMaker; the
	// approved contribution's maker is approved.
	if got := len(w.pendingMakersOfA()); got != 3 {
		t.Fatalf("seed: pending makers of A = %d, want 3", got)
	}
	if e.Count("loadout_items", "loadoutId IN (SELECT loadoutId FROM loadouts WHERE userId = ?)", w.a) != 2 {
		t.Fatal("seed: A's loadout does not hold the hidden gear")
	}
	others := w.everythingExceptA()
	apprBefore := e.dump("gear", "gearId = ?", w.approvedContribution)
	maxGear := int64(0)
	if err := e.DB.QueryRow(`SELECT MAX(gearId) FROM gear`).Scan(&maxGear); err != nil {
		t.Fatal(err)
	}
	approvedBefore := e.Count("gear", "gearCatalogState = 'approved'")

	expectStatus(t, e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil), http.StatusOK)

	// A and everything that was A's is gone.
	if e.User(w.a).Exists {
		t.Error("account still exists")
	}
	for _, id := range w.hiddenGearOfA() {
		if n := e.Count("gear", "gearId = ?", id); n != 0 {
			t.Errorf("hidden gear %d of A remains", id)
		}
	}
	if n := e.Count("gear", "gearCreatorUserId = ? OR (gearCreatorUserId IS NULL AND gearCatalogState <> 'approved')", w.a); n != 0 {
		t.Errorf("%d hidden or A-created gear rows remain", n)
	}
	if n := e.Count("gear_contribution_closures", "contributorUserId = ? OR sourceGearId IN (?, ?)", w.a, w.closureMerged, w.closureWd); n != 0 {
		t.Errorf("%d closure rows of A remain", n)
	}
	if left := w.pendingMakersOfA(); len(left) != 0 {
		t.Errorf("pending makers of A remain: %v", left)
	}
	for _, name := range []string{"ZzDelPrivMaker", "ZzDelWaitMaker", "ZzDelBagMaker"} {
		if n := e.Count("manufacture", "manufactureName = ?", name); n != 0 {
			t.Errorf("maker %s remains", name)
		}
	}
	if n := e.Count("user_gear_registrations", "userId = ?", w.a); n != 0 {
		t.Errorf("%d registrations of A remain", n)
	}

	// The approved contribution stays: same row, creator cleared, state and round
	// and every other column unchanged, and its (approved) maker stays.
	apprAfter := e.dump("gear", "gearId = ?", w.approvedContribution)
	if want := strings.Replace(apprBefore, fmt.Sprintf("|%d|'approved'|", w.a), "|NULL|'approved'|", 1); apprAfter != want || apprBefore == want {
		t.Errorf("approved contribution changed beyond its creator:\nbefore %swant   %sgot    %s", apprBefore, want, apprAfter)
	}
	var round int
	var creator *int64
	if err := e.DB.QueryRow(`SELECT gearReviewRound, gearCreatorUserId FROM gear WHERE gearId = ?`, w.approvedContribution).Scan(&round, &creator); err != nil || round != 1 || creator != nil {
		t.Errorf("approved contribution round %d creator %v (err %v), want round 1 and no creator", round, creator, err)
	}
	for _, id := range []int64{w.approvedMaker, w.approvedUnusedMaker} {
		if n := e.Count("manufacture", "manufactureId = ? AND manufactureState = 'approved' AND manufactureCreatorUserId IS NULL", id); n != 1 {
			t.Errorf("approved maker %d is gone or changed: it is catalog data and keeps its row, with the creator cleared", id)
		}
	}
	if got := e.Count("gear", "gearCatalogState = 'approved'"); got != approvedBefore {
		t.Errorf("approved gear count %d -> %d", approvedBefore, got)
	}
	// It is still ordinary catalog gear for other users.
	if code, body := w.get(w.tokB, fmt.Sprintf("/api/v1/gear/%d/get", w.approvedContribution)); code != http.StatusOK || !strings.Contains(body, "zz-del-approved-contribution") {
		t.Errorf("B can no longer read the approved contribution: %d %s", code, body)
	}

	// Nothing of anybody else changed.
	if got := w.everythingExceptA(); got != others {
		t.Errorf("other users' or catalog data changed:\nbefore:\n%s\nafter:\n%s", others, got)
	}
	// B's own hidden gear is still B's.
	if code, body := w.get(w.tokB, fmt.Sprintf("/api/v1/gear/%d/get", w.bPrivate.Gear.ID)); code != http.StatusOK || !strings.Contains(body, "zz-del-b-private") {
		t.Errorf("B's private item is gone: %d %s", code, body)
	}

	// The deleted IDs are unknown to everyone, and never issued again.
	for _, id := range w.hiddenGearOfA() {
		for who, tok := range map[string]string{"b": w.tokB, "admin": w.tokC} {
			wantCode, wantBody := w.get(tok, "/api/v1/gear/999999/get")
			if code, body := w.get(tok, fmt.Sprintf("/api/v1/gear/%d/get", id)); code != wantCode || body != wantBody {
				t.Errorf("%s: gear %d after deletion = %d %s, want the unknown-ID answer %d %s", who, id, code, body, wantCode, wantBody)
			}
		}
	}
	next := w.create(w.tokB, w.body(map[string]any{"gear_name": "zz-del-after"}))
	if next.Gear.ID <= maxGear {
		t.Errorf("a deleted gear ID may have been reissued: new %d, highest before %d", next.Gear.ID, maxGear)
	}
	// The ordinary gear list shows none of A's rows to anybody; the approved
	// contribution is there for everybody.
	for who, tok := range map[string]string{"b": w.tokB, "admin": w.tokC} {
		names, _ := w.listNames(tok, "/api/v1/gear/list?limit=200")
		joined := strings.Join(names, ",")
		for _, gone := range []string{"zz-del-private", "zz-del-waiting", "zz-del-bag", "zz-del-declined"} {
			if strings.Contains(joined, gone) {
				t.Errorf("%s still lists %q: %s", who, gone, joined)
			}
		}
		if !strings.Contains(joined, "zz-del-approved-contribution") {
			t.Errorf("%s does not list the approved contribution: %s", who, joined)
		}
	}
}

// An account that holds nothing unapproved is deleted exactly as before.
func TestDeleteUser_WithoutUnapprovedCatalogDataIsUnchanged(t *testing.T) {
	w := newVisWorldApprovedOnly(t)
	env := w.env
	reg := env.SeedRegistration(w.a, w.approved)
	lo := env.seedLO(w.a, false, "")
	env.seedRegItem(lo, reg, 0, 1)
	other := env.dump("gear", "") + env.dump("manufacture", "")

	expectStatus(t, env.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil), http.StatusOK)
	if env.User(w.a).Exists || env.Count("user_gear_registrations", "userId = ?", w.a) != 0 {
		t.Error("account or registration remains")
	}
	if got := env.dump("gear", "") + env.dump("manufacture", ""); got != other {
		t.Errorf("catalog changed:\nbefore %s\nafter  %s", other, got)
	}
}

// All or nothing (BR-009 AC-4): a failure at any step leaves the account, the
// hidden gear, the makers, the closures and every other row as they were, and
// the same request succeeds once the fault is gone. The faults are triggers
// that abort the statement of the named step.
func TestDeleteUser_FailureKeepsAllOfAAndOthers(t *testing.T) {
	for _, tc := range []struct{ name, table string }{
		{"closure step", "gear_contribution_closures"},
		{"gear step", "gear"},
		{"maker step", "manufacture"},
		{"final user delete", "users"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDelWorld(t)
			e := w.env
			before := e.dump("users", "") + e.dump("gear", "") + e.dump("manufacture", "") + e.dump("gear_contribution_closures", "") +
				e.dump("user_gear_registrations", "") + e.dump("loadouts", "") + e.dump("loadout_items", "") + e.dump("user_container_registration", "")
			e.mustExec(`CREATE TRIGGER zz_fail_step BEFORE DELETE ON ` + tc.table + ` BEGIN SELECT RAISE(ABORT, 'injected failure'); END`)

			r := e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil)
			expectStatus(t, r, http.StatusInternalServerError)
			if strings.Contains(r.Body.String(), "injected") {
				t.Errorf("500 body leaks the database message: %s", r.Body.String())
			}
			after := e.dump("users", "") + e.dump("gear", "") + e.dump("manufacture", "") + e.dump("gear_contribution_closures", "") +
				e.dump("user_gear_registrations", "") + e.dump("loadouts", "") + e.dump("loadout_items", "") + e.dump("user_container_registration", "")
			if after != before {
				t.Fatal("a failed deletion changed stored rows")
			}
			// A still sees their hidden items.
			if code, body := w.get(w.tokA, fmt.Sprintf("/api/v1/gear/%d/get", w.private.Gear.ID)); code != http.StatusOK || !strings.Contains(body, "zz-del-private") {
				t.Errorf("A no longer sees the private item after the failed deletion: %d %s", code, body)
			}

			e.mustExec(`DROP TRIGGER zz_fail_step`)
			expectStatus(t, e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil), http.StatusOK)
			if e.User(w.a).Exists || e.Count("gear", "gearCreatorUserId = ? AND gearCatalogState <> 'approved'", w.a) != 0 {
				t.Error("the retry did not delete everything")
			}
		})
	}
}

// ADR-005 D-6: the closures are deleted by the deletion itself, before the user
// row, and do not depend on the ON DELETE CASCADE backstop. The cascade would
// give the same stored result, so the order is checked at the moment the user
// row is deleted: no closure, hidden gear or pending maker of the user may be
// left then.
func TestDeleteUser_UnapprovedDataIsGoneBeforeTheUserRow(t *testing.T) {
	w := newDelWorld(t)
	e := w.env
	e.mustExec(`CREATE TRIGGER zz_order_check BEFORE DELETE ON users
		WHEN EXISTS (SELECT 1 FROM gear_contribution_closures WHERE contributorUserId = OLD.userId)
		  OR EXISTS (SELECT 1 FROM gear WHERE gearCreatorUserId = OLD.userId AND gearCatalogState <> 'approved')
		  OR EXISTS (SELECT 1 FROM manufacture WHERE manufactureCreatorUserId = OLD.userId AND manufactureState = 'pending')
		BEGIN SELECT RAISE(ABORT, 'unapproved data left when the user row is deleted'); END`)
	expectStatus(t, e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil), http.StatusOK)
	if e.User(w.a).Exists {
		t.Error("account still exists")
	}
}

// A hidden row the delete steps cannot reach is never published. A pending maker
// that approved gear still uses (a state the review route of a later slice must
// prevent by approving the maker with the gear) would lose its creator and
// break the maker CHECK, so the whole deletion fails and nothing is partial.
func TestDeleteUser_PendingMakerStillUsedByApprovedGearRefusesWholeDeletion(t *testing.T) {
	w := newDelWorld(t)
	e := w.env
	e.mustExec(`UPDATE manufacture SET manufactureState = 'pending' WHERE manufactureId = ?`, w.approvedMaker)
	before := e.dump("users", "") + e.dump("gear", "") + e.dump("manufacture", "") + e.dump("gear_contribution_closures", "") + e.dump("user_gear_registrations", "")

	expectStatus(t, e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil), http.StatusInternalServerError)
	after := e.dump("users", "") + e.dump("gear", "") + e.dump("manufacture", "") + e.dump("gear_contribution_closures", "") + e.dump("user_gear_registrations", "")
	if after != before {
		t.Fatal("a refused deletion changed stored rows")
	}
}

// The permanent admin is still refused before any write, with hidden gear of
// their own in place.
func TestDeleteUser_PermanentAdminKeepsHiddenGear(t *testing.T) {
	w := newNGWorld(t)
	root := w.env.permanentAdmin()
	tok := w.env.Token(root, true)
	res := w.create(tok, w.body(map[string]any{"gear_name": "zz-del-root-private", "new_manufacture_name": "ZzDelRootMaker"}))
	before := w.env.dump("gear", "") + w.env.dump("manufacture", "") + w.env.dump("users", "")

	expectStatus(t, w.env.Do(http.MethodDelete, userPath(root, "delete"), tok, nil), http.StatusForbidden)
	if after := w.env.dump("gear", "") + w.env.dump("manufacture", "") + w.env.dump("users", ""); after != before || w.env.Count("gear", "gearId = ?", res.Gear.ID) != 1 {
		t.Error("a refused deletion of the permanent admin changed stored rows")
	}
}
