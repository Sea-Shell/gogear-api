package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// The D-7 matrix of ARS-001 section 4 (milestone D), through the production
// router.
//
// review_erasure_router_test.go proves the account-deletion and rollback rows
// (T-D7, T-D15 to T-D19, T-D21 to T-D23) on newRouter. This file proves the
// remaining behavioural rows on the same router, the same file database
// (utils.SQLiteDSN) and the same seam (a request held at the begin of its
// first transaction, which for a review decision is the BEGIN IMMEDIATE after
// its observation read): T-D1 to T-D6, T-D8 to T-D13, T-D20, T-D26 to T-D31.
// The pkg/api tests keep proving the same rows on the harness router.
//
// Not request tests by nature, so not here: T-D24 (the slot rule, a table of
// evidence values) and T-D25 (a scan of the source for deleting statements).
// The registry-is-empty clause of T-D20 reads the router's private registry,
// which package main cannot reach without a production seam; the harness test
// asserts it.
//
// Every request is real: the JWT middleware, the middleware chain, the route
// table and the handlers of newRouter. SQL only writes fixtures (the users
// and catalog rows in newREWorld); every contribution, decision, edit,
// replace, resubmission and account deletion is a request.

func (w *reWorld) req(who, method, path string, body any) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.do(context.Background(), method, path, who, body)
}

// contrib sends a contributor route (update, submit, replace) as who.
func (w *reWorld) contrib(who string, gear int64, op string, body any) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.req(who, http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/%s", gear, op), body)
}

// contribBody is the body a well-formed request of a contributor route has.
func (w *reWorld) contribBody(op string) any {
	switch op {
	case "update":
		return map[string]any{"gear_name": "mx-edited"}
	case "replace":
		return map[string]any{"gear_id": w.target}
	}
	return nil
}

// contributeBy is a waiting contribution of who (round 1) with its registration.
func (w *reWorld) contributeBy(who, name string) int64 {
	w.t.Helper()
	rec := w.must(w.req(who, http.MethodPut, "/api/v1/usergear/new-gear", map[string]any{
		"gear_name": name, "new_manufacture_name": "Mx" + name, "gear_category_id": 1, "catalog_state": "catalog",
	}), http.StatusCreated)
	return gearIDOf(w.t, rec)
}

// private is a private item of who, with its registration.
func (w *reWorld) private(who, name string) int64 {
	w.t.Helper()
	rec := w.must(w.req(who, http.MethodPut, "/api/v1/usergear/new-gear", map[string]any{
		"gear_name": name, "manufacture_id": 1, "gear_category_id": 1, "catalog_state": "private",
	}), http.StatusCreated)
	return gearIDOf(w.t, rec)
}

