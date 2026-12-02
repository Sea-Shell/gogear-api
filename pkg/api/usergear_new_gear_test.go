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

// PUT /usergear/new-gear (BR-032, BR-037, ADR-005 D-1, D-3; ARS-001 section 4,
// milestone D). Every state in these tests is created through the API, not by
// SQL, except where a test says it injects a fault. Requests run through the
// real JWT middleware and the route registration main uses.

type ngWorld struct {
	*visWorld
	top, cat, box int64 // a top category with a plain sub-category and a container one
}

func newNGWorld(t *testing.T) *ngWorld {
	t.Helper()
	w := &ngWorld{visWorld: newVisWorldApprovedOnly(t)}
	w.top = w.env.seedTopCategory("NgTop")
	w.cat = w.env.SeedCategory("NgPlain")
	if _, err := w.env.DB.Exec(`UPDATE gear_category SET categoryTopCategoryId = ? WHERE categoryId = ?`, w.top, w.cat); err != nil {
		t.Fatal(err)
	}
	w.box = w.env.seedContainerCategory(w.top)
	return w
}

// body is a valid request that tests change one field of.
func (w *ngWorld) body(extra map[string]any) map[string]any {
	b := map[string]any{
		"gear_name":            "zz-ng-gear",
		"new_manufacture_name": "ZzNgMaker",
		"gear_category_id":     w.cat,
		"catalog_state":        "private",
	}
	for k, v := range extra {
		if v == nil {
			delete(b, k)
		} else {
			b[k] = v
		}
	}
	return b
}

func (w *ngWorld) put(tok string, body any) *httptest.ResponseRecorder {
	w.env.T.Helper()
	return w.env.Do(http.MethodPut, "/api/v1/usergear/new-gear", tok, body)
}

type ngResult struct {
	Gear struct {
		ID          int64   `json:"gear_id"`
		Name        string  `json:"gear_name"`
		Top         int64   `json:"gear_top_category_id"`
		Category    int64   `json:"gear_category_id"`
		Maker       int64   `json:"gear_manufacture_id"`
		Weight      *int64  `json:"gear_weight"`
		Size        string  `json:"gear_size_definition"`
		IsContainer bool    `json:"gear_is_container"`
		State       string  `json:"gear_catalog_state"`
		Reason      *string `json:"gear_state_reason"`
	} `json:"gear"`
	Registration struct {
		ID             int64   `json:"usergear_registration_id"`
		GearID         int64   `json:"usergear_gear_id"`
		UserID         int64   `json:"usergear_user_id"`
		ClosetCount    int64   `json:"closet_count"`
		Measured       *int64  `json:"measured_weight"`
		MeasuredSource *string `json:"measured_weight_source"`
		Unit           *int64  `json:"unit_weight"`
		WeightSource   string  `json:"weight_source"`
		State          string  `json:"gear_catalog_state"`
		IsContainer    bool    `json:"gear_is_container"`
		MaxContainer   *int64  `json:"max_container_weight"`
		MakerName      string  `json:"manufacture_name"`
	} `json:"registration"`
}

func (w *ngWorld) create(tok string, body any) ngResult {
	w.env.T.Helper()
	r := w.put(tok, body)
	expectStatus(w.env.T, r, http.StatusCreated)
	var res ngResult
	decodeJSON(w.env.T, r, &res)
	return res
}

type storedNG struct {
	Name, State, Size      string
	Creator                *int64
	Round                  int
	Weight                 *int64
	Source, Created, Moved *string
	Top, Cat, Maker        int64
}

func (w *ngWorld) storedGear(id int64) storedNG {
	w.env.T.Helper()
	var s storedNG
	err := w.env.DB.QueryRow(
		`SELECT gearName, gearCatalogState, COALESCE(gearSizeDefinition, ''), gearCreatorUserId, gearReviewRound, gearWeight,
		        gearWeightSource, gearCreatedAt, gearStateChangedAt, gearTopCategoryId, gearCategoryId, gearManufactureId
		 FROM gear WHERE gearId = ?`, id).
		Scan(&s.Name, &s.State, &s.Size, &s.Creator, &s.Round, &s.Weight, &s.Source, &s.Created, &s.Moved, &s.Top, &s.Cat, &s.Maker)
	if err != nil {
		w.env.T.Fatalf("read stored gear %d: %v", id, err)
	}
	return s
}

func (w *ngWorld) storedMaker(id int64) (name, state string, creator *int64) {
	w.env.T.Helper()
	err := w.env.DB.QueryRow(`SELECT manufactureName, manufactureState, manufactureCreatorUserId FROM manufacture WHERE manufactureId = ?`, id).
		Scan(&name, &state, &creator)
	if err != nil {
		w.env.T.Fatalf("read stored maker %d: %v", id, err)
	}
	return name, state, creator
}

