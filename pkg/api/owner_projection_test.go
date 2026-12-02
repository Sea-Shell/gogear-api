package endpoints

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Owner-facing projection of hidden gear and the stable contributed name
// (BR-002 AC-3, BR-034 AC-1, BR-037 AC-3, BR-030 AC-1; ARS-001 sections 3 and
// 4, milestone D). Hidden state is created through the real routes where the
// test is about a transition, and seeded by SQL where it is about a read.

type ownerGearRead struct {
	Name   string  `json:"gear_name"`
	State  *string `json:"gear_catalog_state"`
	Reason *string `json:"gear_state_reason"`
}

func (w *visWorld) ownerReads(tok, path string) map[string]ownerGearRead {
	w.env.T.Helper()
	var payload struct {
		Items []ownerGearRead `json:"items"`
	}
	r := w.env.Do(http.MethodGet, path, tok, nil)
	expectStatus(w.env.T, r, http.StatusOK)
	decodeJSON(w.env.T, r, &payload)
	out := map[string]ownerGearRead{}
	for _, it := range payload.Items {
		out[it.Name] = it
	}
	return out
}

// The catalog list and search report the state and the decline reason of the
// caller's own hidden gear; nobody else sees that gear at all, and a reason
// does not outlive the next review round.
func TestOwnerReads_CatalogListAndSearchReportStateAndReason(t *testing.T) {
	w := newVisWorld(t)
	if _, err := w.env.DB.Exec(`UPDATE gear SET gearStateReason = 'zz-stale' WHERE gearId IN (?, ?, ?)`, w.waiting, w.private, w.approved); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/gear/list?limit=100", "/api/v1/gear/search?limit=100&q=zz-"} {
		got := w.ownerReads(w.tokA, path)
		if g := got[hiddenDeclinedName]; g.State == nil || *g.State != "not_approved" || g.Reason == nil || *g.Reason != hiddenDeclineReason {
			t.Errorf("%s declined gear = %+v, want not_approved with its reason", path, g)
		}
		if g := got[hiddenWaitingName]; g.State == nil || *g.State != "waiting" || g.Reason != nil {
			t.Errorf("%s waiting gear = %+v, want waiting without a reason", path, g)
		}
		if g := got[hiddenPrivateName]; g.State == nil || *g.State != "private" || g.Reason != nil {
			t.Errorf("%s private gear = %+v, want private without a reason", path, g)
		}
		if g := got["zz-approved-tent"]; g.State == nil || *g.State != "approved" || g.Reason != nil {
			t.Errorf("%s approved gear = %+v, want approved without a reason", path, g)
		}
		for _, other := range []string{w.tokB, w.tokC} {
			r := w.env.Do(http.MethodGet, path, other, nil)
			expectStatus(t, r, http.StatusOK)
			for _, m := range []string{hiddenDeclinedName, hiddenDeclineReason, hiddenWaitingName, hiddenPrivateName, "zz-stale"} {
				if strings.Contains(r.Body.String(), m) {
					t.Errorf("%s leaks %q to someone who is not the creator", path, m)
				}
			}
		}
	}

	// Sending the declined gear again clears the reason from every read.
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/submit", w.declined), w.tokA, nil), http.StatusOK)
	if g := w.ownerReads(w.tokA, "/api/v1/gear/list?limit=100")[hiddenDeclinedName]; g.State == nil || *g.State != "waiting" || g.Reason != nil {
		t.Errorf("declined gear after it was sent again = %+v, want waiting without a reason", g)
	}
}

// A bag place reports the state and the decline reason of its gear to the
// owner; Worn and Last minute report neither.
func TestOwnerReads_BagPlaceReportsReason(t *testing.T) {
	w := newNGWorld(t)
	bag := w.env.seedVisGear("zz-declined-bag", 400, w.a, "not_approved", 1, hiddenDeclineReason, 1)
	if _, err := w.env.DB.Exec(`UPDATE gear SET gearTopCategoryId = ?, gearCategoryId = ? WHERE gearId = ?`, w.top, w.box, bag); err != nil {
		t.Fatal(err)
	}
	reg := w.env.SeedRegistration(w.a, bag)
	lo := w.env.seedLO(w.a, false, "")
	expectStatus(t, w.env.Do(http.MethodPut, fmt.Sprintf("/api/v1/loadout/%d/place/insert", lo), w.tokA,
		fmt.Sprintf(`{"place_kind":"bag","usergear_registration_id":%d}`, reg)), http.StatusCreated)

	read := func() (bagState, bagReason *string, others int) {
		var full struct {
			Places []struct {
				Kind   string  `json:"place_kind"`
				State  *string `json:"gear_catalog_state"`
				Reason *string `json:"gear_state_reason"`
			} `json:"places"`
		}
		r := w.env.Do(http.MethodGet, fmt.Sprintf("/api/v1/loadout/%d/full", lo), w.tokA, nil)
		expectStatus(t, r, http.StatusOK)
		decodeJSON(t, r, &full)
		for _, p := range full.Places {
			if p.Kind == "bag" {
				bagState, bagReason = p.State, p.Reason
			} else if p.State != nil || p.Reason != nil {
				others++
			}
		}
		return
	}
	if state, reason, others := read(); state == nil || *state != "not_approved" || reason == nil || *reason != hiddenDeclineReason || others != 0 {
		t.Errorf("bag place = %v %v (other places with gear metadata: %d), want not_approved with its reason", state, reason, others)
	}
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/submit", bag), w.tokA, nil), http.StatusOK)
	if state, reason, _ := read(); state == nil || *state != "waiting" || reason != nil {
		t.Errorf("bag place after the gear was sent again = %v %v, want waiting without a reason", state, reason)
	}
}