func gearIDOf(t *testing.T, rec *httptest.ResponseRecorder) int64 {
	t.Helper()
	var res struct {
		Gear struct {
			ID int64 `json:"gear_id"`
		} `json:"gear"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.Gear.ID == 0 {
		t.Fatalf("new-gear reply = %s (%v)", rec.Body.String(), err)
	}
	return res.Gear.ID
}

func (w *reWorld) stateOf(gear int64) (state string, round int64) {
	w.t.Helper()
	if err := w.db.QueryRow(`SELECT gearCatalogState, gearReviewRound FROM gear WHERE gearId = ?`, gear).Scan(&state, &round); err != nil {
		w.t.Fatalf("read gear %d: %v", gear, err)
	}
	return state, round
}

func (w *reWorld) count(q string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.db.QueryRow(`SELECT COUNT(*) FROM `+q, args...).Scan(&n); err != nil {
		w.t.Fatalf("count %s: %v", q, err)
	}
	return n
}

func (w *reWorld) wantState(gear int64, state string, round int64) {
	w.t.Helper()
	if s, r := w.stateOf(gear); s != state || r != round {
		w.t.Errorf("gear %d is %s in round %d, want %s in round %d", gear, s, r, state, round)
	}
}

// sameAsUnknown checks the answer is exactly the answer for an ID that never existed.
func (w *reWorld) sameAsUnknown(what string, rec *httptest.ResponseRecorder) {
	w.t.Helper()
	w.expectUnknownID(what, rec)
}

// ---- T-D1, T-D2: a stale decision cannot decide a later round -------------------

func TestNewRouterD7_T_D1_T_D2_AStaleDecisionCannotDecideALaterRound(t *testing.T) {
	w := newREWorld(t)
	x, _ := w.contribute("mx-t1")
	w.wantState(x, "waiting", 1)

	loser := w.hold("C", "approve", x, nil) // C observes "waiting in round 1"
	w.must(w.review("D", "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
	w.must(w.contrib("A", x, "submit", nil), http.StatusOK) // round 2
	before := w.dump()
	expectReviewConflict(t, "T-D1 the stale approve", loser.finish())
	w.expectUnchanged("the stale approve", before)
	w.wantState(x, "waiting", 2)

	// T-D2: a new request decides round 2.
	w.must(w.review("E", "approve", x, nil), http.StatusOK)
	w.wantState(x, "approved", 2)
}

// ---- T-D3 to T-D5: every way a round ends beats the decision that observed it ---

func TestNewRouterD7_T_D3_to_T_D5_LosersOfEveryWayARoundEnds(t *testing.T) {
	endings := []struct {
		name  string
		do    func(w *reWorld, x int64)
		check func(w *reWorld, x int64)
	}{
		{"T-D3 an approval", func(w *reWorld, x int64) { w.must(w.review("D", "approve", x, nil), http.StatusOK) }, nil},
		{"a decline", func(w *reWorld, x int64) {
			w.must(w.review("D", "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
		}, nil},
		{"T-D4 a merge", func(w *reWorld, x int64) {
			w.must(w.review("D", "merge", x, map[string]any{"gear_id": w.target}), http.StatusOK)
		}, func(w *reWorld, x int64) {
			if w.count(`gear_contribution_closures WHERE sourceGearId = ? AND outcome = 'merged'`, x) != 1 {
				w.t.Errorf("no merged closure")
			}
		}},
		{"T-D5 the contributor's replace", func(w *reWorld, x int64) {
			w.must(w.contrib("A", x, "replace", map[string]any{"gear_id": w.target}), http.StatusOK)
		}, func(w *reWorld, x int64) {
			if w.count(`gear_contribution_closures WHERE sourceGearId = ? AND outcome = 'withdrawn'`, x) != 1 {
				w.t.Errorf("no withdrawn closure")
			}
		}},
	}
	for _, en := range endings {
		for _, op := range []string{"approve", "decline", "merge"} {
			t.Run(en.name+"/"+op, func(t *testing.T) {
				w := newREWorld(t)
				x, _ := w.contribute("mx-race")
				var body any
				switch op {
				case "decline":
					body = map[string]any{"reason": "late"}
				case "merge":
					body = map[string]any{"gear_id": w.target}
				}
				loser := w.hold("C", op, x, body)
				en.do(w, x)
				if en.check != nil {
					en.check(w, x)
				}
				before := w.dump()
				expectReviewConflict(t, "the loser", loser.finish())
				w.expectUnchanged("the loser", before)
			})
		}
	}
}

// ---- T-D6, T-D8, T-D13 -----------------------------------------------------------

// T-D6: an edit keeps the round, so a decision that observed it still applies.
func TestNewRouterD7_T_D6_AnEditKeepsTheRound(t *testing.T) {
	w := newREWorld(t)
	x, _ := w.contribute("mx-t6")
	held := w.hold("C", "approve", x, nil)
	w.must(w.contrib("A", x, "update", map[string]any{"gear_name": "mx-t6-edited"}), http.StatusOK)
	w.must(held.finish(), http.StatusOK)
	w.wantState(x, "approved", 1)
}

// T-D8: a request that observed "not waiting" is judged by the state under the lock.
func TestNewRouterD7_T_D8_ARequestThatObservedNotWaitingDecidesTheNewRound(t *testing.T) {
	w := newREWorld(t)
	x, _ := w.contribute("mx-t8")
	w.must(w.review("D", "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
	held := w.hold("C", "approve", x, nil) // observes "not waiting" (declined)
	w.must(w.contrib("A", x, "submit", nil), http.StatusOK)
	w.must(held.finish(), http.StatusOK)
	w.wantState(x, "approved", 2)
}

// T-D13: the contributor's routes judge only the state under their own lock.
func TestNewRouterD7_T_D13_AnApprovalCommitsThenTheContributorsReplaceIs409(t *testing.T) {
	w := newREWorld(t)
	x, _ := w.contribute("mx-t13")
	w.must(w.review("C", "approve", x, nil), http.StatusOK)
	before := w.dump()
	if r := w.contrib("A", x, "replace", map[string]any{"gear_id": w.target}); r.Code != http.StatusConflict {
		t.Errorf("replace after an approval = %d %s, want 409 (BR-034 AC-6)", r.Code, r.Body.String())
	}
	w.expectUnchanged("the refused replace", before)
}

// ---- T-D9, T-D10, T-D12: the contributor routes ----------------------------------

// T-D9: after a merge and after an approval the creator's edit, send and
// replace are 409 with one fixed body; another user and an admin on the same
// IDs get the unknown-ID 404.
func TestNewRouterD7_T_D9_ContributorRoutesAfterAMergeAndAfterAnApproval(t *testing.T) {
	w := newREWorld(t)
	merged := w.contributeBy("A", "mx-t9-merged")
	w.must(w.review("D", "merge", merged, map[string]any{"gear_id": w.target}), http.StatusOK)
	approved := w.contributeBy("A", "mx-t9-approved")
	w.must(w.review("D", "approve", approved, nil), http.StatusOK)

	before := w.dump()
	var fixed string
	for name, id := range map[string]int64{"merged": merged, "approved": approved} {
		for _, op := range []string{"update", "submit", "replace"} {
			body := w.contribBody(op)
			r := w.contrib("A", id, op, body)
			if r.Code != http.StatusConflict {
				t.Errorf("the creator's %s of the %s contribution = %d %s, want 409", op, name, r.Code, r.Body.String())
			}
			if fixed == "" {
				fixed = r.Body.String()
			} else if r.Body.String() != fixed {
				t.Errorf("the creator's %s of the %s contribution answers %s, want the one fixed body %s", op, name, r.Body.String(), fixed)
			}
			for _, who := range []string{"B", "C"} {
				w.sameAsUnknown(who+"'s "+op+" of the "+name+" contribution", w.contrib(who, id, op, body))
			}
		}
	}
	w.expectUnchanged("the refused contributor routes", before)
}

// T-D10: an approved contribution whose creator deleted their account is 409
// on the review routes and the unknown ID on the contributor routes, for everyone.
func TestNewRouterD7_T_D10_ApprovedContributionOfADeletedCreator(t *testing.T) {
	w := newREWorld(t)
	x := w.contributeBy("A", "mx-t10")
	w.must(w.review("C", "approve", x, nil), http.StatusOK)
	w.deleteAccountOfA()
	var creator sql.NullInt64
	if err := w.db.QueryRow(`SELECT gearCreatorUserId FROM gear WHERE gearId = ?`, x).Scan(&creator); err != nil || creator.Valid {
		t.Fatalf("the approved contribution after the creator's deletion: creator %v, %v", creator, err)
	}
	before := w.dump()
	expectReviewConflict(t, "approve", w.review("D", "approve", x, nil))
	expectReviewConflict(t, "decline", w.review("D", "decline", x, map[string]any{"reason": "no"}))
	expectReviewConflict(t, "merge", w.review("D", "merge", x, map[string]any{"gear_id": w.target}))
	for _, who := range []string{"B", "C", "D"} {
		for _, op := range []string{"update", "submit", "replace"} {
			w.sameAsUnknown(who+"'s "+op, w.contrib(who, x, op, w.contribBody(op)))
		}
	}
	w.expectUnchanged("the refused requests", before)
}

// T-D12: after a replace, repeating it and an edit are the unknown ID (the
// creator's own withdrawn closure).
func TestNewRouterD7_T_D12_RepeatAfterAReplaceIsTheUnknownID(t *testing.T) {
	w := newREWorld(t)
	x, _ := w.contribute("mx-t12")
	w.must(w.contrib("A", x, "replace", map[string]any{"gear_id": w.target}), http.StatusOK)
	before := w.dump()
	w.sameAsUnknown("the repeated replace", w.contrib("A", x, "replace", w.contribBody("replace")))
	w.sameAsUnknown("an edit", w.contrib("A", x, "update", w.contribBody("update")))
	w.sameAsUnknown("a send", w.contrib("A", x, "submit", nil))
	w.expectUnchanged("the refused requests", before)
}

// ---- T-D11, T-D26, T-D27, T-D31: refusal order and what keeps its 409 ------------

// T-D11: the review routes on a private item, on gear an admin added (round 0)
// and on an unknown ID answer identically, whatever the operation and body.
func TestNewRouterD7_T_D11_PrivateAdminAddedAndUnknownAreIndistinguishable(t *testing.T) {
	w := newREWorld(t)
	priv := w.private("A", "mx-t11-private")
	adminAdded := w.target // approved, round 0, added by SQL as the admin's own catalog row
	before := w.dump()
	for _, op := range []struct {
		name, op string
		body     func(id int64) any
	}{
		{"approve", "approve", func(int64) any { return nil }},
		{"decline", "decline", func(int64) any { return map[string]any{"reason": "no"} }},
		{"decline with a blank reason", "decline", func(int64) any { return map[string]any{"reason": ""} }},
		{"merge into approved gear", "merge", func(int64) any { return map[string]any{"gear_id": w.target} }},
		{"merge into itself", "merge", func(id int64) any { return map[string]any{"gear_id": id} }},
		{"merge with a malformed body", "merge", func(int64) any { return "not json" }},
	} {
		want := w.review("C", op.op, 987654, op.body(987654))
		w.expectUnknownID("the unknown ID, "+op.name, want)
		for name, id := range map[string]int64{"private item": priv, "admin-added gear": adminAdded} {
			got := w.review("C", op.op, id, op.body(id))
			if got.Code != want.Code || got.Body.String() != want.Body.String() {
				t.Errorf("%s of %s = %d %s, want the unknown-ID answer %d %s", op.name, name, got.Code, got.Body.String(), want.Code, want.Body.String())
			}
		}
	}
	w.expectUnchanged("the refused requests", before)
}

// T-D26: the refusal order of the contributor and review routes: source 404,
// target 404, then 400, then 409.
func TestNewRouterD7_T_D26_RefusalOrder(t *testing.T) {
	w := newREWorld(t)
	merged := w.contributeBy("A", "mx-t26-merged")
	w.must(w.review("D", "merge", merged, map[string]any{"gear_id": w.target}), http.StatusOK)
	approved := w.contributeBy("A", "mx-t26-approved")
	w.must(w.review("D", "approve", approved, nil), http.StatusOK)
	y := w.contributeBy("B", "mx-t26-y")
	other := w.contributeBy("B", "mx-t26-other")
	before := w.dump()

	for _, tc := range []struct {
		name string
		rec  *httptest.ResponseRecorder
		want int
	}{
		{"own merged source replaced with an unknown G", w.contrib("A", merged, "replace", map[string]any{"gear_id": 987654}), http.StatusNotFound},
		{"own approved source replaced with an unknown G", w.contrib("A", approved, "replace", map[string]any{"gear_id": 987654}), http.StatusNotFound},
		{"own approved source replaced with itself", w.contrib("A", approved, "replace", map[string]any{"gear_id": approved}), http.StatusBadRequest},
		{"merge of a waiting Y into itself", w.review("C", "merge", y, map[string]any{"gear_id": y}), http.StatusBadRequest},
		{"merge of Y into another waiting contribution", w.review("C", "merge", y, map[string]any{"gear_id": other}), http.StatusNotFound},
	} {
		if tc.rec.Code != tc.want {
			t.Errorf("%s = %d %s, want %d", tc.name, tc.rec.Code, tc.rec.Body.String(), tc.want)
		}
	}
	w.expectUnchanged("the refused requests", before)
}

// T-D27 and T-D31: what a fresh decision keeps as 409, and what stays the unknown ID.
func TestNewRouterD7_T_D27_T_D31_FreshDecisionsThatKeep409(t *testing.T) {
	w := newREWorld(t)

	// The admin's own contributions (private items sent): declined, merged, withdrawn.
	own := func(name string) int64 {
		id := w.private("C", name)
		w.must(w.contrib("C", id, "submit", nil), http.StatusOK)
		return id
	}
	declined, merged, withdrawn := own("mx-own-declined"), own("mx-own-merged"), own("mx-own-withdrawn")
	w.must(w.review("C", "decline", declined, map[string]any{"reason": "own"}), http.StatusOK)
	w.must(w.review("C", "merge", merged, map[string]any{"gear_id": w.target}), http.StatusOK)
	w.must(w.contrib("C", withdrawn, "replace", map[string]any{"gear_id": w.target}), http.StatusOK)

	before := w.dump()
	for name, id := range map[string]int64{"declined": declined, "merged": merged, "withdrawn": withdrawn} {
		expectReviewConflict(t, "own "+name+" approve", w.review("C", "approve", id, nil))
		expectReviewConflict(t, "own "+name+" decline", w.review("C", "decline", id, map[string]any{"reason": "again"}))
		expectReviewConflict(t, "own "+name+" merge", w.review("C", "merge", id, map[string]any{"gear_id": w.target}))
		if r := w.review("C", "decline", id, map[string]any{"reason": ""}); r.Code != http.StatusBadRequest {
			t.Errorf("own %s with a blank reason = %d, want 400 before the 409", name, r.Code)
		}
		// Another admin on the same ID: the unknown ID (LP9).
		w.expectUnknownID("another admin's approve of the admin's own "+name, w.review("D", "approve", id, nil))
	}
	w.expectUnchanged("fresh decisions", before)

	// Another user's approved contribution: 409, creator present and creator deleted.
	x := w.contributeBy("A", "mx-t31-approved")
	w.must(w.review("C", "approve", x, nil), http.StatusOK)
	expectReviewConflict(t, "approved contribution, creator present", w.review("D", "approve", x, nil))
	w.deleteAccountOfA()
	expectReviewConflict(t, "approved contribution, creator deleted", w.review("D", "approve", x, nil))

	// Another user's private item and gear an admin added: the unknown ID.
	w.expectUnknownID("another user's private item", w.review("C", "approve", w.private("B", "mx-t31-private-b"), nil))
	w.expectUnknownID("gear an admin added", w.review("C", "approve", w.target, nil))
}

// ---- T-D28: LP9, fresh decisions on another user's decided contribution -----------

func TestNewRouterD7_T_D28_FreshDecisionOnAnotherUsersDecidedContributionIsTheUnknownID(t *testing.T) {
	w := newREWorld(t)
	declined := w.contributeBy("A", "mx-lp9-declined")
	w.must(w.review("D", "decline", declined, map[string]any{"reason": "mx-lp9-reason"}), http.StatusOK)
	merged := w.contributeBy("A", "mx-lp9-merged")
	w.must(w.review("D", "merge", merged, map[string]any{"gear_id": w.target}), http.StatusOK)
	withdrawn := w.contributeBy("A", "mx-lp9-withdrawn")
	w.must(w.contrib("A", withdrawn, "replace", map[string]any{"gear_id": w.target}), http.StatusOK)
	if w.count(`gear WHERE gearId IN (?, ?)`, merged, withdrawn) != 0 || w.count(`gear_contribution_closures`) != 2 {
		t.Fatal("fixture: the merged and withdrawn contributions must be closures only")
	}

	requests := func(id int64) []struct {
		name, op string
		body     any
	} {
		return []struct {
			name, op string
			body     any
		}{
			{"approve", "approve", nil},
			{"decline with a reason", "decline", map[string]any{"reason": "mx-no"}},
			{"decline with a blank reason", "decline", map[string]any{"reason": "  "}},
			{"decline without a body", "decline", nil},
			{"merge into approved gear", "merge", map[string]any{"gear_id": w.target}},
			{"merge into the source itself", "merge", map[string]any{"gear_id": id}},
			{"merge into an unknown ID", "merge", map[string]any{"gear_id": 888888}},
			{"merge with a malformed body", "merge", map[string]any{"gear_id": "x"}},
		}
	}
	// C has read the review list before: an earlier read is not an observation.
	w.must(w.req("C", http.MethodGet, "/api/v1/contribution/review/list", nil), http.StatusOK)
	before := w.dump()
	for name, id := range map[string]int64{"declined": declined, "merged": merged, "withdrawn": withdrawn} {
		for i, rq := range requests(id) {
			got := w.review("C", rq.op, id, rq.body)
			want := w.review("C", rq.op, 987654, requests(987654)[i].body)
			if got.Code == http.StatusConflict {
				t.Errorf("%s: %s answered 409: a fresh decision must not", name, rq.name)
			}
			if got.Code != want.Code || got.Body.String() != want.Body.String() || got.Code != http.StatusNotFound {
				t.Errorf("%s: %s = %d %s, want the unknown-ID answer 404 %s", name, rq.name, got.Code, got.Body.String(), want.Body.String())
			}
		}
	}
	w.expectUnchanged("fresh decisions on decided contributions", before)
}

// ---- T-D29, T-D30 -----------------------------------------------------------------

// T-D29: an earlier review-list read is not an observation.
func TestNewRouterD7_T_D29_AnEarlierListReadIsNotAnObservation(t *testing.T) {
	w := newREWorld(t)
	x := w.contributeBy("A", "mx-t29")
	list := w.must(w.req("C", http.MethodGet, "/api/v1/contribution/review/list", nil), http.StatusOK)
	if !strings.Contains(list.Body.String(), "mx-t29") {
		t.Fatalf("fixture: the review list must show the waiting contribution: %s", list.Body.String())
	}
	w.must(w.review("D", "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
	w.sameAsUnknown("a fresh approve after an earlier list read", w.review("C", "approve", x, nil))
	w.must(w.contrib("A", x, "submit", nil), http.StatusOK)
	w.must(w.review("C", "approve", x, nil), http.StatusOK)
	w.wantState(x, "approved", 2)
}

// T-D30: the observation, not the stored state, separates the loser from a fresh request.
func TestNewRouterD7_T_D30_LoserAndFreshRequestOnTheSameState(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(w *reWorld, x int64)
	}{
		{"decline", func(w *reWorld, x int64) {
			w.must(w.review("D", "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
		}},
		{"merge", func(w *reWorld, x int64) {
			w.must(w.review("D", "merge", x, map[string]any{"gear_id": w.target}), http.StatusOK)
		}},
		{"replace", func(w *reWorld, x int64) {
			w.must(w.contrib("A", x, "replace", map[string]any{"gear_id": w.target}), http.StatusOK)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newREWorld(t)
			x, _ := w.contribute("mx-t30")
			loser := w.hold("C", "approve", x, nil)
			tc.end(w, x)
			w.sameAsUnknown("the fresh request", w.review("E", "approve", x, nil))
			expectReviewConflict(t, "the loser", loser.finish())
		})
	}
}

// ---- T-D20, T-D22 -----------------------------------------------------------------

// T-D20: after a loser has ended, a new approve request on the same erased ID
// is the unknown-ID 404. (The registry-is-empty clause is a harness assertion.)
func TestNewRouterD7_T_D20_AFreshRequestAfterTheLoserIsTheUnknownID(t *testing.T) {
	w := newREWorld(t)
	x, _ := w.contribute("mx-t20")
	loser := w.hold("C", "approve", x, nil)
	w.must(w.review("D", "merge", x, map[string]any{"gear_id": w.target}), http.StatusOK)
	w.deleteAccountOfA()
	w.gone(x)
	expectReviewConflict(t, "T-D15's loser", loser.finish())
	w.expectUnknownID("T-D20's fresh approve", w.review("E", "approve", x, nil))
}

// T-D22: a deletion that rolls back leaves no evidence: the held approve finds
// the contribution waiting in the round it observed and decides it (no false 409).
func TestNewRouterD7_T_D22_ARolledBackErasureLeavesTheHeldDecisionFree(t *testing.T) {
	w := newREWorld(t)
	x, _ := w.contribute("mx-t22")
	held := w.hold("C", "approve", x, nil)

	w.exec(fmt.Sprintf(`CREATE TRIGGER mx_fault BEFORE DELETE ON users WHEN OLD.userId = %d BEGIN SELECT RAISE(ABORT, 'mx fault'); END`, w.id["A"]))
	before := w.dump()
	rec := w.req("A", http.MethodDelete, fmt.Sprintf("/api/v1/users/%d/delete", w.id["A"]), nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("faulted account deletion = %d %s, want 500", rec.Code, rec.Body.String())
	}
	w.expectUnchanged("the rolled-back deletion", before)
	if w.count(`users WHERE userId = ?`, w.id["A"]) != 1 || w.count(`gear WHERE gearId = ?`, x) != 1 {
		t.Fatal("the rolled-back deletion removed the account or the gear")
	}
	w.exec(`DROP TRIGGER mx_fault`)

	w.must(held.finish(), http.StatusOK)
	w.wantState(x, "approved", 1)
}

// ---- two real, concurrent decisions ------------------------------------------------

func TestNewRouterD7_ConcurrentDecisionsTakeEffectOnce(t *testing.T) {
	for i := 0; i < 4; i++ {
		w := newREWorld(t)
		x, _ := w.contribute(fmt.Sprintf("mx-conc-%d", i))
		var wg sync.WaitGroup
		res := make([]*httptest.ResponseRecorder, 2)
		wg.Add(2)
		go func() { defer wg.Done(); res[0] = w.review("C", "approve", x, nil) }()
		go func() { defer wg.Done(); res[1] = w.review("D", "decline", x, map[string]any{"reason": "mx-conc"}) }()
		wg.Wait()
		wins := 0
		for _, r := range res {
			switch r.Code {
			case http.StatusOK:
				wins++
			case http.StatusConflict, http.StatusNotFound: // lost the round, or found the other's decision fresh
			default:
				t.Fatalf("run %d: %d %s", i, r.Code, r.Body.String())
			}
		}
		state, round := w.stateOf(x)
		if wins != 1 || round != 1 || (state == "approved") != (res[0].Code == http.StatusOK) || (state == "not_approved") != (res[1].Code == http.StatusOK) {
			t.Fatalf("run %d: approve %d, decline %d, stored %s round %d: want exactly one decision, matching the stored state", i, res[0].Code, res[1].Code, state, round)
		}
	}
}