func (w *ngWorld) storedRegistration(id int64) (user, gear, closet int64, measured *int64, source *string) {
	w.env.T.Helper()
	err := w.env.DB.QueryRow(`SELECT userId, gearId, closetCount, measuredWeight, measuredWeightSource FROM user_gear_registrations WHERE userGearRegistrationId = ?`, id).
		Scan(&user, &gear, &closet, &measured, &source)
	if err != nil {
		w.env.T.Fatalf("read stored registration %d: %v", id, err)
	}
	return
}

// counts is the number of gear, maker and registration rows.
func (w *ngWorld) counts() [3]int {
	return [3]int{w.env.Count("gear", ""), w.env.Count("manufacture", ""), w.env.Count("user_gear_registrations", "")}
}

func eqPtr(p *int64, want int64) bool { return p != nil && *p == want }

// BR-037 verification, first part: a private item with a new maker and 120 g
// "I weighed it" creates the item, the maker and one registration owned by the
// caller with measured weight 120 weighed.
func TestNewGear_PrivateItemWithNewMaker(t *testing.T) {
	w := newNGWorld(t)
	res := w.create(w.tokA, w.body(map[string]any{
		"gear_weight": 120, "gear_weight_source": "weighed", "gear_size_definition": "L", "closet_count": 2, "max_container_weight": 900,
	}))

	g := w.storedGear(res.Gear.ID)
	if g.State != "private" || g.Round != 0 || !eqPtr(g.Creator, w.a) || g.Name != "zz-ng-gear" || g.Size != "L" ||
		!eqPtr(g.Weight, 120) || g.Source == nil || *g.Source != "weighed" ||
		g.Top != w.top || g.Cat != w.cat || g.Created == nil || g.Moved == nil {
		t.Errorf("stored gear = %+v, want private round 0 of a, top category %d taken from the sub-category", g, w.top)
	}
	name, state, creator := w.storedMaker(g.Maker)
	if name != "ZzNgMaker" || state != "pending" || !eqPtr(creator, w.a) {
		t.Errorf("stored maker = %q %q %v, want a pending maker of a", name, state, creator)
	}
	user, gear, closet, measured, source := w.storedRegistration(res.Registration.ID)
	if user != w.a || gear != res.Gear.ID || closet != 2 || !eqPtr(measured, 120) || source == nil || *source != "weighed" {
		t.Errorf("stored registration = user %d gear %d count %d measured %v %v", user, gear, closet, measured, source)
	}
	if w.env.Count("user_gear_registrations", "gearId = ?", res.Gear.ID) != 1 {
		t.Errorf("want exactly one registration of the new gear")
	}

	// The response identifies both, and reports the state to its owner.
	if res.Gear.State != "private" || res.Gear.Reason != nil || res.Gear.Weight == nil || *res.Gear.Weight != 120 ||
		res.Gear.Top != w.top || res.Gear.Maker != g.Maker || res.Gear.IsContainer {
		t.Errorf("response gear = %+v", res.Gear)
	}
	rg := res.Registration
	if rg.GearID != res.Gear.ID || rg.UserID != w.a || rg.State != "private" || rg.ClosetCount != 2 || rg.MakerName != "ZzNgMaker" ||
		rg.Measured == nil || *rg.Measured != 120 || rg.MeasuredSource == nil || *rg.MeasuredSource != "weighed" ||
		rg.Unit == nil || *rg.Unit != 120 || rg.WeightSource != "weighed" || rg.MaxContainer == nil || *rg.MaxContainer != 900 {
		t.Errorf("response registration = %+v", rg)
	}
}

// BR-032 verification: as non-admin A, a contribution with a new maker, an
// existing sub-category, 412 g "I weighed it" and a product code is one
// waiting contribution (round 1) and one registration with measured weight 412
// weighed. The product code is a milestone E field and is not read yet.
func TestNewGear_ContributionWaitsForReview(t *testing.T) {
	w := newNGWorld(t)
	res := w.create(w.tokA, w.body(map[string]any{
		"catalog_state": "catalog", "gear_weight": 412, "gear_weight_source": "weighed", "gear_product_code": "7310",
	}))
	g := w.storedGear(res.Gear.ID)
	if g.State != "waiting" || g.Round != 1 || !eqPtr(g.Creator, w.a) || !eqPtr(g.Weight, 412) || g.Top != w.top {
		t.Errorf("stored gear = %+v, want waiting round 1 of a, 412 g", g)
	}
	if _, state, creator := w.storedMaker(g.Maker); state != "pending" || !eqPtr(creator, w.a) {
		t.Errorf("maker state %q creator %v, want pending of a", state, creator)
	}
	_, _, closet, measured, source := w.storedRegistration(res.Registration.ID)
	if closet != 1 || !eqPtr(measured, 412) || source == nil || *source != "weighed" {
		t.Errorf("registration count %d measured %v %v, want 1, 412 weighed", closet, measured, source)
	}
	if res.Gear.State != "waiting" || res.Registration.State != "waiting" {
		t.Errorf("response states = %q, %q", res.Gear.State, res.Registration.State)
	}
}

