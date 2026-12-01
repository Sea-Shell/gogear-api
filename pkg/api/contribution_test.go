package endpoints

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Contributor routes: GET /contribution/list, POST /contribution/:gear/update
// and POST /contribution/:gear/submit (BR-034 AC-1, AC-2, AC-4 to AC-6; BR-037
// AC-4, AC-5; ADR-005 D-1 and D-7 "Contributor routes"; ARS-001 section 4,
// milestone D). Replace is tested in contribution_replace_test.go.
//
// The gear and its registrations are created through PUT /usergear/new-gear
// and moved by the routes under test. Three outcomes are written by SQL as
// labeled fixtures here (the review, merge and replace routes exist and are
// tested in contribution_review_test.go, contribution_close_test.go and, as one
// sequence with no SQL fixture, milestone_d_composed_test.go):
//
//	approve(id)          the outcome "approved" of a review
//	decline(id, reason)  the outcome "not approved" of a review
//	merged / withdrawn   the closure rows of a merge or a replace
//
// Nothing else is injected, and every request runs through the real JWT
// middleware and the route registration main uses.

type coWorld struct {
	*ngWorld
	nextClosure int64
}

func newCOWorld(t *testing.T) *coWorld {
	t.Helper()
	return &coWorld{ngWorld: newNGWorld(t), nextClosure: 900000}
}

const (
	coT11 = "2026-11-25T11:00:00.000Z"
	coT12 = "2026-11-25T12:00:00.000Z"
	coT13 = "2026-11-25T13:00:00.000Z"
	coT14 = "2026-11-25T14:00:00.000Z"
)

// STAND-IN for the review route: approving keeps creator and review round.
func (w *coWorld) approve(id int64, at string) {
	w.env.mustExec(`UPDATE gear SET gearCatalogState = 'approved', gearStateChangedAt = ?, gearContributedName = gearName WHERE gearId = ?`, at, id)
}

// STAND-IN for the review route: declining keeps the round and sets the reason.
func (w *coWorld) decline(id int64, reason, at string) {
	w.env.mustExec(`UPDATE gear SET gearCatalogState = 'not_approved', gearStateReason = ?, gearStateChangedAt = ? WHERE gearId = ?`, reason, at, id)
}

// STAND-IN for the merge route: a merged closure under a fresh source gear ID.
func (w *coWorld) merged(contributor int64, name string, target int64, targetName, at string) int64 {
	w.nextClosure++
	var tid any
	if target != 0 {
		tid = target
	}
	w.env.mustExec(`INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, contributedGearName, targetGearId, targetGearName, closedAt)
	                VALUES (?, ?, 'merged', ?, ?, ?, ?)`, w.nextClosure, contributor, name, tid, targetName, at)
	return w.nextClosure
}

// STAND-IN for the replace route: a withdrawn closure.
func (w *coWorld) withdrawn(contributor int64, at string) int64 {
	w.nextClosure++
	w.env.mustExec(`INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, closedAt) VALUES (?, ?, 'withdrawn', ?)`,
		w.nextClosure, contributor, at)
	return w.nextClosure
}

func (w *coWorld) contribute(tok, name string, extra map[string]any) ngResult {
	w.env.T.Helper()
	b := map[string]any{"gear_name": name, "new_manufacture_name": "ZzCo" + name, "catalog_state": "catalog"}
	for k, v := range extra {
		b[k] = v
	}
	return w.create(tok, w.body(b))
}

func (w *coWorld) private(tok, name string, extra map[string]any) ngResult {
	w.env.T.Helper()
	b := map[string]any{"gear_name": name, "new_manufacture_name": "ZzCo" + name, "catalog_state": "private"}
	for k, v := range extra {
		b[k] = v
	}
	return w.create(tok, w.body(b))
}

func (w *coWorld) post(tok string, id any, op string, body any) *httptest.ResponseRecorder {
	w.env.T.Helper()
	return w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%v/%s", id, op), tok, body)
}

type coItem struct {
	GearID   *int64  `json:"gear_id"`
	Name     string  `json:"gear_name"`
	State    string  `json:"gear_catalog_state"`
	Reason   *string `json:"gear_state_reason"`
	Changed  *string `json:"state_changed_at"`
	IntoID   *int64  `json:"merged_into_gear_id"`
	IntoName *string `json:"merged_into_gear_name"`
}

func (w *coWorld) list(tok string) []coItem {
	w.env.T.Helper()
	r := w.env.Do(http.MethodGet, "/api/v1/contribution/list", tok, nil)
	expectStatus(w.env.T, r, http.StatusOK)
	if got := strings.TrimSpace(r.Body.String()); got == "null" {
		w.env.T.Fatalf("an empty list is null, want []")
	}
	var items []coItem
	decodeJSON(w.env.T, r, &items)
	return items
}

func coNames(items []coItem) []string {
	names := []string{}
	for _, it := range items {
		names = append(names, it.Name)
	}
	return names
}

// everything is the stored state of every table a contributor route may touch
// or must leave alone.
func (w *coWorld) everything() string {
	var sb strings.Builder
	for _, table := range []string{"users", "gear", "manufacture", "user_gear_registrations", "user_container_registration",
		"loadouts", "loadout_items", "loadout_places", "gear_contribution_closures"} {
		sb.WriteString(w.env.dump(table, ""))
	}
	return sb.String()
}

func (w *coWorld) reason(id int64) *string {
	w.env.T.Helper()
	var r *string
	if err := w.env.DB.QueryRow(`SELECT gearStateReason FROM gear WHERE gearId = ?`, id).Scan(&r); err != nil {
		w.env.T.Fatal(err)
	}
	return r
}

