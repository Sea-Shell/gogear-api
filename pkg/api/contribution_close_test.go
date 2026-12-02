package endpoints

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/Sea-Shell/gogear-api/pkg/models"
)

// The shared write of a merge and a replace (ADR-005 D-4; BR-033 AC-4 and
// AC-8; BR-034 AC-3 to AC-5; OC-002; ARS-001 section 4, milestone D):
// closeContribution, the target rules mergeTarget and replaceTarget, and
// replaceContribution (the contributor's refusal order plus the write).
//
// What is real and what is not:
//
//   - These tests call the shared write directly, inside the same inTx the
//     routes use, on a file database opened with utils.SQLiteDSN (BEGIN
//     IMMEDIATE, foreign keys on, WAL). The routes now exist (replace in
//     contribution_replace_test.go, merge in contribution_review_test.go, the
//     whole sequence in milestone_d_composed_test.go); the admin merge decision
//     order of ADR-005 D-7 (observation, round, slots) is tested there, and
//     mergeTarget here covers only the target rules of BR-033 AC-4.
//   - The contribution, its registrations, the loadouts, items, places, ticks,
//     notes, roles and container links are created through the real routes
//     (PUT /usergear/new-gear, /usergear/insert, /container/insert, /loadout/...)
//     with real JWTs. Fixtures written by SQL are named in the test: a declined
//     contribution and the closure rows of an earlier merge (SQL fixtures),
//     and one legacy loadout item (the deployed frontend's path, seeded as the
//     other loadout tests seed it).
//   - Everything after the call is read back through the real routes
//     (loadout full, contribution list, ordinary catalog reads) and through a
//     row-by-row dump of every table.
//   - Own codes (BR-035) do not exist before milestone E; the registration
//     values compared here are measured weight and source, closet count and
//     maximum container weight.
//   - Not covered here: the D-7 races and the merge route's 401 and 403
//     (contribution_review_test.go), and the product code of D-4 step 4, which
//     needs milestone E.

var clCtx = context.Background()

// ---- table dumps -------------------------------------------------------

func (e *authzEnv) tableNames() []string {
	e.T.Helper()
	rows, err := e.DB.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		e.T.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			e.T.Fatal(err)
		}
		names = append(names, n)
	}
	return names
}

// dumpTable is every row of table (all columns quoted) that matches where,
// without the skipped columns.
func (e *authzEnv) dumpTable(table, where string, skip ...string) string {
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
		skipped := false
		for _, s := range skip {
			skipped = skipped || s == n
		}
		if !skipped {
			parts = append(parts, "quote("+n+")")
		}
	}
	cols.Close()
	q := `SELECT ` + strings.Join(parts, "||'|'||") + ` FROM ` + table
	if where != "" {
		q += ` WHERE ` + where
	}
	rows, err := e.DB.Query(q + ` ORDER BY 1`)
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

// everyTable is the stored state of the whole database, one entry per table
// (sqlite_sequence included, so a reused or skipped ID shows).
func (e *authzEnv) everyTable() map[string]string {
	e.T.Helper()
	out := map[string]string{}
	for _, t := range e.tableNames() {
		out[t] = e.dumpTable(t, "")
	}
	return out
}

func sameTables(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	names := make([]string, 0, len(before))
	for n := range before {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if before[n] != after[n] {
			t.Errorf("%s: table %s changed\nbefore:\n%s\nafter:\n%s", what, n, before[n], after[n])
		}
	}
}

// ---- the world ----------------------------------------------------------

// clWorld: A has a contribution X (a container, in the container category)
// with registrations, a loadout that uses them in every way the owner can, and
// detached items. B has data of their own, including a contribution of B's.
type clWorld struct {
	*coWorld
	x, makerX  int64 // A's contribution and its new pending maker
	g          int64 // approved target: not a container
	rk, rb     int64 // A's registrations of approved gear: content of X, and a container
	r1, r2, r4 int64 // A's registrations of X that stay
	r3         int64 // a registration of X deleted before the merge (its item is detached)
	lo         int64 // A's loadout, public
	bagB, bagX int64 // bag places: B-container at top level, X inside it
	worn       int64
	iK, iW, i4 int64 // items: K in bag X, X's r2 in Worn, X's r4 with no place
	iDetached  int64 // registration deleted (detachedReason registration_deleted)
	iLegacy    int64 // legacy item naming X (SQL fixture)
	bReg, bLo  int64 // B's own data
	bYour      int64 // B's waiting contribution
}

func (w *clWorld) call(method, path, tok string, body any, want int) map[string]any {
	w.env.T.Helper()
	r := w.env.Do(method, path, tok, body)
	expectStatus(w.env.T, r, want)
	var m map[string]any
	if strings.HasPrefix(strings.TrimSpace(r.Body.String()), "{") {
		decodeJSON(w.env.T, r, &m)
	}
	return m
}

func (w *clWorld) lastRegistration(user, gear int64) int64 {
	w.env.T.Helper()
	var id int64
	if err := w.env.DB.QueryRow(`SELECT MAX(userGearRegistrationId) FROM user_gear_registrations WHERE userId = ? AND gearId = ?`, user, gear).Scan(&id); err != nil {
		w.env.T.Fatal(err)
	}
	return id
}

func (w *clWorld) register(tok string, user, gear int64, extra map[string]any) int64 {
	w.env.T.Helper()
	body := map[string]any{"usergear_gear_id": gear}
	for k, v := range extra {
		body[k] = v
	}
	w.call(http.MethodPut, "/api/v1/usergear/insert", tok, body, http.StatusOK)
	return w.lastRegistration(user, gear)
}

func (w *clWorld) addItem(lo, reg int64, extra map[string]any) int64 {
	w.env.T.Helper()
	body := map[string]any{"usergear_registration_id": reg}
	for k, v := range extra {
		body[k] = v
	}
	m := w.call(http.MethodPut, loPath(lo, "item/insert"), w.tokA, body, http.StatusCreated)
	return int64(m["loadout_item_id"].(float64))
}

func (w *clWorld) addBag(lo, reg int64, parent any) int64 {
	w.env.T.Helper()
	body := map[string]any{"place_kind": "bag", "usergear_registration_id": reg}
	if parent != nil {
		body["parent_place_id"] = parent
	}
	m := w.call(http.MethodPut, pPath(lo, "insert"), w.tokA, body, http.StatusCreated)
	return int64(m["place_id"].(float64))
}

