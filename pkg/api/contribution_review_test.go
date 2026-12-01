package endpoints

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sea-Shell/gogear-api/pkg/models"
)

// The admins' review routes: GET /contribution/review/list and POST
// /contribution/review/:gear/{approve,merge,decline} (BR-033 AC-1 to AC-6, AC-9;
// BR-018; OC-002 G-1 to G-4; ADR-005 D-7; ARS-001 section 4, milestone D). The
// tests are the ones the spec names: T-D1 to T-D8, T-D10, T-D11, T-D13,
// T-D15 to T-D23, T-D26 to T-D31 (the review side of T-D9, T-D12 and T-D14 is
// in the contributor-route tests).
//
// What is real: every request goes through the real JWT middleware, the real
// route registration and the real handlers, on a migrated file database opened
// with utils.SQLiteDSN (WAL, BEGIN IMMEDIATE, every trigger and CHECK of 000013
// in force). The contributions, their registrations, the competing operations
// (decline, merge, replace, submit, edit, registration delete, admin gear
// delete, account deletion) are all real routes. The one stand-in is timing:
// the losing request is held at reviewObserved, the test seam between its real
// observation read and BEGIN IMMEDIATE, while the competing operations commit,
// so each overlap is forced, never left to a timing loop. The rollback cases
// (T-D22, T-D23) use a database trigger that aborts the deleting statement of
// the real account deletion, after its evidence capture and before COMMIT; it
// is a fault in the database, not a fault seam in the handler.
// Race tests install the process-wide seam and so do not run in parallel.

// ---- the world ---------------------------------------------------------------

type rvWorld struct {
	*clWorld
	d, e       int64 // two more admins: the winner of a race, and a fresh caller
	tokD, tokE string

	mu    sync.Mutex
	specs []*rvPause
}

const rvUnknown int64 = 987654

func newRVWorld(t *testing.T, state string) *rvWorld {
	t.Helper()
	w := &rvWorld{clWorld: newCLWorld(t, state)}
	w.d = w.env.SeedUser("dora", "dora@example.com", true)
	w.e = w.env.SeedUser("eve", "eve@example.com", true)
	w.tokD, w.tokE = w.env.Token(w.d, true), w.env.Token(w.e, true)

	hook := func(op string, gear, caller int64) {
		w.mu.Lock()
		var hit *rvPause
		for _, s := range w.specs {
			if !s.used && s.op == op && s.gear == gear && s.caller == caller {
				s.used, hit = true, s
				break
			}
		}
		w.mu.Unlock()
		if hit != nil {
			close(hit.reached)
			<-hit.release
		}
	}
	reviewObserved.Store(&hook)
	t.Cleanup(func() {
		reviewObserved.Store(nil)
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, s := range w.specs {
			s.releaseOnce.Do(func() { close(s.release) })
		}
	})
	return w
}

// rvPause is one request held at the seam.
type rvPause struct {
	op          string
	gear        int64
	caller      int64
	used        bool
	reached     chan struct{}
	release     chan struct{}
	releaseOnce sync.Once
	done        chan *httptest.ResponseRecorder
	w           *rvWorld
}

// startPaused sends a review request as an admin and returns once it has made
// its observation and stands at the seam.
func (w *rvWorld) startPaused(op string, gear int64, tok string, caller int64, body any) *rvPause {
	t := w.env.T
	t.Helper()
	p := &rvPause{op: op, gear: gear, caller: caller, w: w,
		reached: make(chan struct{}), release: make(chan struct{}), done: make(chan *httptest.ResponseRecorder, 1)}
	w.mu.Lock()
	w.specs = append(w.specs, p)
	w.mu.Unlock()
	go func() { p.done <- w.review(tok, op, gear, body) }()
	select {
	case <-p.reached:
	case <-time.After(10 * time.Second):
		t.Fatalf("the %s request for gear %d never reached the seam", op, gear)
	}
	return p
}

// finish releases the held request and returns its response.
func (p *rvPause) finish() *httptest.ResponseRecorder {
	t := p.w.env.T
	t.Helper()
	p.releaseOnce.Do(func() { close(p.release) })
	select {
	case r := <-p.done:
		return r
	case <-time.After(20 * time.Second):
		t.Fatalf("the held %s request for gear %d never finished", p.op, p.gear)
		return nil
	}
}

func (w *rvWorld) review(tok, op string, id any, body any) *httptest.ResponseRecorder {
	return w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%v/%s", id, op), tok, body)
}

func (w *rvWorld) reviewList(tok string) *httptest.ResponseRecorder {
	return w.env.Do(http.MethodGet, "/api/v1/contribution/review/list", tok, nil)
}

// expectConflict checks the one 409 body of the review routes: it states a
// conflict for this request and does not say how the round ended.
func expectConflict(t *testing.T, what string, r *httptest.ResponseRecorder) {
	t.Helper()
	const want = `{"error":"this contribution is not open for a decision"}`
	var compact bytes.Buffer
	if err := json.Compact(&compact, r.Body.Bytes()); err != nil {
		t.Errorf("%s: body is not JSON: %s", what, r.Body.String())
		return
	}
	if r.Code != http.StatusConflict || compact.String() != want {
		t.Errorf("%s = %d %s, want the fixed review 409 %s", what, r.Code, errBody(r), want)
	}
}

// expectUnknown checks a response is exactly the answer for an unknown gear ID
// on the review and contributor routes: 404 "Gear not found".
func (w *rvWorld) expectUnknown(what string, r *httptest.ResponseRecorder) {
	w.env.T.Helper()
	u := w.review(w.tokC, "approve", rvUnknown, nil)
	if u.Code != http.StatusNotFound || !strings.Contains(u.Body.String(), `"Gear not found"`) {
		w.env.T.Fatalf("baseline: an unknown ID = %d %s, want 404 Gear not found", u.Code, errBody(u))
	}
	if r.Code != u.Code || r.Body.String() != u.Body.String() {
		w.env.T.Errorf("%s = %d %s, want the unknown-gear 404 %s", what, r.Code, errBody(r), errBody(u))
	}
}

func (w *rvWorld) unchanged(what string, before map[string]string) {
	w.env.T.Helper()
	sameTables(w.env.T, what, before, w.env.everyTable())
}

func (w *rvWorld) noSlotsLeft() {
	w.env.T.Helper()
	if n := w.env.Evidence.registered(); n != 0 {
		w.env.T.Errorf("%d review slots are still registered after the request ended", n)
	}
}