// A weight from the tag or the maker is the catalog weight only: the
// registration gets no measured weight and reports the catalog weight.
func TestNewGear_MakerWeightIsCatalogWeightOnly(t *testing.T) {
	w := newNGWorld(t)
	res := w.create(w.tokA, w.body(map[string]any{"catalog_state": "catalog", "gear_weight": 395, "gear_weight_source": "maker"}))
	g := w.storedGear(res.Gear.ID)
	if !eqPtr(g.Weight, 395) || g.Source == nil || *g.Source != "maker" {
		t.Errorf("stored weight %v source %v", g.Weight, g.Source)
	}
	_, _, _, measured, source := w.storedRegistration(res.Registration.ID)
	if measured != nil || source != nil {
		t.Errorf("registration measured %v %v, want none", measured, source)
	}
	if res.Registration.Unit == nil || *res.Registration.Unit != 395 || res.Registration.WeightSource != "catalog" {
		t.Errorf("registration weight = %v %q, want 395 catalog", res.Registration.Unit, res.Registration.WeightSource)
	}

	// No weight: stored as NULL, never 0, and no source.
	res = w.create(w.tokA, w.body(map[string]any{"new_manufacture_name": "Another"}))
	g = w.storedGear(res.Gear.ID)
	if g.Weight != nil || g.Source != nil || res.Gear.Weight != nil || res.Registration.Unit != nil || res.Registration.WeightSource != "none" {
		t.Errorf("weightless gear: stored %v %v, response %v, registration %v %q", g.Weight, g.Source, res.Gear.Weight, res.Registration.Unit, res.Registration.WeightSource)
	}
}

// BR-032 AC-4 and BR-037 AC-1: an admin's catalog gear is approved at once and
// is not a contribution; an admin can still add a private item.
func TestNewGear_AdminCatalogIsApprovedAndPrivateStaysPrivate(t *testing.T) {
	w := newNGWorld(t)
	res := w.create(w.tokC, w.body(map[string]any{"catalog_state": "catalog", "gear_name": "zz-ng-admin-catalog", "new_manufacture_name": "ZzNgAdminMaker"}))
	g := w.storedGear(res.Gear.ID)
	if g.State != "approved" || g.Round != 0 || !eqPtr(g.Creator, w.c) {
		t.Errorf("admin catalog gear = %+v, want approved round 0", g)
	}
	if _, state, _ := w.storedMaker(g.Maker); state != "approved" {
		t.Errorf("admin's new maker is %q, want approved", state)
	}
	if res.Gear.State != "approved" || res.Registration.State != "approved" {
		t.Errorf("response states = %q, %q", res.Gear.State, res.Registration.State)
	}
	// Visible to another user at once, with its maker.
	code, body := w.get(w.tokB, fmt.Sprintf("/api/v1/gear/%d/get", res.Gear.ID))
	if code != http.StatusOK || !strings.Contains(body, "zz-ng-admin-catalog") || !strings.Contains(body, "ZzNgAdminMaker") {
		t.Errorf("b reading admin catalog gear = %d %s", code, body)
	}
	names, _ := w.listNames(w.tokB, "/api/v1/gear/list?limit=100")
	if !containsString(names, "zz-ng-admin-catalog") {
		t.Errorf("admin catalog gear missing from b's list: %v", names)
	}
	code, body = w.get(w.tokB, fmt.Sprintf("/api/v1/manufacture/%d/get", g.Maker))
	if code != http.StatusOK || !strings.Contains(body, "ZzNgAdminMaker") {
		t.Errorf("b reading admin's new maker = %d %s", code, body)
	}

	priv := w.create(w.tokC, w.body(map[string]any{"gear_name": "zz-ng-admin-private", "new_manufacture_name": "ZzNgAdminPrivMaker"}))
	pg := w.storedGear(priv.Gear.ID)
	if pg.State != "private" || pg.Round != 0 {
		t.Errorf("admin private gear = %+v", pg)
	}
	if _, state, _ := w.storedMaker(pg.Maker); state != "pending" {
		t.Errorf("admin's private maker is %q, want pending", state)
	}
	code, body = w.get(w.tokB, fmt.Sprintf("/api/v1/gear/%d/get", priv.Gear.ID))
	if code == http.StatusOK || strings.Contains(body, "zz-ng-admin-private") {
		t.Errorf("b reading admin's private item = %d %s", code, body)
	}
}