func (w *clWorld) publicItems() int {
	w.env.T.Helper()
	r := w.env.Do(http.MethodGet, "/api/v1/public/loadout/zz-cl-public/items", "", nil)
	expectStatus(w.env.T, r, http.StatusOK)
	var items []map[string]any
	decodeJSON(w.env.T, r, &items)
	return len(items)
}

func (w *clWorld) full(tok string, lo int64) models.LoadoutFull {
	w.env.T.Helper()
	r := w.env.Do(http.MethodGet, loPath(lo, "full"), tok, nil)
	expectStatus(w.env.T, r, http.StatusOK)
	var f models.LoadoutFull
	decodeJSON(w.env.T, r, &f)
	return f
}

// newCLWorld builds the world with X in the given review state ("waiting" or
// "not_approved"; a declined contribution is an SQL fixture).
func newCLWorld(t *testing.T, state string) *clWorld {
	t.Helper()
	w := &clWorld{coWorld: newCOWorld(t)}
	e := w.env
	w.g = w.approved // 500 g, category 1, not a container

	// X: a contribution of A in the container category, 250 g "I weighed it"
	// (A's registration gets measured 250 weighed), count 3, max container 4000.
	x := w.contribute(w.tokA, "zz-cl-x", map[string]any{
		"gear_category_id": w.box, "gear_weight": 250, "gear_weight_source": "weighed",
		"closet_count": 3, "max_container_weight": 4000,
	})
	w.x, w.r1, w.makerX = x.Gear.ID, x.Registration.ID, w.storedGear(x.Gear.ID).Maker
	if state == "not_approved" {
		w.decline(w.x, "zz-cl-reason", coT11)
	}

	// More registrations of X: a guess, and two plain ones that follow the gear's weight.
	w.r2 = w.register(w.tokA, w.a, w.x, map[string]any{"closet_count": 2, "measured_weight": 280, "measured_weight_source": "guess"})
	w.r3 = w.register(w.tokA, w.a, w.x, nil)
	w.r4 = w.register(w.tokA, w.a, w.x, nil)

	// Approved gear of A: something that goes inside X, and a container X goes inside.
	e.mustExec(`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (?, ?, 1, 'zz-cl-approved-box', 700)`, w.top, w.box)
	var boxGear int64
	if err := e.DB.QueryRow(`SELECT MAX(gearId) FROM gear`).Scan(&boxGear); err != nil {
		t.Fatal(err)
	}
	w.rk = w.register(w.tokA, w.a, w.approved2, nil)
	w.rb = w.register(w.tokA, w.a, boxGear, nil)
	w.call(http.MethodPut, "/api/v1/container/insert", w.tokA, map[string]any{"user_container_id": w.r1, "user_gear_registration_id": w.rk}, http.StatusOK)
	w.call(http.MethodPut, "/api/v1/container/insert", w.tokA, map[string]any{"user_container_id": w.rb, "user_gear_registration_id": w.r2}, http.StatusOK)

	// A's loadout: bag B at the top, bag X inside it and closed, K in X with a
	// tick, a note and the consumable role, X's r2 in Worn, r4 with no place, an
	// item of the registration r3 that is deleted again (detached), and a
	// legacy item naming X.
	m := w.call(http.MethodPut, "/api/v1/loadout/insert", w.tokA, map[string]any{"loadout_name": "zz-cl-l1"}, http.StatusCreated)
	w.lo = int64(m["loadout_id"].(float64))
	w.bagB = w.addBag(w.lo, w.rb, nil)
	w.bagX = w.addBag(w.lo, w.r1, w.bagB)
	for _, p := range w.full(w.tokA, w.lo).Places {
		if p.PlaceKind == "worn" {
			w.worn = p.PlaceID
		}
	}
	w.iK = w.addItem(w.lo, w.rk, map[string]any{"quantity": 2, "notes": "zz-pack-first", "place_id": w.bagX, "consumable": true})
	w.call(http.MethodPost, itemPath(w.lo, w.iK, "tick"), w.tokA, map[string]any{"ticked": true}, http.StatusOK)
	w.iW = w.addItem(w.lo, w.r2, map[string]any{"quantity": 1, "notes": "zz-worn-note", "place_id": w.worn})
	w.i4 = w.addItem(w.lo, w.r4, map[string]any{"quantity": 1, "notes": "zz-plain"})
	w.iDetached = w.addItem(w.lo, w.r3, map[string]any{"quantity": 4, "notes": "zz-detached"})
	w.call(http.MethodPost, pPlacePath(w.lo, w.bagX, "close"), w.tokA, map[string]any{"closed": true}, http.StatusOK)
	w.call(http.MethodDelete, fmt.Sprintf("/api/v1/usergear/registration/%d/delete", w.r3), w.tokA, nil, http.StatusOK)
	w.iLegacy = e.seedItem(w.lo, w.x, 2) // SQL fixture: the deployed frontend's gear_id path
	e.mustExec(`UPDATE loadouts SET loadoutIsPublic = 1, loadoutSlug = 'zz-cl-public' WHERE loadoutId = ?`, w.lo)

	// B: a registration of approved gear in a loadout, and a waiting contribution of their own with its registration.
	w.bReg = e.SeedRegistration(w.b, w.approved)
	w.bLo = e.seedLO(w.b, true, "zz-cl-b")
	e.seedRegItem(w.bLo, w.bReg, 0, 2)
	y := w.contribute(w.tokB, "zz-cl-y", nil)
	w.bYour = y.Gear.ID
	e.seedRegItem(w.bLo, y.Registration.ID, 0, 1)
	return w
}

// snapshot is the stored state with exactly what a merge or replace may change
// taken out: the source gear row and its maker (when it must go), the
// closures of the source, the registrations' gearId and the detached items'
// detachedGearId. Everything else is compared as it is.
func (w *clWorld) snapshot(makerGone bool) map[string]string {
	e := w.env
	out := e.everyTable()
	out["gear"] = e.dumpTable("gear", fmt.Sprintf("gearId <> %d", w.x))
	if makerGone {
		out["manufacture"] = e.dumpTable("manufacture", fmt.Sprintf("manufactureId <> %d", w.makerX))
	}
	out["gear_contribution_closures"] = e.dumpTable("gear_contribution_closures", fmt.Sprintf("sourceGearId <> %d", w.x))
	out["user_gear_registrations"] = e.dumpTable("user_gear_registrations", "", "gearId")
	out["loadout_items"] = e.dumpTable("loadout_items", "", "detachedGearId")
	return out
}

