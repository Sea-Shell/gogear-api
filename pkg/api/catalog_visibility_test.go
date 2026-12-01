package endpoints

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"
)

// OC-002 for the ordinary catalog, maker, registration, loadout and public
// reads and the references they accept (ADR-005 D-2). The hidden state is
// seeded by SQL, because the routes that create it (contribution, private
// item, review) are not part of this slice; what is under test is that every
// ordinary read and reference applies the rule to such rows. They run through
// the real JWT middleware and the route registration main uses.

const (
	hiddenWaitingName   = "zz-waiting-hoody"
	hiddenPrivateName   = "zz-private-trailmix"
	hiddenDeclinedName  = "zz-declined-jacket"
	hiddenBWaitingName  = "zz-b-waiting-pack"
	hiddenAdminName     = "zz-admin-waiting-tarp"
	hiddenWaitingMaker  = "ZzWaitingMaker"
	hiddenPrivateMaker  = "ZzPrivateMaker"
	hiddenBMaker        = "ZzBMaker"
	hiddenDeclineReason = "zz-reason-duplicate"
)

// visWorld is one database with approved gear and, per user, gear that only
// that user may see. Users: a (owner of most hidden rows), b (another user),
// c (an admin). Gear IDs ascend in the order below.
type visWorld struct {
	env              *authzEnv
	a, b, c          int64
	tokA, tokB, tokC string

	approved, approved2                  int64 // catalog gear
	waiting, private, declined           int64 // a's gear
	bWaiting, adminWaiting               int64 // b's and c's own waiting gear
	makerWaiting, makerPrivate, makerOfB int64 // pending makers of a, a and b
}