// key is the stored gear with its pointer fields read, so two reads compare by value.
func (s storedNG) key() string {
	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	num := func(p *int64) string {
		if p == nil {
			return "<nil>"
		}
		return fmt.Sprint(*p)
	}
	return fmt.Sprintf("%q %s %q creator=%s round=%d weight=%s src=%s created=%s moved=%s top=%d cat=%d maker=%d",
		s.Name, s.State, s.Size, num(s.Creator), s.Round, num(s.Weight), str(s.Source), str(s.Created), str(s.Moved), s.Top, s.Cat, s.Maker)
}

func errBody(r *httptest.ResponseRecorder) string { return strings.TrimSpace(r.Body.String()) }

// BR-034 AC-1 verification: A has a waiting, an approved, a merged and a
// not-approved contribution and sees each with its outcome, newest first. A's
// private item, gear an admin added directly, A's withdrawn contribution and
// everything of B's are not in A's list; B and an admin without contributions
// see none of A's.
func TestContribution_ListShowsOnlyTheCallersOwnOutcomes(t *testing.T) {
	w := newCOWorld(t)
	e := w.env

	wait := w.contribute(w.tokA, "zz-co-waiting", nil)
	appr := w.contribute(w.tokA, "zz-co-approved", nil)
	decl := w.contribute(w.tokA, "zz-co-declined", nil)
	w.private(w.tokA, "zz-co-private", nil)
	adminDirect := w.contribute(w.tokC, "zz-co-admin-direct", nil) // an admin's catalog gear: approved at once, not a contribution
	bWait := w.contribute(w.tokB, "zz-co-b-waiting", nil)

	e.mustExec(`UPDATE gear SET gearStateChangedAt = ? WHERE gearId = ?`, coT13, wait.Gear.ID)
	e.mustExec(`UPDATE gear SET gearStateChangedAt = ? WHERE gearId = ?`, coT13, bWait.Gear.ID)
	w.approve(appr.Gear.ID, coT12)
	e.mustExec(`UPDATE gear SET gearStateReason = 'zz-co-stale' WHERE gearId = ?`, appr.Gear.ID) // a reason left on a row that is not declined is never reported
	w.decline(decl.Gear.ID, "zz-co-reason", coT11)
	w.merged(w.a, "zz-co-merged-src", w.approved, "zz-approved-tent", coT14)
	w.withdrawn(w.a, coT14)
	w.merged(w.b, "zz-co-b-merged", w.approved2, "zz-approved-stove", coT14)
	if got := w.storedGear(adminDirect.Gear.ID); got.State != "approved" || got.Round != 0 {
		t.Fatalf("the admin's own catalog gear is %s round %d, want approved round 0", got.State, got.Round)
	}

	got := w.list(w.tokA)
	if want := []string{"zz-co-merged-src", "zz-co-waiting", "zz-co-approved", "zz-co-declined"}; strings.Join(coNames(got), ",") != strings.Join(want, ",") {
		t.Fatalf("a's contributions = %v, want %v (newest state change first; no private item, admin gear or withdrawal)", coNames(got), want)
	}
	byName := map[string]coItem{}
	for _, it := range got {
		byName[it.Name] = it
	}
	m := byName["zz-co-merged-src"]
	if m.GearID != nil || m.State != "merged" || m.Reason != nil || m.Changed == nil || *m.Changed != coT14 ||
		!eqPtr(m.IntoID, w.approved) || m.IntoName == nil || *m.IntoName != "zz-approved-tent" {
		t.Errorf("merged entry = %+v, want no gear_id, state merged, closedAt, merged into %d zz-approved-tent", m, w.approved)
	}
	for name, want := range map[string]struct {
		id     int64
		state  string
		reason *string
		at     string
	}{
		"zz-co-waiting":  {wait.Gear.ID, "waiting", nil, coT13},
		"zz-co-approved": {appr.Gear.ID, "approved", nil, coT12},
		"zz-co-declined": {decl.Gear.ID, "not_approved", strPtr("zz-co-reason"), coT11},
	} {
		it := byName[name]
		if !eqPtr(it.GearID, want.id) || it.State != want.state || it.Changed == nil || *it.Changed != want.at ||
			(want.reason == nil) != (it.Reason == nil) || (want.reason != nil && *it.Reason != *want.reason) ||
			it.IntoID != nil || it.IntoName != nil {
			t.Errorf("%s entry = %+v, want gear %d %s reason %v at %s and no merge target", name, it, want.id, want.state, want.reason, want.at)
		}
	}

	if strings.Contains(fmt.Sprint(byName), "zz-co-stale") {
		t.Errorf("a reason of a row that is not declined is reported: %+v", byName["zz-co-approved"])
	}

	// Nobody sees anybody else's.
	if names := coNames(w.list(w.tokB)); strings.Join(names, ",") != "zz-co-b-merged,zz-co-b-waiting" {
		t.Errorf("b's contributions = %v, want zz-co-b-merged, zz-co-b-waiting", names)
	}
	if got := w.list(w.tokC); len(got) != 0 {
		t.Errorf("admin's list = %v, want none: an admin's own catalog gear is not a contribution and nobody else's is theirs", coNames(got))
	}
	for _, tok := range []string{w.tokB, w.tokC} {
		r := e.Do(http.MethodGet, "/api/v1/contribution/list", tok, nil)
		for _, leak := range []string{"zz-co-waiting", "zz-co-approved", "zz-co-declined", "zz-co-private", "zz-co-merged-src", "zz-co-reason", "zz-co-stale"} {
			if strings.Contains(r.Body.String(), leak) {
				t.Errorf("a list for someone else leaks %q: %s", leak, r.Body.String())
			}
		}
	}

	// The merged entry keeps its text after the target gear is deleted later;
	// gear without a creator (account deleted) is nobody's contribution list.
	e.mustExec(`DELETE FROM gear WHERE gearId = ?`, w.approved)
	m = coItemNamed(w.list(w.tokA), "zz-co-merged-src")
	if m.IntoID != nil || m.IntoName == nil || *m.IntoName != "zz-approved-tent" {
		t.Errorf("after the target was deleted the merged entry = %+v, want merged_into_gear_id null and the name kept", m)
	}
	e.mustExec(`UPDATE gear SET gearCreatorUserId = NULL WHERE gearId = ?`, appr.Gear.ID)
	if names := coNames(w.list(w.tokA)); containsString(names, "zz-co-approved") {
		t.Errorf("approved gear whose creator is gone is still listed: %v", names)
	}
}