// closeIn runs closeContribution in the transaction the routes will use.
func (w *clWorld) closeIn(outcome string, src, target int64) (int64, error) {
	var n int64
	err := inTx(clCtx, w.env.DB, func(tx *sql.Tx) error {
		var err error
		n, err = closeContribution(clCtx, tx, outcome, src, target)
		return err
	})
	return n, err
}

func (w *clWorld) replaceIn(caller, src, target int64) (gear models.Gear, n int64, err error) {
	err = inTx(clCtx, w.env.DB, func(tx *sql.Tx) error {
		var err error
		gear, n, err = replaceContribution(clCtx, tx, src, target, caller)
		return err
	})
	return gear, n, err
}

func (w *clWorld) ids(query string, args ...any) []int64 {
	w.env.T.Helper()
	rows, err := w.env.DB.Query(query, args...)
	if err != nil {
		w.env.T.Fatal(err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			w.env.T.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func eqIDs(got, want []int64) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// itemKeep and placeKeep are what must be the same before and after: every
// value of the item and place that is not the gear it reports.
func itemKeep(it models.LoadoutItem) string {
	opt := func(p *int64) string {
		if p == nil {
			return "-"
		}
		return fmt.Sprint(*p)
	}
	src := "-"
	if it.MeasuredWeightSource != nil {
		src = *it.MeasuredWeightSource
	}
	return fmt.Sprintf("item=%s reg=%s qty=%d notes=%q place=%s ticked=%v consumable=%v detached=%v measured=%s/%s closet=%s",
		opt(it.LoadoutItemID), opt(it.UsergearRegistrationID), it.Quantity, it.Notes, opt(it.PlaceID), it.Ticked, it.Consumable,
		it.DetachedReason != nil, opt(it.MeasuredWeight), src, opt(it.ClosetCount))
}

func placeKeep(p models.LoadoutPlace) string {
	opt := func(v *int64) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprint(*v)
	}
	src := "-"
	if p.MeasuredWeightSource != nil {
		src = *p.MeasuredWeightSource
	}
	return fmt.Sprintf("place=%d kind=%s closed=%v reg=%s max=%s measured=%s/%s parent=%s pos=%s",
		p.PlaceID, p.PlaceKind, p.Closed, opt(p.UsergearRegistrationID), opt(p.MaxContainerWeight), opt(p.MeasuredWeight), src, opt(p.ParentPlaceID), opt(p.Position))
}

func (w *clWorld) keepsOf(f models.LoadoutFull) (items, places []string) {
	for _, it := range f.Items {
		items = append(items, itemKeep(it))
	}
	for _, p := range f.Places {
		places = append(places, placeKeep(p))
	}
	return items, places
}

// publicItemList is A's public item list as an anonymous caller reads it, and
// its raw body.
func (w *clWorld) publicItemList() ([]models.LoadoutItemPublic, string) {
	w.env.T.Helper()
	r := w.env.Do(http.MethodGet, "/api/v1/public/loadout/zz-cl-public/items", "", nil)
	expectStatus(w.env.T, r, http.StatusOK)
	var items []models.LoadoutItemPublic
	decodeJSON(w.env.T, r, &items)
	return items, r.Body.String()
}

// requirePublicNamesAreTheTarget: after a merge or replace the public list shows
// the items that now name the approved target under the target's own name, and
// nothing of the contribution's original name, which the owner's detached item
// keeps as their snapshot (OC-002 G-4, G-5).
func (w *clWorld) requirePublicNamesAreTheTarget(gName string) {
	w.env.T.Helper()
	items, body := w.publicItemList()
	if strings.Contains(body, "zz-cl-x") {
		w.env.T.Errorf("the public item list carries the contribution's original name:\n%s", body)
	}
	byID := map[int64]models.LoadoutItemPublic{}
	for _, it := range items {
		byID[*it.LoadoutItemID] = it
	}
	for _, id := range []int64{w.iW, w.i4, w.iDetached, w.iLegacy} {
		it, ok := byID[id]
		if !ok || it.GearID != w.g || it.GearName != gName {
			w.env.T.Errorf("public item %d = %+v (listed %v), want gear %d named %q", id, it, ok, w.g, gName)
		}
	}
}

func itemByID(t *testing.T, f models.LoadoutFull, id int64) models.LoadoutItem {
	t.Helper()
	for _, it := range f.Items {
		if it.LoadoutItemID != nil && *it.LoadoutItemID == id {
			return it
		}
	}
	t.Fatalf("item %d is not in the loadout", id)
	return models.LoadoutItem{}
}

func ptrVal(p *int64) int64 {
	if p == nil {
		return -1
	}
	return *p
}

// ---- the defining tests -------------------------------------------------------------

// BR-033 AC-8 and ADR-005 Confirmation ("merge test seeded with ..."): the
// stored rows of every table are the same after the write except the source
// gear and its maker (gone), one new closure row, user_gear_registrations.gearId
// and loadout_items.detachedGearId. The loadout read back through the API keeps
// every value of every item and place; only the reported gear changes.
func TestCloseContribution_RowDiffOnlyRepointsAndKeepsEverythingTheUserProvided(t *testing.T) {
	for _, tc := range []struct {
		name, state, outcome string
	}{
		{"merge of a waiting contribution", "waiting", closureMerged},
		{"replace of a waiting contribution", "waiting", closureWithdrawn},
		{"replace of a declined contribution", "not_approved", closureWithdrawn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCLWorld(t, tc.state)
			e := w.env
			beforeFull := w.full(w.tokA, w.lo)
			beforeItems, beforePlaces := w.keepsOf(beforeFull)
			before := w.snapshot(true)
			weightBefore := e.weight(w.lo)
			regsOfX := w.ids(`SELECT userGearRegistrationId FROM user_gear_registrations WHERE gearId = ? ORDER BY 1`, w.x)
			detachedOfX := w.ids(`SELECT loadoutItemId FROM loadout_items WHERE detachedGearId = ? ORDER BY 1`, w.x)
			if !eqIDs(regsOfX, []int64{w.r1, w.r2, w.r4}) || !eqIDs(detachedOfX, []int64{w.iDetached, w.iLegacy}) {
				t.Fatalf("fixture: registrations of X %v, detached items naming X %v", regsOfX, detachedOfX)
			}
			// The registration values the requirement lists, read before.
			regBefore := e.dumpTable("user_gear_registrations", fmt.Sprintf("gearId = %d", w.x), "gearId")
			if !strings.Contains(regBefore, "250") || !strings.Contains(regBefore, "4000") {
				t.Fatalf("fixture lacks the measured weight or the maximum container weight:\n%s", regBefore)
			}
			ctB := e.Count("gear", "")
			var gName string
			if err := e.DB.QueryRow(`SELECT gearName FROM gear WHERE gearId = ?`, w.g).Scan(&gName); err != nil {
				t.Fatal(err)
			}

			n, err := w.closeIn(tc.outcome, w.x, w.g)
			if err != nil {
				t.Fatalf("close: %v", err)
			}
			if n != 3 {
				t.Errorf("registrations repointed = %d, want 3", n)
			}

			// Row diff.
			sameTables(t, "after "+tc.name, before, w.snapshot(true))
			if got := w.ids(`SELECT userGearRegistrationId FROM user_gear_registrations WHERE gearId = ? ORDER BY 1`, w.g); !eqIDs(got, []int64{w.r1, w.r2, w.r4, w.bReg}) {
				t.Errorf("registrations of the target = %v, want A's %d %d %d and B's %d", got, w.r1, w.r2, w.r4, w.bReg)
			}
			if got := w.ids(`SELECT loadoutItemId FROM loadout_items WHERE detachedGearId = ? ORDER BY 1`, w.g); !eqIDs(got, []int64{w.iDetached, w.iLegacy}) {
				t.Errorf("detached items naming the target = %v, want %d %d", got, w.iDetached, w.iLegacy)
			}
			if e.Count("user_gear_registrations", "gearId = ?", w.x)+e.Count("loadout_items", "detachedGearId = ?", w.x) != 0 {
				t.Errorf("something still names the source gear")
			}
			if e.Count("gear", "gearId = ?", w.x) != 0 || e.Count("gear", "") != ctB-1 {
				t.Errorf("the source gear row was not the only gear row removed")
			}
			if e.Count("manufacture", "manufactureId = ?", w.makerX) != 0 {
				t.Errorf("the source's unused pending maker is still there")
			}
			// The target gear row is byte for byte what it was (it is in the dump, not filtered).

			// The closure row.
			var contributor int64
			var outcome, closedAt string
			var cName, tName *string
			var tID *int64
			if err := e.DB.QueryRow(`SELECT contributorUserId, outcome, contributedGearName, targetGearId, targetGearName, closedAt FROM gear_contribution_closures WHERE sourceGearId = ?`, w.x).
				Scan(&contributor, &outcome, &cName, &tID, &tName, &closedAt); err != nil {
				t.Fatalf("closure row: %v", err)
			}
			if contributor != w.a || outcome != tc.outcome || !strings.HasSuffix(closedAt, "Z") {
				t.Errorf("closure = contributor %d outcome %s closedAt %q", contributor, outcome, closedAt)
			}
			if tc.outcome == closureMerged && (cName == nil || *cName != "zz-cl-x" || ptrVal(tID) != w.g || tName == nil || *tName != gName) {
				t.Errorf("merged closure names = %v %v %v, want zz-cl-x, %d, %s", cName, tID, tName, w.g, gName)
			}
			if tc.outcome == closureWithdrawn && (cName != nil || tID != nil || tName != nil) {
				t.Errorf("withdrawn closure stores names: %v %v %v", cName, tID, tName)
			}
			if e.Count("gear_contribution_closures", "") != 1 {
				t.Errorf("closure rows = %d, want 1", e.Count("gear_contribution_closures", ""))
			}

			// Through the API: every kept value is the same; only the gear reported changes.
			afterFull := w.full(w.tokA, w.lo)
			afterItems, afterPlaces := w.keepsOf(afterFull)
			if strings.Join(beforeItems, "\n") != strings.Join(afterItems, "\n") {
				t.Errorf("items changed beyond their gear:\nbefore:\n%s\nafter:\n%s", strings.Join(beforeItems, "\n"), strings.Join(afterItems, "\n"))
			}
			if strings.Join(beforePlaces, "\n") != strings.Join(afterPlaces, "\n") {
				t.Errorf("places changed beyond their gear:\nbefore:\n%s\nafter:\n%s", strings.Join(beforePlaces, "\n"), strings.Join(afterPlaces, "\n"))
			}
			// Every item that was X now reports the target; K (approved stove) is not X.
			for _, id := range []int64{w.iW, w.i4, w.iDetached, w.iLegacy} {
				if it := itemByID(t, afterFull, id); ptrVal(it.GearID) != w.g {
					t.Errorf("item %d reports gear %d, want the target %d", id, ptrVal(it.GearID), w.g)
				}
			}
			// X's registrations and the legacy item report the target's name and state; the
			// item of the deleted registration keeps the name it was snapshotted with (BR-030 AC-1).
			for _, id := range []int64{w.iW, w.i4, w.iLegacy} {
				it := itemByID(t, afterFull, id)
				if it.GearName != gName || it.GearCatalogState == nil || *it.GearCatalogState != "approved" {
					t.Errorf("item %d reports %q %v, want %q approved", id, it.GearName, it.GearCatalogState, gName)
				}
			}
			if it := itemByID(t, afterFull, w.iDetached); it.GearName != "zz-cl-x" {
				t.Errorf("the item of the deleted registration reports %q, want the snapshot zz-cl-x", it.GearName)
			}
			// The same item is public under the approved target's name, never the snapshot.
			w.requirePublicNamesAreTheTarget(gName)
			// Weights: a measured weight stays whatever the gear weighs; a registration
			// without one follows the new gear (that is the point of the merge).
			unit := func(id int64) string {
				it := itemByID(t, afterFull, id)
				return fmt.Sprintf("%d %s", ptrVal(it.UnitWeight), it.WeightSource)
			}
			if got := unit(w.iW); got != "280 guess" {
				t.Errorf("r2's item weighs %s, want its own 280 guess", got)
			}
			if got := unit(w.i4); got != "500 catalog" {
				t.Errorf("r4's item weighs %s, want the target's 500 catalog", got)
			}
			if got := unit(w.iDetached); got != "250 catalog" {
				t.Errorf("the item of the deleted registration weighs %s, want its frozen 250 catalog", got)
			}
			// On-your-back total: r4 (+250) and the legacy item (2 x 250 -> 2 x 500, +500) follow the gear;
			// measured weights, Worn, the bags and the detached snapshot do not.
			if got, want := e.weight(w.lo), weightBefore+250+500; got != want {
				t.Errorf("loadout total = %d, want %d", got, want)
			}
			// A bag whose gear is no longer container-capable keeps what it holds (BR-024 AC-6).
			var bagX *models.LoadoutPlace
			for i := range afterFull.Places {
				if afterFull.Places[i].PlaceID == w.bagX {
					bagX = &afterFull.Places[i]
				}
			}
			if bagX == nil || bagX.GearIsContainer == nil || *bagX.GearIsContainer || !bagX.Closed || ptrVal(bagX.ParentPlaceID) != w.bagB {
				t.Errorf("bag X after the write = %+v, want closed, inside bag B, no longer a container", bagX)
			}
			if it := itemByID(t, afterFull, w.iK); ptrVal(it.PlaceID) != w.bagX || !it.Ticked || !it.Consumable {
				t.Errorf("the item inside bag X lost its place, tick or role: %+v", it)
			}

			// B and everything outside A's closet.
			bFull := w.full(w.tokB, w.bLo)
			if len(bFull.Items) != 2 {
				t.Errorf("B's loadout has %d items, want 2", len(bFull.Items))
			}
		})
	}
}

// OC-002 G-2, G-4: after the write the source ID is closed. The creator's own
// edit or send is 409 for a merge (BR-034 AC-4) and an unknown ID for a replace
// (the caller's own withdrawn closure); everyone else and every ordinary read
// answers as for an unknown ID.
func TestCloseContribution_ClosedIDAnswersLikeAnUnknownID(t *testing.T) {
	for _, outcome := range []string{closureMerged, closureWithdrawn} {
		t.Run(outcome, func(t *testing.T) {
			w := newCLWorld(t, "waiting")
			if got := w.publicItems(); got != 1 {
				t.Fatalf("public loadout lists %d items before the write, want 1 (hidden gear is left out)", got)
			}
			if _, err := w.closeIn(outcome, w.x, w.g); err != nil {
				t.Fatal(err)
			}
			unknown := int64(999999)

			// Ordinary reads and references, for the contributor, another user and an admin.
			for who, tok := range map[string]string{"a": w.tokA, "b": w.tokB, "admin": w.tokC} {
				for _, p := range []string{"/api/v1/gear/%d/get"} {
					got := w.env.Do(http.MethodGet, fmt.Sprintf(p, w.x), tok, nil)
					want := w.env.Do(http.MethodGet, fmt.Sprintf(p, unknown), tok, nil)
					// Whatever the route answers for an unknown ID (today 400 "no rows"), the closed ID answers the same.
					if got.Code != want.Code || errBody(got) != errBody(want) || got.Code == http.StatusOK {
						t.Errorf("%s GET %s = %d %s, want the unknown-ID answer %d %s", who, fmt.Sprintf(p, w.x), got.Code, errBody(got), want.Code, errBody(want))
					}
				}
				got := w.env.Do(http.MethodPut, "/api/v1/usergear/insert", tok, map[string]any{"usergear_gear_id": w.x})
				want := w.env.Do(http.MethodPut, "/api/v1/usergear/insert", tok, map[string]any{"usergear_gear_id": unknown})
				if got.Code != http.StatusNotFound || got.Code != want.Code || errBody(got) != errBody(want) {
					t.Errorf("%s registering the closed ID = %d %s, want the unknown-ID answer %d %s", who, got.Code, errBody(got), want.Code, errBody(want))
				}
			}
			// Contribution routes.
			for who, tok := range map[string]string{"b": w.tokB, "admin": w.tokC} {
				for _, op := range []string{"update", "submit"} {
					got := w.post(tok, w.x, op, map[string]any{"gear_name": "zz-x"})
					want := w.post(tok, unknown, op, map[string]any{"gear_name": "zz-x"})
					if got.Code != http.StatusNotFound || got.Code != want.Code || errBody(got) != errBody(want) {
						t.Errorf("%s %s on the closed ID = %d %s, want the unknown-ID answer %d %s", who, op, got.Code, errBody(got), want.Code, errBody(want))
					}
				}
			}
			wantA := http.StatusNotFound // the caller's own withdrawn closure
			if outcome == closureMerged {
				wantA = http.StatusConflict // BR-034 AC-4: one fixed body
			}
			for _, op := range []string{"update", "submit"} {
				got := w.post(w.tokA, w.x, op, map[string]any{"gear_name": "zz-x"})
				if got.Code != wantA {
					t.Errorf("A's %s on the closed ID = %d %s, want %d", op, got.Code, errBody(got), wantA)
				}
			}
			// The contributor's list: a merge is listed with its target, a replace is not.
			names := coNames(w.list(w.tokA))
			if merged := containsString(names, "zz-cl-x"); merged != (outcome == closureMerged) {
				t.Errorf("A's list %v: zz-cl-x listed = %v for outcome %s", names, merged, outcome)
			}
			if outcome == closureMerged {
				it := coItemNamed(w.list(w.tokA), "zz-cl-x")
				if it.State != "merged" || it.GearID != nil || ptrVal(it.IntoID) != w.g || it.IntoName == nil || *it.IntoName != "zz-approved-tent" {
					t.Errorf("merged entry = %+v", it)
				}
			}
			// B and the admin never list it.
			for _, tok := range []string{w.tokB, w.tokC} {
				if containsString(coNames(w.list(tok)), "zz-cl-x") {
					t.Errorf("another user's list shows the closed contribution")
				}
			}
			// The items that now name approved gear appear in the public view; before, only K did.
			if got := w.publicItems(); got != 5 {
				t.Errorf("public loadout lists %d items after the write, want 5 (every item names approved gear now)", got)
			}
		})
	}
}

// BR-034 AC-3: replace twice, or edit after a replace, is the unknown-ID 404 (T-D12);
// two replaces at once take effect once (the second sees the first's withdrawn closure).
func TestReplaceContribution_RepeatAndConcurrentReplaceTakeEffectOnce(t *testing.T) {
	w := newCLWorld(t, "waiting")
	gear, n, err := w.replaceIn(w.a, w.x, w.g)
	if err != nil || n != 3 || ptrVal(gear.GearID) != w.g || gear.GearCatalogState != "approved" {
		t.Fatalf("replace = %+v %d %v, want the target as approved gear and 3 registrations", gear, n, err)
	}
	after := w.env.everyTable()
	var oe *opError
	if _, _, err := w.replaceIn(w.a, w.x, w.g); !errors.As(err, &oe) || oe.status != http.StatusNotFound {
		t.Errorf("repeat replace = %v, want 404", err)
	}
	if got := w.post(w.tokA, w.x, "update", map[string]any{"gear_name": "zz"}); got.Code != http.StatusNotFound {
		t.Errorf("edit after replace = %d, want 404", got.Code)
	}
	sameTables(t, "a refused repeat", after, w.env.everyTable())

	// Concurrent: a fresh world, two replaces of the same source.
	w2 := newCLWorld(t, "waiting")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, errs[i] = w2.replaceIn(w2.a, w2.x, w2.g)
		}()
	}
	wg.Wait()
	ok, notFound := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.As(err, &oe) && oe.status == http.StatusNotFound:
			notFound++
		default:
			t.Errorf("concurrent replace: unexpected %v", err)
		}
	}
	if ok != 1 || notFound != 1 {
		t.Errorf("concurrent replaces: %d succeeded, %d 404, want one each", ok, notFound)
	}
	if w2.env.Count("gear_contribution_closures", "") != 1 || w2.env.Count("gear", "gearId = ?", w2.x) != 0 {
		t.Errorf("concurrent replaces left closures=%d, source rows=%d", w2.env.Count("gear_contribution_closures", ""), w2.env.Count("gear", "gearId = ?", w2.x))
	}
}

