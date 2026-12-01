package endpoints

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Sea-Shell/gogear-api/pkg/models"
)

// Row-diff proof for a contribution whose registration is a bag used in two
// loadouts (BR-033 AC-8, BR-034 AC-3 and AC-4, ADR-005 D-4 and its Confirmation;
// ARD-001 composition check "merge a contribution whose registration is a bag in
// two loadouts with ticks and a closed state", invariant I-8).
//
// The existing row-diff tests (contribution_close_test.go, contribution_replace_test.go,
// TestReview_MergeRepoints...) put the bag in one loadout. Here the same bag
// registration r1 of contribution X is also a bag place in a second loadout of
// the same user, with its own state: closed and nested in bag B in the first,
// open and at the top in the second; its content ticked in one and not in the
// other. Nothing of that may change, in either loadout, when the contribution is
// merged by an admin or replaced by its contributor, in any of the three ways a
// contribution can be closed.
//
// What is real: every fixture is built through the real routes with real JWTs
// (newCLWorld, then loadout insert, place insert, item insert, tick and close
// for the second loadout); the closing request is the real merge or replace
// route of the real router; the comparison is a row-by-row dump of every table
// (sameTables, snapshot) plus the loadout read back through the API. The only
// thing taken out of the comparison is what a close may change: the source gear
// and its unused maker, the closure row, registrations' gearId and detached
// items' detachedGearId.

// twoLoadouts is A's second loadout, which holds bag X (registration r1) again.
type twoLoadouts struct {
	lo2           int64
	bagX2         int64 // r1 as a bag at the top level of the second loadout, open
	iK2, iW2, i42 int64 // items in the second loadout: K in bag X, r2 in bag X (ticked), r4 outside any bag (ticked)
}

func (w *clWorld) addSecondLoadoutWithBagX() twoLoadouts {
	w.env.T.Helper()
	var l twoLoadouts
	m := w.call(http.MethodPut, "/api/v1/loadout/insert", w.tokA, map[string]any{"loadout_name": "zz-bt-l2"}, http.StatusCreated)
	l.lo2 = int64(m["loadout_id"].(float64))
	l.bagX2 = w.addBag(l.lo2, w.r1, nil)
	l.iK2 = w.addItem(l.lo2, w.rk, map[string]any{"quantity": 1, "notes": "zz-l2-k", "place_id": l.bagX2})
	l.iW2 = w.addItem(l.lo2, w.r2, map[string]any{"quantity": 3, "notes": "zz-l2-r2", "place_id": l.bagX2, "consumable": true})
	l.i42 = w.addItem(l.lo2, w.r4, map[string]any{"quantity": 5, "notes": "zz-l2-r4"})
	w.call(http.MethodPost, itemPath(l.lo2, l.iW2, "tick"), w.tokA, map[string]any{"ticked": true}, http.StatusOK)
	w.call(http.MethodPost, itemPath(l.lo2, l.i42, "tick"), w.tokA, map[string]any{"ticked": true}, http.StatusOK)
	return l
}

func joinLines(s []string) string { return strings.Join(s, "\n") }