func coItemNamed(items []coItem, name string) coItem {
	for _, it := range items {
		if it.Name == name {
			return it
		}
	}
	return coItem{}
}

func strPtr(s string) *string { return &s }

// A user with no contribution gets an empty list, never null; and every route
// needs a signed-in caller.
func TestContribution_EmptyListAndSignInRequired(t *testing.T) {
	w := newCOWorld(t)
	if got := w.list(w.tokA); len(got) != 0 {
		t.Errorf("list = %v, want none", got)
	}
	for _, rt := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/contribution/list"},
		{http.MethodPost, "/api/v1/contribution/1/update"},
		{http.MethodPost, "/api/v1/contribution/1/submit"},
	} {
		for _, tok := range []string{"", "garbage"} {
			if r := w.env.Do(rt.method, rt.path, tok, `{"gear_name":"x"}`); r.Code != http.StatusUnauthorized {
				t.Errorf("%s %s token %q = %d, want 401", rt.method, rt.path, tok, r.Code)
			}
		}
	}
}

// BR-034 AC-2 and BR-037 AC-4: the creator edits a private item, a waiting and
// a not-approved contribution. Name, maker, sub-category (and its top
// category), weight with source and size change; state, review round, creator,
// time of the state, reason and every registration stay.
func TestContribution_UpdateEditsEachUneditedStateAndKeepsTheRest(t *testing.T) {
	for _, state := range []string{"private", "waiting", "not_approved"} {
		t.Run(state, func(t *testing.T) {
			w := newCOWorld(t)
			otherTop := w.env.seedTopCategory("CoOtherTop")
			otherCat := w.env.seedContainerCategory(otherTop)
			extra := map[string]any{"gear_weight": 300, "gear_weight_source": "weighed", "closet_count": 2}
			var res ngResult
			if state == "private" {
				res = w.private(w.tokA, "zz-co-item", extra)
			} else {
				res = w.contribute(w.tokA, "zz-co-item", extra)
			}
			id := res.Gear.ID
			if state == "not_approved" {
				w.decline(id, "zz-co-reason", coT11)
			}
			before, regBefore := w.storedGear(id), w.env.dump("user_gear_registrations", "")
			reasonBefore := w.reason(id)
			makersBefore := w.env.Count("manufacture", "")

			r := w.post(w.tokA, id, "update", map[string]any{
				"gear_name": "  zz-co-renamed ", "manufacture_id": 1, "gear_category_id": otherCat,
				"gear_weight": 280, "gear_weight_source": "maker", "gear_size_definition": "XL",
			})
			expectStatus(t, r, http.StatusOK)
			var out ngResult
			decodeJSON(t, r, &out.Gear)
			after := w.storedGear(id)
			if after.Name != "zz-co-renamed" || after.Size != "XL" || !eqPtr(after.Weight, 280) || after.Source == nil || *after.Source != "maker" ||
				after.Cat != otherCat || after.Top != otherTop || after.Maker != 1 {
				t.Errorf("stored gear after the edit = %+v", after)
			}
			if after.State != before.State || after.Round != before.Round || !eqPtr(after.Creator, w.a) ||
				*after.Created != *before.Created || *after.Moved != *before.Moved {
				t.Errorf("an edit changed state, round, creator or timestamps: %+v -> %+v", before, after)
			}
			if got := w.reason(id); (got == nil) != (reasonBefore == nil) || (got != nil && *got != *reasonBefore) {
				t.Errorf("an edit changed the reason: %v -> %v", reasonBefore, got)
			}
			if out.Gear.ID != id || out.Gear.State != state || out.Gear.Name != "zz-co-renamed" || !out.Gear.IsContainer ||
				out.Gear.Weight == nil || *out.Gear.Weight != 280 || out.Gear.Category != otherCat || out.Gear.Top != otherTop {
				t.Errorf("response = %+v, want the edited gear, still %s", out.Gear, state)
			}
			if state == "not_approved" && (out.Gear.Reason == nil || *out.Gear.Reason != "zz-co-reason") {
				t.Errorf("response reason = %v, want the decline reason to stay until the gear is sent again", out.Gear.Reason)
			}
			if w.env.dump("user_gear_registrations", "") != regBefore {
				t.Errorf("an edit changed a registration (a changed catalog weight must not change a measured weight)")
			}
			if w.env.Count("manufacture", "") != makersBefore {
				t.Errorf("naming an existing maker created or removed a maker")
			}
		})
	}
}