// The pending maker goes only while nothing else uses it; an approved maker
// never goes; a contribution without registrations closes with nothing repointed.
func TestCloseContribution_MakerAndNoRegistrations(t *testing.T) {
	w := newCOWorld(t)
	e := w.env

	// X1's pending maker is shared by A's private item: it stays pending and in use.
	x1 := w.contribute(w.tokA, "zz-cl-x1", nil)
	maker1 := w.storedGear(x1.Gear.ID).Maker
	p1 := w.create(w.tokA, w.body(map[string]any{"gear_name": "zz-cl-p1", "manufacture_id": maker1, "new_manufacture_name": nil}))
	// X2 uses an approved maker that no other gear uses: an approved maker is never removed with the gear.
	solo := e.seedManufacturer("ZzClSoloApprovedMaker")
	x2 := w.contribute(w.tokA, "zz-cl-x2", map[string]any{"manufacture_id": solo, "new_manufacture_name": nil})
	// X3 has no registration left (deleting registrations does not withdraw a contribution, BR-034 AC-7).
	x3 := w.contribute(w.tokA, "zz-cl-x3", nil)
	maker3 := w.storedGear(x3.Gear.ID).Maker
	expectStatus(t, e.Do(http.MethodDelete, fmt.Sprintf("/api/v1/usergear/registration/%d/delete", x3.Registration.ID), w.tokA, nil), http.StatusOK)

	runAs := func(outcome string, src int64) (int64, error) {
		var n int64
		err := inTx(clCtx, e.DB, func(tx *sql.Tx) error {
			var err error
			n, err = closeContribution(clCtx, tx, outcome, src, w.approved)
			return err
		})
		return n, err
	}
	run := func(src int64) (int64, error) { return runAs(closureMerged, src) }
	if n, err := run(x1.Gear.ID); err != nil || n != 1 {
		t.Fatalf("merge of x1 = %d %v", n, err)
	}
	if _, state, creator := w.storedMaker(maker1); state != "pending" || !eqPtr(creator, w.a) {
		t.Errorf("the shared maker is %s, creator %v, want it kept pending", state, creator)
	}
	if w.storedGear(p1.Gear.ID).Maker != maker1 {
		t.Errorf("the private item lost its maker")
	}
	if n, err := run(x2.Gear.ID); err != nil || n != 1 {
		t.Fatalf("merge of x2 = %d %v", n, err)
	}
	if e.Count("manufacture", "manufactureId = ?", solo) != 1 {
		t.Errorf("an approved maker was removed")
	}
	if n, err := run(x3.Gear.ID); err != nil || n != 0 {
		t.Fatalf("merge of x3 = %d %v, want nothing repointed", n, err)
	}
	if e.Count("manufacture", "manufactureId = ?", maker3) != 0 || e.Count("gear_contribution_closures", "sourceGearId = ?", x3.Gear.ID) != 1 {
		t.Errorf("x3's maker or closure wrong after its merge")
	}

	// The closure names the contribution's creator, whoever asks: B's contribution closes as B's.
	y := w.contribute(w.tokB, "zz-cl-y", nil)
	if n, err := run(y.Gear.ID); err != nil || n != 1 {
		t.Fatalf("merge of B's contribution = %d %v", n, err)
	}
	y2 := w.contribute(w.tokB, "zz-cl-y2", nil)
	if n, err := runAs(closureWithdrawn, y2.Gear.ID); err != nil || n != 1 {
		t.Fatalf("replace of B's contribution = %d %v", n, err)
	}
	for _, id := range []int64{y.Gear.ID, y2.Gear.ID} {
		var contributor int64
		if err := e.DB.QueryRow(`SELECT contributorUserId FROM gear_contribution_closures WHERE sourceGearId = ?`, id).Scan(&contributor); err != nil || contributor != w.b {
			t.Errorf("closure of B's contribution %d names user %d (%v), want B %d", id, contributor, err, w.b)
		}
	}
}