// Catalog gear an admin adds must not name a maker that is not approved: that
// would publish the maker's name (OC-002 G-3), as the admin catalog insert
// also refuses.
func TestNewGear_AdminCatalogNeedsApprovedMaker(t *testing.T) {
	w := newNGWorld(t)
	priv := w.create(w.tokC, w.body(map[string]any{"gear_name": "zz-ng-admin-private", "new_manufacture_name": "ZzNgAdminPrivMaker"}))
	before := w.counts()
	r := w.put(w.tokC, w.body(map[string]any{"catalog_state": "catalog", "new_manufacture_name": nil, "manufacture_id": w.storedGear(priv.Gear.ID).Maker}))
	expectStatus(t, r, http.StatusBadRequest)
	if w.counts() != before {
		t.Errorf("counts %v -> %v: a refused request stored something", before, w.counts())
	}
	// The same maker is fine for the admin's own private item, and for any
	// catalog maker.
	pm := w.storedGear(priv.Gear.ID).Maker
	w.create(w.tokC, w.body(map[string]any{"new_manufacture_name": nil, "manufacture_id": pm}))
	w.create(w.tokC, w.body(map[string]any{"catalog_state": "catalog", "new_manufacture_name": nil, "manufacture_id": 1}))
}

// An existing maker: an approved one, or the caller's own pending maker. Gear
// that uses it never creates another maker, and the maker keeps its state.
func TestNewGear_ExistingMaker(t *testing.T) {
	w := newNGWorld(t)
	makers := w.env.Count("manufacture", "")

	res := w.create(w.tokA, w.body(map[string]any{"new_manufacture_name": nil, "manufacture_id": 1, "catalog_state": "catalog"}))
	if g := w.storedGear(res.Gear.ID); g.Maker != 1 || g.State != "waiting" {
		t.Errorf("gear = %+v, want maker 1, waiting", g)
	}
	own := w.create(w.tokA, w.body(map[string]any{"gear_name": "zz-ng-own-maker"}))
	ownMaker := w.storedGear(own.Gear.ID).Maker
	again := w.create(w.tokA, w.body(map[string]any{"new_manufacture_name": nil, "manufacture_id": ownMaker, "catalog_state": "catalog"}))
	if g := w.storedGear(again.Gear.ID); g.Maker != ownMaker {
		t.Errorf("maker = %d, want own pending maker %d", g.Maker, ownMaker)
	}
	if _, state, _ := w.storedMaker(ownMaker); state != "pending" {
		t.Errorf("own maker is %q after a contribution used it, want pending", state)
	}
	if got := w.env.Count("manufacture", ""); got != makers+1 {
		t.Errorf("makers = %d, want %d (one new maker in total)", got, makers+1)
	}

	// Another user's pending maker, and an unknown one, are the same 404 for
	// everyone, admins included.
	before := w.counts()
	unknown := w.put(w.tokB, w.body(map[string]any{"new_manufacture_name": nil, "manufacture_id": 999999}))
	expectStatus(t, unknown, http.StatusNotFound)
	for _, who := range []struct{ name, tok string }{{"b", w.tokB}, {"admin", w.tokC}} {
		r := w.put(who.tok, w.body(map[string]any{"new_manufacture_name": nil, "manufacture_id": ownMaker}))
		if r.Code != http.StatusNotFound || r.Body.String() != unknown.Body.String() {
			t.Errorf("%s naming a's pending maker = %d %q, want the unknown-maker response %q", who.name, r.Code, r.Body.String(), unknown.Body.String())
		}
	}
	if w.counts() != before {
		t.Errorf("counts %v -> %v: a refused request stored something", before, w.counts())
	}
}