// BR-034 AC-2: a changed catalog weight changes no measured weight, and what the
// owner's loadouts weigh is the measured weight.
func TestContribution_UpdateWeightKeepsMeasuredWeight(t *testing.T) {
	w := newCOWorld(t)
	res := w.contribute(w.tokA, "zz-co-weighed", map[string]any{"gear_weight": 300, "gear_weight_source": "weighed"})
	lo := w.env.seedLO(w.a, false, "")
	w.env.seedRegItem(lo, res.Registration.ID, 0, 1)
	totalBefore := w.env.weight(lo)

	expectStatus(t, w.post(w.tokA, res.Gear.ID, "update", map[string]any{"gear_weight": 280, "gear_weight_source": "maker"}), http.StatusOK)
	if g := w.storedGear(res.Gear.ID); !eqPtr(g.Weight, 280) || *g.Source != "maker" {
		t.Errorf("catalog weight = %v %v, want 280 maker", g.Weight, g.Source)
	}
	if _, _, _, measured, source := w.storedRegistration(res.Registration.ID); !eqPtr(measured, 300) || *source != "weighed" {
		t.Errorf("measured weight = %v %v, want 300 weighed", measured, source)
	}
	if got := w.env.weight(lo); got != totalBefore || got != 300 {
		t.Errorf("loadout weight %d -> %d, want 300 both times", totalBefore, got)
	}
}

// An absent field and a null field both keep the stored value, so a partial
// body changes only what it names.
func TestContribution_UpdateIsPartialAndNullKeepsTheValue(t *testing.T) {
	w := newCOWorld(t)
	res := w.private(w.tokA, "zz-co-partial", map[string]any{"gear_weight": 120, "gear_weight_source": "weighed", "gear_size_definition": "M"})
	before := w.storedGear(res.Gear.ID)
	expectStatus(t, w.post(w.tokA, res.Gear.ID, "update", `{"gear_name":"zz-co-only-name","gear_weight":null,"gear_weight_source":null,"gear_size_definition":null,"manufacture_id":null,"new_manufacture_name":null,"gear_category_id":null}`), http.StatusOK)
	after := w.storedGear(res.Gear.ID)
	want := before
	want.Name = "zz-co-only-name"
	if after.key() != want.key() {
		t.Errorf("stored gear = %s, want only the name changed from %s", after.key(), before.key())
	}
	// An empty size can be set: it is a value, not an absent field.
	expectStatus(t, w.post(w.tokA, res.Gear.ID, "update", `{"gear_size_definition":""}`), http.StatusOK)
	if got := w.storedGear(res.Gear.ID); got.Size != "" || got.Name != "zz-co-only-name" {
		t.Errorf("after an empty size: %+v", got)
	}
}

// A maker named by ID must be visible to the caller (an approved one or their
// own pending one); a new maker is created pending for the caller, in the same
// transaction as the change, and nobody else sees it.
func TestContribution_UpdateMakerRules(t *testing.T) {
	w := newCOWorld(t)
	a1 := w.private(w.tokA, "zz-co-m1", nil)
	a2 := w.private(w.tokA, "zz-co-m2", nil)
	b1 := w.private(w.tokB, "zz-co-bm", nil)
	makerA2, makerB := w.storedGear(a2.Gear.ID).Maker, w.storedGear(b1.Gear.ID).Maker

	before := w.everything()
	r := w.post(w.tokA, a1.Gear.ID, "update", map[string]any{"manufacture_id": makerB})
	expectStatus(t, r, http.StatusNotFound)
	if want := w.post(w.tokA, a1.Gear.ID, "update", map[string]any{"manufacture_id": 999999}); errBody(r) != errBody(want) {
		t.Errorf("another user's pending maker = %q, want the response for an unknown maker %q", errBody(r), errBody(want))
	}
	if w.everything() != before {
		t.Errorf("a refused edit changed data")
	}

	expectStatus(t, w.post(w.tokA, a1.Gear.ID, "update", map[string]any{"manufacture_id": makerA2}), http.StatusOK)
	if got := w.storedGear(a1.Gear.ID).Maker; got != makerA2 {
		t.Errorf("maker = %d, want A's own pending maker %d", got, makerA2)
	}

	makers := w.env.Count("manufacture", "")
	expectStatus(t, w.post(w.tokA, a1.Gear.ID, "update", map[string]any{"new_manufacture_name": "  ZzCoBrandNew "}), http.StatusOK)
	nm := w.storedGear(a1.Gear.ID).Maker
	if name, state, creator := w.storedMaker(nm); name != "ZzCoBrandNew" || state != "pending" || !eqPtr(creator, w.a) {
		t.Errorf("new maker = %q %q %v, want a pending maker of a", name, state, creator)
	}
	if got := w.env.Count("manufacture", ""); got != makers+1 {
		t.Errorf("makers %d -> %d, want one more (the previous maker is not removed by an edit)", makers, got)
	}
	for _, tok := range []string{w.tokB, w.tokC} {
		code, body := w.get(tok, "/api/v1/manufacture/list?limit=100")
		if code != http.StatusOK || strings.Contains(body, "ZzCoBrandNew") {
			t.Errorf("a new maker of A shows to someone else: %d %s", code, body)
		}
	}
}