func TestCloseContribution_BagInTwoLoadoutsKeepsEachLoadoutsOwnState(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		closeIt     func(w *rvWorld) *httptest.ResponseRecorder
	}{
		{"merge by an admin", "waiting", func(w *rvWorld) *httptest.ResponseRecorder {
			return w.review(w.tokC, "merge", w.x, map[string]any{"gear_id": w.g})
		}},
		{"replace by the contributor of a waiting contribution", "waiting", func(w *rvWorld) *httptest.ResponseRecorder {
			return w.post(w.tokA, w.x, "replace", map[string]any{"gear_id": w.g})
		}},
		{"replace by the contributor of a declined contribution", "not_approved", func(w *rvWorld) *httptest.ResponseRecorder {
			return w.post(w.tokA, w.x, "replace", map[string]any{"gear_id": w.g})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRVWorld(t, tc.state)
			e := w.env
			l := w.addSecondLoadoutWithBagX()

			// The fixture really is a bag in two loadouts, with state that differs.
			if got := w.ids(`SELECT placeId FROM loadout_places WHERE registrationId = ? ORDER BY 1`, w.r1); !eqIDs(got, []int64{w.bagX, l.bagX2}) {
				t.Fatalf("fixture: places of r1 = %v, want the bag in both loadouts %d and %d", got, w.bagX, l.bagX2)
			}
			firstBefore, secondBefore := w.full(w.tokA, w.lo), w.full(w.tokA, l.lo2)
			if p := placeByID(t, firstBefore, w.bagX); !p.Closed || ptrVal(p.ParentPlaceID) != w.bagB {
				t.Fatalf("fixture: first loadout's bag X = %+v, want closed inside bag B", p)
			}
			if p := placeByID(t, secondBefore, l.bagX2); p.Closed || p.ParentPlaceID != nil {
				t.Fatalf("fixture: second loadout's bag X = %+v, want open at the top level", p)
			}
			if !itemByID(t, firstBefore, w.iK).Ticked || itemByID(t, secondBefore, l.iK2).Ticked || !itemByID(t, secondBefore, l.iW2).Ticked {
				t.Fatalf("fixture: ticks must differ between the loadouts")
			}

			firstItems, firstPlaces := w.keepsOf(firstBefore)
			secondItems, secondPlaces := w.keepsOf(secondBefore)
			before := w.snapshot(true)
			weight1, weight2 := e.weight(w.lo), e.weight(l.lo2)
			bBefore := e.dumpTable("user_gear_registrations", fmt.Sprintf("userId = %d", w.b)) +
				e.dumpTable("loadouts", fmt.Sprintf("userId = %d", w.b)) +
				e.dumpTable("loadout_items", fmt.Sprintf("loadoutId = %d", w.bLo)) +
				e.dumpTable("loadout_places", fmt.Sprintf("loadoutId = %d", w.bLo))

			expectStatus(t, tc.closeIt(w), http.StatusOK)

			// Every stored row but the ones a close may change is the same, the
			// second loadout's rows included.
			sameTables(t, "after the close", before, w.snapshot(true))
			if e.Count("gear", "gearId = ?", w.x) != 0 || e.Count("user_gear_registrations", "gearId = ?", w.x) != 0 {
				t.Errorf("something still names the closed contribution")
			}
			if got := w.ids(`SELECT placeId FROM loadout_places WHERE registrationId = ? ORDER BY 1`, w.r1); !eqIDs(got, []int64{w.bagX, l.bagX2}) {
				t.Errorf("places of r1 = %v, want the same two bag places %d and %d", got, w.bagX, l.bagX2)
			}
			if got := w.ids(`SELECT userGearRegistrationId FROM user_gear_registrations WHERE gearId = ? AND userId = ? ORDER BY 1`, w.g, w.a); !eqIDs(got, []int64{w.r1, w.r2, w.r4}) {
				t.Errorf("A's registrations of the target = %v, want %d %d %d (repointed, not recreated)", got, w.r1, w.r2, w.r4)
			}
			if aft := e.dumpTable("user_gear_registrations", fmt.Sprintf("userId = %d", w.b)) +
				e.dumpTable("loadouts", fmt.Sprintf("userId = %d", w.b)) +
				e.dumpTable("loadout_items", fmt.Sprintf("loadoutId = %d", w.bLo)) +
				e.dumpTable("loadout_places", fmt.Sprintf("loadoutId = %d", w.bLo)); aft != bBefore {
				t.Errorf("B's data changed\nbefore:\n%s\nafter:\n%s", bBefore, aft)
			}

			// Read back through the API: each loadout keeps every value it had.
			firstAfter, secondAfter := w.full(w.tokA, w.lo), w.full(w.tokA, l.lo2)
			for name, c := range map[string]struct {
				beforeItems, beforePlaces []string
				after                     models.LoadoutFull
			}{
				"first loadout":  {firstItems, firstPlaces, firstAfter},
				"second loadout": {secondItems, secondPlaces, secondAfter},
			} {
				items, places := w.keepsOf(c.after)
				if joinLines(items) != joinLines(c.beforeItems) {
					t.Errorf("%s: items changed\nbefore:\n%s\nafter:\n%s", name, joinLines(c.beforeItems), joinLines(items))
				}
				if joinLines(places) != joinLines(c.beforePlaces) {
					t.Errorf("%s: places changed\nbefore:\n%s\nafter:\n%s", name, joinLines(c.beforePlaces), joinLines(places))
				}
			}
			// The two bags stayed independent: closed and nested here, open and at the top there.
			if p := placeByID(t, firstAfter, w.bagX); !p.Closed || ptrVal(p.ParentPlaceID) != w.bagB || ptrVal(p.UsergearRegistrationID) != w.r1 {
				t.Errorf("first loadout's bag X after = %+v, want closed inside bag B on registration %d", p, w.r1)
			}
			if p := placeByID(t, secondAfter, l.bagX2); p.Closed || p.ParentPlaceID != nil || ptrVal(p.UsergearRegistrationID) != w.r1 {
				t.Errorf("second loadout's bag X after = %+v, want open at the top level on registration %d", p, w.r1)
			}
			if !itemByID(t, firstAfter, w.iK).Ticked || itemByID(t, secondAfter, l.iK2).Ticked || !itemByID(t, secondAfter, l.iW2).Ticked || !itemByID(t, secondAfter, l.i42).Ticked {
				t.Errorf("a tick moved between the loadouts")
			}
			// Weights: the registration without a measured weight (r4) follows the
			// new gear, in each loadout by its own quantity; measured weights and
			// the bag's measured 250 g stay (BR-029).
			if got, want := e.weight(w.lo), weight1+250+500; got != want {
				t.Errorf("first loadout total = %d, want %d", got, want)
			}
			if got, want := e.weight(l.lo2), weight2+5*250; got != want {
				t.Errorf("second loadout total = %d, want %d (r4 x 5 follows the target's 500 g)", got, want)
			}
		})
	}
}

func placeByID(t *testing.T, f models.LoadoutFull, id int64) models.LoadoutPlace {
	t.Helper()
	for _, p := range f.Places {
		if p.PlaceID == id {
			return p
		}
	}
	t.Fatalf("place %d is not in the loadout", id)
	return models.LoadoutPlace{}
}