func (w *rvWorld) stateOf(id int64) (state string, round int64) {
	w.env.T.Helper()
	if err := w.env.DB.QueryRow(`SELECT gearCatalogState, gearReviewRound FROM gear WHERE gearId = ?`, id).Scan(&state, &round); err != nil {
		w.env.T.Fatalf("read gear %d: %v", id, err)
	}
	return state, round
}

// contributeA is a waiting contribution of A (round 1) with a registration.
func (w *rvWorld) contributeA(name string) int64 {
	return w.contribute(w.tokA, name, nil).Gear.ID
}

func (w *rvWorld) deleteAccountOfA() int {
	return w.env.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil).Code
}

// ---- routes, access and the list ---------------------------------------------

func TestReview_SignInAndAdminRequiredNothingChanges(t *testing.T) {
	w := newRVWorld(t, "waiting")
	before := w.env.everyTable()
	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/contribution/review/list"},
		{http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/approve", w.x)},
		{http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/merge", w.x)},
		{http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/decline", w.x)},
	}
	bodies := []any{nil, nil, map[string]any{"gear_id": w.g}, map[string]any{"reason": "no"}}
	for i, rt := range routes {
		if r := w.env.Do(rt.method, rt.path, "", bodies[i]); r.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a token = %d, want 401", rt.method, rt.path, r.Code)
		}
		// The contributor and another user: 403, as BR-018 AC-1 says.
		for name, tok := range map[string]string{"contributor": w.tokA, "other user": w.tokB} {
			r := w.env.Do(rt.method, rt.path, tok, bodies[i])
			if r.Code != http.StatusForbidden || strings.Contains(r.Body.String(), "zz-cl-x") {
				t.Errorf("%s %s as the %s = %d %s, want 403 with no gear data", rt.method, rt.path, name, r.Code, r.Body.String())
			}
		}
	}
	w.unchanged("refused callers", before)
	w.noSlotsLeft()
}

func TestReview_ListShowsOnlyWaitingContributionsAndNothingOfTheContributor(t *testing.T) {
	w := newRVWorld(t, "waiting")
	e := w.env

	// An empty review list is [], not null.
	empty := newRVWorldEmpty(t)
	if r := empty.reviewList(empty.tokC); r.Code != http.StatusOK || strings.TrimSpace(r.Body.String()) != "[]" {
		t.Fatalf("empty review list = %d %s, want 200 []", r.Code, r.Body.String())
	}

	// A: X (waiting, a new maker, 250 g weighed) from newCLWorld; B: Y (waiting).
	// More: A's private item, a declined and a merged contribution of A, and a
	// contribution of B that uses an approved maker.
	priv := w.private(w.tokA, "zz-rv-private", nil).Gear.ID
	declined := w.contributeA("zz-rv-declined")
	if r := w.review(w.tokD, "decline", declined, map[string]any{"reason": "zz-rv-reason"}); r.Code != http.StatusOK {
		t.Fatalf("decline: %d %s", r.Code, r.Body.String())
	}
	merged := w.contributeA("zz-rv-merged")
	if r := w.review(w.tokD, "merge", merged, map[string]any{"gear_id": w.g}); r.Code != http.StatusOK {
		t.Fatalf("merge: %d %s", r.Code, r.Body.String())
	}
	two := w.contribute(w.tokB, "zz-rv-two", map[string]any{"new_manufacture_name": nil, "manufacture_id": 1, "gear_size_definition": "L"}).Gear.ID
	// Fix the submission times so the order is known.
	e.mustExec(`UPDATE gear SET gearStateChangedAt = '2026-11-25T10:00:00.000Z' WHERE gearId = ?`, two)
	e.mustExec(`UPDATE gear SET gearStateChangedAt = '2026-11-25T09:00:00.000Z' WHERE gearId = ?`, w.x)

	for name, tok := range map[string]string{"C": w.tokC, "D": w.tokD} {
		r := w.reviewList(tok)
		expectStatus(t, r, http.StatusOK)
		var raw []map[string]any
		decodeJSON(t, r, &raw)
		var ids []int64
		for _, it := range raw {
			ids = append(ids, int64(it["gear_id"].(float64)))
			keys := make([]string, 0, len(it))
			for k := range it {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			if got, want := strings.Join(keys, ","), "category_name,contributor_username,gear_id,gear_name,gear_size_definition,gear_weight,gear_weight_source,manufacture_is_new,manufacture_name,submitted_at"; got != want {
				t.Errorf("%s: review item fields = %s, want %s (nothing of the contributor's registrations, weights or codes)", name, got, want)
			}
		}
		if want := []int64{w.x, two, w.bYour}; !eqIDs(ids, want) {
			t.Errorf("%s: review list = %v, want %v (waiting only, oldest first: X at 09:00, %d at 10:00, then B's later one)", name, ids, want, two)
		}
		body := r.Body.String()
		for _, hidden := range []string{"zz-rv-private", "zz-rv-declined", "zz-rv-merged", "zz-rv-reason"} {
			if strings.Contains(body, hidden) {
				t.Errorf("%s: the review list shows %q", name, hidden)
			}
		}
	}

	var items []models.ContributionReviewItem
	decodeJSON(t, w.reviewList(w.tokC), &items)
	byID := map[int64]models.ContributionReviewItem{}
	for _, it := range items {
		byID[it.GearID] = it
	}
	x, y := byID[w.x], byID[two]
	if x.GearName != "zz-cl-x" || !x.ManufactureIsNew || x.ManufactureName != "ZzCozz-cl-x" || x.ContributorUsername != "ann" ||
		x.GearWeight == nil || *x.GearWeight != 250 || x.GearWeightSource == nil || *x.GearWeightSource != "weighed" ||
		x.CategoryName == "" || x.SubmittedAt == nil || *x.SubmittedAt != "2026-11-25T09:00:00.000Z" {
		t.Errorf("X in the list = %+v", x)
	}
	if y.ManufactureIsNew || y.ManufactureName != "base" || y.GearSizeDefinition != "L" || y.ContributorUsername != "ben" || y.GearWeight != nil {
		t.Errorf("a contribution with an approved maker and no weight = %+v", y)
	}
	if priv == 0 {
		t.Fatal("fixture")
	}

	// A decision takes the contribution out of the list.
	if r := w.review(w.tokC, "approve", w.x, nil); r.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", r.Code, r.Body.String())
	}
	var after []models.ContributionReviewItem
	decodeJSON(t, w.reviewList(w.tokC), &after)
	for _, it := range after {
		if it.GearID == w.x {
			t.Errorf("an approved contribution is still in the review list")
		}
	}
	w.noSlotsLeft()
}

// newRVWorldEmpty is a world with admins and no contribution at all.
func newRVWorldEmpty(t *testing.T) *rvWorld {
	t.Helper()
	w := &rvWorld{clWorld: &clWorld{coWorld: newCOWorld(t)}}
	return w
}

// ---- the three decisions through the routes ----------------------------------

func TestReview_ApproveMakesTheGearAndItsMakerOrdinaryAndKeepsEverythingElse(t *testing.T) {
	w := newRVWorld(t, "waiting")
	e := w.env
	before := w.snapshotKeepingX()

	r := w.review(w.tokC, "approve", w.x, nil)
	expectStatus(t, r, http.StatusOK)
	var g models.Gear
	decodeJSON(t, r, &g)
	if g.GearID == nil || *g.GearID != w.x || g.GearCatalogState != "approved" || g.GearStateReason != nil {
		t.Errorf("approve reply = %+v", g)
	}
	if state, round := w.stateOf(w.x); state != "approved" || round != 1 {
		t.Errorf("stored state %s round %d, want approved round 1", state, round)
	}
	// Only the gear row and its maker changed.
	sameTables(t, "after approve", before, w.snapshotKeepingX())
	var makerState string
	e.DB.QueryRow(`SELECT manufactureState FROM manufacture WHERE manufactureId = ?`, w.makerX).Scan(&makerState)
	if makerState != "approved" {
		t.Errorf("maker state = %s, want approved", makerState)
	}
	// B sees the gear and its maker from now on; A's contribution list says approved.
	if r := e.Do(http.MethodGet, fmt.Sprintf("/api/v1/gear/%d/get", w.x), w.tokB, nil); r.Code != http.StatusOK {
		t.Errorf("B reads the approved gear = %d", r.Code)
	}
	if r := e.Do(http.MethodGet, fmt.Sprintf("/api/v1/manufacture/%d/get", w.makerX), w.tokB, nil); r.Code != http.StatusOK {
		t.Errorf("B reads the approved maker = %d", r.Code)
	}
	if items := w.list(w.tokA); coItemNamed(items, "zz-cl-x").State != "approved" {
		t.Errorf("A's list: %+v", items)
	}
	if got := w.publicItems(); got < 3 {
		t.Errorf("public loadout lists %d items after the approval, want A's items of X included", got)
	}
	w.noSlotsLeft()
}

// snapshotKeepingX is every table with the contribution's gear row and maker row
// taken out, the only two rows an approval or a decline may change.
func (w *rvWorld) snapshotKeepingX() map[string]string {
	e := w.env
	out := e.everyTable()
	out["gear"] = e.dumpTable("gear", fmt.Sprintf("gearId <> %d", w.x))
	out["manufacture"] = e.dumpTable("manufacture", fmt.Sprintf("manufactureId <> %d", w.makerX))
	return out
}

func TestReview_DeclineStoresTheReasonAndTheContributionStaysUsable(t *testing.T) {
	w := newRVWorld(t, "waiting")
	e := w.env
	before := w.snapshotKeepingX()

	// A blank or missing reason is 400 and changes nothing.
	for _, body := range []any{map[string]any{"reason": ""}, map[string]any{"reason": "  \t "}, map[string]any{}, map[string]any{"reason": nil}, map[string]any{"reason": 7}, "[1]", "not json"} {
		r := w.review(w.tokC, "decline", w.x, body)
		if r.Code != http.StatusBadRequest {
			t.Errorf("decline with body %v = %d %s, want 400", body, r.Code, r.Body.String())
		}
	}
	sameTables(t, "refused declines", before, w.snapshotKeepingX())

	r := w.review(w.tokC, "decline", w.x, map[string]any{"reason": "  zz-rv-reason  "})
	expectStatus(t, r, http.StatusOK)
	var g models.Gear
	decodeJSON(t, r, &g)
	if g.GearCatalogState != "not_approved" || g.GearStateReason == nil || *g.GearStateReason != "  zz-rv-reason  " {
		t.Errorf("decline reply = %+v", g)
	}
	if state, round := w.stateOf(w.x); state != "not_approved" || round != 1 {
		t.Errorf("stored state %s round %d", state, round)
	}
	// A sees the reason, B and an admin outside the review see nothing, the
	// maker stays pending, and A's loadout is unchanged.
	it := coItemNamed(w.list(w.tokA), "zz-cl-x")
	if it.State != "not_approved" || it.Reason == nil || *it.Reason != "  zz-rv-reason  " {
		t.Errorf("A's contribution list: %+v", it)
	}
	w.expectUnknownRead(w.tokB, w.x)
	w.expectUnknownRead(w.tokD, w.x)
	var makerState string
	e.DB.QueryRow(`SELECT manufactureState FROM manufacture WHERE manufactureId = ?`, w.makerX).Scan(&makerState)
	if makerState != "pending" {
		t.Errorf("maker state = %s, want pending", makerState)
	}
	// Decided once: a second decision is 409 for an admin who has not seen it
	// waiting... not for another user's declined contribution: that is the fresh 404.
	w.expectUnknown("fresh approve of another user's declined contribution", w.review(w.tokD, "approve", w.x, nil))

	// A sends it again; it is waiting in round 2 and can be decided.
	expectStatus(t, w.post(w.tokA, w.x, "submit", nil), http.StatusOK)
	if r := w.review(w.tokD, "approve", w.x, nil); r.Code != http.StatusOK {
		t.Errorf("approve of the resubmission = %d %s", r.Code, r.Body.String())
	}
	if state, round := w.stateOf(w.x); state != "approved" || round != 2 {
		t.Errorf("after resubmission and approval: %s round %d, want approved round 2", state, round)
	}
	w.noSlotsLeft()
}

// expectUnknownRead checks gear id reads as an unknown ID for tok.
func (w *rvWorld) expectUnknownRead(tok string, id int64) {
	w.env.T.Helper()
	got := w.env.Do(http.MethodGet, fmt.Sprintf("/api/v1/gear/%d/get", id), tok, nil)
	want := w.env.Do(http.MethodGet, fmt.Sprintf("/api/v1/gear/%d/get", rvUnknown), tok, nil)
	if got.Code != want.Code || got.Body.String() != want.Body.String() {
		w.env.T.Errorf("GET gear %d = %d %s, want the unknown-gear answer %d %s", id, got.Code, errBody(got), want.Code, errBody(want))
	}
}

func TestReview_MergeRepointsRegistrationsAndKeepsEverythingTheUserProvided(t *testing.T) {
	w := newRVWorld(t, "waiting")
	e := w.env
	beforeFull := w.full(w.tokA, w.lo)
	beforeItems, beforePlaces := w.keepsOf(beforeFull)
	before := w.snapshot(true)

	r := w.review(w.tokC, "merge", w.x, map[string]any{"gear_id": w.g})
	expectStatus(t, r, http.StatusOK)
	var res models.ContributionMergeResult
	decodeJSON(t, r, &res)
	if res.MergedInto.GearID == nil || *res.MergedInto.GearID != w.g || res.MergedInto.GearCatalogState != "approved" || res.Registrations != 3 {
		t.Errorf("merge reply = %+v", res)
	}
	// Only what a merge may change changed (the row diff of ADR-005 D-4).
	sameTables(t, "after merge", before, w.snapshot(true))
	if e.Count("gear", "gearId = ?", w.x) != 0 || e.Count("manufacture", "manufactureId = ?", w.makerX) != 0 {
		t.Errorf("the merged contribution or its unused pending maker still exists")
	}
	var contributor int64
	var outcome string
	if err := e.DB.QueryRow(`SELECT contributorUserId, outcome FROM gear_contribution_closures WHERE sourceGearId = ?`, w.x).Scan(&contributor, &outcome); err != nil || contributor != w.a || outcome != "merged" {
		t.Errorf("closure = %d %s (%v), want A's merged closure", contributor, outcome, err)
	}
	afterItems, afterPlaces := w.keepsOf(w.full(w.tokA, w.lo))
	if strings.Join(beforeItems, "\n") != strings.Join(afterItems, "\n") || strings.Join(beforePlaces, "\n") != strings.Join(afterPlaces, "\n") {
		t.Errorf("A's loadout changed beyond the gear it reports")
	}
	if it := coItemNamed(w.list(w.tokA), "zz-cl-x"); it.State != "merged" || it.IntoID == nil || *it.IntoID != w.g {
		t.Errorf("A's contribution list: %+v", it)
	}
	// Nobody can read the merged contribution as gear any more.
	w.expectUnknownRead(w.tokA, w.x)
	w.expectUnknownRead(w.tokB, w.x)
	w.noSlotsLeft()
}

// ---- refusal order (T-D11, T-D26, T-D27, T-D31, BR-033 AC-4, AC-5, AC-9) -------

func TestReview_RefusalOrder(t *testing.T) {
	w := newRVWorld(t, "waiting")
	e := w.env
	priv := w.private(w.tokA, "zz-rv-priv", nil).Gear.ID
	adminGear := w.approved // gear an admin added: approved, round 0
	y := w.bYour            // another waiting contribution (B's)
	bPrivate := w.private(w.tokB, "zz-rv-priv-b", nil).Gear.ID
	before := e.everyTable()

	// T-D11: a private item, admin-added gear and an unknown ID give identical 404s, whatever the op and body.
	for _, op := range []struct {
		op   string
		body func(id int64) any
	}{
		{"approve", func(int64) any { return nil }},
		{"decline", func(int64) any { return map[string]any{"reason": "no"} }},
		{"decline", func(int64) any { return map[string]any{"reason": ""} }},
		{"merge", func(int64) any { return map[string]any{"gear_id": w.g} }},
		{"merge", func(id int64) any { return map[string]any{"gear_id": id} }},
		{"merge", func(int64) any { return "not json" }},
	} {
		want := w.review(w.tokC, op.op, rvUnknown, op.body(rvUnknown))
		w.expectUnknown("unknown gear "+op.op, want)
		for name, id := range map[string]int64{"private item": priv, "admin-added gear": adminGear} {
			got := w.review(w.tokC, op.op, id, op.body(id))
			if got.Code != want.Code || got.Body.String() != want.Body.String() {
				t.Errorf("%s of %s = %d %s, want the unknown-ID answer %s", op.op, name, got.Code, errBody(got), errBody(want))
			}
		}
	}
	w.unchanged("refused 404s", before)

	// A waiting contribution: the checks between the source's 404 and 409.
	// T-D26: a merge into the source itself is 400; into another waiting contribution is 404.
	if r := w.review(w.tokC, "merge", w.x, map[string]any{"gear_id": w.x}); r.Code != http.StatusBadRequest {
		t.Errorf("merge into itself = %d %s, want 400", r.Code, r.Body.String())
	}
	if r := w.review(w.tokC, "merge", w.x, map[string]any{"gear_id": y}); r.Code != http.StatusNotFound {
		t.Errorf("merge into another waiting contribution = %d %s, want 404", r.Code, r.Body.String())
	}
	for _, target := range []int64{rvUnknown, bPrivate} {
		if r := w.review(w.tokC, "merge", w.x, map[string]any{"gear_id": target}); r.Code != http.StatusNotFound {
			t.Errorf("merge into %d = %d, want 404", target, r.Code)
		}
	}
	for _, body := range []any{map[string]any{}, "not json", map[string]any{"gear_id": "x"}, map[string]any{"gear_id": 1.5}} {
		if r := w.review(w.tokC, "merge", w.x, body); r.Code != http.StatusBadRequest {
			t.Errorf("merge with body %v = %d, want 400", body, r.Code)
		}
	}
	// Path IDs that are not a positive whole number are 400.
	for _, bad := range []string{"abc", "0", "-3"} {
		if r := w.review(w.tokC, "approve", bad, nil); r.Code != http.StatusBadRequest {
			t.Errorf("approve of %q = %d, want 400", bad, r.Code)
		}
	}
	w.unchanged("refused checks", before)

	// An approved contribution is 409; the 400s and the target's 404 still come first.
	expectStatus(t, w.review(w.tokC, "approve", w.x, nil), http.StatusOK)
	w.noSlotsLeft()
	post := e.everyTable()
	expectConflict(t, "approve of an approved contribution", w.review(w.tokD, "approve", w.x, nil))
	expectConflict(t, "decline of an approved contribution", w.review(w.tokD, "decline", w.x, map[string]any{"reason": "no"}))
	expectConflict(t, "merge of an approved contribution", w.review(w.tokD, "merge", w.x, map[string]any{"gear_id": w.g}))
	if r := w.review(w.tokD, "decline", w.x, map[string]any{"reason": " "}); r.Code != http.StatusBadRequest {
		t.Errorf("blank reason on an approved contribution = %d, want 400 before the 409", r.Code)
	}
	if r := w.review(w.tokD, "merge", w.x, map[string]any{"gear_id": w.x}); r.Code != http.StatusBadRequest {
		t.Errorf("merge of an approved contribution into itself = %d, want 400 before the 409", r.Code)
	}
	if r := w.review(w.tokD, "merge", w.x, map[string]any{"gear_id": rvUnknown}); r.Code != http.StatusNotFound {
		t.Errorf("merge of an approved contribution into an unknown ID = %d, want 404 before the 409", r.Code)
	}
	w.unchanged("refused 409s", post)
	w.noSlotsLeft()
}

// T-D27 and T-D31: what stays 409 for a fresh decision, and what stays 404.
func TestReview_FreshDecisionsThatKeep409AndThoseThatAre404(t *testing.T) {
	w := newRVWorld(t, "waiting")
	e := w.env

	// The admin's own contributions: a sent private item, declined; another, merged; another, withdrawn.
	own := func(name string) int64 {
		id := w.private(w.tokC, name, nil).Gear.ID
		expectStatus(t, w.post(w.tokC, id, "submit", nil), http.StatusOK)
		return id
	}
	ownDeclined, ownMerged, ownWithdrawn := own("zz-rv-own-declined"), own("zz-rv-own-merged"), own("zz-rv-own-withdrawn")
	// The contributor may decide their own contribution while it is waiting (D-1): the admin's private item sent.
	expectStatus(t, w.review(w.tokC, "decline", ownDeclined, map[string]any{"reason": "own"}), http.StatusOK)
	expectStatus(t, w.review(w.tokC, "merge", ownMerged, map[string]any{"gear_id": w.g}), http.StatusOK)
	expectStatus(t, w.post(w.tokC, ownWithdrawn, "replace", map[string]any{"gear_id": w.g}), http.StatusOK)
	before := e.everyTable()
	for name, id := range map[string]int64{"declined": ownDeclined, "merged": ownMerged, "withdrawn": ownWithdrawn} {
		expectConflict(t, "own "+name+" approve", w.review(w.tokC, "approve", id, nil))
		expectConflict(t, "own "+name+" decline", w.review(w.tokC, "decline", id, map[string]any{"reason": "again"}))
		expectConflict(t, "own "+name+" merge", w.review(w.tokC, "merge", id, map[string]any{"gear_id": w.g}))
		if r := w.review(w.tokC, "decline", id, map[string]any{"reason": ""}); r.Code != http.StatusBadRequest {
			t.Errorf("own %s with a blank reason = %d, want 400 before the 409", name, r.Code)
		}
	}
	// Another admin on the same IDs: the unknown-ID 404 (LP9).
	for name, id := range map[string]int64{"declined": ownDeclined, "merged": ownMerged, "withdrawn": ownWithdrawn} {
		w.expectUnknown("another admin approve of "+name, w.review(w.tokD, "approve", id, nil))
	}
	w.unchanged("fresh decisions", before)

	// Another user's approved contribution: 409, with the creator present and after the creator's account is gone.
	expectStatus(t, w.review(w.tokC, "approve", w.x, nil), http.StatusOK)
	expectConflict(t, "approved contribution, creator present", w.review(w.tokD, "approve", w.x, nil))
	if c := w.deleteAccountOfA(); c != http.StatusOK {
		t.Fatalf("delete A: %d", c)
	}
	var creator *int64
	if err := e.DB.QueryRow(`SELECT gearCreatorUserId FROM gear WHERE gearId = ?`, w.x).Scan(&creator); err != nil || creator != nil {
		t.Fatalf("approved contribution after the creator's deletion: creator %v, %v", creator, err)
	}
	// T-D10: review routes 409; the contributor routes are 404 for everyone.
	expectConflict(t, "approved contribution, creator deleted: approve", w.review(w.tokD, "approve", w.x, nil))
	expectConflict(t, "approved contribution, creator deleted: merge", w.review(w.tokD, "merge", w.x, map[string]any{"gear_id": w.g}))
	for _, tok := range []string{w.tokB, w.tokC, w.tokD} {
		for _, op := range []string{"update", "submit", "replace"} {
			w.expectUnknown("contributor route "+op, w.post(tok, w.x, op, map[string]any{"gear_id": w.g, "gear_name": "x"}))
		}
	}
	// Another user's private item and the admin-added gear: 404 (T-D11).
	w.expectUnknown("private item of B", w.review(w.tokC, "approve", w.private(w.tokB, "zz-rv-b-priv", nil).Gear.ID, nil))
	w.noSlotsLeft()
}

// ---- LP9: fresh decisions on another user's decided contribution (T-D28) ------

func TestReview_FreshDecisionOnAnotherUsersDecidedContributionIsTheUnknownIDAnswer(t *testing.T) {
	w := newRVWorld(t, "waiting")
	e := w.env

	// A's contributions in three outcomes, made through the real routes.
	declined := w.contributeA("zz-rv-lp9-declined")
	expectStatus(t, w.review(w.tokD, "decline", declined, map[string]any{"reason": "zz-lp9-reason"}), http.StatusOK)
	merged := w.contributeA("zz-rv-lp9-merged")
	expectStatus(t, w.review(w.tokD, "merge", merged, map[string]any{"gear_id": w.g}), http.StatusOK)
	withdrawn := w.contributeA("zz-rv-lp9-withdrawn")
	expectStatus(t, w.post(w.tokA, withdrawn, "replace", map[string]any{"gear_id": w.g}), http.StatusOK)
	if e.Count("gear", "gearId IN (?, ?)", merged, withdrawn) != 0 || e.Count("gear_contribution_closures", "") != 2 {
		t.Fatalf("fixture: merged and withdrawn contributions must be closures only")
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
			{"decline with a reason", "decline", map[string]any{"reason": "zz-no"}},
			{"decline with a blank reason", "decline", map[string]any{"reason": "  "}},
			{"decline without a body", "decline", nil},
			{"merge into approved gear", "merge", map[string]any{"gear_id": w.g}},
			{"merge into the source itself", "merge", map[string]any{"gear_id": id}},
			{"merge into an unknown ID", "merge", map[string]any{"gear_id": 888888}},
			{"merge with a malformed body", "merge", map[string]any{"gear_id": "x"}},
		}
	}
	// C has read the review list before (an earlier read is not an observation).
	expectStatus(t, w.reviewList(w.tokC), http.StatusOK)
	before := e.everyTable()
	for name, id := range map[string]int64{"declined": declined, "merged": merged, "withdrawn": withdrawn} {
		for i, rq := range requests(id) {
			got := w.review(w.tokC, rq.op, id, rq.body)
			want := w.review(w.tokC, rq.op, rvUnknown, requests(rvUnknown)[i].body)
			if got.Code == http.StatusConflict {
				t.Errorf("%s: %s answered 409: a fresh decision must not", name, rq.name)
			}
			if got.Code != want.Code || got.Body.String() != want.Body.String() {
				t.Errorf("%s: %s = %d %s, want the unknown-ID answer %d %s", name, rq.name, got.Code, errBody(got), want.Code, errBody(want))
			}
			if got.Code != http.StatusNotFound {
				t.Errorf("%s: %s = %d, want 404", name, rq.name, got.Code)
			}
		}
	}
	w.unchanged("fresh decisions on decided contributions", before)

	// These answers grant no access to the history on other operations: the
	// IDs still read as unknown gear to the admin and to others, and the
	// merged and withdrawn IDs to the contributor too.
	for _, id := range []int64{declined, merged, withdrawn} {
		w.expectUnknownRead(w.tokC, id)
		w.expectUnknownRead(w.tokB, id)
	}
	w.expectUnknownRead(w.tokA, merged)
	w.expectUnknownRead(w.tokA, withdrawn)
	w.noSlotsLeft()
}