// Every field rule refuses with 400 and stores nothing.
func TestContribution_UpdateFieldRulesRefuseAndStoreNothing(t *testing.T) {
	w := newCOWorld(t)
	res := w.contribute(w.tokA, "zz-co-rules", map[string]any{"gear_weight": 300, "gear_weight_source": "weighed"})
	before := w.everything()
	for _, tc := range []struct{ name, body string }{
		{"blank name", `{"gear_name":"   "}`},
		{"name not a string", `{"gear_name":5}`},
		{"weight zero", `{"gear_weight":0,"gear_weight_source":"maker"}`},
		{"weight a fraction", `{"gear_weight":1.5,"gear_weight_source":"maker"}`},
		{"weight beyond int32", fmt.Sprintf(`{"gear_weight":%d,"gear_weight_source":"maker"}`, int64(math.MaxInt32)+1)},
		{"weight without a source", `{"gear_weight":10}`},
		{"source without a weight", `{"gear_weight_source":"maker"}`},
		{"unknown source", `{"gear_weight":10,"gear_weight_source":"guess"}`},
		{"blank new maker", `{"new_manufacture_name":" "}`},
		{"two makers", `{"manufacture_id":1,"new_manufacture_name":"ZzTwo"}`},
		{"maker id not a number", `{"manufacture_id":"x"}`},
		{"size not a string", `{"gear_size_definition":3}`},
		{"no field", `{}`},
		{"only fields that never take effect", `{"closet_count":3,"catalog_state":"private","max_container_weight":9}`},
		{"not an object", `[1]`},
		{"not JSON", `nope`},
		{"body gear_id differs from the path", `{"gear_name":"zz-co-x","gear_id":999999}`},
	} {
		r := w.post(w.tokA, res.Gear.ID, "update", tc.body)
		if r.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", tc.name, r.Code, r.Body.String())
		}
		if w.everything() != before {
			t.Fatalf("%s: a refused edit changed stored data", tc.name)
		}
	}
	// A body gear_id equal to the path is fine.
	expectStatus(t, w.post(w.tokA, res.Gear.ID, "update", fmt.Sprintf(`{"gear_id":%d,"gear_name":"zz-co-same-id"}`, res.Gear.ID)), http.StatusOK)
}

// BR-017: nothing in a body decides the state, round, creator or the
// registration; only the gear fields of the rule take effect.
func TestContribution_UpdateBodyCannotChooseStateOwnerOrRegistration(t *testing.T) {
	w := newCOWorld(t)
	res := w.private(w.tokA, "zz-co-fixed", map[string]any{"gear_weight": 120, "gear_weight_source": "weighed", "closet_count": 2, "max_container_weight": 700})
	before := w.storedGear(res.Gear.ID)
	regBefore := w.env.dump("user_gear_registrations", "")
	expectStatus(t, w.post(w.tokA, res.Gear.ID, "update", map[string]any{
		"gear_name": "zz-co-fixed-2", "catalog_state": "approved", "gear_catalog_state": "approved", "gear_review_round": 9,
		"gearReviewRound": 9, "gear_creator_user_id": w.b, "gear_state_reason": "x", "gear_top_category_id": 999999,
		"closet_count": 5, "max_container_weight": 1, "measured_weight": 5, "measured_weight_source": "guess", "usergear_user_id": w.b,
	}), http.StatusOK)
	after := w.storedGear(res.Gear.ID)
	want := before
	want.Name = "zz-co-fixed-2"
	if after.key() != want.key() || w.reason(res.Gear.ID) != nil {
		t.Errorf("stored gear = %s reason %v, want only the name changed from %s", after.key(), w.reason(res.Gear.ID), before.key())
	}
	if w.env.dump("user_gear_registrations", "") != regBefore {
		t.Errorf("a body field changed the registration")
	}
}

