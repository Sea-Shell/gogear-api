package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// T-D14 (ARS-001 section 4, milestone D; OC-002 G-2 and G-4; ADR-005 D-4 and
// D-2): a merged ID and a withdrawn ID behave as an unknown ID on every
// ordinary route, for the contributor, another user and an admin, through
// newRouter.
//
// "Every ordinary route" is the route table of newRouter itself. Each route is
// classified below, and the classification test fails on a route that is not
// listed and on a listed route that does not exist, so a route added later
// cannot escape the sweep:
//
//   - id: the route takes a gear ID (path or body). The closed ID is sent as
//     each of the three callers and the answer must be the answer for an ID
//     that never existed, byte for byte, status included. The one exception
//     is the contributor's own contribution routes on the merged ID, which are
//     the fixed 409 of BR-034 AC-4 (compared with the same 409 for an approved
//     contribution); on the withdrawn ID they are the unknown ID too.
//   - maker: the route takes a maker ID. The closed contribution's pending
//     maker was removed with it (ADR-005 D-4 step 6) and must be an unknown
//     maker.
//   - data: the route takes no such ID; what it returns is checked at its data
//     boundary. No response to any caller may contain the closed gear's
//     name or its removed maker's name, except the contributor's own list
//     naming the merged contribution (BR-034 AC-1, by design). A route is not
//     given a fabricated ID argument.
//   - response: the route takes no gear or maker ID but its response carries
//     the live gear of an item or bag (a LoadoutItem or LoadoutPlace). It is
//     called as every caller on their own loadout, with a registration the
//     closure repointed for the contributor, and its response must name the
//     approved target and none of the closed names.
//   - none: the route neither takes nor returns gear or makers; its IDs name
//     users, loadouts, items, places, registrations or taxonomy entries. The
//     reason is given per route. The classification was checked against the
//     handlers' inputs and response models (every c.JSON of pkg/api), not only
//     against the paths.
//
// Beyond the ID routes, the sweep sends the actual maker filters of the lists
// (manufacturer on the Catalog list; manufacture on the maker and registration
// lists) and the removed maker as the edit target of existing gear
// (gear_manufacture_id on the admin update, manufacture_id on a contributor's
// own editable gear), each against an unknown-ID control.
//
// The code lookup (GET /code/lookup) belongs to milestone E and does not exist yet.

var t14Classes = map[string]string{
	// id: a gear ID in the path or the body.
	"GET /api/v1/gear/:gear/get":                     "id",
	"POST /api/v1/gear/:gear/update":                 "id",
	"DELETE /api/v1/gear/:gear/delete":               "id",
	"PUT /api/v1/usergear/insert":                    "id",
	"PUT /api/v1/loadout/:loadout/item/insert":       "id",
	"POST /api/v1/contribution/:gear/update":         "id",
	"POST /api/v1/contribution/:gear/submit":         "id",
	"POST /api/v1/contribution/:gear/replace":        "id",
	"POST /api/v1/contribution/review/:gear/approve": "id",
	"POST /api/v1/contribution/review/:gear/decline": "id",
	"POST /api/v1/contribution/review/:gear/merge":   "id",
	// maker: a maker ID in the path or the body.
	"GET /api/v1/manufacture/:manufacture/get":       "maker",
	"POST /api/v1/manufacture/:manufacture/update":   "maker",
	"DELETE /api/v1/manufacture/:manufacture/delete": "maker",
	"POST /api/v1/manufacture/:manufacture/archive":  "maker",
	"PUT /api/v1/usergear/new-gear":                  "maker",
	"PUT /api/v1/gear/insert":                        "maker",
	// data: no such ID; checked at the data boundary.
	"GET /api/v1/gear/list":                           "data",
	"GET /api/v1/gear/search":                         "data",
	"GET /api/v1/manufacture/list":                    "data",
	"GET /api/v1/category/list":                       "data",
	"GET /api/v1/topCategory/list":                    "data",
	"GET /api/v1/usergear/:user/list":                 "data",
	"GET /api/v1/usergear/registration/:usergear/get": "data",
	"GET /api/v1/container/:container/list":           "data",
	"GET /api/v1/loadout/list":                        "data",
	"GET /api/v1/loadout/:loadout/get":                "data",
	"GET /api/v1/loadout/:loadout/full":               "data",
	"GET /api/v1/loadout/:loadout/item/list":          "data",
	"POST /api/v1/loadout/:loadout/copy":              "data",
	"GET /api/v1/public/loadout/:slug":                "data",
	"GET /api/v1/public/loadout/:slug/items":          "data",
	"GET /api/v1/contribution/list":                   "data",
	"GET /api/v1/contribution/review/list":            "data",

	// none: taxonomy entries are not gear, and no taxonomy route takes or returns gear.
	"GET /api/v1/category/:category/get":             "none",
	"POST /api/v1/category/:category/update":         "none",
	"DELETE /api/v1/category/:category/delete":       "none",
	"POST /api/v1/category/:category/archive":        "none",
	"PUT /api/v1/category/insert":                    "none",
	"GET /api/v1/topCategory/:topCategory/get":       "none",
	"POST /api/v1/topCategory/:topCategory/update":   "none",
	"DELETE /api/v1/topCategory/:topCategory/delete": "none",
	"POST /api/v1/topCategory/:topCategory/archive":  "none",
	"PUT /api/v1/topCategory/insert":                 "none",
	"PUT /api/v1/manufacture/insert":                 "none", // creates an approved maker by name; names no existing ID
	// response: the four loadout writes whose response is a LoadoutItem or LoadoutPlace with live gear.
	// none: registrations, closet links and loadout writes are addressed by their own IDs; the gear is
	// whatever the registration already names, and a registration of closed gear no longer exists.
	"POST /api/v1/usergear/registration/:usergear/update":   "none",
	"DELETE /api/v1/usergear/registration/:usergear/delete": "none",
	"PUT /api/v1/container/insert":                          "none",
	"DELETE /api/v1/container/:container/delete":            "none",
	"PUT /api/v1/loadout/insert":                            "none",
	"POST /api/v1/loadout/:loadout/update":                  "none",
	"DELETE /api/v1/loadout/:loadout/delete":                "none",
	"POST /api/v1/loadout/:loadout/item/:item/update":       "response",
	"POST /api/v1/loadout/:loadout/item/:item/tick":         "none",
	"DELETE /api/v1/loadout/:loadout/item/:item/delete":     "none",
	"PUT /api/v1/loadout/:loadout/place/insert":             "response",
	"POST /api/v1/loadout/:loadout/place/order":             "response",
	"POST /api/v1/loadout/:loadout/place/:place/update":     "response",
	"POST /api/v1/loadout/:loadout/place/:place/close":      "none",
	"DELETE /api/v1/loadout/:loadout/place/:place/delete":   "none",
	// none: accounts, sign-in, health and documentation.
	"GET /api/v1/users/list":                      "none",
	"GET /api/v1/users/:user/get":                 "none",
	"POST /api/v1/users/:user/update":             "none",
	"DELETE /api/v1/users/:user/delete":           "none",
	"POST /api/v1/users/:user/admin":              "none",
	"POST /api/v1/users/:user/email-edited/clear": "none",
	"PUT /api/v1/users/insert":                    "none",
	"GET /auth/google/callback":                   "none",
	"POST /auth/google/callback":                  "none",
	"POST /auth/refresh":                          "none",
	"GET /health":                                 "none",
	"GET /swagger/*any":                           "none",
}