func TestNewGear_FieldRulesRefuseAndStoreNothing(t *testing.T) {
	w := newNGWorld(t)
	cases := []struct {
		name string
		body any
	}{
		{"no name", w.body(map[string]any{"gear_name": nil})},
		{"blank name", w.body(map[string]any{"gear_name": "  \t"})},
		{"name not a string", w.body(map[string]any{"gear_name": 7})},
		{"no maker", w.body(map[string]any{"new_manufacture_name": nil})},
		{"both makers", w.body(map[string]any{"manufacture_id": 1})},
		{"blank new maker", w.body(map[string]any{"new_manufacture_name": " "})},
		{"maker id not a number", w.body(map[string]any{"new_manufacture_name": nil, "manufacture_id": "1"})},
		{"no category", w.body(map[string]any{"gear_category_id": nil})},
		{"category not a number", w.body(map[string]any{"gear_category_id": 1.5})},
		{"no catalog_state", w.body(map[string]any{"catalog_state": nil})},
		{"catalog_state approved", w.body(map[string]any{"catalog_state": "approved"})},
		{"catalog_state empty", w.body(map[string]any{"catalog_state": ""})},
		{"catalog_state number", w.body(map[string]any{"catalog_state": 1})},
		{"weight zero", w.body(map[string]any{"gear_weight": 0, "gear_weight_source": "maker"})},
		{"weight negative", w.body(map[string]any{"gear_weight": -5, "gear_weight_source": "maker"})},
		{"weight fraction", w.body(map[string]any{"gear_weight": 1.5, "gear_weight_source": "maker"})},
		{"weight string", w.body(map[string]any{"gear_weight": "100", "gear_weight_source": "maker"})},
		{"weight too large", w.body(map[string]any{"gear_weight": int64(math.MaxInt32) + 1, "gear_weight_source": "weighed"})},
		{"weight without source", w.body(map[string]any{"gear_weight": 100})},
		{"source without weight", w.body(map[string]any{"gear_weight_source": "weighed"})},
		{"unknown source", w.body(map[string]any{"gear_weight": 100, "gear_weight_source": "guess"})},
		{"closet count zero", w.body(map[string]any{"closet_count": 0})},
		{"closet count text", w.body(map[string]any{"closet_count": "x"})},
		{"max container weight fraction", w.body(map[string]any{"max_container_weight": 1.5})},
		{"size not a string", w.body(map[string]any{"gear_size_definition": 3})},
		{"not an object", `[1,2]`},
		{"not JSON", `{"gear_name":`},
		{"empty body", ``},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := w.counts()
			r := w.put(w.tokA, tc.body)
			if r.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", r.Code, r.Body.String())
			}
			if w.counts() != before {
				t.Errorf("counts %v -> %v: a refused request stored something", before, w.counts())
			}
		})
	}

	// The largest weight the catalog readers can hold is accepted, and the
	// gear still lists.
	res := w.create(w.tokA, w.body(map[string]any{"gear_weight": math.MaxInt32, "gear_weight_source": "maker"}))
	if res.Gear.Weight == nil || *res.Gear.Weight != math.MaxInt32 {
		t.Errorf("max weight response = %v", res.Gear.Weight)
	}
	if names, _ := w.listNames(w.tokA, "/api/v1/gear/list?limit=100"); !containsString(names, "zz-ng-gear") {
		t.Errorf("gear with the largest weight does not list for its owner: %v", names)
	}
}

// ARS-001 section 1 and BR-032 AC-1: an unknown maker is a hidden target, 404
// before a field error is 400, and a maker that is hidden from the caller gets
// the same 404 body. A sub-category that does not exist is invalid input: 400,
// with nothing stored, and never the 404 of a hidden target.
func TestNewGear_UnknownMakerIs404AndUnknownSubCategoryIs400(t *testing.T) {
	w := newNGWorld(t)
	before := w.counts()

	unknownMaker := w.put(w.tokA, w.body(map[string]any{"new_manufacture_name": nil, "manufacture_id": 999999}))
	for name, body := range map[string]map[string]any{
		"unknown maker, blank name":            w.body(map[string]any{"new_manufacture_name": nil, "manufacture_id": 999999, "gear_name": ""}),
		"unknown maker, no category":           w.body(map[string]any{"new_manufacture_name": nil, "manufacture_id": 999999, "gear_category_id": nil}),
		"unknown maker with a new maker name":  w.body(map[string]any{"manufacture_id": 999999}),
		"unknown maker, weight without source": w.body(map[string]any{"new_manufacture_name": nil, "manufacture_id": 999999, "gear_weight": 5}),
		"unknown maker, unknown category":      w.body(map[string]any{"new_manufacture_name": nil, "manufacture_id": 999999, "gear_category_id": 999999}),
	} {
		r := w.put(w.tokA, body)
		if r.Code != http.StatusNotFound {
			t.Errorf("%s = %d %s, want 404", name, r.Code, r.Body.String())
		} else if errBody(r) != errBody(unknownMaker) {
			t.Errorf("%s answers %q, want the unknown-maker body %q", name, errBody(r), errBody(unknownMaker))
		}
	}

	for name, body := range map[string]map[string]any{
		"unknown category":             w.body(map[string]any{"gear_category_id": 999999}),
		"unknown category, new maker":  w.body(map[string]any{"gear_category_id": 999999, "new_manufacture_name": "zz-ng-new-maker", "manufacture_id": nil}),
		"unknown category, private":    w.body(map[string]any{"gear_category_id": 999999, "catalog_state": "private"}),
		"unknown category, blank name": w.body(map[string]any{"gear_category_id": 999999, "gear_name": ""}),
		"unknown category, bad state":  w.body(map[string]any{"gear_category_id": 999999, "catalog_state": "x"}),
		"negative category":            w.body(map[string]any{"gear_category_id": -1}),
		"zero category":                w.body(map[string]any{"gear_category_id": 0}),
	} {
		if r := w.put(w.tokA, body); r.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", name, r.Code, r.Body.String())
		}
	}
	if w.counts() != before {
		t.Errorf("counts %v -> %v: a refused request stored something", before, w.counts())
	}
}

func TestNewGear_RequiresSignIn(t *testing.T) {
	w := newNGWorld(t)
	before := w.counts()
	expectStatus(t, w.put("", w.body(nil)), http.StatusUnauthorized)
	expectStatus(t, w.put("not-a-token", w.body(nil)), http.StatusUnauthorized)
	if w.counts() != before {
		t.Errorf("counts changed without a token: %v -> %v", before, w.counts())
	}
}