// BR-034 AC-5 and AC-4, ARS-001 "Contributor-route order": for everyone but the
// creator, and for the creator's gear that is not a contribution, every route
// answers as for an unknown ID, admins included; the creator's own approved or
// merged contribution is 409 with one fixed body; and the order is source 404,
// hidden maker 404, input 400 (a field or a missing sub-category), state 409.
func TestContribution_RefusalOrderAndNotFoundForEveryoneElse(t *testing.T) {
	w := newCOWorld(t)
	priv := w.private(w.tokA, "zz-co-ro-private", nil).Gear.ID
	wait := w.contribute(w.tokA, "zz-co-ro-waiting", nil).Gear.ID
	decl := w.contribute(w.tokA, "zz-co-ro-declined", nil).Gear.ID
	w.decline(decl, "zz-co-reason", coT11)
	appr := w.contribute(w.tokA, "zz-co-ro-approved", nil).Gear.ID
	w.approve(appr, coT12)
	merged := w.merged(w.a, "zz-co-ro-merged", w.approved, "zz-approved-tent", coT13)
	wd := w.withdrawn(w.a, coT13)
	adminOwn := w.contribute(w.tokC, "zz-co-ro-admin-own", nil).Gear.ID // approved, round 0
	bOwn := w.private(w.tokB, "zz-co-ro-b", nil).Gear.ID
	bMerged := w.merged(w.b, "zz-co-ro-b-merged", w.approved2, "zz-approved-stove", coT13)
	before := w.everything()

	valid := map[string]any{"gear_name": "zz-co-ro-new"}
	invalid := `{"gear_weight":0,"gear_weight_source":"maker"}`
	ops := []struct {
		op   string
		body any
	}{{"update", valid}, {"update", invalid}, {"update", `{}`}, {"submit", nil}}

	// Not the creator, or not a contribution: the unknown-ID answer.
	deny := func(who, tok string, id int64) {
		for _, o := range ops {
			got := w.post(tok, id, o.op, o.body)
			want := w.post(tok, 999999, o.op, o.body)
			if got.Code != http.StatusNotFound || got.Code != want.Code || errBody(got) != errBody(want) {
				t.Errorf("%s %s on %d with %v = %d %s, want the unknown-ID answer %d %s", who, o.op, id, o.body, got.Code, errBody(got), want.Code, errBody(want))
			}
		}
	}
	for _, id := range []int64{priv, wait, decl, appr, merged, wd, adminOwn} { // not b's own
		deny("b", w.tokB, id)
	}
	for _, id := range []int64{priv, wait, decl, appr, merged, wd, adminOwn, bOwn, bMerged} { // the admin created only adminOwn, and it is no contribution
		deny("admin", w.tokC, id)
	}
	for _, id := range []int64{adminOwn, wd, bOwn, bMerged} { // not a's own
		deny("a", w.tokA, id)
	}
	if w.everything() != before {
		t.Fatalf("a refused request changed stored data")
	}

	// The creator's own approved and merged contribution: one fixed 409 body.
	var closedBody string
	for _, id := range []int64{appr, merged} {
		for _, o := range []struct {
			op   string
			body any
		}{{"update", valid}, {"submit", nil}} {
			r := w.post(w.tokA, id, o.op, o.body)
			if r.Code != http.StatusConflict {
				t.Fatalf("%s on closed contribution %d = %d %s, want 409", o.op, id, r.Code, r.Body.String())
			}
			if closedBody == "" {
				closedBody = errBody(r)
			}
			if errBody(r) != closedBody {
				t.Errorf("%s on %d answers %q, want the one fixed body %q (approved and merged must not differ)", o.op, id, errBody(r), closedBody)
			}
		}
	}
	// 404 for a hidden maker, then 400 for input (a field, or a sub-category
	// that does not exist), both before the 409.
	if r := w.post(w.tokA, appr, "update", map[string]any{"gear_category_id": 999999}); r.Code != http.StatusBadRequest {
		t.Errorf("closed contribution with an unknown sub-category = %d, want 400 before 409", r.Code)
	}
	if r := w.post(w.tokA, merged, "update", map[string]any{"manufacture_id": 999999}); r.Code != http.StatusNotFound {
		t.Errorf("merged contribution with an unknown maker = %d, want 404 before 409", r.Code)
	}
	if r := w.post(w.tokA, merged, "update", map[string]any{"manufacture_id": 999999, "gear_category_id": 999999, "gear_weight": 0}); r.Code != http.StatusNotFound {
		t.Errorf("unknown maker with an unknown sub-category = %d, want the maker's 404", r.Code)
	}
	for _, id := range []int64{appr, merged} {
		for _, body := range []any{invalid, `{}`} {
			if r := w.post(w.tokA, id, "update", body); r.Code != http.StatusBadRequest {
				t.Errorf("closed contribution %d with %v = %d, want 400 before 409", id, body, r.Code)
			}
		}
	}
	// A sub-category that does not exist is 400 on an editable contribution
	// too, with or without another field error, and changes nothing.
	for _, body := range []string{`{"gear_category_id":999999,"gear_weight":0}`, `{"gear_category_id":999999}`, `{"gear_category_id":-1}`, `{"gear_name":"x","gear_category_id":999999}`} {
		if r := w.post(w.tokA, priv, "update", body); r.Code != http.StatusBadRequest {
			t.Errorf("unknown sub-category %s = %d %s, want 400", body, r.Code, r.Body.String())
		}
	}
	if w.everything() != before {
		t.Fatalf("a refused request changed stored data")
	}
	// Sending a waiting contribution again is its own 409.
	if r := w.post(w.tokA, wait, "submit", nil); r.Code != http.StatusConflict || errBody(r) == closedBody {
		t.Errorf("submit while waiting = %d %s, want a 409 that is not the approved-or-merged body", r.Code, errBody(r))
	}
	if w.everything() != before {
		t.Fatalf("a refused request changed stored data")
	}

	// A path that is not an ID is a malformed request, whoever asks.
	for _, id := range []string{"abc", "0", "-3"} {
		for _, o := range []string{"update", "submit"} {
			if r := w.post(w.tokA, id, o, valid); r.Code != http.StatusBadRequest {
				t.Errorf("%s with id %q = %d, want 400", o, id, r.Code)
			}
		}
	}
}