// t14 is the world of the sweep: A's merged and withdrawn contributions, the
// pending makers that went with them, and a loadout for every caller.
type t14 struct {
	*reWorld
	merged, withdrawn           int64 // the closed gear IDs
	mergedMaker, withdrawnMaker int64 // their removed pending makers
	waiting                     int64 // A's other contribution, still waiting: the source for target checks
	approvedOwn                 int64 // A's approved contribution, for the closed-contribution 409
	lo                          map[string]int64
	reg                         map[string]int64 // one registration of the target per caller
	closedRegs                  []int64          // A's registrations of the two closed contributions (repointed to the target)
	edit                        map[string]int64 // gear each caller may still edit as a contributor
	names                       []string         // what no response may carry
}

const (
	t14MergedName    = "t14-merged-x"
	t14WithdrawnName = "t14-withdrawn-x"
	t14Slug          = "t14-public"
)

func newT14(t *testing.T) *t14 {
	t.Helper()
	w := &t14{reWorld: newREWorld(t), lo: map[string]int64{}, reg: map[string]int64{}, edit: map[string]int64{}}

	w.merged = w.contributeBy("A", t14MergedName)
	w.withdrawn = w.contributeBy("A", t14WithdrawnName)
	w.waiting = w.contributeBy("A", "t14-waiting-y")
	w.approvedOwn = w.contributeBy("A", "t14-approved-z")
	w.must(w.review("D", "approve", w.approvedOwn, nil), http.StatusOK)
	for _, g := range []int64{w.merged, w.withdrawn} {
		var maker int64
		if err := w.db.QueryRow(`SELECT gearManufactureId FROM gear WHERE gearId = ?`, g).Scan(&maker); err != nil {
			t.Fatal(err)
		}
		if g == w.merged {
			w.mergedMaker = maker
		} else {
			w.withdrawnMaker = maker
		}
	}

	// A's loadout is public and holds an item of each contribution's registration.
	for _, who := range []string{"A", "B", "C"} {
		public := 0
		slug := any(nil)
		if who == "A" {
			public, slug = 1, t14Slug
		}
		w.exec(`INSERT INTO loadouts (userId, loadoutName, loadoutDescription, loadoutIsPublic, loadoutSlug) VALUES (?, ?, '', ?, ?)`, w.id[who], "t14-"+who, public, slug)
		w.lo[who] = w.lastID("loadouts", "loadoutId")
	}
	for _, g := range []int64{w.merged, w.withdrawn} {
		var reg int64
		if err := w.db.QueryRow(`SELECT userGearRegistrationId FROM user_gear_registrations WHERE gearId = ?`, g).Scan(&reg); err != nil {
			t.Fatal(err)
		}
		w.must(w.req("A", http.MethodPut, fmt.Sprintf("/api/v1/loadout/%d/item/insert", w.lo["A"]), map[string]any{"usergear_registration_id": reg}), http.StatusCreated)
		w.closedRegs = append(w.closedRegs, reg)
	}

	// The two closures, by the real routes.
	w.must(w.review("D", "merge", w.merged, map[string]any{"gear_id": w.target}), http.StatusOK)
	w.must(w.contrib("A", w.withdrawn, "replace", map[string]any{"gear_id": w.target}), http.StatusOK)
	for _, g := range []int64{w.merged, w.withdrawn} {
		if w.count(`gear WHERE gearId = ?`, g) != 0 || w.count(`gear_contribution_closures WHERE sourceGearId = ?`, g) != 1 {
			t.Fatalf("fixture: gear %d must be a closure and no gear row", g)
		}
	}
	for _, m := range []int64{w.mergedMaker, w.withdrawnMaker} {
		if w.count(`manufacture WHERE manufactureId = ?`, m) != 0 {
			t.Fatalf("fixture: the unused pending maker %d must go with its closed contribution (ADR-005 D-4 step 6)", m)
		}
	}
	if w.count(`gear_contribution_closures WHERE outcome = 'merged'`) != 1 || w.count(`gear_contribution_closures WHERE outcome = 'withdrawn'`) != 1 {
		t.Fatal("fixture: want one merged and one withdrawn closure")
	}

	// Every caller has a registration of the target, so every list has something to show.
	for _, who := range []string{"A", "B", "C"} {
		if who != "A" { // A's registrations were repointed to the target by the closures
			w.must(w.req(who, http.MethodPut, "/api/v1/usergear/insert", map[string]any{"usergear_gear_id": w.target}), http.StatusOK)
		}
		var reg int64
		if err := w.db.QueryRow(`SELECT MAX(userGearRegistrationId) FROM user_gear_registrations WHERE userId = ?`, w.id[who]).Scan(&reg); err != nil {
			t.Fatal(err)
		}
		w.reg[who] = reg
		if who != "A" { // one item of the target in each other caller's loadout, so their reads and writes have a gear to report
			w.must(w.req(who, http.MethodPut, fmt.Sprintf("/api/v1/loadout/%d/item/insert", w.lo[who]), map[string]any{"usergear_registration_id": reg}), http.StatusCreated)
		}
	}
	// Gear each caller may still edit as a contributor: A's waiting contribution, and a private item for B and C.
	w.edit["A"] = w.waiting
	w.edit["B"] = w.private("B", "t14-edit-b")
	w.edit["C"] = w.private("C", "t14-edit-c")
	w.names = []string{t14MergedName, t14WithdrawnName, "Mx" + t14MergedName, "Mx" + t14WithdrawnName}
	return w
}