// BR-030 AC-1 keeps the snapshot of an item whose registration was deleted. The
// item reports the gear's state and reason only while it still names a gear row
// the owner may see; a gear row that is someone else's hidden gear, or that is
// not named at all, is a historical snapshot and gets no lifecycle metadata.
// The snapshot name is never replaced, and the public projection is unchanged:
// approved gear only, under the approved row's own name.
func TestOwnerDetachedItems_StateOnlyForTheSameVisibleGear(t *testing.T) {
	w := newVisWorld(t)
	lo := w.env.seedLO(w.a, true, "trip")

	detach := func(gear int64) int64 {
		w.env.T.Helper()
		reg := w.env.SeedRegistration(w.a, gear)
		item := w.env.seedRegItem(lo, reg, 0, 1)
		expectStatus(t, w.env.Do(http.MethodDelete, fmt.Sprintf("/api/v1/usergear/registration/%d/delete", reg), w.tokA, nil), http.StatusOK)
		return item
	}
	waiting, declined, private, approved := detach(w.waiting), detach(w.declined), detach(w.private), detach(w.approved)
	// The same snapshot kinds that no longer name the owner's visible gear.
	foreign, unnamed := detach(w.approved2), detach(w.approved2)
	w.env.mustExec(`UPDATE loadout_items SET detachedGearId = ? WHERE loadoutItemId = ?`, w.bWaiting, foreign)
	w.env.mustExec(`UPDATE loadout_items SET detachedGearId = NULL WHERE loadoutItemId = ?`, unnamed)

	type owned struct {
		ID     int64   `json:"loadout_item_id"`
		Name   string  `json:"gear_name"`
		State  *string `json:"gear_catalog_state"`
		Reason *string `json:"gear_state_reason"`
	}
	read := func() map[int64]owned {
		var list []owned
		r := w.env.Do(http.MethodGet, fmt.Sprintf("/api/v1/loadout/%d/item/list", lo), w.tokA, nil)
		expectStatus(t, r, http.StatusOK)
		decodeJSON(t, r, &list)
		out := map[int64]owned{}
		for _, it := range list {
			out[it.ID] = it
		}
		return out
	}
	check := func(got map[int64]owned) {
		t.Helper()
		want := []struct {
			item          int64
			name          string
			state, reason string
		}{
			{waiting, hiddenWaitingName, "waiting", ""},
			{declined, hiddenDeclinedName, "not_approved", hiddenDeclineReason},
			{private, hiddenPrivateName, "private", ""},
			{approved, "zz-approved-tent", "approved", ""},
			{foreign, "zz-approved-stove", "", ""}, // the snapshot name stays; no state of b's gear
			{unnamed, "zz-approved-stove", "", ""},
		}
		for _, c := range want {
			g := got[c.item]
			stateOK := (c.state == "" && g.State == nil) || (g.State != nil && *g.State == c.state)
			reasonOK := (c.reason == "" && g.Reason == nil) || (g.Reason != nil && *g.Reason == c.reason)
			if g.Name != c.name || !stateOK || !reasonOK {
				t.Errorf("detached item %d = %+v, want name %q state %q reason %q", c.item, g, c.name, c.state, c.reason)
			}
		}
	}
	check(read())

	// The public projection lists approved gear only, under the approved row's
	// own name, with no state or reason fields, and nothing hidden.
	r := w.env.Do(http.MethodGet, "/api/v1/public/loadout/trip/items", "", nil)
	expectStatus(t, r, http.StatusOK)
	body := r.Body.String()
	expectNoMarkers(t, "the public items", body)
	if !strings.Contains(body, "zz-approved-tent") || strings.Contains(body, "gear_catalog_state") || strings.Contains(body, "gear_state_reason") {
		t.Errorf("public items = %s, want the approved gear without lifecycle fields", body)
	}

	// A decision moves the same item with the gear: approval drops the reason
	// and the state; a decline that was reset by sending again leaves no stale
	// reason.
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/submit", w.declined), w.tokA, nil), http.StatusOK)
	if g := read()[declined]; g.State == nil || *g.State != "waiting" || g.Reason != nil {
		t.Errorf("detached item after the gear was sent again = %+v, want waiting without a reason", g)
	}
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/approve", w.declined), w.tokC, nil), http.StatusOK)
	if g := read()[declined]; g.State == nil || *g.State != "approved" || g.Reason != nil {
		t.Errorf("detached item after approval = %+v, want approved without a reason", g)
	}

	// Another user's loadout read never carries the owner's hidden metadata.
	rb := w.env.Do(http.MethodGet, fmt.Sprintf("/api/v1/loadout/%d/item/list", lo), w.tokB, nil)
	if strings.Contains(rb.Body.String(), hiddenDeclineReason) || strings.Contains(rb.Body.String(), hiddenWaitingName) {
		t.Errorf("another user's read of the loadout items leaks hidden metadata: %d %s", rb.Code, rb.Body.String())
	}
}