// BR-037 AC-5: sending a private item makes it a waiting contribution of its
// owner (round 1). The registration, the loadouts that use it, the maker and
// every other field stay; others still cannot see it; the owner can still edit
// it and the edit keeps it waiting.
func TestContribution_SubmitPrivateItemBecomesWaitingAndChangesNothingElse(t *testing.T) {
	w := newCOWorld(t)
	e := w.env
	res := w.private(w.tokA, "zz-co-send", map[string]any{"gear_weight": 120, "gear_weight_source": "weighed", "closet_count": 2})
	id := res.Gear.ID
	const longAgo = "2020-01-01T00:00:00.000Z"
	e.mustExec(`UPDATE gear SET gearStateChangedAt = ? WHERE gearId = ?`, longAgo, id)
	lo := e.seedLO(w.a, true, "zz-co-send-pub")
	e.seedRegItem(lo, res.Registration.ID, 0, 3)
	weightBefore := e.weight(lo)

	owned := []string{"users", "manufacture", "user_gear_registrations", "user_container_registration", "loadouts", "loadout_items", "loadout_places", "gear_contribution_closures"}
	dumpOwned := func() string {
		var sb strings.Builder
		for _, table := range owned {
			sb.WriteString(e.dump(table, ""))
		}
		return sb.String()
	}
	beforeOwned, before := dumpOwned(), w.storedGear(id)
	if before.State != "private" || before.Round != 0 {
		t.Fatalf("setup: %+v", before)
	}

	r := w.post(w.tokA, id, "submit", nil)
	expectStatus(t, r, http.StatusOK)
	var out ngResult
	decodeJSON(t, r, &out.Gear)
	after := w.storedGear(id)
	if after.State != "waiting" || after.Round != 1 || w.reason(id) != nil || after.Moved == nil || *after.Moved <= longAgo {
		t.Errorf("stored gear after sending = %+v reason %v, want waiting round 1 with no reason", after, w.reason(id))
	}
	if out.Gear.State != "waiting" || out.Gear.Reason != nil || out.Gear.ID != id {
		t.Errorf("response = %+v, want the gear waiting with no reason", out.Gear)
	}
	want := before
	want.State, want.Round, want.Moved = after.State, after.Round, after.Moved
	if after.key() != want.key() {
		t.Errorf("sending changed more than state, round and time: %s -> %s", before.key(), after.key())
	}
	if dumpOwned() != beforeOwned {
		t.Errorf("sending changed a registration, loadout, maker or closure")
	}
	if got := e.weight(lo); got != weightBefore {
		t.Errorf("loadout weight %d -> %d", weightBefore, got)
	}
	if name, state, creator := w.storedMaker(after.Maker); state != "pending" || !eqPtr(creator, w.a) || name != "ZzCozz-co-send" {
		t.Errorf("maker = %q %q %v, want the same pending maker of a", name, state, creator)
	}

	// Still hidden from everyone else (OC-002): waiting is not approved.
	for _, tok := range []string{w.tokB, w.tokC} {
		code, body := w.get(tok, fmt.Sprintf("/api/v1/gear/%d/get", id))
		wantCode, wantBody := w.get(tok, "/api/v1/gear/999999/get")
		if code != wantCode || body != wantBody {
			t.Errorf("a waiting contribution to someone else = %d %s, want the unknown-gear response", code, body)
		}
		if names, _ := w.listNames(tok, "/api/v1/gear/list?limit=100"); containsString(names, "zz-co-send") {
			t.Errorf("a waiting contribution is in someone else's gear list")
		}
	}
	// It is now a contribution of A's.
	if it := coItemNamed(w.list(w.tokA), "zz-co-send"); !eqPtr(it.GearID, id) || it.State != "waiting" || it.Reason != nil || it.Changed == nil {
		t.Errorf("a's list entry after sending = %+v", it)
	}
	// An edit keeps it waiting in round 1; sending again is 409 and changes nothing.
	expectStatus(t, w.post(w.tokA, id, "update", `{"gear_name":"zz-co-send-edited"}`), http.StatusOK)
	if g := w.storedGear(id); g.State != "waiting" || g.Round != 1 || g.Name != "zz-co-send-edited" {
		t.Errorf("after an edit while waiting: %+v", g)
	}
	frozen := w.everything()
	if r := w.post(w.tokA, id, "submit", nil); r.Code != http.StatusConflict {
		t.Errorf("sending a waiting contribution = %d %s, want 409", r.Code, r.Body.String())
	}
	if w.everything() != frozen {
		t.Errorf("a refused send changed stored data")
	}
}

// BR-034 AC-2: a not-approved contribution is edited and sent again; it is
// waiting in the next round and the earlier reason is gone, in the response,
// the contributor's list and storage. Each decline-and-send takes the round up
// by one more.
func TestContribution_SubmitDeclinedContributionStartsTheNextRound(t *testing.T) {
	w := newCOWorld(t)
	res := w.contribute(w.tokA, "zz-co-again", map[string]any{"gear_weight": 90, "gear_weight_source": "weighed"})
	id := res.Gear.ID
	regBefore := w.env.dump("user_gear_registrations", "")

	for round := 2; round <= 4; round++ {
		w.decline(id, fmt.Sprintf("zz-co-reason-%d", round), coT11)
		if it := coItemNamed(w.list(w.tokA), "zz-co-again"); it.State != "not_approved" || it.Reason == nil || *it.Reason != fmt.Sprintf("zz-co-reason-%d", round) {
			t.Fatalf("round %d: list before sending = %+v", round, it)
		}
		if round == 3 {
			expectStatus(t, w.post(w.tokA, id, "update", `{"gear_size_definition":"edited while declined"}`), http.StatusOK)
		}
		r := w.post(w.tokA, id, "submit", nil)
		expectStatus(t, r, http.StatusOK)
		var out ngResult
		decodeJSON(t, r, &out.Gear)
		if g := w.storedGear(id); g.State != "waiting" || g.Round != round || w.reason(id) != nil {
			t.Fatalf("after sending in round %d: %+v reason %v", round, g, w.reason(id))
		}
		if out.Gear.State != "waiting" || out.Gear.Reason != nil {
			t.Errorf("round %d response = %+v", round, out.Gear)
		}
		if it := coItemNamed(w.list(w.tokA), "zz-co-again"); it.State != "waiting" || it.Reason != nil {
			t.Errorf("round %d: list after sending = %+v", round, it)
		}
	}
	if w.env.dump("user_gear_registrations", "") != regBefore {
		t.Errorf("sending again changed a registration")
	}
}

// An admin's private item is sent like anyone's and becomes a waiting
// contribution (BR-037 AC-5; BR-032 AC-4 does not apply to a sent item); the
// admin's catalog gear, approved at once, is not a contribution and is 404.
func TestContribution_SubmitAdminPrivateItem(t *testing.T) {
	w := newCOWorld(t)
	priv := w.private(w.tokC, "zz-co-admin-private", nil).Gear.ID
	direct := w.contribute(w.tokC, "zz-co-admin-direct", nil).Gear.ID
	expectStatus(t, w.post(w.tokC, priv, "submit", nil), http.StatusOK)
	if g := w.storedGear(priv); g.State != "waiting" || g.Round != 1 || !eqPtr(g.Creator, w.c) {
		t.Errorf("admin's sent item = %+v", g)
	}
	if names := coNames(w.list(w.tokC)); strings.Join(names, ",") != "zz-co-admin-private" {
		t.Errorf("admin's list = %v, want only the sent item", names)
	}
	before := w.everything()
	if r := w.post(w.tokC, direct, "submit", nil); r.Code != http.StatusNotFound {
		t.Errorf("sending the admin's own catalog gear = %d, want 404", r.Code)
	}
	if w.everything() != before {
		t.Errorf("a refused request changed stored data")
	}
}