// ---- preconditions ---------------------------------------------------------------

// closeContribution is called after the routes have refused everything else. A
// source or target they should have refused is a defect: it returns
// errCloseContract (a logged 500), never a client status, and writes nothing.
func TestCloseContribution_RefusesWhatTheRoutesMustHaveRefused(t *testing.T) {
	w := newCLWorld(t, "waiting")
	other := w.contribute(w.tokA, "zz-cl-other-waiting", nil).Gear.ID
	priv := w.private(w.tokA, "zz-cl-priv", nil).Gear.ID
	decl := w.contribute(w.tokA, "zz-cl-decl", nil).Gear.ID
	w.decline(decl, "zz-r", coT11)
	appr := w.contribute(w.tokA, "zz-cl-appr", nil).Gear.ID
	w.approve(appr, coT12)
	adminOwn := w.contribute(w.tokC, "zz-cl-admin-own", nil).Gear.ID // approved, round 0

	cases := []struct {
		name, outcome string
		src, target   int64
	}{
		{"unknown outcome", "approved", w.x, w.g},
		{"merge of a declined contribution", closureMerged, decl, w.g},
		{"merge of a private item", closureMerged, priv, w.g},
		{"replace of a private item", closureWithdrawn, priv, w.g},
		{"merge of an approved contribution", closureMerged, appr, w.g},
		{"replace of an approved contribution", closureWithdrawn, appr, w.g},
		{"merge of gear an admin added", closureMerged, adminOwn, w.g},
		{"merge of an unknown source", closureMerged, 999999, w.g},
		{"target waiting", closureMerged, w.x, other},
		{"target private", closureMerged, w.x, priv},
		{"target declined", closureWithdrawn, w.x, decl},
		{"target unknown", closureMerged, w.x, 999999},
		{"target is the source", closureMerged, w.x, w.x},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := w.env.everyTable()
			_, err := w.closeIn(tc.outcome, tc.src, tc.target)
			if !errors.Is(err, errCloseContract) {
				t.Fatalf("err = %v, want errCloseContract", err)
			}
			var oe *opError
			if errors.As(err, &oe) {
				t.Errorf("a precondition violation must not be a client refusal: %v", err)
			}
			sameTables(t, tc.name, before, w.env.everyTable())
		})
	}
}