func (e *authzEnv) seedVisGear(name string, weight int64, creator any, state string, round int, reason any, maker int64) int64 {
	e.T.Helper()
	res, err := e.DB.Exec(
		`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight,
		                   gearCreatorUserId, gearCatalogState, gearReviewRound, gearStateReason)
		 VALUES (1, 1, ?, ?, ?, ?, ?, ?, ?)`, maker, name, weight, creator, state, round, reason)
	if err != nil {
		e.T.Fatalf("seed gear %s: %v", name, err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (e *authzEnv) seedPendingMaker(name string, creator int64) int64 {
	e.T.Helper()
	res, err := e.DB.Exec(
		`INSERT INTO manufacture (manufactureName, manufactureCreatorUserId, manufactureState) VALUES (?, ?, 'pending')`, name, creator)
	if err != nil {
		e.T.Fatalf("seed pending maker %s: %v", name, err)
	}
	id, _ := res.LastInsertId()
	return id
}

// newVisWorldApprovedOnly seeds users and the two approved gear only.
func newVisWorldApprovedOnly(t *testing.T) *visWorld {
	t.Helper()
	env := newAuthzEnv(t)
	w := &visWorld{env: env}
	w.a = env.SeedUser("ann", "ann@example.com", false)
	w.b = env.SeedUser("ben", "ben@example.com", false)
	w.c = env.SeedUser("root", "root@example.com", true)
	w.tokA, w.tokB, w.tokC = env.Token(w.a, false), env.Token(w.b, false), env.Token(w.c, true)
	w.approved = env.seedVisGear("zz-approved-tent", 500, nil, "approved", 0, nil, 1)
	w.approved2 = env.seedVisGear("zz-approved-stove", 200, nil, "approved", 0, nil, 1)
	return w
}

// addHiddenOfA, addHiddenOfB and addHiddenOfC seed the rows only that user
// may see (and, for a and b, their pending makers).
func (w *visWorld) addHiddenOfA() {
	e := w.env
	w.makerWaiting = e.seedPendingMaker(hiddenWaitingMaker, w.a)
	w.makerPrivate = e.seedPendingMaker(hiddenPrivateMaker, w.a)
	w.waiting = e.seedVisGear(hiddenWaitingName, 300, w.a, "waiting", 1, nil, w.makerWaiting)
	w.private = e.seedVisGear(hiddenPrivateName, 120, w.a, "private", 0, nil, w.makerPrivate)
	w.declined = e.seedVisGear(hiddenDeclinedName, 80, w.a, "not_approved", 1, hiddenDeclineReason, 1)
}

func (w *visWorld) addHiddenOfB() {
	w.makerOfB = w.env.seedPendingMaker(hiddenBMaker, w.b)
	w.bWaiting = w.env.seedVisGear(hiddenBWaitingName, 90, w.b, "waiting", 1, nil, w.makerOfB)
}

func (w *visWorld) addHiddenOfC() {
	w.adminWaiting = w.env.seedVisGear(hiddenAdminName, 70, w.c, "waiting", 1, nil, 1)
}

func newVisWorld(t *testing.T) *visWorld {
	w := newVisWorldApprovedOnly(t)
	w.addHiddenOfA()
	w.addHiddenOfB()
	w.addHiddenOfC()
	return w
}

func (w *visWorld) get(tok, path string) (int, string) {
	w.env.T.Helper()
	r := w.env.Do(http.MethodGet, path, tok, nil)
	return r.Code, r.Body.String()
}

// listNames returns gear_name of every item of a paged gear list, in order.
func (w *visWorld) listNames(tok, path string) (names []string, total int) {
	w.env.T.Helper()
	var payload struct {
		Total int `json:"total_item_count"`
		Items []struct {
			Name string `json:"gear_name"`
		} `json:"items"`
	}
	r := w.env.Do(http.MethodGet, path, tok, nil)
	expectStatus(w.env.T, r, http.StatusOK)
	decodeJSON(w.env.T, r, &payload)
	for _, it := range payload.Items {
		names = append(names, it.Name)
	}
	return names, payload.Total
}

var allHiddenMarkers = []string{
	hiddenWaitingName, hiddenPrivateName, hiddenDeclinedName, hiddenBWaitingName, hiddenAdminName,
	hiddenWaitingMaker, hiddenPrivateMaker, hiddenBMaker, hiddenDeclineReason,
}

func expectNoMarkers(t *testing.T, what, body string, allowed ...string) {
	t.Helper()
Outer:
	for _, m := range allHiddenMarkers {
		for _, a := range allowed {
			if m == a {
				continue Outer
			}
		}
		if strings.Contains(body, m) {
			t.Fatalf("%s leaks %q:\n%s", what, m, body)
		}
	}
}

// The visibility rule itself, run against every state, caller and the public
// view (ADR-005 D-2; OC-002 G-1).
func TestVisibilityRule_Matrix(t *testing.T) {
	w := newVisWorld(t)
	gears := map[string]int64{
		"approved": w.approved, "waiting": w.waiting, "private": w.private, "declined": w.declined,
		"bWaiting": w.bWaiting, "adminWaiting": w.adminWaiting,
	}
	visibleTo := map[string]map[string]bool{ // caller -> gear -> visible
		"a":      {"approved": true, "waiting": true, "private": true, "declined": true},
		"b":      {"approved": true, "bWaiting": true},
		"admin":  {"approved": true, "adminWaiting": true}, // admin status adds nothing
		"nobody": {"approved": true},
	}
	callers := map[string]int64{"a": w.a, "b": w.b, "admin": w.c, "nobody": 0}
	ctx := t.Context()
	for who, id := range callers {
		for name, gid := range gears {
			got, err := gearVisibleTo(ctx, w.env.DB, gid, id)
			if err != nil {
				t.Fatal(err)
			}
			if want := visibleTo[who][name]; got != want {
				t.Errorf("gearVisibleTo(%s, caller %s) = %v, want %v", name, who, got, want)
			}
		}
	}
	// The public rule is approved only.
	for name, gid := range gears {
		var ok bool
		if err := w.env.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM gear WHERE gearId = ? AND `+gearApprovedSQL("gear")+`)`, gid).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		if want := name == "approved"; ok != want {
			t.Errorf("public rule for %s = %v, want %v", name, ok, want)
		}
	}
	// A gear ID that does not exist is not visible to anyone.
	if ok, err := gearVisibleTo(ctx, w.env.DB, 999999, w.a); err != nil || ok {
		t.Errorf("unknown gear visible = %v, %v", ok, err)
	}
	// Makers: an own pending maker is visible, another user's and an admin's view are not.
	makerVisible := func(maker, caller int64) bool {
		cond, args := makerVisibleSQL("m", caller)
		var ok bool
		if err := w.env.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM manufacture m WHERE m.manufactureId = ? AND `+cond+`)`, append([]any{maker}, args...)...).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for _, tc := range []struct {
		maker  int64
		caller int64
		want   bool
	}{
		{1, w.b, true}, {1, w.a, true},
		{w.makerWaiting, w.a, true}, {w.makerWaiting, w.b, false}, {w.makerWaiting, w.c, false},
		{w.makerPrivate, w.a, true}, {w.makerPrivate, w.b, false}, {w.makerPrivate, w.c, false},
		{w.makerOfB, w.b, true}, {w.makerOfB, w.a, false},
	} {
		if got := makerVisible(tc.maker, tc.caller); got != tc.want {
			t.Errorf("maker %d visible to %d = %v, want %v", tc.maker, tc.caller, got, tc.want)
		}
	}
}

// OC-002 G-2: another user's catalog reads are the same before and after a
// hidden row exists, byte for byte, for every ordinary read; single reads of
// hidden gear and makers are the unknown-ID response.
func TestCatalogReads_HiddenRowsChangeNothingForOthers(t *testing.T) {
	reads := func(w *visWorld) []string {
		return []string{
			"/api/v1/gear/list?limit=100",
			"/api/v1/gear/list?limit=1&page=2",
			"/api/v1/gear/list?category=1&manufacturer=1",
			"/api/v1/gear/search?searchString=zz&searchType=contains&limit=100",
			"/api/v1/gear/search?searchString=zz-&searchType=startswith",
			"/api/v1/manufacture/list?limit=100",
			"/api/v1/manufacture/list?manufacture=1&limit=1",
			fmt.Sprintf("/api/v1/gear/%d/get", w.approved),
			"/api/v1/manufacture/1/get",
			"/api/v1/category/list", "/api/v1/topCategory/list",
		}
	}
	// Each reader sees the rows of the other two users appear; their own are
	// not added, because the reader may see those.
	for _, rd := range []struct {
		name string
		tok  func(*visWorld) string
		add  func(*visWorld)
		// IDs that exist for this reader and are not theirs.
		gear, makers func(*visWorld) []int64
	}{
		{"b", func(w *visWorld) string { return w.tokB },
			func(w *visWorld) { w.addHiddenOfA(); w.addHiddenOfC() },
			func(w *visWorld) []int64 { return []int64{w.waiting, w.private, w.declined, w.adminWaiting} },
			func(w *visWorld) []int64 { return []int64{w.makerWaiting, w.makerPrivate} }},
		{"admin", func(w *visWorld) string { return w.tokC },
			func(w *visWorld) { w.addHiddenOfA(); w.addHiddenOfB() },
			func(w *visWorld) []int64 { return []int64{w.waiting, w.private, w.declined, w.bWaiting} },
			func(w *visWorld) []int64 { return []int64{w.makerWaiting, w.makerPrivate, w.makerOfB} }},
	} {
		t.Run(rd.name, func(t *testing.T) {
			w := newVisWorldApprovedOnly(t)
			tok := rd.tok(w)
			before := map[string]string{}
			for _, p := range reads(w) {
				code, body := w.get(tok, p)
				if code != http.StatusOK {
					t.Fatalf("%s = %d: %s", p, code, body)
				}
				before[p] = body
			}
			rd.add(w)
			for _, p := range reads(w) {
				code, body := w.get(tok, p)
				if code != http.StatusOK {
					t.Fatalf("%s = %d: %s", p, code, body)
				}
				if body != before[p] {
					t.Errorf("%s changed after other users' hidden rows were added:\nbefore: %s\nafter:  %s", p, before[p], body)
				}
				expectNoMarkers(t, p, body)
			}

			// Single reads of hidden gear and makers are the unknown-ID response.
			const unknown = 999999
			wantCode, wantBody := w.get(tok, fmt.Sprintf("/api/v1/gear/%d/get", unknown))
			for _, id := range rd.gear(w) {
				code, body := w.get(tok, fmt.Sprintf("/api/v1/gear/%d/get", id))
				if code != wantCode || body != wantBody {
					t.Errorf("GET gear %d = %d %q, want the unknown-ID response %d %q", id, code, body, wantCode, wantBody)
				}
			}
			wantCode, wantBody = w.get(tok, fmt.Sprintf("/api/v1/manufacture/%d/get", unknown))
			for _, id := range rd.makers(w) {
				code, body := w.get(tok, fmt.Sprintf("/api/v1/manufacture/%d/get", id))
				// The existing unknown-ID response echoes the requested ID;
				// nothing else may differ.
				if norm, wantNorm := strings.ReplaceAll(body, fmt.Sprint(id), "ID"), strings.ReplaceAll(wantBody, fmt.Sprint(unknown), "ID"); code != wantCode || norm != wantNorm {
					t.Errorf("GET maker %d = %d %q, want the unknown-ID response %d %q", id, code, body, wantCode, wantBody)
				}
			}
		})
	}
}

// The owner sees their own gear and makers, with state; nobody else's.
func TestCatalogReads_OwnerSeesOwnWithState(t *testing.T) {
	w := newVisWorld(t)
	names, total := w.listNames(w.tokA, "/api/v1/gear/list?limit=100")
	want := []string{"zz-approved-tent", "zz-approved-stove", hiddenWaitingName, hiddenPrivateName, hiddenDeclinedName}
	if fmt.Sprint(names) != fmt.Sprint(want) || total != 5 {
		t.Fatalf("a's list = %v (total %d), want %v (total 5)", names, total, want)
	}
	if names, total = w.listNames(w.tokB, "/api/v1/gear/list?limit=100"); total != 3 || names[2] != hiddenBWaitingName {
		t.Fatalf("b's list = %v (total %d)", names, total)
	}
	if names, total = w.listNames(w.tokC, "/api/v1/gear/list?limit=100"); total != 3 || names[2] != hiddenAdminName {
		t.Fatalf("admin's list = %v (total %d)", names, total)
	}

	// Search finds the owner's gear, and only the owner's.
	for _, tc := range []struct {
		tok  string
		term string
		want int
	}{
		{w.tokA, "zz-waiting", 1}, {w.tokB, "zz-waiting", 0}, {w.tokC, "zz-waiting", 0},
		{w.tokA, "trailmix", 1}, {w.tokB, "trailmix", 0},
		{w.tokA, "zz-", 5}, {w.tokB, "zz-", 3}, {w.tokC, "zz-", 3},
	} {
		if _, total := w.listNames(tc.tok, "/api/v1/gear/search?searchType=contains&limit=100&searchString="+tc.term); total != tc.want {
			t.Errorf("search %q total = %d, want %d", tc.term, total, tc.want)
		}
	}

	// Projected state and reason.
	type gearBody struct {
		State  string  `json:"gear_catalog_state"`
		Reason *string `json:"gear_state_reason"`
		Maker  string  `json:"manufacture_name"`
	}
	read := func(tok string, id int64) gearBody {
		var g gearBody
		r := w.env.Do(http.MethodGet, fmt.Sprintf("/api/v1/gear/%d/get", id), tok, nil)
		expectStatus(t, r, http.StatusOK)
		decodeJSON(t, r, &g)
		return g
	}
	if g := read(w.tokA, w.approved); g.State != "approved" || g.Reason != nil {
		t.Errorf("approved gear = %+v", g)
	}
	if g := read(w.tokA, w.waiting); g.State != "waiting" || g.Reason != nil || g.Maker != hiddenWaitingMaker {
		t.Errorf("waiting gear = %+v", g)
	}
	if g := read(w.tokA, w.private); g.State != "private" || g.Reason != nil || g.Maker != hiddenPrivateMaker {
		t.Errorf("private gear = %+v", g)
	}
	if g := read(w.tokA, w.declined); g.State != "not_approved" || g.Reason == nil || *g.Reason != hiddenDeclineReason {
		t.Errorf("declined gear = %+v", g)
	}
	// The reason is only reported for a declined gear, whatever is stored.
	if _, err := w.env.DB.Exec(`UPDATE gear SET gearStateReason = 'stale' WHERE gearId = ?`, w.waiting); err != nil {
		t.Fatal(err)
	}
	if g := read(w.tokA, w.waiting); g.Reason != nil {
		t.Errorf("waiting gear reports reason %q", *g.Reason)
	}
	// The list reports the state, and the ID of the owner's gear is readable by the owner.
	var list struct {
		Items []struct {
			Name  string `json:"gear_name"`
			State string `json:"gear_catalog_state"`
		} `json:"items"`
	}
	r := w.env.Do(http.MethodGet, "/api/v1/gear/list?limit=100", w.tokA, nil)
	decodeJSON(t, r, &list)
	states := map[string]string{}
	for _, it := range list.Items {
		states[it.Name] = it.State
	}
	if states["zz-approved-tent"] != "approved" || states[hiddenWaitingName] != "waiting" ||
		states[hiddenPrivateName] != "private" || states[hiddenDeclinedName] != "not_approved" {
		t.Errorf("list states = %v", states)
	}

	// Makers: each user's list holds approved makers and their own pending ones.
	makerNames := func(tok string) []string {
		var p struct {
			Items []struct {
				Name string `json:"manufacture_name"`
			} `json:"items"`
		}
		r := w.env.Do(http.MethodGet, "/api/v1/manufacture/list?limit=100", tok, nil)
		expectStatus(t, r, http.StatusOK)
		decodeJSON(t, r, &p)
		var out []string
		for _, it := range p.Items {
			out = append(out, it.Name)
		}
		return out
	}
	if got := fmt.Sprint(makerNames(w.tokA)); got != fmt.Sprint([]string{"base", hiddenWaitingMaker, hiddenPrivateMaker}) {
		t.Errorf("a's makers = %s", got)
	}
	if got := fmt.Sprint(makerNames(w.tokB)); got != fmt.Sprint([]string{"base", hiddenBMaker}) {
		t.Errorf("b's makers = %s", got)
	}
	if got := fmt.Sprint(makerNames(w.tokC)); got != fmt.Sprint([]string{"base"}) {
		t.Errorf("admin's makers = %s", got)
	}
	// Filtering by a maker the reader cannot see finds nothing, as for an unknown maker.
	for _, id := range []int64{w.makerWaiting, w.makerPrivate, 999999} {
		if _, total := w.listNames(w.tokB, fmt.Sprintf("/api/v1/gear/list?manufacturer=%d", id)); total != 0 {
			t.Errorf("b's gear list filtered by maker %d has total %d", id, total)
		}
		var p struct {
			Total int `json:"total_item_count"`
		}
		r := w.env.Do(http.MethodGet, fmt.Sprintf("/api/v1/manufacture/list?manufacture=%d", id), w.tokB, nil)
		expectStatus(t, r, http.StatusOK)
		decodeJSON(t, r, &p)
		if p.Total != 0 {
			t.Errorf("b's maker list for maker %d has total %d", id, p.Total)
		}
	}
}

// Paging is exact: every visible gear once, in ID order, with the total of
// the visible gear only.
func TestCatalogLists_PagingIsExactOverVisibleRows(t *testing.T) {
	w := newVisWorld(t)
	for _, tc := range []struct {
		who   string
		tok   string
		limit int
		want  []string
	}{
		{"a", w.tokA, 2, []string{"zz-approved-tent", "zz-approved-stove", hiddenWaitingName, hiddenPrivateName, hiddenDeclinedName}},
		{"b", w.tokB, 2, []string{"zz-approved-tent", "zz-approved-stove", hiddenBWaitingName}},
		{"admin", w.tokC, 1, []string{"zz-approved-tent", "zz-approved-stove", hiddenAdminName}},
	} {
		var got []string
		pages := (len(tc.want) + tc.limit - 1) / tc.limit
		for page := 1; page <= pages+1; page++ {
			var p struct {
				Total      int     `json:"total_item_count"`
				TotalPages int     `json:"total_pages"`
				NextPage   *string `json:"next_page"`
				Items      []struct {
					Name string `json:"gear_name"`
				} `json:"items"`
			}
			r := w.env.Do(http.MethodGet, fmt.Sprintf("/api/v1/gear/list?limit=%d&page=%d", tc.limit, page), tc.tok, nil)
			expectStatus(t, r, http.StatusOK)
			decodeJSON(t, r, &p)
			if p.Total != len(tc.want) || p.TotalPages != pages {
				t.Fatalf("%s page %d: total %d pages %d, want %d and %d", tc.who, page, p.Total, p.TotalPages, len(tc.want), pages)
			}
			if page <= pages {
				if len(p.Items) == 0 || len(p.Items) > tc.limit {
					t.Fatalf("%s page %d has %d items, limit %d", tc.who, page, len(p.Items), tc.limit)
				}
				if (p.NextPage != nil) != (page < pages) {
					t.Fatalf("%s page %d next_page = %v", tc.who, page, p.NextPage)
				}
			} else if len(p.Items) != 0 {
				t.Fatalf("%s page %d past the end has %d items", tc.who, page, len(p.Items))
			}
			for _, it := range p.Items {
				got = append(got, it.Name)
			}
		}
		if fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("%s: paged names = %v, want %v", tc.who, got, tc.want)
		}
	}
}

// OC-002 G-4: a list's total and its page come from one snapshot. An approval
// commits between the count and the page; the response still describes the
// state before it, in full.
func TestCatalogLists_CountAndPageShareOneSnapshot(t *testing.T) {
	t.Run("gear", func(t *testing.T) {
		w := newVisWorld(t)
		// b sees 3 gear. a's waiting gear is approved between b's count and
		// b's page: b's total says 3 and b's page must too.
		onFirstRead(t, "gear", "gearName", func() {
			if _, err := w.env.DB.Exec(`UPDATE gear SET gearCatalogState = 'approved' WHERE gearId = ?`, w.waiting); err != nil {
				t.Errorf("approve between reads: %v", err)
			}
		})
		names, total := w.listNames(w.tokB, "/api/v1/gear/list?limit=100")
		if total != 3 || len(names) != 3 {
			t.Fatalf("total = %d, items = %v; the count and the page describe different states", total, names)
		}
		// The next request sees the approval.
		readHook.Store(nil)
		names, total = w.listNames(w.tokB, "/api/v1/gear/list?limit=100")
		if total != 4 || len(names) != 4 {
			t.Fatalf("after the approval: total = %d, items = %v", total, names)
		}
	})
	t.Run("maker", func(t *testing.T) {
		w := newVisWorld(t)
		onFirstRead(t, "manufacture", "manufactureName", func() {
			if _, err := w.env.DB.Exec(`UPDATE manufacture SET manufactureState = 'approved' WHERE manufactureId = ?`, w.makerWaiting); err != nil {
				t.Errorf("approve between reads: %v", err)
			}
		})
		var p struct {
			Total int `json:"total_item_count"`
			Items []struct {
				Name string `json:"manufacture_name"`
			} `json:"items"`
		}
		r := w.env.Do(http.MethodGet, "/api/v1/manufacture/list?limit=100", w.tokB, nil)
		expectStatus(t, r, http.StatusOK)
		decodeJSON(t, r, &p)
		if p.Total != 2 || len(p.Items) != 2 {
			t.Fatalf("total = %d, items = %v", p.Total, p.Items)
		}
	})
}

// OC-002 G-3: naming gear the caller cannot see when registering it is the
// unknown-gear outcome, and nothing is created.
func TestRegistrationCreate_HiddenGearIsUnknownGear(t *testing.T) {
	w := newVisWorld(t)
	insert := func(tok string, gear int64, extra string) (int, string) {
		r := w.env.Do(http.MethodPut, "/api/v1/usergear/insert", tok, fmt.Sprintf(`{"usergear_gear_id":%d%s}`, gear, extra))
		return r.Code, r.Body.String()
	}
	wantCode, wantBody := insert(w.tokB, 999999, "")
	if wantCode != http.StatusNotFound {
		t.Fatalf("unknown gear = %d %s, want 404", wantCode, wantBody)
	}
	before := w.env.Count("user_gear_registrations", "")
	for _, who := range []struct {
		name string
		tok  string
	}{{"b", w.tokB}, {"admin", w.tokC}} {
		for name, gear := range map[string]int64{"waiting": w.waiting, "private": w.private, "declined": w.declined} {
			for _, extra := range []string{"", `,"measured_weight":5`, `,"closet_count":0`} {
				// The visibility refusal comes before a malformed field is 400.
				code, body := insert(who.tok, gear, extra)
				if code != wantCode || body != wantBody {
					t.Errorf("%s registering %s%s = %d %q, want the unknown-gear response %d %q", who.name, name, extra, code, body, wantCode, wantBody)
				}
			}
		}
	}
	if n := w.env.Count("user_gear_registrations", ""); n != before {
		t.Fatalf("registrations %d -> %d: a refused request created one", before, n)
	}

	// Unchanged: approved gear, the caller's own gear and field errors.
	if code, body := insert(w.tokB, w.approved, ""); code != http.StatusOK {
		t.Errorf("b registering approved gear = %d %s", code, body)
	}
	if code, body := insert(w.tokB, w.bWaiting, ""); code != http.StatusOK {
		t.Errorf("b registering own waiting gear = %d %s", code, body)
	}
	for _, gear := range []int64{w.waiting, w.private, w.declined} {
		if code, body := insert(w.tokA, gear, ""); code != http.StatusOK {
			t.Errorf("a registering own gear %d = %d %s", gear, code, body)
		}
	}
	if code, _ := insert(w.tokB, w.approved, `,"measured_weight":5`); code != http.StatusBadRequest {
		t.Errorf("a malformed field on visible gear = %d, want 400", code)
	}
}

// OC-002 G-3 for the deprecated gear_id path of a loadout item, which would
// otherwise let the loadout's reader read the gear live.
func TestLegacyLoadoutItemInsert_HiddenGearIsUnknownGear(t *testing.T) {
	w := newVisWorld(t)
	loB := w.env.seedLO(w.b, false, "")
	loC := w.env.seedLO(w.c, false, "")
	loA := w.env.seedLO(w.a, false, "")
	w.env.SeedRegistration(w.a, w.waiting)
	insert := func(tok string, lo, gear int64) (int, string) {
		r := w.env.Do(http.MethodPut, fmt.Sprintf("/api/v1/loadout/%d/item/insert", lo), tok, fmt.Sprintf(`{"gear_id":%d}`, gear))
		return r.Code, r.Body.String()
	}
	wantCode, wantBody := insert(w.tokB, loB, 999999)
	if wantCode != http.StatusNotFound {
		t.Fatalf("unknown gear = %d %s, want 404", wantCode, wantBody)
	}
	for _, tc := range []struct {
		tok string
		lo  int64
	}{{w.tokB, loB}, {w.tokC, loC}} {
		for _, gear := range []int64{w.waiting, w.private, w.declined} {
			if code, body := insert(tc.tok, tc.lo, gear); code != wantCode || body != wantBody {
				t.Errorf("legacy insert of hidden gear %d = %d %q, want %d %q", gear, code, body, wantCode, wantBody)
			}
		}
	}
	if n := w.env.Count("loadout_items", "loadoutId IN (?, ?)", loB, loC); n != 0 {
		t.Fatalf("%d items created by refused requests", n)
	}
	if code, body := insert(w.tokB, loB, w.approved); code != http.StatusCreated {
		t.Errorf("approved gear = %d %s", code, body)
	}
	code, body := insert(w.tokA, loA, w.waiting)
	if code != http.StatusCreated || !strings.Contains(body, `"gear_catalog_state":"waiting"`) {
		t.Errorf("a's own waiting gear = %d %s", code, body)
	}
}

// OC-002 G-5, BR-016 AC-6, BR-037 AC-6: the public item list holds approved
// gear only; the reported total still counts every item.
func TestPublicLoadout_ApprovedItemsOnly_TotalUnchanged(t *testing.T) {
	w := newVisWorld(t)
	lo := w.env.seedLO(w.a, true, "trip")
	regApproved := w.env.SeedRegistration(w.a, w.approved)
	regWaiting := w.env.SeedRegistration(w.a, w.waiting)
	regPrivate := w.env.SeedRegistration(w.a, w.private)
	w.env.seedRegItem(lo, regApproved, 0, 1)
	w.env.seedRegItem(lo, regWaiting, 0, 2)
	w.env.seedRegItem(lo, regPrivate, 0, 1)
	w.env.seedItem(lo, w.declined, 1) // a legacy item reading the declined gear live
	const total = 500 + 2*300 + 120 + 80

	items := func() (names []string, body string) {
		r := w.env.Do(http.MethodGet, "/api/v1/public/loadout/trip/items", "", nil)
		expectStatus(t, r, http.StatusOK)
		var list []struct {
			GearName string `json:"gear_name"`
		}
		decodeJSON(t, r, &list)
		for _, it := range list {
			names = append(names, it.GearName)
		}
		return names, r.Body.String()
	}
	publicTotal := func() string {
		r := w.env.Do(http.MethodGet, "/api/v1/public/loadout/trip", "", nil)
		expectStatus(t, r, http.StatusOK)
		var l struct {
			Total jsonNumber `json:"total_weight"`
		}
		decodeJSON(t, r, &l)
		return string(l.Total)
	}

	names, body := items()
	if fmt.Sprint(names) != fmt.Sprint([]string{"zz-approved-tent"}) {
		t.Fatalf("public items = %v, want only the approved gear", names)
	}
	expectNoMarkers(t, "public items", body)
	for _, id := range []int64{w.waiting, w.private, w.declined} {
		if strings.Contains(body, fmt.Sprintf(`"gear_id": %d,`, id)) {
			t.Errorf("public items name hidden gear %d: %s", id, body)
		}
	}
	if got := publicTotal(); got != fmt.Sprint(total) {
		t.Fatalf("public total_weight = %s, want %d (hidden items still count)", got, total)
	}
	if got := w.env.weight(lo); got != total {
		t.Fatalf("stored total = %d, want %d", got, total)
	}

	// Once approved they are listed, and the total has not moved.
	if _, err := w.env.DB.Exec(`UPDATE gear SET gearCatalogState = 'approved' WHERE gearId IN (?, ?, ?)`, w.waiting, w.private, w.declined); err != nil {
		t.Fatal(err)
	}
	names, _ = items()
	if len(names) != 4 {
		t.Fatalf("public items after approval = %v, want 4", names)
	}
	if got := publicTotal(); got != fmt.Sprint(total) {
		t.Fatalf("public total_weight after approval = %s, want %d", got, total)
	}
}

// jsonNumber keeps a number's literal text.
type jsonNumber string

func (n *jsonNumber) UnmarshalJSON(b []byte) error { *n = jsonNumber(b); return nil }

// The owner's own reads report the state of the gear, and nothing else's.
func TestOwnerReads_ProjectStateAndReason(t *testing.T) {
	w := newVisWorld(t)
	regW := w.env.SeedRegistration(w.a, w.waiting)
	regD := w.env.SeedRegistration(w.a, w.declined)
	regA := w.env.SeedRegistration(w.a, w.approved)
	// A reason that is stored on gear that is not declined is never reported.
	if _, err := w.env.DB.Exec(`UPDATE gear SET gearStateReason = 'zz-stale' WHERE gearId IN (?, ?)`, w.waiting, w.approved); err != nil {
		t.Fatal(err)
	}

	type reg struct {
		Gear   string  `json:"gear_name"`
		State  string  `json:"gear_catalog_state"`
		Reason *string `json:"gear_state_reason"`
	}
	var list struct {
		Total int   `json:"total_item_count"`
		Items []reg `json:"items"`
	}
	r := w.env.Do(http.MethodGet, fmt.Sprintf("/api/v1/usergear/%d/list", w.a), w.tokA, nil)
	expectStatus(t, r, http.StatusOK)
	decodeJSON(t, r, &list)
	got := map[string]reg{}
	for _, it := range list.Items {
		got[it.Gear] = it
	}
	if list.Total != 3 || got["zz-approved-tent"].State != "approved" || got[hiddenWaitingName].State != "waiting" ||
		got[hiddenDeclinedName].State != "not_approved" || got[hiddenDeclinedName].Reason == nil || *got[hiddenDeclinedName].Reason != hiddenDeclineReason ||
		got[hiddenWaitingName].Reason != nil || got["zz-approved-tent"].Reason != nil {
		t.Fatalf("registration list = %+v", list)
	}
	var one reg
	r = w.env.Do(http.MethodGet, fmt.Sprintf("/api/v1/usergear/registration/%d/get", regW), w.tokA, nil)
	expectStatus(t, r, http.StatusOK)
	decodeJSON(t, r, &one)
	if one.State != "waiting" {
		t.Errorf("registration get state = %q", one.State)
	}

	// Loadout items and a bag place report the state live.
	top := w.env.seedTopCategory("Bags")
	box := w.env.seedContainerCategory(top)
	bag := w.env.seedVisGear("zz-private-bag", 400, w.a, "private", 0, nil, 1)
	if _, err := w.env.DB.Exec(`UPDATE gear SET gearTopCategoryId = ?, gearCategoryId = ? WHERE gearId = ?`, top, box, bag); err != nil {
		t.Fatal(err)
	}
	regBag := w.env.SeedRegistration(w.a, bag)
	lo := w.env.seedLO(w.a, false, "")
	r = w.env.Do(http.MethodPut, fmt.Sprintf("/api/v1/loadout/%d/place/insert", lo), w.tokA, fmt.Sprintf(`{"place_kind":"bag","usergear_registration_id":%d}`, regBag))
	expectStatus(t, r, http.StatusCreated)
	w.env.seedRegItem(lo, regW, 0, 1)
	w.env.seedRegItem(lo, regD, 0, 1)
	w.env.seedRegItem(lo, regA, 0, 1)

	var full struct {
		Places []struct {
			Kind  string  `json:"place_kind"`
			State *string `json:"gear_catalog_state"`
		} `json:"places"`
		Items []struct {
			Gear   string  `json:"gear_name"`
			State  *string `json:"gear_catalog_state"`
			Reason *string `json:"gear_state_reason"`
		} `json:"items"`
	}
	r = w.env.Do(http.MethodGet, fmt.Sprintf("/api/v1/loadout/%d/full", lo), w.tokA, nil)
	expectStatus(t, r, http.StatusOK)
	decodeJSON(t, r, &full)
	states := map[string]string{}
	for _, p := range full.Places {
		if p.State != nil {
			states[p.Kind] = *p.State
		}
	}
	if len(full.Places) != 2 || states["bag"] != "private" || len(states) != 1 {
		t.Errorf("places = %+v, want a private bag and Worn without a state", full.Places)
	}
	for _, it := range full.Items {
		switch it.Gear {
		case hiddenWaitingName:
			if it.State == nil || *it.State != "waiting" || it.Reason != nil {
				t.Errorf("waiting item = %+v", it)
			}
		case hiddenDeclinedName:
			if it.State == nil || *it.State != "not_approved" || it.Reason == nil || *it.Reason != hiddenDeclineReason {
				t.Errorf("declined item = %+v", it)
			}
		case "zz-approved-tent":
			if it.State == nil || *it.State != "approved" {
				t.Errorf("approved item = %+v", it)
			}
		}
	}
	if len(full.Items) != 3 {
		t.Errorf("items = %d, want 3", len(full.Items))
	}

	// An item whose registration was deleted keeps its snapshot, and, while it
	// still names the owner's own hidden gear, reports that gear's state and
	// reason like any other owner projection (BR-002 AC-3, BR-034 AC-1;
	// TestOwnerDetachedItems_StateOnlyForTheSameVisibleGear covers the rest).
	expectStatus(t, w.env.Do(http.MethodDelete, fmt.Sprintf("/api/v1/usergear/registration/%d/delete", regD), w.tokA, nil), http.StatusOK)
	r = w.env.Do(http.MethodGet, fmt.Sprintf("/api/v1/loadout/%d/item/list", lo), w.tokA, nil)
	expectStatus(t, r, http.StatusOK)
	var items []struct {
		Gear    string  `json:"gear_name"`
		State   *string `json:"gear_catalog_state"`
		Reason  *string `json:"gear_state_reason"`
		Reason2 *string `json:"detached_reason"`
	}
	decodeJSON(t, r, &items)
	detached := 0
	for _, it := range items {
		if it.Reason2 == nil {
			continue
		}
		detached++
		if it.Gear != hiddenDeclinedName || it.State == nil || *it.State != "not_approved" || it.Reason == nil || *it.Reason != hiddenDeclineReason {
			t.Errorf("registration-deleted item of the owner's declined gear = %+v, want its state and reason", it)
		}
	}
	if detached != 1 {
		t.Errorf("registration-deleted items = %d, want 1", detached)
	}
}

// OC-002 G-1 for the admin catalog routes: non-approved gear and makers are
// not found by ID, the admin's own included, and an admin write cannot name a
// maker that is not approved.
func TestAdminCatalogWrites_NonApprovedIsUnknown(t *testing.T) {
	w := newVisWorld(t)
	ownMaker := w.env.seedPendingMaker("ZzAdminMaker", w.c)
	adminOwn := w.env.seedVisGear("zz-admin-own-private", 60, w.c, "private", 0, nil, ownMaker)
	gearState := func() string {
		var sb strings.Builder
		rows, err := w.env.DB.Query(`SELECT quote(gearId)||quote(gearName)||quote(gearCatalogState)||quote(gearManufactureId)||quote(gearWeight) FROM gear ORDER BY gearId`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			sb.WriteString(s + "\n")
		}
		m, _ := w.env.DB.Query(`SELECT quote(manufactureId)||quote(manufactureName)||quote(manufactureState) FROM manufacture ORDER BY manufactureId`)
		defer m.Close()
		for m.Next() {
			var s string
			_ = m.Scan(&s)
			sb.WriteString(s + "\n")
		}
		return sb.String()
	}
	do := func(method, path, body string) (int, string) {
		r := w.env.Do(method, path, w.tokC, body)
		return r.Code, r.Body.String()
	}

	before := gearState()
	unknownUpdate := func(kind string) (int, string) {
		return do(http.MethodPost, fmt.Sprintf("/api/v1/%s/999999/update", kind), `{"gear_name":"x","manufacture_name":"x"}`)
	}
	unknownDelete := func(kind string) (int, string) {
		return do(http.MethodDelete, fmt.Sprintf("/api/v1/%s/999999/delete", kind), "")
	}
	for _, tc := range []struct {
		kind string
		ids  []int64
	}{
		{"gear", []int64{w.waiting, w.private, w.declined, w.bWaiting, w.adminWaiting, adminOwn}},
		{"manufacture", []int64{w.makerWaiting, w.makerPrivate, w.makerOfB, ownMaker}},
	} {
		wantCode, wantBody := unknownUpdate(tc.kind)
		wantDCode, wantDBody := unknownDelete(tc.kind)
		if wantCode != http.StatusNotFound || wantDCode != http.StatusNotFound {
			t.Fatalf("unknown %s update/delete = %d, %d; want 404", tc.kind, wantCode, wantDCode)
		}
		for _, id := range tc.ids {
			if code, body := do(http.MethodPost, fmt.Sprintf("/api/v1/%s/%d/update", tc.kind, id), `{"gear_name":"x","manufacture_name":"x"}`); code != wantCode || body != wantBody {
				t.Errorf("update %s %d = %d %q, want %d %q", tc.kind, id, code, body, wantCode, wantBody)
			}
			if code, body := do(http.MethodDelete, fmt.Sprintf("/api/v1/%s/%d/delete", tc.kind, id), ""); code != wantDCode || body != wantDBody {
				t.Errorf("delete %s %d = %d %q, want %d %q", tc.kind, id, code, body, wantDCode, wantDBody)
			}
		}
	}
	if after := gearState(); after != before {
		t.Fatalf("a refused request changed the catalog:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	// Naming a maker that is not approved is an unknown reference, as for a
	// maker that does not exist, and creates or changes nothing.
	insertBody := func(maker int64) string {
		return fmt.Sprintf(`{"gear_top_category_id":1,"gear_category_id":1,"gear_manufacture_id":%d,"gear_name":"zz-new"}`, maker)
	}
	wantCode, wantBody := do(http.MethodPut, "/api/v1/gear/insert", insertBody(999999))
	if wantCode != http.StatusBadRequest {
		t.Fatalf("insert naming an unknown maker = %d %s, want 400", wantCode, wantBody)
	}
	for _, maker := range []int64{w.makerWaiting, w.makerPrivate, ownMaker} {
		if code, body := do(http.MethodPut, "/api/v1/gear/insert", insertBody(maker)); code != wantCode || body != wantBody {
			t.Errorf("insert naming maker %d = %d %q, want %d %q", maker, code, body, wantCode, wantBody)
		}
		wantUCode, wantUBody := do(http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", w.approved), `{"gear_manufacture_id":999999}`)
		if code, body := do(http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", w.approved), fmt.Sprintf(`{"gear_manufacture_id":%d}`, maker)); code != wantUCode || body != wantUBody {
			t.Errorf("update naming maker %d = %d %q, want %d %q", maker, code, body, wantUCode, wantUBody)
		}
	}
	if after := gearState(); after != before {
		t.Fatalf("a refused maker reference changed the catalog:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	// A refusal order stays: the target is checked before the reference.
	if code, _ := do(http.MethodPost, "/api/v1/gear/999999/update", fmt.Sprintf(`{"gear_manufacture_id":%d}`, w.makerWaiting)); code != http.StatusNotFound {
		t.Errorf("unknown gear with a hidden maker = %d, want 404", code)
	}

	// Approved catalog data is unchanged: update and delete work, and an
	// approved maker can be named.
	if code, body := do(http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", w.approved), `{"gear_name":"zz-approved-tent-2","gear_manufacture_id":1}`); code != http.StatusOK {
		t.Errorf("approved gear update = %d %s", code, body)
	}
	if code, body := do(http.MethodPut, "/api/v1/gear/insert", insertBody(1)); code != http.StatusOK {
		t.Errorf("insert naming an approved maker = %d %s", code, body)
	}
	if code, body := do(http.MethodDelete, fmt.Sprintf("/api/v1/gear/%d/delete", w.approved2), ""); code != http.StatusOK {
		t.Errorf("approved gear delete = %d %s", code, body)
	}
	if code, body := do(http.MethodPost, "/api/v1/manufacture/1/update", `{"manufacture_name":"base2"}`); code != http.StatusOK {
		t.Errorf("approved maker update = %d %s", code, body)
	}
}

// routeClasses classifies every route the harness registers, which is the
// route table main registers through the same Register* functions. A new
// route that is not listed fails TestRouteTable_EveryRouteIsClassified, so
// whoever adds a route that returns or accepts gear or makers has to decide
// whether it applies the visibility rule and where that is tested.
//
//	catalog-read   returns catalog gear or makers: swept for leaks below
//	owner-gear     returns the caller's own gear data: TestOwnerReads_*
//	gear-reference accepts a gear ID: TestRegistrationCreate_*, TestLegacyLoadoutItemInsert_*
//	gear-create    creates gear, and a maker, for the caller; accepts a maker ID: TestNewGear_*
//	contribution   creator-only list, edit, send and replace of the caller's own gear; anyone else gets
//	               the unknown-ID 404: TestContribution_*
//	review         admin list and decisions on waiting contributions; the one place an admin sees a
//	               waiting contribution, and every refusal answers like an unknown ID or the fixed 409: TestReview_*
//	public         anonymous: TestPublicLoadout_*
//	admin-catalog  admin writes to gear or makers: TestAdminCatalogWrites_*
//	taxonomy       categories and top categories: no gear or maker data
//	no-gear        returns and accepts no gear or maker data
var routeClasses = map[string]string{
	"GET /api/v1/gear/list":                          "catalog-read",
	"GET /api/v1/gear/search":                        "catalog-read",
	"GET /api/v1/gear/:gear/get":                     "catalog-read",
	"GET /api/v1/manufacture/list":                   "catalog-read",
	"GET /api/v1/manufacture/:manufacture/get":       "catalog-read",
	"POST /api/v1/gear/:gear/update":                 "admin-catalog",
	"DELETE /api/v1/gear/:gear/delete":               "admin-catalog",
	"PUT /api/v1/gear/insert":                        "admin-catalog",
	"POST /api/v1/manufacture/:manufacture/update":   "admin-catalog",
	"DELETE /api/v1/manufacture/:manufacture/delete": "admin-catalog",
	"POST /api/v1/manufacture/:manufacture/archive":  "admin-catalog",
	"PUT /api/v1/manufacture/insert":                 "admin-catalog",

	"GET /api/v1/topCategory/list":                   "taxonomy",
	"GET /api/v1/topCategory/:topCategory/get":       "taxonomy",
	"POST /api/v1/topCategory/:topCategory/update":   "taxonomy",
	"DELETE /api/v1/topCategory/:topCategory/delete": "taxonomy",
	"POST /api/v1/topCategory/:topCategory/archive":  "taxonomy",
	"PUT /api/v1/topCategory/insert":                 "taxonomy",
	"GET /api/v1/category/list":                      "taxonomy",
	"GET /api/v1/category/:category/get":             "taxonomy",
	"POST /api/v1/category/:category/update":         "taxonomy",
	"DELETE /api/v1/category/:category/delete":       "taxonomy",
	"POST /api/v1/category/:category/archive":        "taxonomy",
	"PUT /api/v1/category/insert":                    "taxonomy",

	"GET /api/v1/usergear/:user/list":                       "owner-gear",
	"GET /api/v1/usergear/registration/:usergear/get":       "owner-gear",
	"POST /api/v1/usergear/registration/:usergear/update":   "no-gear",
	"DELETE /api/v1/usergear/registration/:usergear/delete": "no-gear",
	"PUT /api/v1/usergear/insert":                           "gear-reference",
	"PUT /api/v1/usergear/new-gear":                         "gear-create",
	"GET /api/v1/contribution/list":                         "contribution",
	"POST /api/v1/contribution/:gear/update":                "contribution",
	"POST /api/v1/contribution/:gear/submit":                "contribution",
	"POST /api/v1/contribution/:gear/replace":               "contribution",
	"GET /api/v1/contribution/review/list":                  "review",
	"POST /api/v1/contribution/review/:gear/approve":        "review",
	"POST /api/v1/contribution/review/:gear/merge":          "review",
	"POST /api/v1/contribution/review/:gear/decline":        "review",
	"GET /api/v1/container/:container/list":                 "owner-gear",
	"PUT /api/v1/container/insert":                          "no-gear",
	"DELETE /api/v1/container/:container/delete":            "no-gear",

	"PUT /api/v1/loadout/insert":                          "no-gear",
	"GET /api/v1/loadout/list":                            "owner-gear",
	"GET /api/v1/loadout/:loadout/get":                    "owner-gear",
	"GET /api/v1/loadout/:loadout/full":                   "owner-gear",
	"POST /api/v1/loadout/:loadout/update":                "no-gear",
	"POST /api/v1/loadout/:loadout/copy":                  "owner-gear", // copies the caller's own loadout and items; the left-out list names only the caller's own items. Composed with the catalog states in TestMilestoneD_ComposedLifecycle
	"DELETE /api/v1/loadout/:loadout/delete":              "no-gear",
	"PUT /api/v1/loadout/:loadout/item/insert":            "gear-reference",
	"GET /api/v1/loadout/:loadout/item/list":              "owner-gear",
	"POST /api/v1/loadout/:loadout/item/:item/update":     "owner-gear",
	"POST /api/v1/loadout/:loadout/item/:item/tick":       "no-gear",
	"DELETE /api/v1/loadout/:loadout/item/:item/delete":   "no-gear",
	"PUT /api/v1/loadout/:loadout/place/insert":           "owner-gear",
	"POST /api/v1/loadout/:loadout/place/order":           "owner-gear",
	"POST /api/v1/loadout/:loadout/place/:place/update":   "owner-gear",
	"POST /api/v1/loadout/:loadout/place/:place/close":    "no-gear",
	"DELETE /api/v1/loadout/:loadout/place/:place/delete": "no-gear",

	"GET /api/v1/public/loadout/:slug":       "public",
	"GET /api/v1/public/loadout/:slug/items": "public",

	"GET /api/v1/users/list":                      "no-gear",
	"GET /api/v1/users/:user/get":                 "no-gear",
	"POST /api/v1/users/:user/update":             "no-gear",
	"DELETE /api/v1/users/:user/delete":           "no-gear",
	"POST /api/v1/users/:user/admin":              "no-gear",
	"POST /api/v1/users/:user/email-edited/clear": "no-gear",
	"PUT /api/v1/users/insert":                    "no-gear",
	"POST /auth/refresh":                          "no-gear",
	"POST /auth/google/callback":                  "no-gear",
}

func TestRouteTable_EveryRouteIsClassified(t *testing.T) {
	w := newVisWorld(t)
	registered := map[string]bool{}
	for _, r := range w.env.Router.Routes() {
		key := r.Method + " " + r.Path
		registered[key] = true
		if _, ok := routeClasses[key]; !ok {
			t.Errorf("route %q is not classified in routeClasses: decide whether it returns or accepts gear or makers, and where the visibility rule is tested for it", key)
		}
	}
	var stale []string
	for key := range routeClasses {
		if !registered[key] {
			stale = append(stale, key)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Errorf("routeClasses lists routes that are not registered: %v", stale)
	}
}

// Every route that returns catalog gear or makers is read as a user and as an
// admin who may not see the hidden rows: no response contains one. Listed
// routes are taken from routeClasses, so a new catalog read joins this sweep.
func TestRouteTable_CatalogReadsNeverLeakHiddenRows(t *testing.T) {
	w := newVisWorld(t)
	ids := []int64{w.approved, w.waiting, w.private, w.declined, w.bWaiting, w.adminWaiting, 999999}
	makers := []int64{1, w.makerWaiting, w.makerPrivate, w.makerOfB, 999999}
	swept := 0
	for key, class := range routeClasses {
		method, path, _ := strings.Cut(key, " ")
		if class != "catalog-read" || method != http.MethodGet {
			continue
		}
		var paths []string
		switch {
		case strings.Contains(path, ":gear"):
			for _, id := range ids {
				paths = append(paths, strings.Replace(path, ":gear", fmt.Sprint(id), 1))
			}
		case strings.Contains(path, ":manufacture"):
			for _, id := range makers {
				paths = append(paths, strings.Replace(path, ":manufacture", fmt.Sprint(id), 1))
			}
		case strings.HasSuffix(path, "/search"):
			for _, term := range []string{"zz", "hoody", "trailmix", "jacket", "Zz"} {
				paths = append(paths, path+"?limit=100&searchType=contains&searchString="+term)
			}
		default:
			paths = append(paths, path+"?limit=100")
		}
		for _, p := range paths {
			for _, rd := range []struct {
				name, tok string
				own       []string
			}{{"b", w.tokB, []string{hiddenBWaitingName, hiddenBMaker}}, {"admin", w.tokC, []string{hiddenAdminName}}} {
				swept++
				r := w.env.Do(http.MethodGet, p, rd.tok, nil)
				if r.Code >= 500 {
					t.Fatalf("%s GET %s = %d %s", rd.name, p, r.Code, r.Body.String())
				}
				expectNoMarkers(t, rd.name+" GET "+p, r.Body.String(), rd.own...)
			}
		}
	}
	// Two readers; per reader every gear ID, every maker ID, five search
	// terms and the two lists. A different count means a catalog read was
	// added or dropped without this sweep noticing.
	if want := 2 * (len(ids) + len(makers) + 5 + 2); swept != want {
		t.Fatalf("swept %d requests, want %d: the sweep does not cover the catalog reads in routeClasses", swept, want)
	}
}