// Twelve sends of one private item at once: exactly one takes effect and the
// round goes up exactly once (BR-034 AC-6; the transaction decides).
func TestContribution_SubmitConcurrentSendsTakeEffectOnce(t *testing.T) {
	w := newCOWorld(t)
	id := w.private(w.tokA, "zz-co-race", nil).Gear.ID
	const n = 12
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = w.post(w.tokA, id, "submit", nil).Code
		}()
	}
	wg.Wait()
	ok, conflict := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
			conflict++
		}
	}
	if ok != 1 || conflict != n-1 {
		t.Errorf("codes = %v, want one 200 and %d 409", codes, n-1)
	}
	if g := w.storedGear(id); g.State != "waiting" || g.Round != 1 {
		t.Errorf("after the race: %+v, want waiting in round 1", g)
	}
}

// Edits racing a send are each judged against the state under the lock: all
// edits succeed (private and waiting are both editable), one send wins, and the
// gear ends waiting in round 1 with one of the edited names.
func TestContribution_UpdateRacingSubmit(t *testing.T) {
	w := newCOWorld(t)
	id := w.private(w.tokA, "zz-co-race2", nil).Gear.ID
	const n = 6
	updates, submits := make([]int, n), make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			updates[i] = w.post(w.tokA, id, "update", map[string]any{"gear_name": fmt.Sprintf("zz-co-race2-%d", i)}).Code
		}()
		go func() {
			defer wg.Done()
			submits[i] = w.post(w.tokA, id, "submit", nil).Code
		}()
	}
	wg.Wait()
	for i, c := range updates {
		if c != http.StatusOK {
			t.Errorf("update %d = %d, want 200", i, c)
		}
	}
	ok := 0
	for _, c := range submits {
		if c == http.StatusOK {
			ok++
		} else if c != http.StatusConflict {
			t.Errorf("submit = %d, want 200 or 409", c)
		}
	}
	if ok != 1 {
		t.Errorf("%d sends took effect, want 1 (%v)", ok, submits)
	}
	g := w.storedGear(id)
	if g.State != "waiting" || g.Round != 1 || !strings.HasPrefix(g.Name, "zz-co-race2-") {
		t.Errorf("after the race: %+v", g)
	}
}

// A failure inside a contributor write stores nothing, answers a generic 500
// and is logged; the same request works once the fault is gone. The edit
// creates a maker first, so the failing gear update must take it back too.
func TestContribution_FailureRollsBackEverything(t *testing.T) {
	w := newCOWorld(t)
	id := w.private(w.tokA, "zz-co-fault", nil).Gear.ID
	before := w.everything()
	if _, err := w.env.DB.Exec(`CREATE TRIGGER zz_fail_gear_update BEFORE UPDATE ON gear BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ op, body string }{
		{"update", `{"new_manufacture_name":"ZzCoNeverStored","gear_name":"zz-co-never"}`},
		{"submit", ``},
	} {
		r := w.post(w.tokA, id, c.op, c.body)
		expectStatus(t, r, http.StatusInternalServerError)
		if strings.Contains(r.Body.String(), "injected") {
			t.Errorf("%s: the 500 body leaks the database message: %s", c.op, r.Body.String())
		}
		if w.everything() != before {
			t.Fatalf("%s: a failed request left changes behind", c.op)
		}
	}
	if n := w.env.Logs.FilterMessageSnippet("contribution edit failed").Len(); n != 1 {
		t.Errorf("logged %d edit failures, want 1", n)
	}
	if n := w.env.Logs.FilterMessageSnippet("contribution send failed").Len(); n != 1 {
		t.Errorf("logged %d send failures, want 1", n)
	}
	w.env.mustExec(`DROP TRIGGER zz_fail_gear_update`)
	expectStatus(t, w.post(w.tokA, id, "update", `{"new_manufacture_name":"ZzCoStored","gear_name":"zz-co-ok"}`), http.StatusOK)
	expectStatus(t, w.post(w.tokA, id, "submit", nil), http.StatusOK)
	if g := w.storedGear(id); g.State != "waiting" || g.Round != 1 || g.Name != "zz-co-ok" {
		t.Errorf("after the fault is gone: %+v", g)
	}
}

// The contributor routes keep OC-002: a contribution that was sent and edited is
// still invisible to B and to an admin on every read the contributor could
// reach, and a repeated request does not turn the 404 into anything else.
func TestContribution_OtherUsersNeverSeeTheGearOrItsMakerThroughTheseRoutes(t *testing.T) {
	w := newCOWorld(t)
	id := w.private(w.tokA, "zz-co-hidden-item", nil).Gear.ID
	expectStatus(t, w.post(w.tokA, id, "update", `{"new_manufacture_name":"ZzCoHiddenMaker"}`), http.StatusOK)
	expectStatus(t, w.post(w.tokA, id, "submit", nil), http.StatusOK)
	for _, tok := range []string{w.tokB, w.tokC} {
		for _, req := range []struct{ method, path, op string }{
			{http.MethodGet, "/api/v1/contribution/list", ""},
			{http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/update", id), `{"gear_name":"zz-co-takeover"}`},
			{http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/submit", id), ""},
		} {
			r := w.env.Do(req.method, req.path, tok, req.op)
			for _, leak := range []string{"zz-co-hidden-item", "ZzCoHiddenMaker", "zz-co-takeover"} {
				if strings.Contains(r.Body.String(), leak) {
					t.Errorf("%s %s leaks %q: %s", req.method, req.path, leak, r.Body.String())
				}
			}
		}
	}
	if g := w.storedGear(id); g.Name != "zz-co-hidden-item" || g.State != "waiting" || !eqPtr(g.Creator, w.a) {
		t.Errorf("another user changed the gear: %+v", g)
	}
}