// BR-017: nothing in the body decides who owns the registration, who created
// the gear or what state it gets.
func TestNewGear_RequestCannotChooseOwnerOrState(t *testing.T) {
	w := newNGWorld(t)
	existing := w.env.SeedRegistration(w.b, w.approved) // the ID a body must not be able to take over
	res := w.create(w.tokA, w.body(map[string]any{
		"catalog_state": "catalog", "usergear_user_id": w.b, "user_id": w.b, "gear_creator_user_id": w.b,
		"gear_catalog_state": "approved", "gearCatalogState": "approved", "gear_id": w.approved, "gear_review_round": 0,
		"usergear_registration_id": existing, "gear_is_container": true, "gear_state_reason": "x",
	}))
	g := w.storedGear(res.Gear.ID)
	if g.State != "waiting" || g.Round != 1 || !eqPtr(g.Creator, w.a) || res.Gear.ID == w.approved || res.Gear.IsContainer || res.Gear.Reason != nil {
		t.Errorf("gear = %+v (response id %d), want a's waiting contribution under a new ID", g, res.Gear.ID)
	}
	if user, gear, _, _, _ := w.storedRegistration(res.Registration.ID); user != w.a || gear != res.Gear.ID || res.Registration.ID == existing {
		t.Errorf("registration owner = %d gear %d id %d", user, gear, res.Registration.ID)
	}
	if user, gear, _, _, _ := w.storedRegistration(existing); user != w.b || gear != w.approved {
		t.Errorf("the existing registration changed: owner %d gear %d", user, gear)
	}
}

// BR-032 AC-6 and AC-7: a name that looks like existing gear is not refused,
// and the container capability follows the sub-category.
func TestNewGear_DuplicateNameAllowedAndCapabilityFollowsCategory(t *testing.T) {
	w := newNGWorld(t)
	w.create(w.tokA, w.body(map[string]any{"gear_name": "zz-approved-tent", "manufacture_id": 1, "new_manufacture_name": nil, "catalog_state": "catalog"}))
	w.create(w.tokA, w.body(map[string]any{"gear_name": "zz-approved-tent", "manufacture_id": 1, "new_manufacture_name": nil, "catalog_state": "catalog"}))

	plain := w.create(w.tokA, w.body(nil))
	bag := w.create(w.tokA, w.body(map[string]any{"gear_name": "zz-ng-bag", "gear_category_id": w.box}))
	if plain.Gear.IsContainer || plain.Registration.IsContainer {
		t.Errorf("plain sub-category reports container: %+v", plain)
	}
	if !bag.Gear.IsContainer || !bag.Registration.IsContainer {
		t.Errorf("container sub-category reports no container: %+v", bag)
	}
	if w.storedGear(bag.Gear.ID).Top != w.top {
		t.Errorf("top category not taken from the sub-category")
	}
}