// route builds the method and path of a route key, naming each placeholder's value.
func t14Route(route string, subs ...any) (method, path string) {
	method, path, _ = strings.Cut(route, " ")
	for i := 0; i+1 < len(subs); i += 2 {
		path = strings.Replace(path, subs[i].(string), fmt.Sprint(subs[i+1]), 1)
	}
	return method, path
}

func (w *t14) send(who, route string, body any, subs ...any) *httptest.ResponseRecorder {
	w.t.Helper()
	method, path := t14Route(route, subs...)
	return w.req(who, method, path, body)
}

// The classification covers exactly the routes newRouter registers.
func TestNewRouter_T_D14_EveryRouteIsClassified(t *testing.T) {
	w := newREWorld(t)
	registered := map[string]bool{}
	for _, r := range w.router.Routes() {
		key := r.Method + " " + r.Path
		registered[key] = true
		if _, ok := t14Classes[key]; !ok {
			t.Errorf("route %q is not classified in t14Classes: decide whether it takes or returns gear or makers and add it to the closed-ID sweep", key)
		}
	}
	var stale []string
	for key := range t14Classes {
		if !registered[key] {
			stale = append(stale, key)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Errorf("t14Classes lists routes newRouter does not register: %v", stale)
	}
}

// id and maker routes: the closed ID answers as an unknown ID.
func TestNewRouter_T_D14_ClosedIDsAnswerLikeAnUnknownIDOnEveryIDRoute(t *testing.T) {
	w := newT14(t)
	const unknown = 987654
	type spec struct {
		route string
		build func(who string, id int64) (body any, subs []any)
	}
	own := func(who string) []any { return []any{":loadout", w.lo[who]} }
	gearPath := func(id int64) []any { return []any{":gear", id} }
	idSpecs := []spec{
		{"GET /api/v1/gear/:gear/get", func(who string, id int64) (any, []any) { return nil, gearPath(id) }},
		{"POST /api/v1/gear/:gear/update", func(who string, id int64) (any, []any) { return map[string]any{"gear_name": "t14-x"}, gearPath(id) }},
		{"DELETE /api/v1/gear/:gear/delete", func(who string, id int64) (any, []any) { return nil, gearPath(id) }},
		{"PUT /api/v1/usergear/insert", func(who string, id int64) (any, []any) { return map[string]any{"usergear_gear_id": id}, nil }},
		{"PUT /api/v1/loadout/:loadout/item/insert", func(who string, id int64) (any, []any) { return map[string]any{"gear_id": id}, own(who) }},
		{"POST /api/v1/contribution/:gear/update", func(who string, id int64) (any, []any) { return map[string]any{"gear_name": "t14-x"}, gearPath(id) }},
		{"POST /api/v1/contribution/:gear/submit", func(who string, id int64) (any, []any) { return nil, gearPath(id) }},
		{"POST /api/v1/contribution/:gear/replace", func(who string, id int64) (any, []any) { return map[string]any{"gear_id": w.target}, gearPath(id) }},
		{"POST /api/v1/contribution/review/:gear/approve", func(who string, id int64) (any, []any) { return nil, gearPath(id) }},
		{"POST /api/v1/contribution/review/:gear/decline", func(who string, id int64) (any, []any) { return map[string]any{"reason": "t14"}, gearPath(id) }},
		{"POST /api/v1/contribution/review/:gear/merge", func(who string, id int64) (any, []any) { return map[string]any{"gear_id": w.target}, gearPath(id) }},
		// The closed ID as the target of a replace of A's waiting contribution, and of an admin's merge of it.
		{"POST /api/v1/contribution/:gear/replace", func(who string, id int64) (any, []any) { return map[string]any{"gear_id": id}, gearPath(w.waiting) }},
		{"POST /api/v1/contribution/review/:gear/merge", func(who string, id int64) (any, []any) { return map[string]any{"gear_id": id}, gearPath(w.waiting) }},
	}
	makerSpecs := []spec{
		{"GET /api/v1/manufacture/:manufacture/get", func(who string, id int64) (any, []any) { return nil, []any{":manufacture", id} }},
		{"POST /api/v1/manufacture/:manufacture/update", func(who string, id int64) (any, []any) {
			return map[string]any{"manufacture_name": "t14-x"}, []any{":manufacture", id}
		}},
		{"DELETE /api/v1/manufacture/:manufacture/delete", func(who string, id int64) (any, []any) { return nil, []any{":manufacture", id} }},
		{"POST /api/v1/manufacture/:manufacture/archive", func(who string, id int64) (any, []any) { return nil, []any{":manufacture", id} }},
		{"PUT /api/v1/usergear/new-gear", func(who string, id int64) (any, []any) {
			return map[string]any{"gear_name": "t14-new", "manufacture_id": id, "gear_category_id": 1, "catalog_state": "private"}, nil
		}},
		{"PUT /api/v1/gear/insert", func(who string, id int64) (any, []any) {
			return map[string]any{"gear_top_category_id": 1, "gear_category_id": 1, "gear_manufacture_id": id, "gear_name": "t14-new"}, nil
		}},
		// The removed maker as the new maker of gear that exists: the admin's update of approved gear
		// (gear_manufacture_id) and a contributor's update of their own editable gear (manufacture_id).
		{"POST /api/v1/gear/:gear/update", func(who string, id int64) (any, []any) {
			return map[string]any{"gear_manufacture_id": id}, gearPath(w.target)
		}},
		{"POST /api/v1/contribution/:gear/update", func(who string, id int64) (any, []any) {
			return map[string]any{"manufacture_id": id}, gearPath(w.edit[who])
		}},
	}

	// The fixed 409 of a closed contribution, from an approved one, for the contributor's own routes on the merged ID.
	closed409 := map[string]string{}
	for _, op := range []string{"update", "submit", "replace"} {
		r := w.send("A", "POST /api/v1/contribution/:gear/"+op, w.contribBody(op), ":gear", w.approvedOwn)
		if r.Code != http.StatusConflict {
			t.Fatalf("fixture: A's %s of an approved contribution = %d %s, want 409", op, r.Code, r.Body.String())
		}
		closed409[op] = r.Body.String()
	}

	exercised := map[string]bool{}
	before := w.dump()
	check := func(what string, who string, s spec, id int64, want func(sp spec) (code int, body string, ok bool)) {
		t.Helper()
		exercised[s.route] = true
		body, subs := s.build(who, id)
		got := w.send(who, s.route, body, subs...)
		ubody, usubs := s.build(who, unknown)
		ref := w.send(who, s.route, ubody, usubs...)
		if want != nil {
			if code, b, ok := want(s); ok {
				if got.Code != code || got.Body.String() != b {
					t.Errorf("%s as %s = %d %s, want %d %s", what, who, got.Code, got.Body.String(), code, b)
				}
				return
			}
		}
		if got.Code != ref.Code || normalizeEcho(s.route, id, got.Body.String()) != normalizeEcho(s.route, unknown, ref.Body.String()) {
			t.Errorf("%s as %s = %d %s, want the answer for an unknown ID: %d %s", what, who, got.Code, got.Body.String(), ref.Code, ref.Body.String())
		}
	}

	for _, who := range []string{"A", "B", "C"} {
		for _, s := range idSpecs {
			for outcome, id := range map[string]int64{"merged": w.merged, "withdrawn": w.withdrawn} {
				what := fmt.Sprintf("%s on the %s ID", s.route, outcome)
				var want func(spec) (int, string, bool)
				// The contributor's own edit, send and replace of the merged contribution: the fixed 409
				// (BR-034 AC-4), only where the closed ID is the contribution itself, not a target.
				if who == "A" && outcome == "merged" && strings.HasPrefix(s.route, "POST /api/v1/contribution/:gear/") && !strings.Contains(s.route, "review") {
					_, subs := s.build(who, id)
					if subs[1] == id {
						op := strings.TrimPrefix(s.route, "POST /api/v1/contribution/:gear/")
						want = func(spec) (int, string, bool) { return http.StatusConflict, closed409[op], true }
					}
				}
				check(what, who, s, id, want)
			}
		}
		for _, s := range makerSpecs {
			for outcome, id := range map[string]int64{"merged": w.mergedMaker, "withdrawn": w.withdrawnMaker} {
				check(fmt.Sprintf("%s on the %s contribution's removed maker", s.route, outcome), who, s, id, nil)
			}
		}
	}
	w.expectUnchanged("the closed-ID sweep", before)

	for route, class := range t14Classes {
		if (class == "id" || class == "maker") && !exercised[route] {
			t.Errorf("route %s is classified %s and was not swept", route, class)
		}
	}
}

// data routes: no response carries the closed gear's name or its removed maker's name.
func TestNewRouter_T_D14_NoDataRouteCarriesAClosedContribution(t *testing.T) {
	w := newT14(t)
	exercised := map[string]bool{}
	// contributorList is the one place a closed name is by design: the contributor's own list of a merged contribution.
	allowedFor := func(who, route string) []string {
		if who == "A" && route == "GET /api/v1/contribution/list" {
			return []string{t14MergedName}
		}
		return nil
	}
	sweep := func(who, route string, subs ...any) {
		t.Helper()
		exercised[route] = true
		method, path := t14Route(route, subs...)
		switch route {
		case "GET /api/v1/gear/list", "GET /api/v1/manufacture/list", "GET /api/v1/category/list", "GET /api/v1/topCategory/list":
			path += "?limit=100"
		case "GET /api/v1/gear/search":
			path += "?limit=100&searchType=contains&searchString=t14"
		}
		r := w.req(who, method, path, nil)
		if r.Code >= 500 || (r.Code >= 400 && who != "" && route != "GET /api/v1/contribution/review/list") {
			t.Errorf("%s as %s = %d %s", route, who, r.Code, r.Body.String())
		}
		body := r.Body.String()
		for _, name := range w.names {
			if strings.Contains(body, name) && !containsString(allowedFor(who, route), name) {
				t.Errorf("%s as %s carries the closed contribution's %q: %s", route, who, name, body)
			}
		}
		if who == "A" && route == "GET /api/v1/contribution/list" {
			if !strings.Contains(body, t14MergedName) || strings.Contains(body, t14WithdrawnName) {
				t.Errorf("A's contribution list = %s, want the merged contribution listed and the withdrawn one not (BR-034 AC-1)", body)
			}
		}
	}

	for _, who := range []string{"A", "B", "C"} {
		for _, route := range []string{"GET /api/v1/gear/list", "GET /api/v1/gear/search", "GET /api/v1/manufacture/list", "GET /api/v1/category/list",
			"GET /api/v1/topCategory/list", "GET /api/v1/loadout/list", "GET /api/v1/contribution/list", "GET /api/v1/contribution/review/list"} {
			sweep(who, route)
		}
		sweep(who, "GET /api/v1/usergear/:user/list", ":user", w.id[who])
		sweep(who, "GET /api/v1/usergear/registration/:usergear/get", ":usergear", w.reg[who])
		sweep(who, "GET /api/v1/container/:container/list", ":container", w.reg[who])
		sweep(who, "GET /api/v1/loadout/:loadout/get", ":loadout", w.lo[who])
		sweep(who, "GET /api/v1/loadout/:loadout/full", ":loadout", w.lo[who])
		sweep(who, "GET /api/v1/loadout/:loadout/item/list", ":loadout", w.lo[who])
	}
	// The public routes, anonymously and as every caller.
	for _, who := range []string{"", "A", "B", "C"} {
		sweep(who, "GET /api/v1/public/loadout/:slug", ":slug", t14Slug)
		sweep(who, "GET /api/v1/public/loadout/:slug/items", ":slug", t14Slug)
	}
	// The copy response, as each caller on their own nonempty loadout. A's items
	// are the registrations the merge and the replace repointed to the target;
	// B's and C's are their own registrations of the target. A copy names what
	// it leaves out, which must be nothing (every item has a live registration
	// of approved gear), carries no closed name, and reports and creates as many
	// items as its source holds, each named by the target.
	copied := map[string]bool{}
	for _, who := range []string{"A", "B", "C"} {
		var source int
		if err := w.db.QueryRow(`SELECT COUNT(*) FROM loadout_items WHERE loadoutId = ?`, w.lo[who]).Scan(&source); err != nil || source == 0 {
			t.Fatalf("fixture: %s's loadout holds %d items (%v), want a nonempty source", who, source, err)
		}
		rec := w.send(who, "POST /api/v1/loadout/:loadout/copy", map[string]any{"loadout_name": "t14-copy-" + who, "copy_places": true, "copy_notes_and_goal": true}, ":loadout", w.lo[who])
		exercised["POST /api/v1/loadout/:loadout/copy"] = true
		copied[who] = true
		w.must(rec, http.StatusCreated)
		body := rec.Body.String()
		var res struct {
			Loadout struct {
				ID        int64  `json:"loadout_id"`
				UserID    int64  `json:"user_id"`
				Name      string `json:"loadout_name"`
				ItemCount int    `json:"item_count"`
			} `json:"loadout"`
			LeftOut []json.RawMessage `json:"left_out"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("%s's copy reply = %s (%v)", who, body, err)
		}
		if res.Loadout.UserID != w.id[who] || res.Loadout.Name != "t14-copy-"+who || res.Loadout.ID == w.lo[who] || res.Loadout.ItemCount != source {
			t.Errorf("%s's copy = %+v, want a new loadout of %s named t14-copy-%s with %d items", who, res.Loadout, who, who, source)
		}
		if res.LeftOut == nil || len(res.LeftOut) != 0 {
			t.Errorf("%s's copy leaves out %s, want an empty list: every item follows the target", who, body)
		}
		for _, name := range w.names {
			if strings.Contains(body, name) {
				t.Errorf("%s's copy response carries the closed contribution's %q: %s", who, name, body)
			}
		}
		items := w.must(w.req(who, http.MethodGet, fmt.Sprintf("/api/v1/loadout/%d/item/list", res.Loadout.ID), nil), http.StatusOK).Body.String()
		if n := strings.Count(items, `"gear_name": "re-approved"`) + strings.Count(items, `"gear_name":"re-approved"`); n != source {
			t.Errorf("%s's copied items name the target %d times, want %d: %s", who, n, source, items)
		}
		for _, name := range w.names {
			if strings.Contains(items, name) {
				t.Errorf("%s's copied items carry the closed contribution's %q: %s", who, name, items)
			}
		}
	}
	if len(copied) != 3 {
		t.Errorf("the copy response was read as %v, want A, B and C", copied)
	}

	// The data the sweep reads is not empty: the public list shows A's two items under the target's name.
	pub := w.req("", http.MethodGet, "/api/v1/public/loadout/"+t14Slug+"/items", nil)
	if n := strings.Count(pub.Body.String(), "re-approved"); n != 2 {
		t.Errorf("the public items name the target %d times, want 2: %s", n, pub.Body.String())
	}

	for route, class := range t14Classes {
		if class == "data" && !exercised[route] {
			t.Errorf("route %s is classified data and was not swept", route)
		}
	}
}

// normalizeEcho masks the one echo this suite knows of: the maker read's 404
// body (pkg/api/manufacture.go) repeats the path parameter under the key
// "gearId", so {"error":"No results","gearId":"<requested ID>"} differs between
// any two requested IDs by the caller's own input. Only that route's body and
// only the exact requested ID are masked; no other field or route is touched.
func normalizeEcho(route string, requested int64, body string) string {
	if route != "GET /api/v1/manufacture/:manufacture/get" {
		return body
	}
	re := regexp.MustCompile(`("gearId":\s*)"` + regexp.QuoteMeta(fmt.Sprint(requested)) + `"`)
	return re.ReplaceAllString(body, `${1}"<requested>"`)
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// The approved public name, through newRouter: after a merge or a replace, an
// item of the owner's public loadout is listed under the approved gear's name,
// never under the name of the contribution it was made for, whether the item
// follows a registration or is the snapshot of a deleted one (ADR-005 D-2 and
// D-4 step 5; OC-002 G-4 and G-5). The owner keeps reading their own snapshot
// (BR-030 AC-1). One request chain: contribute, register again, put both in the
// public loadout, delete one registration, close the contribution, read.
func TestNewRouter_PublicItemNameAfterAMergeOrReplaceIsTheApprovedName(t *testing.T) {
	for _, outcome := range []string{"merged", "withdrawn"} {
		t.Run(outcome, func(t *testing.T) {
			w := newREWorld(t)
			name := "mx-pub-" + outcome
			x, reg := w.contribute(name)
			w.must(w.req("A", http.MethodPut, "/api/v1/usergear/insert", map[string]any{"usergear_gear_id": x}), http.StatusOK)
			second := w.lastID("user_gear_registrations", "userGearRegistrationId")
			if second == reg {
				t.Fatal("fixture: the second registration of the same gear was not created")
			}
			w.exec(`INSERT INTO loadouts (userId, loadoutName, loadoutDescription, loadoutIsPublic, loadoutSlug) VALUES (?, 'pub', '', 1, 'mx-pub')`, w.id["A"])
			lo := w.lastID("loadouts", "loadoutId")
			itemsPath := fmt.Sprintf("/api/v1/loadout/%d/item/insert", lo)
			w.must(w.req("A", http.MethodPut, itemsPath, map[string]any{"usergear_registration_id": reg}), http.StatusCreated)
			w.must(w.req("A", http.MethodPut, itemsPath, map[string]any{"usergear_registration_id": second}), http.StatusCreated)
			// The second registration is deleted: its item keeps a snapshot that names the contribution.
			w.must(w.req("A", http.MethodDelete, fmt.Sprintf("/api/v1/usergear/registration/%d/delete", second), nil), http.StatusOK)

			publicNames := func() []string {
				var items []struct {
					Name string `json:"gear_name"`
				}
				rec := w.must(w.req("", http.MethodGet, "/api/v1/public/loadout/mx-pub/items", nil), http.StatusOK)
				if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
					t.Fatalf("public items = %s (%v)", rec.Body.String(), err)
				}
				var out []string
				for _, it := range items {
					out = append(out, it.Name)
				}
				return out
			}
			ownerNames := func() []string {
				var items []struct {
					Name string `json:"gear_name"`
				}
				rec := w.must(w.req("A", http.MethodGet, fmt.Sprintf("/api/v1/loadout/%d/item/list", lo), nil), http.StatusOK)
				if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
					t.Fatalf("owner items = %s (%v)", rec.Body.String(), err)
				}
				var out []string
				for _, it := range items {
					out = append(out, it.Name)
				}
				return out
			}
			if got := publicNames(); len(got) != 0 {
				t.Fatalf("before the close, the public list shows %v, want nothing (hidden gear)", got)
			}
			if got := ownerNames(); len(got) != 2 || got[0] != name || got[1] != name {
				t.Fatalf("before the close, the owner reads %v, want the contribution's name twice", got)
			}

			if outcome == "merged" {
				w.must(w.review("D", "merge", x, map[string]any{"gear_id": w.target}), http.StatusOK)
			} else {
				w.must(w.contrib("A", x, "replace", map[string]any{"gear_id": w.target}), http.StatusOK)
			}

			got := publicNames()
			if len(got) != 2 || got[0] != "re-approved" || got[1] != "re-approved" {
				t.Errorf("after the close, the public list shows %v, want the approved gear's name twice and never %q", got, name)
			}
			rec := w.req("", http.MethodGet, "/api/v1/public/loadout/mx-pub/items", nil)
			if strings.Contains(rec.Body.String(), name) {
				t.Errorf("the public list carries the contribution's name: %s", rec.Body.String())
			}
			// The owner's own record: the live item follows the target, the snapshot keeps its name.
			owner := ownerNames()
			sort.Strings(owner)
			if len(owner) != 2 || owner[0] != name || owner[1] != "re-approved" {
				t.Errorf("after the close, the owner reads %v, want the snapshot %q and the approved gear's name", owner, name)
			}
		})
	}
}

// The removed maker as the new maker of gear that exists, on the two edit
// routes (OC-002 G-2, G-3): the admin's update of approved gear
// (gear_manufacture_id) and a contributor's update of their own editable gear
// (manufacture_id; A's waiting contribution, a private item for B and C). Each
// answers exactly as it answers a maker that never existed (the status and
// body of the unknown control, stated here so that two equal accidents cannot
// pass), writes nothing, and a live maker is accepted by the same request, so
// the refusal is the maker's and not the route's.
func TestNewRouter_T_D14_RemovedMakerAsTheEditTargetOfExistingGear(t *testing.T) {
	w := newT14(t)
	const unknown = 987654
	live := w.newMaker("t14-live-edit-maker")
	before := w.dump()

	for _, removed := range []int64{w.mergedMaker, w.withdrawnMaker} {
		// Admin update of approved gear: 400 for a maker that does not exist, 403 for everyone else.
		want := w.send("C", "POST /api/v1/gear/:gear/update", map[string]any{"gear_manufacture_id": unknown}, ":gear", w.target)
		if want.Code != http.StatusBadRequest {
			t.Fatalf("control: the admin update naming an unknown maker = %d %s, want 400", want.Code, want.Body.String())
		}
		got := w.send("C", "POST /api/v1/gear/:gear/update", map[string]any{"gear_manufacture_id": removed}, ":gear", w.target)
		if got.Code != want.Code || got.Body.String() != want.Body.String() {
			t.Errorf("admin update naming the removed maker %d = %d %s, want the unknown maker's %d %s", removed, got.Code, got.Body.String(), want.Code, want.Body.String())
		}
		for _, who := range []string{"A", "B"} {
			got := w.send(who, "POST /api/v1/gear/:gear/update", map[string]any{"gear_manufacture_id": removed}, ":gear", w.target)
			ctl := w.send(who, "POST /api/v1/gear/:gear/update", map[string]any{"gear_manufacture_id": unknown}, ":gear", w.target)
			if got.Code != http.StatusForbidden || got.Code != ctl.Code || got.Body.String() != ctl.Body.String() {
				t.Errorf("%s's admin update naming the removed maker = %d %s, want the same 403 as for an unknown maker (%d %s)", who, got.Code, got.Body.String(), ctl.Code, ctl.Body.String())
			}
		}
		// Contributor update of the caller's own editable gear: the maker is not found.
		for _, who := range []string{"A", "B", "C"} {
			ctl := w.send(who, "POST /api/v1/contribution/:gear/update", map[string]any{"manufacture_id": unknown}, ":gear", w.edit[who])
			if ctl.Code != http.StatusNotFound {
				t.Fatalf("control: %s's update naming an unknown maker = %d %s, want 404", who, ctl.Code, ctl.Body.String())
			}
			got := w.send(who, "POST /api/v1/contribution/:gear/update", map[string]any{"manufacture_id": removed}, ":gear", w.edit[who])
			if got.Code != ctl.Code || got.Body.String() != ctl.Body.String() {
				t.Errorf("%s's update naming the removed maker %d = %d %s, want the unknown maker's %d %s", who, removed, got.Code, got.Body.String(), ctl.Code, ctl.Body.String())
			}
		}
	}
	w.expectUnchanged("the refused edits", before)

	// The same requests with a live maker are accepted, and the maker is stored.
	w.must(w.send("C", "POST /api/v1/gear/:gear/update", map[string]any{"gear_manufacture_id": live}, ":gear", w.target), http.StatusOK)
	for _, who := range []string{"A", "B", "C"} {
		w.must(w.send(who, "POST /api/v1/contribution/:gear/update", map[string]any{"manufacture_id": live}, ":gear", w.edit[who]), http.StatusOK)
	}
	for name, g := range map[string]int64{"target": w.target, "A": w.edit["A"], "B": w.edit["B"], "C": w.edit["C"]} {
		var maker int64
		if err := w.db.QueryRow(`SELECT gearManufactureId FROM gear WHERE gearId = ?`, g).Scan(&maker); err != nil || maker != live {
			t.Errorf("the live maker was not stored on %s's gear: %d (%v)", name, maker, err)
		}
	}
}

// The actual maker filters of the lists: manufacturer on the Catalog list,
// manufacture on the maker list and on the registration list. A removed maker
// filters to nothing, with the count of an unknown maker, and the same filter
// on a live maker returns exactly its match and excludes the seeded controls,
// so a filter that is ignored cannot pass.
func TestNewRouter_T_D14_MakerFiltersOfTheListsAnswerLikeAnUnknownMaker(t *testing.T) {
	w := newT14(t)
	const unknown = 987654
	live := w.newMaker("t14-live-filter-maker")
	liveGear := w.adminGear("t14-live-filter-gear", mxRefs{1, 1, live})
	for _, who := range []string{"A", "B", "C"} {
		w.must(w.req(who, http.MethodPut, "/api/v1/usergear/insert", map[string]any{"usergear_gear_id": liveGear}), http.StatusOK)
	}

	filters := []struct {
		route, param, idKey string
		want                int64 // the one item a filter on the live maker returns
	}{
		{"GET /api/v1/gear/list", "manufacturer", "gear_id", liveGear},
		{"GET /api/v1/manufacture/list", "manufacture", "manufacture_id", live},
		{"GET /api/v1/usergear/:user/list", "manufacture", "usergear_gear_id", liveGear},
	}
	read := func(who string, f struct {
		route, param, idKey string
		want                int64
	}, filter string) (*mxListPayload, string) {
		t.Helper()
		method, path := t14Route(f.route, ":user", w.id[who])
		path += "?limit=100"
		if filter != "" {
			path += "&" + f.param + "=" + filter
		}
		rec := w.req(who, method, path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s as %s with %q = %d %s", f.route, who, filter, rec.Code, rec.Body.String())
		}
		var p mxListPayload
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return &p, rec.Body.String()
	}

	for _, who := range []string{"A", "B", "C"} {
		for _, f := range filters {
			// The seeded controls exist: the unfiltered list has more than the match.
			all, _ := read(who, f, "")
			if all.Total < 2 || len(all.Items) < 2 {
				t.Fatalf("%s as %s: the unfiltered list has %d items of %d, want the seeded controls too", f.route, who, len(all.Items), all.Total)
			}
			// The live maker: exactly its match, the count of that match.
			pos, _ := read(who, f, fmt.Sprint(live))
			if ids := idsOf(pos.Items, f.idKey); pos.Total != 1 || len(ids) != 1 || ids[0] != f.want {
				t.Errorf("%s as %s filtered to the live maker = %v of %d, want exactly [%d]", f.route, who, idsOf(pos.Items, f.idKey), pos.Total, f.want)
			}
			// The unknown control, then each removed maker: nothing, with the unknown's exact answer.
			ctl, ctlBody := read(who, f, fmt.Sprint(unknown))
			if ctl.Total != 0 || len(ctl.Items) != 0 {
				t.Errorf("%s as %s filtered to an unknown maker = %d items of %d, want none", f.route, who, len(ctl.Items), ctl.Total)
			}
			for _, removed := range []int64{w.mergedMaker, w.withdrawnMaker} {
				got, body := read(who, f, fmt.Sprint(removed))
				if got.Total != 0 || len(got.Items) != 0 || body != ctlBody {
					t.Errorf("%s as %s filtered to the removed maker %d = %d items of %d %s, want the unknown maker's answer %s", f.route, who, removed, len(got.Items), got.Total, body, ctlBody)
				}
			}
		}
	}
}

// The four loadout writes that return a LoadoutItem or a LoadoutPlace carry
// the live gear. The contributor's registrations were repointed to the
// approved target by the closures; after them, every caller's item update,
// bag insert, bag update and bag order names the target and none of the closed
// names. The category is made container-capable by a fixture so that the bag
// routes can be called.
func TestNewRouter_T_D14_LoadoutWriteResponsesCarryTheApprovedGearNotAClosedOne(t *testing.T) {
	w := newT14(t)
	w.exec(`UPDATE gear_category SET categoryIsContainer = 1 WHERE categoryId = 1`)
	exercised := map[string]bool{}

	check := func(who, route string, rec *httptest.ResponseRecorder, want int, named int, subs ...any) {
		t.Helper()
		exercised[route] = true
		body := rec.Body.String()
		if rec.Code != want {
			t.Fatalf("%s as %s = %d %s, want %d", route, who, rec.Code, body, want)
		}
		for _, name := range w.names {
			if strings.Contains(body, name) {
				t.Errorf("%s as %s carries the closed contribution's %q: %s", route, who, name, body)
			}
		}
		if n := strings.Count(body, `"gear_name":"re-approved"`); n != named {
			t.Errorf("%s as %s names the approved target %d times, want %d: %s", route, who, n, named, body)
		}
	}

	for _, who := range []string{"A", "B", "C"} {
		regs := w.closedRegs
		if who != "A" {
			regs = []int64{w.reg[who]}
		}
		lo := w.lo[who]
		var items []struct {
			ID int64 `json:"loadout_item_id"`
		}
		list := w.must(w.req(who, http.MethodGet, fmt.Sprintf("/api/v1/loadout/%d/item/list", lo), nil), http.StatusOK)
		if err := json.Unmarshal(list.Body.Bytes(), &items); err != nil || len(items) == 0 {
			t.Fatalf("%s's items = %s (%v)", who, list.Body.String(), err)
		}
		for _, it := range items {
			rec := w.send(who, "POST /api/v1/loadout/:loadout/item/:item/update", map[string]any{"quantity": 2, "notes": "t14"}, ":loadout", lo, ":item", it.ID)
			check(who, "POST /api/v1/loadout/:loadout/item/:item/update", rec, http.StatusOK, 1)
		}

		var bags []int64
		for _, reg := range regs {
			rec := w.send(who, "PUT /api/v1/loadout/:loadout/place/insert", map[string]any{"place_kind": "bag", "usergear_registration_id": reg}, ":loadout", lo)
			check(who, "PUT /api/v1/loadout/:loadout/place/insert", rec, http.StatusCreated, 1)
			var p struct {
				ID int64 `json:"place_id"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || p.ID == 0 {
				t.Fatalf("bag insert reply = %s (%v)", rec.Body.String(), err)
			}
			bags = append(bags, p.ID)
		}
		for i, bag := range bags {
			parent := any(nil)
			if i > 0 {
				parent = bags[0]
			}
			rec := w.send(who, "POST /api/v1/loadout/:loadout/place/:place/update", map[string]any{"parent_place_id": parent}, ":loadout", lo, ":place", bag)
			check(who, "POST /api/v1/loadout/:loadout/place/:place/update", rec, http.StatusOK, 1)
		}
		order := make([]int64, len(bags))
		for i, b := range bags {
			order[len(bags)-1-i] = b
		}
		rec := w.send(who, "POST /api/v1/loadout/:loadout/place/order", map[string]any{"place_ids": order}, ":loadout", lo)
		check(who, "POST /api/v1/loadout/:loadout/place/order", rec, http.StatusOK, len(bags))
	}

	for route, class := range t14Classes {
		if class == "response" && !exercised[route] {
			t.Errorf("route %s is classified response and was not exercised", route)
		}
	}
}