// BR-033 AC-4's target rules in their order: the source itself is 400, decided
// before a target that is missing or not approved is 404.
func TestMergeTarget_ApprovedOnlyAndSelfIs400BeforeNotFound(t *testing.T) {
	w := newCLWorld(t, "waiting")
	other := w.contribute(w.tokA, "zz-cl-other-waiting", nil).Gear.ID
	priv := w.private(w.tokA, "zz-cl-priv", nil).Gear.ID
	decl := w.contribute(w.tokA, "zz-cl-decl", nil).Gear.ID
	w.decline(decl, "zz-r", coT11)
	adminOwn := w.contribute(w.tokC, "zz-cl-admin-own", nil).Gear.ID // approved at once

	for _, tc := range []struct {
		name         string
		src, target  int64
		want         int
		noErr        bool
		replaceWant  int
		replaceNoErr bool
	}{
		{"approved catalog gear", w.x, w.g, 0, true, 0, true},
		{"gear an admin added (approved)", w.x, adminOwn, 0, true, 0, true},
		{"itself, a waiting contribution", w.x, w.x, http.StatusBadRequest, false, http.StatusNotFound, false}, // replace: not approved comes first
		{"another waiting contribution", w.x, other, http.StatusNotFound, false, http.StatusNotFound, false},
		{"a private item", w.x, priv, http.StatusNotFound, false, http.StatusNotFound, false},
		{"a declined contribution", w.x, decl, http.StatusNotFound, false, http.StatusNotFound, false},
		{"an unknown ID", w.x, 999999, http.StatusNotFound, false, http.StatusNotFound, false},
		{"itself when it does not exist", 999999, 999999, http.StatusBadRequest, false, http.StatusNotFound, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(what string, err error, noErr bool, want int) {
				var oe *opError
				switch {
				case noErr && err != nil:
					t.Errorf("%s = %v, want nil", what, err)
				case !noErr && (!errors.As(err, &oe) || oe.status != want):
					t.Errorf("%s = %v, want %d", what, err, want)
				}
			}
			check("mergeTarget", mergeTarget(clCtx, w.env.DB, tc.src, tc.target), tc.noErr, tc.want)
			check("replaceTarget", replaceTarget(clCtx, w.env.DB, tc.src, tc.target), tc.replaceNoErr, tc.replaceWant)
		})
	}
	// The unknown-ID body is the one the catalog answers.
	err := mergeTarget(clCtx, w.env.DB, w.x, other)
	if err != errGearNotFound {
		t.Errorf("a waiting target answers %v, want the unknown-ID error itself", err)
	}
}