// T-D29: an earlier list read is not an observation.
func TestReview_AnEarlierListReadIsNotAnObservation(t *testing.T) {
	w := newRVWorld(t, "waiting")
	x := w.contributeA("zz-rv-t29")
	var items []models.ContributionReviewItem
	decodeJSON(t, w.reviewList(w.tokC), &items) // C saw X waiting in round 1
	if len(items) == 0 {
		t.Fatal("fixture: X must be in the list")
	}
	expectStatus(t, w.review(w.tokD, "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
	w.expectUnknown("fresh approve after an earlier list read", w.review(w.tokC, "approve", x, nil))
	expectStatus(t, w.post(w.tokA, x, "submit", nil), http.StatusOK)
	expectStatus(t, w.review(w.tokC, "approve", x, nil), http.StatusOK)
	if state, round := w.stateOf(x); state != "approved" || round != 2 {
		t.Errorf("state %s round %d, want approved round 2", state, round)
	}
}

// ---- races (T-D1 to T-D8, T-D13, T-D30) ---------------------------------------

func TestReview_RaceT_D1_AStaleDecisionCannotDecideALaterRound(t *testing.T) {
	w := newRVWorld(t, "waiting")
	x := w.contributeA("zz-rv-t1")
	if _, round := w.stateOf(x); round != 1 {
		t.Fatalf("fixture: round %d", round)
	}

	loser := w.startPaused("approve", x, w.tokC, w.c, nil) // C observes "waiting in round 1"
	expectStatus(t, w.review(w.tokD, "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
	expectStatus(t, w.post(w.tokA, x, "submit", nil), http.StatusOK) // round 2
	before := w.env.everyTable()
	expectConflict(t, "T-D1 stale approve", loser.finish())
	w.unchanged("T-D1 loser", before)
	if state, round := w.stateOf(x); state != "waiting" || round != 2 {
		t.Errorf("after the loser: %s round %d, want waiting round 2 (the loser decided nothing)", state, round)
	}

	// T-D2: a new request decides round 2.
	expectStatus(t, w.review(w.tokE, "approve", x, nil), http.StatusOK)
	if state, round := w.stateOf(x); state != "approved" || round != 2 {
		t.Errorf("after a new request: %s round %d, want approved round 2", state, round)
	}
	w.noSlotsLeft()
}

func TestReview_RaceLosersOfEveryWayARoundEnds(t *testing.T) {
	type ending struct {
		name string
		do   func(w *rvWorld, x int64)
		// afterwards checks the stored result of the ending itself.
		check func(w *rvWorld, x int64)
	}
	endings := []ending{
		{"T-D3 an approval", func(w *rvWorld, x int64) { expectStatus(w.env.T, w.review(w.tokD, "approve", x, nil), http.StatusOK) }, nil},
		{"a decline", func(w *rvWorld, x int64) {
			expectStatus(w.env.T, w.review(w.tokD, "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
		}, nil},
		{"T-D4 a merge", func(w *rvWorld, x int64) {
			expectStatus(w.env.T, w.review(w.tokD, "merge", x, map[string]any{"gear_id": w.g}), http.StatusOK)
		}, func(w *rvWorld, x int64) {
			if w.env.Count("gear_contribution_closures", "sourceGearId = ? AND outcome = 'merged'", x) != 1 {
				w.env.T.Errorf("no merged closure")
			}
		}},
		{"T-D5 the contributor's replace", func(w *rvWorld, x int64) {
			expectStatus(w.env.T, w.post(w.tokA, x, "replace", map[string]any{"gear_id": w.approved2}), http.StatusOK)
		}, func(w *rvWorld, x int64) {
			if w.env.Count("gear_contribution_closures", "sourceGearId = ? AND outcome = 'withdrawn'", x) != 1 {
				w.env.T.Errorf("no withdrawn closure")
			}
		}},
	}
	losers := []struct {
		op   string
		body any
	}{
		{"approve", nil},
		{"decline", map[string]any{"reason": "late"}},
		{"merge", map[string]any{"gear_id": nil}}, // gear_id filled in per world
	}
	for _, en := range endings {
		for _, ls := range losers {
			t.Run(en.name+"/"+ls.op, func(t *testing.T) {
				w := newRVWorld(t, "waiting")
				x := w.contributeA("zz-rv-race")
				body := ls.body
				if ls.op == "merge" {
					body = map[string]any{"gear_id": w.approved}
				}
				loser := w.startPaused(ls.op, x, w.tokC, w.c, body)
				en.do(w, x)
				if en.check != nil {
					en.check(w, x)
				}
				before := w.env.everyTable()
				expectConflict(t, "the loser", loser.finish())
				w.unchanged("the loser", before)
				w.noSlotsLeft()
			})
		}
	}
}

// T-D6: an edit keeps the round, so a decision that observed it still applies.
func TestReview_RaceT_D6_AnEditKeepsTheRound(t *testing.T) {
	w := newRVWorld(t, "waiting")
	x := w.contributeA("zz-rv-t6")
	held := w.startPaused("approve", x, w.tokC, w.c, nil)
	expectStatus(t, w.post(w.tokA, x, "update", map[string]any{"gear_name": "zz-rv-t6-edited"}), http.StatusOK)
	expectStatus(t, held.finish(), http.StatusOK)
	if state, round := w.stateOf(x); state != "approved" || round != 1 {
		t.Errorf("state %s round %d, want approved round 1", state, round)
	}
	w.noSlotsLeft()
}

// T-D8: a request that observed "not waiting" is judged by the state under the lock.
func TestReview_RaceT_D8_ARequestThatObservedNotWaitingDecidesTheNewRound(t *testing.T) {
	w := newRVWorld(t, "waiting")
	x := w.contributeA("zz-rv-t8")
	expectStatus(t, w.review(w.tokD, "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
	held := w.startPaused("approve", x, w.tokC, w.c, nil) // observes "not waiting" (declined)
	expectStatus(t, w.post(w.tokA, x, "submit", nil), http.StatusOK)
	expectStatus(t, held.finish(), http.StatusOK)
	if state, round := w.stateOf(x); state != "approved" || round != 2 {
		t.Errorf("state %s round %d, want approved round 2", state, round)
	}
	w.noSlotsLeft()
}

// T-D13: the contributor's routes judge only the state under their lock.
func TestReview_RaceT_D13_AnApprovalCommitsThenTheContributorsReplaceIs409(t *testing.T) {
	w := newRVWorld(t, "waiting")
	x := w.contributeA("zz-rv-t13")
	expectStatus(t, w.review(w.tokC, "approve", x, nil), http.StatusOK)
	r := w.post(w.tokA, x, "replace", map[string]any{"gear_id": w.g})
	if r.Code != http.StatusConflict {
		t.Errorf("replace after an approval = %d %s, want 409", r.Code, r.Body.String())
	}
}

// T-D30: the observation separates the loser from a fresh request on the same state.
func TestReview_RaceT_D30_LoserAndFreshRequestOnTheSameState(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(w *rvWorld, x int64)
	}{
		{"decline", func(w *rvWorld, x int64) {
			expectStatus(w.env.T, w.review(w.tokD, "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
		}},
		{"merge", func(w *rvWorld, x int64) {
			expectStatus(w.env.T, w.review(w.tokD, "merge", x, map[string]any{"gear_id": w.g}), http.StatusOK)
		}},
		{"replace", func(w *rvWorld, x int64) {
			expectStatus(w.env.T, w.post(w.tokA, x, "replace", map[string]any{"gear_id": w.g}), http.StatusOK)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRVWorld(t, "waiting")
			x := w.contributeA("zz-rv-t30")
			loser := w.startPaused("approve", x, w.tokC, w.c, nil)
			tc.end(w, x)
			w.expectUnknown("the fresh request", w.review(w.tokE, "approve", x, nil))
			expectConflict(t, "the loser", loser.finish())
			w.noSlotsLeft()
		})
	}
}

// Two real, concurrent decisions on one waiting contribution: exactly one takes effect.
func TestReview_ConcurrentDecisionsTakeEffectOnce(t *testing.T) {
	for i := 0; i < 8; i++ {
		w := newRVWorld(t, "waiting")
		x := w.contributeA(fmt.Sprintf("zz-rv-conc-%d", i))
		var wg sync.WaitGroup
		res := make([]*httptest.ResponseRecorder, 2)
		wg.Add(2)
		go func() { defer wg.Done(); res[0] = w.review(w.tokC, "approve", x, nil) }()
		go func() {
			defer wg.Done()
			res[1] = w.review(w.tokD, "decline", x, map[string]any{"reason": "zz-conc"})
		}()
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
		w.noSlotsLeft()
	}
}

// ---- deletion composition (T-D7, T-D15 to T-D23) ------------------------------

func TestReview_DeletionComposition(t *testing.T) {
	gearGone := func(w *rvWorld, x int64) {
		w.env.T.Helper()
		if w.env.Count("gear", "gearId = ?", x) != 0 || w.env.Count("gear_contribution_closures", "sourceGearId = ?", x) != 0 {
			w.env.T.Fatalf("fixture: gear %d must leave neither a row nor a closure", x)
		}
	}
	deleteA := func(w *rvWorld) {
		w.env.T.Helper()
		if c := w.deleteAccountOfA(); c != http.StatusOK {
			w.env.T.Fatalf("delete A = %d", c)
		}
	}
	cases := []struct {
		name   string
		op     string
		body   func(w *rvWorld) any
		before func(w *rvWorld, x int64) // runs while the request is held
		want   int
	}{
		{"T-D7 deletion alone while the round is waiting", "approve", nil, func(w *rvWorld, x int64) { deleteA(w) }, http.StatusNotFound},
		{"T-D21 an edit and then the deletion", "approve", nil, func(w *rvWorld, x int64) {
			expectStatus(w.env.T, w.post(w.tokA, x, "update", map[string]any{"gear_name": "zz-rv-edited"}), http.StatusOK)
			deleteA(w)
		}, http.StatusNotFound},
		{"T-D15 a merge, then the contributor's deletion", "approve", nil, func(w *rvWorld, x int64) {
			expectStatus(w.env.T, w.review(w.tokD, "merge", x, map[string]any{"gear_id": w.g}), http.StatusOK)
			deleteA(w)
		}, http.StatusConflict},
		{"T-D16 a replace, then the deletion", "decline", func(w *rvWorld) any { return map[string]any{"reason": "late"} }, func(w *rvWorld, x int64) {
			expectStatus(w.env.T, w.post(w.tokA, x, "replace", map[string]any{"gear_id": w.approved2}), http.StatusOK)
			deleteA(w)
		}, http.StatusConflict},
		{"T-D17 a decline, then the deletion", "approve", nil, func(w *rvWorld, x int64) {
			expectStatus(w.env.T, w.review(w.tokD, "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
			deleteA(w)
		}, http.StatusConflict},
		{"T-D18 a decline, a resubmission, then the deletion", "merge", func(w *rvWorld) any { return map[string]any{"gear_id": w.g} }, func(w *rvWorld, x int64) {
			expectStatus(w.env.T, w.review(w.tokD, "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
			expectStatus(w.env.T, w.post(w.tokA, x, "submit", nil), http.StatusOK)
			deleteA(w)
		}, http.StatusConflict},
		{"T-D19 an approval, the registration's deletion, then the admin's gear delete", "approve", nil, func(w *rvWorld, x int64) {
			expectStatus(w.env.T, w.review(w.tokD, "approve", x, nil), http.StatusOK)
			var reg int64
			if err := w.env.DB.QueryRow(`SELECT userGearRegistrationId FROM user_gear_registrations WHERE gearId = ?`, x).Scan(&reg); err != nil {
				w.env.T.Fatal(err)
			}
			expectStatus(w.env.T, w.env.Do(http.MethodDelete, fmt.Sprintf("/api/v1/usergear/registration/%d/delete", reg), w.tokA, nil), http.StatusOK)
			expectStatus(w.env.T, w.env.Do(http.MethodDelete, fmt.Sprintf("/api/v1/gear/%d/delete", x), w.tokD, nil), http.StatusOK)
		}, http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newRVWorld(t, "waiting")
			x := w.contributeA("zz-rv-del")
			var body any
			if tc.body != nil {
				body = tc.body(w)
			}
			held := w.startPaused(tc.op, x, w.tokC, w.c, body)
			tc.before(w, x)
			gearGone(w, x)
			before := w.env.everyTable()
			got := held.finish()
			if tc.want == http.StatusConflict {
				expectConflict(t, "the held request", got)
			} else {
				w.expectUnknown("the held request", got)
			}
			w.unchanged("the held request", before)
			w.noSlotsLeft()

			// T-D20: a fresh request on the same, now erased, ID is the unknown-ID 404.
			w.expectUnknown("a fresh approve afterwards", w.review(w.tokE, "approve", x, nil))
			w.noSlotsLeft()
		})
	}
}

// faultOnAccountDeletion makes the real account deletion of user id fail at its
// last statement, after the evidence capture and every earlier write, so the
// transaction rolls back. The returned func removes the fault.
func (w *rvWorld) faultOnAccountDeletion(id int64) (remove func()) {
	w.env.mustExec(fmt.Sprintf(`CREATE TRIGGER zz_rv_fault BEFORE DELETE ON users WHEN OLD.userId = %d BEGIN SELECT RAISE(ABORT, 'zz-rv fault'); END`, id))
	return func() { w.env.mustExec(`DROP TRIGGER zz_rv_fault`) }
}

// T-D22 and T-D23: a rolled-back deletion causes no false 409.
func TestReview_RolledBackDeletionCausesNoFalse409(t *testing.T) {
	w := newRVWorld(t, "waiting")
	x := w.contributeA("zz-rv-t22")
	held := w.startPaused("approve", x, w.tokC, w.c, nil)
	remove := w.faultOnAccountDeletion(w.a)
	before := w.env.everyTable()
	if c := w.deleteAccountOfA(); c != http.StatusInternalServerError {
		t.Fatalf("faulted deletion = %d, want 500", c)
	}
	w.unchanged("the rolled-back deletion", before)
	if w.env.Count("users", "userId = ?", w.a) != 1 || w.env.Count("gear", "gearId = ?", x) != 1 {
		t.Fatalf("the rolled-back deletion removed the account or the gear")
	}
	remove()
	// T-D22: the held approve finds the gear waiting in round 1 and decides it.
	expectStatus(t, held.finish(), http.StatusOK)
	if state, round := w.stateOf(x); state != "approved" || round != 1 {
		t.Errorf("T-D22: %s round %d, want approved round 1", state, round)
	}
	w.noSlotsLeft()

	// T-D23: the same shape, then the deletion commits: 404, not a false 409.
	w2 := newRVWorld(t, "waiting")
	x2 := w2.contributeA("zz-rv-t23")
	held2 := w2.startPaused("approve", x2, w2.tokC, w2.c, nil)
	remove2 := w2.faultOnAccountDeletion(w2.a)
	if c := w2.deleteAccountOfA(); c != http.StatusInternalServerError {
		t.Fatalf("faulted deletion = %d, want 500", c)
	}
	remove2()
	if c := w2.deleteAccountOfA(); c != http.StatusOK {
		t.Fatalf("second deletion = %d, want 200", c)
	}
	w2.expectUnknown("T-D23 the held approve", held2.finish())
	w2.noSlotsLeft()
}

// ---- BR-033 AC-6: each decision and all its effects happen together or not at all ----

func TestReview_AFailedDecisionStoresNothing(t *testing.T) {
	for _, tc := range []struct {
		name, fault, op string
		body            func(w *rvWorld) any
	}{
		{"approve fails writing the maker", `CREATE TRIGGER zz_rv_fault BEFORE UPDATE ON manufacture BEGIN SELECT RAISE(ABORT, 'zz-rv fault'); END`, "approve", nil},
		{"decline fails after the gear update", `CREATE TRIGGER zz_rv_fault AFTER UPDATE ON gear WHEN NEW.gearCatalogState = 'not_approved' BEGIN SELECT RAISE(ABORT, 'zz-rv fault'); END`, "decline",
			func(w *rvWorld) any { return map[string]any{"reason": "no"} }},
		{"merge fails deleting the source", `CREATE TRIGGER zz_rv_fault BEFORE DELETE ON gear BEGIN SELECT RAISE(ABORT, 'zz-rv fault'); END`, "merge",
			func(w *rvWorld) any { return map[string]any{"gear_id": w.g} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRVWorld(t, "waiting")
			var body any
			if tc.body != nil {
				body = tc.body(w)
			}
			before := w.env.everyTable()
			w.env.mustExec(tc.fault)
			r := w.review(w.tokC, tc.op, w.x, body)
			if r.Code != http.StatusInternalServerError || strings.Contains(r.Body.String(), "zz-rv fault") || strings.Contains(r.Body.String(), "zz-cl-x") {
				t.Errorf("faulted %s = %d %s, want a generic 500", tc.op, r.Code, r.Body.String())
			}
			w.unchanged("the faulted decision", before)
			w.noSlotsLeft()
			w.env.mustExec(`DROP TRIGGER zz_rv_fault`)
			if r := w.review(w.tokC, tc.op, w.x, body); r.Code != http.StatusOK {
				t.Errorf("retry = %d %s, want 200", r.Code, r.Body.String())
			}
		})
	}
}