// BR-034 AC-1: the contributor's list keeps the name the contribution had when
// an admin approved it, however the gear is renamed afterwards. The name is the
// contributor's current name at approval, not the first name sent. Declined,
// waiting and merged outcomes keep their own names, and no other read of the
// gear changes.
func TestContributorList_KeepsTheNameAtApprovalAfterAnAdminRename(t *testing.T) {
	w := newNGWorld(t)
	submit := func(name string) int64 {
		return w.create(w.tokA, w.body(map[string]any{"gear_name": name, "catalog_state": "catalog"})).Gear.ID
	}
	listed := func() map[string]ownerGearRead {
		var items []struct {
			ID     *int64  `json:"gear_id"`
			Name   string  `json:"gear_name"`
			State  string  `json:"gear_catalog_state"`
			Reason *string `json:"gear_state_reason"`
		}
		r := w.env.Do(http.MethodGet, "/api/v1/contribution/list", w.tokA, nil)
		expectStatus(t, r, http.StatusOK)
		decodeJSON(t, r, &items)
		out := map[string]ownerGearRead{}
		for _, it := range items {
			state := it.State
			out[it.Name] = ownerGearRead{Name: it.Name, State: &state, Reason: it.Reason}
		}
		return out
	}

	// X: renamed by its contributor while waiting, then approved, then renamed by an admin.
	x := submit("zz-first-name")
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/update", x), w.tokA, map[string]any{"gear_name": "zz-name-at-approval"}), http.StatusOK)
	// Y: declined, edited, sent again, approved.
	y := submit("zz-y-first")
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/decline", y), w.tokC, map[string]any{"reason": "zz-why"}), http.StatusOK)
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/update", y), w.tokA, map[string]any{"gear_name": "zz-y-final"}), http.StatusOK)
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/submit", y), w.tokA, nil), http.StatusOK)
	// Z stays waiting, W is declined.
	z := submit("zz-z-waiting")
	wd := submit("zz-w-declined")
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/decline", wd), w.tokC, map[string]any{"reason": "zz-w-why"}), http.StatusOK)

	for _, id := range []int64{x, y} {
		expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/approve", id), w.tokC, nil), http.StatusOK)
	}
	for id, name := range map[int64]string{x: "zz-admin-renamed-x", y: "zz-admin-renamed-y"} {
		expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", id), w.tokC, map[string]any{"gear_name": name}), http.StatusOK)
	}

	got := listed()
	for name, state := range map[string]string{"zz-name-at-approval": "approved", "zz-y-final": "approved", "zz-z-waiting": "waiting", "zz-w-declined": "not_approved"} {
		if g, ok := got[name]; !ok || *g.State != state {
			t.Errorf("contributor list has %q = %+v (present %v), want state %s; list: %v", name, g, ok, state, got)
		}
	}
	if g := got["zz-w-declined"]; g.Reason == nil || *g.Reason != "zz-w-why" {
		t.Errorf("declined entry = %+v, want its reason", g)
	}
	for _, renamed := range []string{"zz-admin-renamed-x", "zz-admin-renamed-y", "zz-first-name", "zz-y-first"} {
		if _, ok := got[renamed]; ok {
			t.Errorf("contributor list shows %q, want only the name at approval", renamed)
		}
	}
	if len(got) != 4 {
		t.Errorf("contributor list = %v, want 4 entries", got)
	}

	// The ordinary catalog reads show the admin's rename: only the list differs.
	if names, _ := w.listNames(w.tokB, "/api/v1/gear/list?limit=100"); !containsString(names, "zz-admin-renamed-x") || containsString(names, "zz-name-at-approval") {
		t.Errorf("catalog list for another user = %v, want the admin's rename and not the contributed name", names)
	}
	_ = z

	// The stored contributed name is written once: nothing changes it again,
	// not even a direct write (the rename went to gearName only).
	var contributed, current string
	if err := w.env.DB.QueryRow(`SELECT gearContributedName, gearName FROM gear WHERE gearId = ?`, x).Scan(&contributed, &current); err != nil {
		t.Fatal(err)
	}
	if contributed != "zz-name-at-approval" || current != "zz-admin-renamed-x" {
		t.Errorf("stored names = %q and %q", contributed, current)
	}
	if _, err := w.env.DB.Exec(`UPDATE gear SET gearContributedName = 'zz-forged' WHERE gearId = ?`, x); err == nil || !strings.Contains(err.Error(), "contributed name") {
		t.Errorf("a direct change of the contributed name = %v, want the database guard", err)
	}
	if n := w.env.Count("gear", "gearContributedName IS NOT NULL"); n != 2 {
		t.Errorf("gear with a contributed name = %d, want only the two approved contributions", n)
	}
}