// ARS-001 "Contributor-route order" and ADR-005 D-7 (T-D9, T-D26): source 404,
// then target 404, then 400, then 409. Every refusal writes nothing.
func TestReplaceContribution_RefusalOrder(t *testing.T) {
	w := newCLWorld(t, "waiting")
	priv := w.private(w.tokA, "zz-cl-priv", nil).Gear.ID
	wait2 := w.contribute(w.tokA, "zz-cl-wait2", nil).Gear.ID
	appr := w.contribute(w.tokA, "zz-cl-appr", nil).Gear.ID
	w.approve(appr, coT12)
	mergedID := w.merged(w.a, "zz-cl-merged", w.approved, "zz-approved-tent", coT13)
	wdID := w.withdrawn(w.a, coT13)
	adminOwn := w.contribute(w.tokC, "zz-cl-admin-own", nil).Gear.ID // approved, round 0
	bOwn := w.contribute(w.tokB, "zz-cl-b-own", nil).Gear.ID
	unknown := int64(999999)

	cases := []struct {
		name              string
		caller, src, targ int64
		want              int
	}{
		{"own merged source, target unknown: 404", w.a, mergedID, unknown, http.StatusNotFound},
		{"own approved source, target unknown: 404", w.a, appr, unknown, http.StatusNotFound},
		{"own approved source, itself: 400", w.a, appr, appr, http.StatusBadRequest},
		{"own approved source, real target: 409", w.a, appr, w.g, http.StatusConflict},
		{"own merged source, real target: 409", w.a, mergedID, w.g, http.StatusConflict},
		{"private source, real target: 409", w.a, priv, w.g, http.StatusConflict},
		{"private source, target unknown: 404", w.a, priv, unknown, http.StatusNotFound},
		{"waiting source, itself: 404 (not approved)", w.a, w.x, w.x, http.StatusNotFound},
		{"waiting source, a waiting target: 404", w.a, w.x, wait2, http.StatusNotFound},
		{"another user's contribution: 404", w.a, bOwn, w.g, http.StatusNotFound},
		{"the admin on A's contribution: 404", w.c, w.x, w.g, http.StatusNotFound},
		{"B on A's contribution: 404", w.b, w.x, w.g, http.StatusNotFound},
		{"gear the admin added, as the admin: 404", w.c, adminOwn, w.g, http.StatusNotFound},
		{"own withdrawn closure: 404", w.a, wdID, w.g, http.StatusNotFound},
		{"unknown source: 404", w.a, unknown, w.g, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := w.env.everyTable()
			_, _, err := w.replaceIn(tc.caller, tc.src, tc.targ)
			var oe *opError
			if !errors.As(err, &oe) || oe.status != tc.want {
				t.Fatalf("err = %v, want status %d", err, tc.want)
			}
			sameTables(t, tc.name, before, w.env.everyTable())
		})
	}

	// Each 404 for the source and each 409 for a closed contribution has one fixed body.
	_, _, e1 := w.replaceIn(w.a, appr, w.g)
	_, _, e2 := w.replaceIn(w.a, mergedID, w.g)
	if e1 != errContributionClosed || e2 != errContributionClosed {
		t.Errorf("closed contribution answers %v and %v, want the one fixed error", e1, e2)
	}
	for _, src := range []int64{bOwn, adminOwn, wdID, unknown} {
		if _, _, err := w.replaceIn(w.a, src, w.g); err != errGearNotFound {
			t.Errorf("source %d answers %v, want the unknown-ID error itself", src, err)
		}
	}
}