// An injected failure at the last step or in the middle leaves no gear, no
// maker and no registration (BR-032 AC-2, ADR-005 D-3), and the same request
// succeeds once the fault is gone.
func TestNewGear_FailureRollsBackEverything(t *testing.T) {
	for _, tc := range []struct{ name, table string }{
		{"registration step", "user_gear_registrations"},
		{"gear step", "gear"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newNGWorld(t)
			before := w.counts()
			trigger := "zz_fail_" + tc.table
			if _, err := w.env.DB.Exec(`CREATE TRIGGER ` + trigger + ` BEFORE INSERT ON ` + tc.table + ` BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
				t.Fatal(err)
			}
			for _, state := range []string{"private", "catalog"} {
				r := w.put(w.tokA, w.body(map[string]any{"catalog_state": state, "gear_weight": 50, "gear_weight_source": "weighed"}))
				expectStatus(t, r, http.StatusInternalServerError)
				if strings.Contains(r.Body.String(), "injected") {
					t.Errorf("500 body leaks the database message: %s", r.Body.String())
				}
				if w.counts() != before {
					t.Fatalf("%s: counts %v -> %v: a failed request left rows behind", state, before, w.counts())
				}
			}
			if n := w.env.Logs.FilterMessageSnippet("new gear failed").Len(); n != 2 {
				t.Errorf("logged %d failures, want 2", n)
			}
			if _, err := w.env.DB.Exec(`DROP TRIGGER ` + trigger); err != nil {
				t.Fatal(err)
			}
			w.create(w.tokA, w.body(nil))
			if got := w.counts(); got != [3]int{before[0] + 1, before[1] + 1, before[2] + 1} {
				t.Errorf("counts after a good request = %v from %v", got, before)
			}
		})
	}
}

// OC-002 with state created only through the API: A adds a private item and a
// contribution, each with a new maker. Nobody else (another user, an admin) can
// see, find or use them; A sees both, marked with their state; the item and
// bag work in A's loadout, and a public view leaves them out but counts their
// weight (BR-037 AC-2, AC-3, AC-6; BR-032 AC-3, AC-7).
func TestNewGear_StateCreatedThroughTheApiIsInvisibleToOthers(t *testing.T) {
	w := newNGWorld(t)
	priv := w.create(w.tokA, w.body(map[string]any{
		"gear_name": "zz-ng-private-item", "new_manufacture_name": "ZzNgPrivMaker", "gear_weight": 120, "gear_weight_source": "weighed"}))
	wait := w.create(w.tokA, w.body(map[string]any{
		"gear_name": "zz-ng-waiting-item", "new_manufacture_name": "ZzNgWaitMaker", "catalog_state": "catalog", "gear_weight": 300, "gear_weight_source": "maker"}))
	bag := w.create(w.tokA, w.body(map[string]any{
		"gear_name": "zz-ng-private-bag", "new_manufacture_name": "ZzNgBagMaker", "gear_category_id": w.box, "gear_weight": 400, "gear_weight_source": "weighed"}))
	privMaker, waitMaker := w.storedGear(priv.Gear.ID).Maker, w.storedGear(wait.Gear.ID).Maker
	markers := []string{"zz-ng-", "ZzNg"}

	unknownGear := func(tok, path string) (int, string) { return w.get(tok, strings.Replace(path, "{id}", "999999", 1)) }
	for _, who := range []struct{ name, tok string }{{"b", w.tokB}, {"admin", w.tokC}} {
		paths := []string{
			"/api/v1/gear/list?limit=100",
			"/api/v1/gear/search?limit=100&searchType=contains&searchString=zz-ng",
			"/api/v1/gear/search?limit=100&searchType=contains&searchString=Ng",
			"/api/v1/manufacture/list?limit=100",
		}
		for _, p := range paths {
			code, body := w.get(who.tok, p)
			if code != http.StatusOK {
				t.Fatalf("%s GET %s = %d %s", who.name, p, code, body)
			}
			for _, m := range markers {
				if strings.Contains(body, m) {
					t.Errorf("%s GET %s leaks %q: %s", who.name, p, m, body)
				}
			}
		}
		for _, id := range []int64{priv.Gear.ID, wait.Gear.ID, bag.Gear.ID} {
			p := fmt.Sprintf("/api/v1/gear/%d/get", id)
			code, body := w.get(who.tok, p)
			wantCode, wantBody := unknownGear(who.tok, "/api/v1/gear/{id}/get")
			if code != wantCode || body != wantBody {
				t.Errorf("%s GET %s = %d %q, want the unknown-gear response %d %q", who.name, p, code, body, wantCode, wantBody)
			}
			r := w.env.Do(http.MethodPut, "/api/v1/usergear/insert", who.tok, fmt.Sprintf(`{"usergear_gear_id":%d}`, id))
			if r.Code != http.StatusNotFound {
				t.Errorf("%s registering gear %d = %d %s, want 404", who.name, id, r.Code, r.Body.String())
			}
		}
		for _, id := range []int64{privMaker, waitMaker} {
			p := fmt.Sprintf("/api/v1/manufacture/%d/get", id)
			code, body := w.get(who.tok, p)
			// The unknown-ID body repeats the requested ID, so compare with
			// an unknown ID written as this one.
			wantCode, wantBody := w.get(who.tok, "/api/v1/manufacture/999999/get")
			wantBody = strings.ReplaceAll(wantBody, "999999", fmt.Sprint(id))
			if code != wantCode || body != wantBody {
				t.Errorf("%s GET %s = %d %q, want the unknown-maker response %d %q", who.name, p, code, body, wantCode, wantBody)
			}
		}
	}
	// The other user's own registrations never show them either.
	code, body := w.get(w.tokB, fmt.Sprintf("/api/v1/usergear/%d/list", w.b))
	if code != http.StatusOK || strings.Contains(body, "zz-ng-") {
		t.Errorf("b's registration list = %d %s", code, body)
	}

	// A sees them, marked.
	names, _ := w.listNames(w.tokA, "/api/v1/gear/list?limit=100")
	for _, n := range []string{"zz-ng-private-item", "zz-ng-waiting-item", "zz-ng-private-bag"} {
		if !containsString(names, n) {
			t.Errorf("a's gear list lacks %s: %v", n, names)
		}
	}
	code, body = w.get(w.tokA, "/api/v1/manufacture/list?limit=100")
	if code != http.StatusOK || !strings.Contains(body, "ZzNgPrivMaker") || !strings.Contains(body, "ZzNgWaitMaker") {
		t.Errorf("a's maker list = %d %s", code, body)
	}
	for id, want := range map[int64]string{priv.Gear.ID: "private", wait.Gear.ID: "waiting"} {
		code, body := w.get(w.tokA, fmt.Sprintf("/api/v1/gear/%d/get", id))
		if code != http.StatusOK || !strings.Contains(body, `"gear_catalog_state": "`+want+`"`) {
			t.Errorf("a reading gear %d = %d %s, want state %s", id, code, body, want)
		}
	}

	// Use in A's loadout: the private item as an item, the private bag as a bag.
	lo := w.env.seedLO(w.a, true, "ng-slug")
	path := fmt.Sprintf("/api/v1/loadout/%d", lo)
	expectStatus(t, w.env.Do(http.MethodPut, path+"/item/insert", w.tokA, map[string]any{"usergear_registration_id": priv.Registration.ID, "quantity": 1}), http.StatusCreated)
	expectStatus(t, w.env.Do(http.MethodPut, path+"/item/insert", w.tokA, map[string]any{"usergear_registration_id": wait.Registration.ID, "quantity": 1}), http.StatusCreated)
	expectStatus(t, w.env.Do(http.MethodPut, path+"/place/insert", w.tokA, map[string]any{"place_kind": "bag", "usergear_registration_id": bag.Registration.ID}), http.StatusCreated)
	r := w.env.Do(http.MethodGet, path+"/full", w.tokA, nil)
	expectStatus(t, r, http.StatusOK)
	var full struct {
		Places []struct {
			Kind  string  `json:"place_kind"`
			State *string `json:"gear_catalog_state"`
		} `json:"places"`
		Items []struct {
			Name  string  `json:"gear_name"`
			State *string `json:"gear_catalog_state"`
		} `json:"items"`
	}
	decodeJSON(t, r, &full)
	states := map[string]string{}
	for _, it := range full.Items {
		if it.State != nil {
			states[it.Name] = *it.State
		}
	}
	bagState := ""
	for _, p := range full.Places {
		if p.Kind == "bag" && p.State != nil {
			bagState = *p.State
		}
	}
	if states["zz-ng-private-item"] != "private" || states["zz-ng-waiting-item"] != "waiting" || bagState != "private" {
		t.Errorf("loadout reports item states %v and bag state %q", states, bagState)
	}

	// The public view lists neither item, shows no detail of them, and still
	// counts their weight: 120 + 300 + the bag's own 400.
	pub := w.env.Do(http.MethodGet, "/api/v1/public/loadout/ng-slug/items", "", nil)
	expectStatus(t, pub, http.StatusOK)
	for _, m := range markers {
		if strings.Contains(pub.Body.String(), m) {
			t.Errorf("public items leak %q: %s", m, pub.Body.String())
		}
	}
	var items []map[string]any
	decodeJSON(t, pub, &items)
	if len(items) != 0 {
		t.Errorf("public items = %v, want none", items)
	}
	pl := w.env.Do(http.MethodGet, "/api/v1/public/loadout/ng-slug", "", nil)
	expectStatus(t, pl, http.StatusOK)
	var total struct {
		Total float64 `json:"total_weight"`
	}
	decodeJSON(t, pl, &total)
	if total.Total != 820 {
		t.Errorf("public total_weight = %v, want 820 (hidden weight still counts)", total.Total)
	}
}

// Concurrent requests each get their own complete pair: one gear row with one
// registration of its creator, one new maker each, nothing shared or lost.
func TestNewGear_ConcurrentRequestsEachGetOnePair(t *testing.T) {
	w := newNGWorld(t)
	before := w.counts()
	const n = 12
	var wg sync.WaitGroup
	results := make([]*httptest.ResponseRecorder, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			state, tok := "private", w.tokA
			if i%3 == 1 {
				state = "catalog"
			}
			if i%3 == 2 {
				tok = w.tokC
			}
			results[i] = w.put(tok, w.body(map[string]any{"gear_name": fmt.Sprintf("zz-ng-%d", i), "catalog_state": state, "new_manufacture_name": fmt.Sprintf("ZzNgMaker%d", i)}))
		}()
	}
	wg.Wait()
	for i, r := range results {
		if r.Code != http.StatusCreated {
			t.Fatalf("request %d = %d %s", i, r.Code, r.Body.String())
		}
		var res ngResult
		decodeJSON(t, r, &res)
		if w.env.Count("user_gear_registrations", "gearId = ?", res.Gear.ID) != 1 || res.Registration.GearID != res.Gear.ID {
			t.Errorf("request %d: gear %d does not have exactly its one registration", i, res.Gear.ID)
		}
	}
	if got := w.counts(); got != [3]int{before[0] + n, before[1] + n, before[2] + n} {
		t.Errorf("counts after %d requests = %v from %v", n, got, before)
	}
	if bad := w.env.Count("gear", "gearCatalogState <> 'approved' AND gearCreatorUserId IS NULL"); bad != 0 {
		t.Errorf("%d hidden gear rows without a creator", bad)
	}
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
