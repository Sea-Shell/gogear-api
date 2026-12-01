package endpoints

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Sea-Shell/gogear-api/pkg/models"
)

// Milestone D composed proof (integration task of ADR-005, ARS-001 section 4,
// milestone D; BR-002, BR-032 to BR-034, BR-037, BR-009 AC-8, BR-001 AC-9,
// OC-002 G-1 to G-6; owner decisions LP9 and LP10).
//
// The per-route tests in this package prove each rule on its own, and several of
// them seed an earlier step with SQL (contribution_test.go and
// contribution_close_test.go stand in for the review routes that did not yet
// exist). This test is the one sequence that carries ONE database through the
// whole life of the catalog states with no SQL stand-in: every state change is a
// real request through the real JWT middleware and the route table main
// registers, on a migrated file database opened with utils.SQLiteDSN (WAL,
// BEGIN IMMEDIATE, every trigger and CHECK of 000013 in force). SQL is used
// only to read tables back and to compare rows. The steps run in order and
// share state, so they are subtests that stop at the first failure.
//
// Carried, not repeated: the 40 deterministic race and refusal-order cases
// T-D1 to T-D40 (contribution_review_test.go, catalog_archive_test.go,
// erasure_evidence_test.go), the migration 000013 tests (migration13_test.go),
// the copy options and failure behavior (loadout_copy_test.go), and the replay of
// the deployed frontend (replay_deployed_frontend_test.go) are not re-run here;
// the full suite runs them. This test adds what they cannot show alone: that the
// outcomes still hold after the other features have acted on the same rows.
func TestMilestoneD_ComposedLifecycle(t *testing.T) {
	w := newRVWorld(t, "waiting")
	e := w.env
	const (
		xName       = "zz-cl-x" // A's contribution, with a loadout built on its registrations
		yName       = "zz-cl-y" // B's contribution
		privateName = "zz-cd-private"
		sentName    = "zz-cd-sent"
		hiddenMaker = "zz-cd-maker-hidden"
		unusedMaker = "zz-cd-maker-unused"
	)

	// seenBy is what an ordinary caller can learn about one gear ID: its name in
	// the catalog list and the status of the single read.
	seenBy := func(tok string, id int64, name string) (listed bool, get int) {
		t.Helper()
		names, _ := w.listNames(tok, "/api/v1/gear/list?limit=1000")
		for _, n := range names {
			listed = listed || n == name
		}
		return listed, e.Do(http.MethodGet, fmt.Sprintf("/api/v1/gear/%d/get", id), tok, nil).Code
	}
	expectVisible := func(what string, id int64, name string, a, b, admin bool) {
		t.Helper()
		for who, c := range map[string]struct {
			tok  string
			want bool
		}{"A": {w.tokA, a}, "B": {w.tokB, b}, "admin C": {w.tokC, admin}, "admin D": {w.tokD, admin}} {
			listed, get := seenBy(c.tok, id, name)
			if listed != c.want || (get == http.StatusOK) != c.want {
				t.Errorf("%s: %s sees %q listed=%v get=%d, want visible=%v", what, who, name, listed, get, c.want)
			}
		}
	}
	reviewIDs := func() []int64 {
		t.Helper()
		r := w.reviewList(w.tokC)
		expectStatus(t, r, http.StatusOK)
		var items []models.ContributionReviewItem
		decodeJSON(t, r, &items)
		ids := []int64{}
		for _, it := range items {
			ids = append(ids, it.GearID)
		}
		return ids
	}
	contains := func(ids []int64, id int64) bool {
		for _, x := range ids {
			if x == id {
				return true
			}
		}
		return false
	}
	contribution := func(tok string, name string) models.ContributionListItem {
		t.Helper()
		r := e.Do(http.MethodGet, "/api/v1/contribution/list", tok, nil)
		expectStatus(t, r, http.StatusOK)
		var items []models.ContributionListItem
		decodeJSON(t, r, &items)
		for _, it := range items {
			if it.GearName == name {
				return it
			}
		}
		t.Fatalf("%q is not in the contribution list: %s", name, r.Body.String())
		return models.ContributionListItem{}
	}
	publicNames := func(slug string) string {
		t.Helper()
		r := e.Do(http.MethodGet, "/api/v1/public/loadout/"+slug+"/items", "", nil)
		expectStatus(t, r, http.StatusOK)
		return r.Body.String()
	}
	idOfX := w.x
	var privateGear int64 // A's private item: sent to the catalog in step 5

	// ---- 1. Private, waiting: visible to the owner only (OC-002 G-1 to G-5) ----------
	t.Run("1 private and waiting gear are the owner's alone", func(t *testing.T) {
		privateGear = w.private(w.tokA, privateName, nil).Gear.ID
		expectVisible("A's private item", privateGear, privateName, true, false, false)
		expectVisible("A's waiting contribution", idOfX, xName, true, false, false)
		ids := reviewIDs()
		if !contains(ids, idOfX) || !contains(ids, w.bYour) || contains(ids, privateGear) {
			t.Errorf("review list = %v, want X %d and Y %d and never the private item %d (BR-037 AC-2)", ids, idOfX, w.bYour, privateGear)
		}
		// The pending makers of both are as hidden as the gear.
		for _, tok := range []string{w.tokB, w.tokC} {
			if body := e.Do(http.MethodGet, "/api/v1/manufacture/list?limit=1000", tok, nil).Body.String(); strings.Contains(body, "ZzCo"+privateName) || strings.Contains(body, "ZzCozz-cl-x") {
				t.Errorf("maker list leaks a pending maker: %s", body)
			}
		}
	})
	if t.Failed() {
		return
	}

	// ---- 2. Declined: the contributor alone sees it and its reason; a fresh decision is the unknown-ID 404 (LP9)
	t.Run("2 a declined contribution stays hidden, and a fresh decision is the unknown ID", func(t *testing.T) {
		expectStatus(t, w.review(w.tokD, "decline", idOfX, map[string]any{"reason": "zz-cd-reason"}), http.StatusOK)
		expectVisible("declined X", idOfX, xName, true, false, false)
		got := contribution(w.tokA, xName)
		if got.GearCatalogState != "not_approved" || got.GearStateReason == nil || *got.GearStateReason != "zz-cd-reason" {
			t.Errorf("A's list entry = %+v, want not_approved with the reason", got)
		}
		if contains(reviewIDs(), idOfX) {
			t.Errorf("a declined contribution is still in the review list")
		}
		for _, c := range []struct {
			op   string
			body any
		}{
			{"approve", nil}, {"decline", map[string]any{"reason": "again"}}, {"decline", map[string]any{"reason": ""}},
			{"merge", map[string]any{"gear_id": w.g}}, {"merge", map[string]any{"gear_id": idOfX}},
		} {
			w.expectUnknown("fresh "+c.op+" on the declined contribution by an admin who did not decline it", w.review(w.tokE, c.op, idOfX, c.body))
		}
		// The ordinary read of the declined, private and waiting rows is unchanged for others.
		for _, tok := range []string{w.tokB, w.tokC} {
			if body := e.Do(http.MethodGet, "/api/v1/gear/list?limit=1000", tok, nil).Body.String(); strings.Contains(body, "zz-cd-reason") || strings.Contains(body, xName) {
				t.Errorf("the catalog list leaks the declined contribution: %s", body)
			}
		}
	})
	if t.Failed() {
		return
	}

	// ---- 3. Merge preserves everything the user provided (BR-033 AC-4, AC-8) -------------
	t.Run("3 merge repoints A's registrations and keeps every value of A's loadout", func(t *testing.T) {
		// A resubmits (a new round), then an admin merges it into the approved gear G.
		expectStatus(t, w.post(w.tokA, idOfX, "submit", nil), http.StatusOK)
		itemsBefore, placesBefore := w.keepsOf(w.full(w.tokA, w.lo))
		bBefore := e.dumpTable("user_gear_registrations", fmt.Sprintf("userId = %d", w.b)) +
			e.dumpTable("loadouts", fmt.Sprintf("userId = %d", w.b)) +
			e.dumpTable("loadout_items", fmt.Sprintf("loadoutId = %d", w.bLo)) +
			e.dumpTable("loadout_places", fmt.Sprintf("loadoutId = %d", w.bLo))
		moved := w.ids(`SELECT userGearRegistrationId FROM user_gear_registrations WHERE gearId = ? ORDER BY 1`, idOfX)
		if len(moved) == 0 {
			t.Fatalf("A has no registration of X to merge")
		}
		regBefore := e.dumpTable("user_gear_registrations", "", "gearId")

		r := w.review(w.tokD, "merge", idOfX, map[string]any{"gear_id": w.g})
		expectStatus(t, r, http.StatusOK)

		itemsAfter, placesAfter := w.keepsOf(w.full(w.tokA, w.lo))
		if !reflect.DeepEqual(itemsBefore, itemsAfter) || !reflect.DeepEqual(placesBefore, placesAfter) {
			t.Errorf("A's loadout changed by the merge\nitems before: %v\nitems after:  %v\nplaces before: %v\nplaces after:  %v", itemsBefore, itemsAfter, placesBefore, placesAfter)
		}
		if got := w.ids(`SELECT userGearRegistrationId FROM user_gear_registrations WHERE gearId = ? AND userId = ? ORDER BY 1`, w.g, w.a); !containsAll(got, moved) {
			t.Errorf("A's registrations of G = %v, want %v among them (repointed, not recreated)", got, moved)
		}
		if got := e.dumpTable("user_gear_registrations", "", "gearId"); got != regBefore {
			t.Errorf("a registration value changed (only its gear may)\nbefore:\n%s\nafter:\n%s", regBefore, got)
		}
		if aft := e.dumpTable("user_gear_registrations", fmt.Sprintf("userId = %d", w.b)) +
			e.dumpTable("loadouts", fmt.Sprintf("userId = %d", w.b)) +
			e.dumpTable("loadout_items", fmt.Sprintf("loadoutId = %d", w.bLo)) +
			e.dumpTable("loadout_places", fmt.Sprintf("loadoutId = %d", w.bLo)); aft != bBefore {
			t.Errorf("B's data changed by a merge of A's contribution\nbefore:\n%s\nafter:\n%s", bBefore, aft)
		}
		if n := e.Count("gear", "gearId = ?", idOfX); n != 0 {
			t.Errorf("the merged contribution row still exists")
		}
		got := contribution(w.tokA, xName)
		if got.GearCatalogState != "merged" || got.GearID != nil || !eqPtr(got.MergedIntoGearID, w.g) {
			t.Errorf("A's list entry = %+v, want merged into %d without a gear ID", got, w.g)
		}
		// The closed ID answers like an unknown one on every route family (OC-002).
		w.expectUnknown("a fresh decision on the merged contribution", w.review(w.tokE, "approve", idOfX, nil))
		expectVisible("merged X", idOfX, xName, false, false, false)
	})
	if t.Failed() {
		return
	}

	// ---- 4. Approve: B's contribution becomes ordinary catalog gear and its items public -
	t.Run("4 approving a contribution makes it visible without touching the contributor's rows", func(t *testing.T) {
		before := publicNames("zz-cl-b")
		if strings.Contains(before, yName) {
			t.Fatalf("B's public loadout shows B's waiting contribution: %s", before)
		}
		bRegs := e.dumpTable("user_gear_registrations", fmt.Sprintf("userId = %d", w.b))
		expectVisible("B's waiting contribution", w.bYour, yName, false, true, false)
		expectStatus(t, w.review(w.tokD, "approve", w.bYour, nil), http.StatusOK)
		expectVisible("B's approved contribution", w.bYour, yName, true, true, true)
		if after := publicNames("zz-cl-b"); !strings.Contains(after, yName) {
			t.Errorf("B's public loadout does not show the approved item: %s", after)
		}
		if got := e.dumpTable("user_gear_registrations", fmt.Sprintf("userId = %d", w.b)); got != bRegs {
			t.Errorf("approving changed B's registrations\nbefore:\n%s\nafter:\n%s", bRegs, got)
		}
		// Another user now registers it like any approved gear.
		expectStatus(t, e.Do(http.MethodPut, "/api/v1/usergear/insert", w.tokA, map[string]any{"usergear_gear_id": w.bYour}), http.StatusOK)
	})
	if t.Failed() {
		return
	}

	// ---- 5. Private to catalog: send, wait, approve (BR-037 AC-5) --------------------------
	t.Run("5 a private item sent to the catalog is waiting, then ordinary", func(t *testing.T) {
		expectStatus(t, w.post(w.tokA, privateGear, "submit", nil), http.StatusOK)
		expectVisible("the sent item, waiting", privateGear, privateName, true, false, false)
		if !contains(reviewIDs(), privateGear) {
			t.Errorf("the sent item is not in the review list")
		}
		expectStatus(t, w.review(w.tokC, "approve", privateGear, nil), http.StatusOK)
		expectVisible("the sent item, approved", privateGear, privateName, true, true, true)
		if got := contribution(w.tokA, privateName); got.GearCatalogState != "approved" {
			t.Errorf("A's list entry = %+v, want approved", got)
		}
	})
	if t.Failed() {
		return
	}

	// ---- 6. Archive is independent of hidden references (LP10, OC-002 G-6) -----------------
	var hiddenMakerID, unusedMakerID, hiddenGear int64
	t.Run("6 archive and delete answer the same with and without hidden references", func(t *testing.T) {
		mk := func(name string) int64 {
			r := e.Do(http.MethodPut, "/api/v1/manufacture/insert", w.tokC, map[string]any{"manufacture_name": name})
			expectStatus(t, r, http.StatusOK)
			var m models.Manufacture
			decodeJSON(t, r, &m)
			return *m.ManufactureID
		}
		hiddenMakerID, unusedMakerID = mk(hiddenMaker), mk(unusedMaker)
		// A's private item whose maker is the hidden one, registered and in A's loadout.
		res := w.private(w.tokA, sentName, map[string]any{"new_manufacture_name": nil, "manufacture_id": hiddenMakerID})
		hiddenGear = res.Gear.ID
		itemID := w.addItem(w.lo, res.Registration.ID, map[string]any{"quantity": 1, "notes": "zz-cd-note"})
		gearBefore := e.dumpTable("gear", fmt.Sprintf("gearId = %d", hiddenGear))

		del := func(id int64) (int, string) {
			r := e.Do(http.MethodDelete, fmt.Sprintf("/api/v1/manufacture/%d/delete", id), w.tokC, nil)
			return r.Code, r.Body.String()
		}
		arch := func(id int64) (int, string) {
			r := e.Do(http.MethodPost, fmt.Sprintf("/api/v1/manufacture/%d/archive", id), w.tokC, nil)
			return r.Code, r.Body.String()
		}
		dc1, db1 := del(hiddenMakerID)
		dc2, db2 := del(unusedMakerID)
		if dc1 != http.StatusConflict || dc1 != dc2 || db1 != db2 {
			t.Errorf("delete with and without a hidden reference = %d %s / %d %s, want the same 409", dc1, db1, dc2, db2)
		}
		ac1, ab1 := arch(hiddenMakerID)
		ac2, ab2 := arch(unusedMakerID)
		if ac1 != http.StatusOK || ac1 != ac2 || ab1 != ab2 {
			t.Errorf("archive with and without a hidden reference = %d %s / %d %s, want the same 200", ac1, ab1, ac2, ab2)
		}
		for _, tok := range []string{w.tokB, w.tokC} {
			if body := e.Do(http.MethodGet, "/api/v1/manufacture/list?limit=1000", tok, nil).Body.String(); strings.Contains(body, hiddenMaker) || strings.Contains(body, unusedMaker) {
				t.Errorf("an archived maker is still offered: %s", body)
			}
		}
		if got := e.dumpTable("gear", fmt.Sprintf("gearId = %d", hiddenGear)); got != gearBefore {
			t.Errorf("archiving changed the gear that uses the maker\nbefore:\n%s\nafter:\n%s", gearBefore, got)
		}
		// A keeps the reference (the item, its registration, its loadout item and its maker name) ...
		var maker int64
		if err := e.DB.QueryRow(`SELECT gearManufactureId FROM gear WHERE gearId = ?`, hiddenGear).Scan(&maker); err != nil || maker != hiddenMakerID {
			t.Errorf("the item's maker = %d (%v), want the archived maker %d kept", maker, err, hiddenMakerID)
		}
		if it := itemByID(t, w.full(w.tokA, w.lo), itemID); it.ManufactureName == nil || *it.ManufactureName != hiddenMaker || it.GearName != sentName {
			t.Errorf("A's loadout item reports maker %v and name %q, want the archived maker %q and %q kept", it.ManufactureName, it.GearName, hiddenMaker, sentName)
		}
		// ... may rename the item under it (not a new assignment, T-D38) ...
		expectStatus(t, w.post(w.tokA, hiddenGear, "update", map[string]any{"gear_name": sentName + "-renamed"}), http.StatusOK)
		// ... and nobody can newly assign it (T-D37).
		for name, tok := range map[string]string{"B": w.tokB, "A": w.tokA} {
			r := w.put(tok, w.body(map[string]any{"gear_name": "zz-cd-new-" + name, "new_manufacture_name": nil, "manufacture_id": hiddenMakerID}))
			if r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), archivedMessage) {
				t.Errorf("%s naming the archived maker on new gear = %d %s, want 409 %q", name, r.Code, errBody(r), archivedMessage)
			}
		}
		if n := e.Count("gear", "gearName LIKE ?", "zz-cd-new-%"); n != 0 {
			t.Errorf("a refused assignment created %d gear rows", n)
		}
	})
	if t.Failed() {
		return
	}

	// ---- 7. Copy and the other earlier milestones still work on the changed rows ----------
	t.Run("7 copy composes with merged, approved, archived and detached items", func(t *testing.T) {
		src := w.full(w.tokA, w.lo)
		r := e.Do(http.MethodPost, loPath(w.lo, "copy"), w.tokA, copyBody("zz-cd-copy", true, true))
		expectStatus(t, r, http.StatusCreated)
		var res models.LoadoutCopyResult
		decodeJSON(t, r, &res)
		if res.LeftOut == nil {
			t.Errorf("left_out is null, want an array")
		}
		cp := w.full(w.tokA, *res.Loadout.LoadoutID)
		if len(cp.Items)+len(res.LeftOut) != len(src.Items) {
			t.Errorf("copy has %d items and left out %d, source has %d: every item is copied or reported", len(cp.Items), len(res.LeftOut), len(src.Items))
		}
		// The copy reaches nothing the caller may not see: B cannot read or copy it, like an unknown loadout.
		unknown := e.Do(http.MethodPost, loPath(*res.Loadout.LoadoutID+1000, "copy"), w.tokB, copyBody("x", true, true))
		for name, r := range map[string]*httptest.ResponseRecorder{
			"B copies A's loadout": e.Do(http.MethodPost, loPath(w.lo, "copy"), w.tokB, copyBody("x", true, true)),
			"B copies A's copy":    e.Do(http.MethodPost, loPath(*res.Loadout.LoadoutID, "copy"), w.tokB, copyBody("x", true, true)),
		} {
			if r.Code != unknown.Code || r.Body.String() != unknown.Body.String() {
				t.Errorf("%s = %d %s, want the unknown-loadout answer %d %s", name, r.Code, errBody(r), unknown.Code, errBody(unknown))
			}
		}
		// B copies their own loadout, which now holds an approved former contribution.
		bc := e.Do(http.MethodPost, loPath(w.bLo, "copy"), w.tokB, copyBody("zz-cd-b-copy", true, true))
		expectStatus(t, bc, http.StatusCreated)
		var bRes models.LoadoutCopyResult
		decodeJSON(t, bc, &bRes)
		if len(bRes.LeftOut) != 0 || bRes.Loadout.ItemCount != 2 {
			t.Errorf("B's copy has %d items and left out %v, want 2 items (the approved gear and the former contribution) and nothing left out", bRes.Loadout.ItemCount, bRes.LeftOut)
		}
	})
	if t.Failed() {
		return
	}

	// ---- 8. Account deletion (BR-009 AC-8, ADR-005 D-6) -----------------------------------
	t.Run("8 deleting A's account removes what only A may see and keeps what is catalog", func(t *testing.T) {
		stillPrivate := w.private(w.tokA, "zz-cd-still-private", nil).Gear.ID
		sentGear := privateGear // approved in step 5
		bBefore := e.dumpTable("user_gear_registrations", fmt.Sprintf("userId = %d", w.b)) +
			e.dumpTable("loadouts", fmt.Sprintf("userId = %d", w.b)) +
			e.dumpTable("loadout_items", fmt.Sprintf("loadoutId IN (SELECT loadoutId FROM loadouts WHERE userId = %d)", w.b)) +
			e.dumpTable("loadout_places", fmt.Sprintf("loadoutId IN (SELECT loadoutId FROM loadouts WHERE userId = %d)", w.b))
		publicBefore := publicNames("zz-cl-b")
		waiting := w.contributeA("zz-cd-waiting-at-deletion")

		if code := w.deleteAccountOfA(); code != http.StatusOK {
			t.Fatalf("account deletion = %d, want 200", code)
		}
		w.noSlotsLeft()

		// Nothing of A's is left, anywhere.
		for table, where := range map[string]string{
			"users": "userId = %d", "user_gear_registrations": "userId = %d", "loadouts": "userId = %d",
			"gear_contribution_closures": "contributorUserId = %d", "gear": "gearCreatorUserId = %d AND gearCatalogState <> 'approved'",
		} {
			if n := e.Count(table, fmt.Sprintf(where, w.a)); n != 0 {
				t.Errorf("%s still has %d rows of the deleted account", table, n)
			}
		}
		for _, id := range []int64{stillPrivate, waiting, hiddenGear} {
			if n := e.Count("gear", "gearId = ?", id); n != 0 {
				t.Errorf("A's unapproved gear %d survived the account", id)
			}
		}
		// Approved gear stays as catalog gear, for everyone.
		if st := w.storedGear(sentGear); st.State != "approved" {
			t.Errorf("A's approved contribution is %q after the account is gone, want approved", st.State)
		}
		expectVisibleOnlyByOthers := func(id int64, name string) {
			for who, tok := range map[string]string{"B": w.tokB, "admin C": w.tokC} {
				if listed, get := seenBy(tok, id, name); !listed || get != http.StatusOK {
					t.Errorf("%s no longer sees approved %q (listed=%v get=%d)", who, name, listed, get)
				}
			}
		}
		expectVisibleOnlyByOthers(sentGear, privateName)
		expectVisibleOnlyByOthers(w.bYour, yName)
		// The archives are untouched by the deletion and still offered to nobody.
		for _, id := range []int64{hiddenMakerID, unusedMakerID} {
			if n := e.Count("manufacture", "manufactureId = ? AND manufactureArchived = 1", id); n != 1 {
				t.Errorf("maker %d lost its archive flag or row with the account", id)
			}
		}
		// B's data is exactly as before, and so is what the public sees of it.
		if after := e.dumpTable("user_gear_registrations", fmt.Sprintf("userId = %d", w.b)) +
			e.dumpTable("loadouts", fmt.Sprintf("userId = %d", w.b)) +
			e.dumpTable("loadout_items", fmt.Sprintf("loadoutId IN (SELECT loadoutId FROM loadouts WHERE userId = %d)", w.b)) +
			e.dumpTable("loadout_places", fmt.Sprintf("loadoutId IN (SELECT loadoutId FROM loadouts WHERE userId = %d)", w.b)); after != bBefore {
			t.Errorf("B's data changed with A's account\nbefore:\n%s\nafter:\n%s", bBefore, after)
		}
		if got := publicNames("zz-cl-b"); got != publicBefore {
			t.Errorf("B's public loadout changed with A's account\nbefore: %s\nafter:  %s", publicBefore, got)
		}
		if ids := reviewIDs(); contains(ids, waiting) || contains(ids, stillPrivate) {
			t.Errorf("review list = %v still holds the deleted account's gear", ids)
		}
		// The database as a whole is consistent.
		if n := e.Count("pragma_foreign_key_check", ""); n != 0 {
			t.Errorf("foreign_key_check reports %d violations", n)
		}
	})
}

func containsAll(have, want []int64) bool {
	set := map[int64]bool{}
	for _, h := range have {
		set[h] = true
	}
	for _, x := range want {
		if !set[x] {
			return false
		}
	}
	return true
}