// ---- atomicity ----------------------------------------------------------------------

// BR-033 AC-6, BR-034 AC-3: every step is all or nothing. A failure injected at
// each step (a trigger that aborts it) rolls back every earlier step, then the
// same call succeeds once the fault is gone.
func TestCloseContribution_FailureAtEachStepRollsBackEverything(t *testing.T) {
	steps := []struct {
		name, trigger string
	}{
		{"registrations", `CREATE TRIGGER zz_fault BEFORE UPDATE OF gearId ON user_gear_registrations WHEN NEW.gearId = {g} BEGIN SELECT RAISE(ABORT, 'zz fault: registrations'); END`},
		{"detached items", `CREATE TRIGGER zz_fault BEFORE UPDATE OF detachedGearId ON loadout_items WHEN NEW.detachedGearId = {g} BEGIN SELECT RAISE(ABORT, 'zz fault: detached items'); END`},
		{"closure", `CREATE TRIGGER zz_fault BEFORE INSERT ON gear_contribution_closures BEGIN SELECT RAISE(ABORT, 'zz fault: closure'); END`},
		{"source gear delete", `CREATE TRIGGER zz_fault BEFORE DELETE ON gear WHEN OLD.gearId = {x} BEGIN SELECT RAISE(ABORT, 'zz fault: gear delete'); END`},
		{"maker delete", `CREATE TRIGGER zz_fault BEFORE DELETE ON manufacture BEGIN SELECT RAISE(ABORT, 'zz fault: maker delete'); END`},
	}
	for _, step := range steps {
		for _, outcome := range []string{closureMerged, closureWithdrawn} {
			t.Run(step.name+"/"+outcome, func(t *testing.T) {
				w := newCLWorld(t, "waiting")
				before := w.env.everyTable()
				w.env.mustExec(strings.NewReplacer("{x}", fmt.Sprint(w.x), "{g}", fmt.Sprint(w.g)).Replace(step.trigger))

				_, err := w.closeIn(outcome, w.x, w.g)
				if err == nil || !strings.Contains(err.Error(), "zz fault") {
					t.Fatalf("err = %v, want the injected fault", err)
				}
				sameTables(t, "after the failed "+step.name, before, w.env.everyTable())

				w.env.mustExec(`DROP TRIGGER zz_fault`)
				if n, err := w.closeIn(outcome, w.x, w.g); err != nil || n != 3 {
					t.Fatalf("retry = %d %v, want 3 registrations and no error", n, err)
				}
				if w.env.Count("gear", "gearId = ?", w.x) != 0 || w.env.Count("gear_contribution_closures", "sourceGearId = ?", w.x) != 1 {
					t.Errorf("the retry did not complete")
				}
			})
		}
	}
}

// A failure of the caller after the write (here, reading the reply) rolls the
// whole write back: the function does not commit.
func TestCloseContribution_CallerFailureAfterTheWriteRollsBack(t *testing.T) {
	w := newCLWorld(t, "waiting")
	before := w.env.everyTable()
	boom := errors.New("zz caller failed")
	err := inTx(clCtx, w.env.DB, func(tx *sql.Tx) error {
		if _, err := closeContribution(clCtx, tx, closureMerged, w.x, w.g); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	sameTables(t, "after the caller's failure", before, w.env.everyTable())
}

// ---- composition with account deletion (D5a) -------------------------------

// After a merge, A's account deletion removes A's closure and registrations
// (BR-009 AC-8) and touches nothing of the target or of B.
func TestCloseContribution_AccountDeletionAfterAMerge(t *testing.T) {
	w := newCLWorld(t, "waiting")
	if _, err := w.closeIn(closureMerged, w.x, w.g); err != nil {
		t.Fatal(err)
	}
	e := w.env
	target := e.dumpTable("gear", fmt.Sprintf("gearId = %d", w.g))
	bData := e.dumpTable("user_gear_registrations", fmt.Sprintf("userId = %d", w.b)) + e.dumpTable("loadout_items", fmt.Sprintf("loadoutId = %d", w.bLo))

	expectStatus(t, e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil), http.StatusOK)

	if e.Count("gear_contribution_closures", "contributorUserId = ?", w.a) != 0 || e.Count("user_gear_registrations", "userId = ?", w.a) != 0 {
		t.Errorf("A's closure or registrations survived the account")
	}
	if got := e.dumpTable("gear", fmt.Sprintf("gearId = %d", w.g)); got != target {
		t.Errorf("the target changed:\n%s\nwas\n%s", got, target)
	}
	if got := e.dumpTable("user_gear_registrations", fmt.Sprintf("userId = %d", w.b)) + e.dumpTable("loadout_items", fmt.Sprintf("loadoutId = %d", w.bLo)); got != bData {
		t.Errorf("B's data changed")
	}
	if e.Count("gear", "gearId = ?", w.x) != 0 {
		t.Errorf("the source gear came back")
	}
}
