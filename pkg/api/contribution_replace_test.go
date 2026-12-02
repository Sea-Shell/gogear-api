package endpoints

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// POST /contribution/:gear/replace (BR-034 AC-3 to AC-6; BR-037; BR-018 AC-4;
// OC-002 G-1 to G-4; ADR-005 D-1, D-4 and D-7 "Contributor routes"; ARS-001
// section 1 and section 4, milestone D "Contributor-route order"; T-D9, T-D12,
// T-D13, T-D26).
//
// These tests drive the assembled route: the real router and route
// registration main uses, the real JWT middleware, the real handler and the
// real replaceContribution write on a file database opened with
// utils.SQLiteDSN (WAL, BEGIN IMMEDIATE, foreign keys on). The write itself is
// tested at function level in contribution_close_test.go; what is added here
// is the route around it: request parsing, refusal order and bodies as a
// client sees them, the response, logging and rollback of a failure, and
// concurrency between real requests.
//
// Fixture limits, so a green run is not read as more than it is:
//
//   - The contribution, its registrations, the loadout, items, bags, ticks,
//     notes, roles and container links are created through real routes with
//     real tokens (newCLWorld). Written by SQL fixtures here, not through the
//     review routes (which are tested in contribution_review_test.go): a declined
//     contribution ("not_approved") and an approved one, the earlier
//     merged and withdrawn closure rows are inserted by SQL, one legacy
//     loadout item is seeded as the other loadout tests seed it, and one
//     loadout is made public by SQL.
//   - Failures of the write are injected with database triggers that abort one
//     step. They prove that the route rolls back and answers a generic 500;
//     they are not a model of real disk or lock failures.
//   - This file does not drive the review routes, so a race between a replace
//     and an admin decision is only the sequence "the approval has committed,
//     then the replace runs" (T-D13; the real-route races are in
//     contribution_review_test.go); contributor routes make no observation, so that
//     sequence is the race outcome ADR-005 D-7 specifies. The race tests below
//     are between real routes only: two replaces, a replace and an edit, a
//     replace and the creator's account deletion. They overlap requests; they
//     do not force an interleaving, so each outcome allowed by the contract is
//     accepted and the invariants are what is asserted.
//   - Own codes (BR-035) do not exist before milestone E.

type replaceReply struct {
	ReplacedBy struct {
		GearID *int64 `json:"gear_id"`
		Name   string `json:"gear_name"`
		State  string `json:"gear_catalog_state"`
	} `json:"replaced_by"`
	Registrations int64 `json:"registrations"`
}

func (w *clWorld) replace(tok string, id any, body any) (int, string) {
	w.env.T.Helper()
	r := w.post(tok, id, "replace", body)
	return r.Code, errBody(r)
}

func (w *clWorld) replaceOK(tok string, id, target int64) replaceReply {
	w.env.T.Helper()
	r := w.post(tok, id, "replace", map[string]any{"gear_id": target})
	expectStatus(w.env.T, r, http.StatusOK)
	var got replaceReply
	decodeJSON(w.env.T, r, &got)
	return got
}

func (w *clWorld) gearName(id int64) string {
	w.env.T.Helper()
	var name string
	if err := w.env.DB.QueryRow(`SELECT gearName FROM gear WHERE gearId = ?`, id).Scan(&name); err != nil {
		w.env.T.Fatal(err)
	}
	return name
}

// registrationGears is user's registration -> gear map, to see which gear a
// user's registrations refer to (the table snapshot leaves gearId out).
func (w *clWorld) registrationGears(user int64) string {
	w.env.T.Helper()
	return strings.Join(idPairs(w.ids2(`SELECT userGearRegistrationId, gearId FROM user_gear_registrations WHERE userId = ? ORDER BY 1`, user)), " ")
}

func (w *clWorld) ids2(query string, args ...any) [][2]int64 {
	w.env.T.Helper()
	rows, err := w.env.DB.Query(query, args...)
	if err != nil {
		w.env.T.Fatal(err)
	}
	defer rows.Close()
	var out [][2]int64
	for rows.Next() {
		var p [2]int64
		if err := rows.Scan(&p[0], &p[1]); err != nil {
			w.env.T.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func idPairs(ps [][2]int64) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = fmt.Sprintf("%d>%d", p[0], p[1])
	}
	return out
}

// BR-034 AC-3 and AC-4 of BR-033 (nothing lost), through the route: replacing a
// waiting or a declined contribution moves A's registrations to the approved
// gear and deletes the contribution; every value A provided is read back
// through the API unchanged, and only the gear the items report changes. Rows
// of B and of every table are byte for byte the same except for the source
// gear, its unused pending maker, one withdrawn closure, the registrations'
// gearId and the detached items' detachedGearId. The ID is then closed for
// everyone (OC-002 G-2, G-4), and other hidden gear of A stays hidden from B.
func TestReplaceRoute_ReplacesAndKeepsEverythingTheUserProvided(t *testing.T) {
	for _, state := range []string{"waiting", "not_approved"} {
		t.Run(state, func(t *testing.T) {
			w := newCLWorld(t, state)
			e := w.env
			// A's other hidden gear, which a replace must leave exactly as hidden as it was.
			otherWaiting := w.contribute(w.tokA, "zz-cl-other-waiting", nil).Gear.ID
			otherPrivate := w.private(w.tokA, "zz-cl-other-private", nil).Gear.ID

			beforeFull := w.full(w.tokA, w.lo)
			beforeItems, beforePlaces := w.keepsOf(beforeFull)
			before := w.snapshot(true)
			weightBefore := e.weight(w.lo)
			bRegs := w.registrationGears(w.b)
			gName := w.gearName(w.g)

			// The body names only the target: a client cannot choose the owner, the state or another user's rows (BR-017).
			r := w.post(w.tokA, w.x, "replace", map[string]any{
				"gear_id": w.g, "usergear_user_id": w.b, "user_id": w.b, "catalog_state": "private", "gear_catalog_state": "waiting",
			})
			expectStatus(t, r, http.StatusOK)
			var raw map[string]json.RawMessage
			decodeJSON(t, r, &raw)
			if len(raw) != 2 || raw["replaced_by"] == nil || raw["registrations"] == nil {
				t.Errorf("reply fields = %v, want exactly replaced_by and registrations", r.Body.String())
			}
			var got replaceReply
			decodeJSON(t, r, &got)
			if got.Registrations != 3 || ptrVal(got.ReplacedBy.GearID) != w.g || got.ReplacedBy.Name != gName || got.ReplacedBy.State != "approved" {
				t.Errorf("reply = %+v, want 3 registrations moved to approved %d %q", got, w.g, gName)
			}
			if n := e.Logs.FilterMessageSnippet("contribution replaced").Len(); n != 1 {
				t.Errorf("logged %d replaced events, want 1", n)
			}

			// Stored rows.
			sameTables(t, "after the replace route", before, w.snapshot(true))
			if got := w.ids(`SELECT userGearRegistrationId FROM user_gear_registrations WHERE gearId = ? ORDER BY 1`, w.g); !eqIDs(got, []int64{w.r1, w.r2, w.r4, w.bReg}) {
				t.Errorf("registrations of the target = %v, want A's %d %d %d and B's %d", got, w.r1, w.r2, w.r4, w.bReg)
			}
			if bRegs != w.registrationGears(w.b) {
				t.Errorf("B's registrations changed: %s -> %s", bRegs, w.registrationGears(w.b))
			}
			if e.Count("user_gear_registrations", "gearId = ?", w.x)+e.Count("loadout_items", "detachedGearId = ?", w.x) != 0 {
				t.Errorf("something still names the replaced contribution")
			}
			if e.Count("gear", "gearId = ?", w.x) != 0 || e.Count("manufacture", "manufactureId = ?", w.makerX) != 0 {
				t.Errorf("the contribution or its unused pending maker is still there")
			}
			var contributor int64
			var outcome string
			var cName, tName *string
			var tID *int64
			if err := e.DB.QueryRow(`SELECT contributorUserId, outcome, contributedGearName, targetGearId, targetGearName FROM gear_contribution_closures WHERE sourceGearId = ?`, w.x).
				Scan(&contributor, &outcome, &cName, &tID, &tName); err != nil {
				t.Fatalf("closure row: %v", err)
			}
			if contributor != w.a || outcome != "withdrawn" || cName != nil || tID != nil || tName != nil {
				t.Errorf("closure = %d %s %v %v %v, want A's withdrawn closure without names", contributor, outcome, cName, tID, tName)
			}

			// What A provided, read back through the API.
			afterFull := w.full(w.tokA, w.lo)
			afterItems, afterPlaces := w.keepsOf(afterFull)
			if strings.Join(beforeItems, "\n") != strings.Join(afterItems, "\n") {
				t.Errorf("items changed beyond their gear:\nbefore:\n%s\nafter:\n%s", strings.Join(beforeItems, "\n"), strings.Join(afterItems, "\n"))
			}
			if strings.Join(beforePlaces, "\n") != strings.Join(afterPlaces, "\n") {
				t.Errorf("places changed beyond their gear:\nbefore:\n%s\nafter:\n%s", strings.Join(beforePlaces, "\n"), strings.Join(afterPlaces, "\n"))
			}
			for _, id := range []int64{w.iW, w.i4, w.iLegacy} {
				if it := itemByID(t, afterFull, id); ptrVal(it.GearID) != w.g || it.GearName != gName || it.GearCatalogState == nil || *it.GearCatalogState != "approved" {
					t.Errorf("item %d reports %d %q %v, want the approved target %d %q", id, ptrVal(it.GearID), it.GearName, it.GearCatalogState, w.g, gName)
				}
			}
			if it := itemByID(t, afterFull, w.iDetached); ptrVal(it.GearID) != w.g || it.GearName != "zz-cl-x" {
				t.Errorf("the item of the deleted registration reports %d %q, want the target and its snapshot name zz-cl-x", ptrVal(it.GearID), it.GearName)
			}
			unit := func(id int64) string {
				it := itemByID(t, afterFull, id)
				return fmt.Sprintf("%d %s", ptrVal(it.UnitWeight), it.WeightSource)
			}
			if got := unit(w.iW); got != "280 guess" {
				t.Errorf("r2's item weighs %s, want its own measured 280 guess", got)
			}
			if got := unit(w.i4); got != "500 catalog" {
				t.Errorf("r4's item weighs %s, want the target's 500 catalog", got)
			}
			if got, want := e.weight(w.lo), weightBefore+250+500; got != want {
				t.Errorf("loadout total = %d, want %d", got, want)
			}
			if it := itemByID(t, afterFull, w.iK); ptrVal(it.PlaceID) != w.bagX || !it.Ticked || !it.Consumable || it.Quantity != 2 || it.Notes != "zz-pack-first" {
				t.Errorf("the item inside bag X lost a value: %+v", it)
			}
			if len(w.full(w.tokB, w.bLo).Items) != 2 {
				t.Errorf("B's loadout changed")
			}

			// The ID is closed: the unknown-ID answer for everyone, on the contribution routes and on ordinary reads.
			unknown := int64(999999)
			for who, tok := range map[string]string{"a": w.tokA, "b": w.tokB, "admin": w.tokC} {
				for _, op := range []string{"update", "submit", "replace"} {
					body := map[string]any{"gear_name": "zz-x", "gear_id": w.g}
					got := w.post(tok, w.x, op, body)
					want := w.post(tok, unknown, op, body)
					if got.Code != http.StatusNotFound || got.Code != want.Code || errBody(got) != errBody(want) {
						t.Errorf("%s %s on the replaced ID = %d %s, want the unknown-ID answer %d %s", who, op, got.Code, errBody(got), want.Code, errBody(want))
					}
				}
				got := e.Do(http.MethodGet, fmt.Sprintf("/api/v1/gear/%d/get", w.x), tok, nil)
				want := e.Do(http.MethodGet, fmt.Sprintf("/api/v1/gear/%d/get", unknown), tok, nil)
				if got.Code != want.Code || errBody(got) != errBody(want) || got.Code == http.StatusOK {
					t.Errorf("%s reading the replaced ID = %d %s, want the unknown-ID answer %d %s", who, got.Code, errBody(got), want.Code, errBody(want))
				}
				got = e.Do(http.MethodPut, "/api/v1/usergear/insert", tok, map[string]any{"usergear_gear_id": w.x})
				want = e.Do(http.MethodPut, "/api/v1/usergear/insert", tok, map[string]any{"usergear_gear_id": unknown})
				if got.Code != http.StatusNotFound || got.Code != want.Code || errBody(got) != errBody(want) {
					t.Errorf("%s registering the replaced ID = %d %s, want the unknown-ID answer %d %s", who, got.Code, errBody(got), want.Code, errBody(want))
				}
			}
			// A withdrawn contribution is not listed (BR-034 AC-1); nobody else lists it either.
			for who, tok := range map[string]string{"a": w.tokA, "b": w.tokB, "admin": w.tokC} {
				if containsString(coNames(w.list(tok)), "zz-cl-x") {
					t.Errorf("%s still lists the replaced contribution", who)
				}
			}
			if got := w.publicItems(); got != 5 {
				t.Errorf("public loadout lists %d items, want 5 (every item now names approved gear)", got)
			}

			// No widening: A's other hidden gear and its makers are still invisible to B and to an admin, and A still sees them.
			for who, tok := range map[string]string{"b": w.tokB, "admin": w.tokC} {
				for _, p := range []string{"/api/v1/gear/list?limit=100", "/api/v1/manufacture/list?limit=100",
					"/api/v1/gear/search?limit=100&searchType=contains&searchString=zz-cl"} {
					body := e.Do(http.MethodGet, p, tok, nil).Body.String()
					for _, leak := range []string{"zz-cl-other-waiting", "zz-cl-other-private", "ZzCozz-cl-other", "zz-cl-x"} {
						if strings.Contains(body, leak) {
							t.Errorf("%s GET %s shows %q after the replace", who, p, leak)
						}
					}
				}
				for _, id := range []int64{otherWaiting, otherPrivate} {
					got := e.Do(http.MethodGet, fmt.Sprintf("/api/v1/gear/%d/get", id), tok, nil)
					want := e.Do(http.MethodGet, fmt.Sprintf("/api/v1/gear/%d/get", unknown), tok, nil)
					if got.Code != want.Code || errBody(got) != errBody(want) {
						t.Errorf("%s reading A's other hidden gear %d = %d %s, want the unknown-ID answer", who, id, got.Code, errBody(got))
					}
				}
			}
			if g := w.storedGear(otherWaiting); g.State != "waiting" || !eqPtr(g.Creator, w.a) {
				t.Errorf("A's other waiting contribution changed: %+v", g)
			}
			if g := w.storedGear(otherPrivate); g.State != "private" || !eqPtr(g.Creator, w.a) {
				t.Errorf("A's other private item changed: %+v", g)
			}
		})
	}
}

// ARS-001 "Contributor-route order", BR-034 AC-3 to AC-5, BR-037, BR-018 AC-4,
// T-D9, T-D12, T-D26, over HTTP: source 404, then a malformed body 400, then
// target 404, then target is the source 400, then 409. Every refused request
// stores nothing, and every 404 for the source and every 404 for the target has
// the body of an unknown ID, for admins too (OC-002 G-1, G-2).
func TestReplaceRoute_RefusalOrderAndBodies(t *testing.T) {
	w := newCLWorld(t, "waiting")
	priv := w.private(w.tokA, "zz-cl-priv", nil).Gear.ID
	wait2 := w.contribute(w.tokA, "zz-cl-wait2", nil).Gear.ID
	decl := w.contribute(w.tokA, "zz-cl-decl", nil).Gear.ID
	w.decline(decl, "zz-cl-r", coT11)
	appr := w.contribute(w.tokA, "zz-cl-appr", nil).Gear.ID
	w.approve(appr, coT12)
	mergedID := w.merged(w.a, "zz-cl-merged", w.g, "zz-approved-tent", coT13)
	wdID := w.withdrawn(w.a, coT13)
	adminOwn := w.contribute(w.tokC, "zz-cl-admin-own", nil).Gear.ID // approved, round 0: not a contribution
	bWait := w.contribute(w.tokB, "zz-cl-b-wait", nil).Gear.ID
	bPriv := w.private(w.tokB, "zz-cl-b-priv", nil).Gear.ID
	unknown := int64(999999)
	g := map[string]any{"gear_id": w.g}
	to := func(id int64) map[string]any { return map[string]any{"gear_id": id} }

	// Each answer is compared with the answer to the same request on an
	// unknown source ID (or an unknown target ID), so "same as unknown" is
	// measured, not assumed.
	answerOf := func(tok string, id any, body any) string {
		code, msg := w.replace(tok, id, body)
		return fmt.Sprintf("%d %s", code, msg)
	}
	unknownSource := answerOf(w.tokA, unknown, g)
	unknownTarget := answerOf(w.tokA, w.x, to(unknown))
	if !strings.HasPrefix(unknownSource, "404 ") || !strings.HasPrefix(unknownTarget, "404 ") {
		t.Fatalf("unknown source %q, unknown target %q: want 404 both", unknownSource, unknownTarget)
	}
	closedAnswer := ""

	type tc struct {
		name string
		tok  string
		id   int64
		body any
		want string // "404 source", "404 target", "400", "409 closed", "409 private"
	}
	cases := []tc{
		// The source is not the caller's to replace: the unknown-ID answer, whatever the body.
		{"B on A's contribution", w.tokB, w.x, g, "404 source"},
		{"B on A's contribution, malformed body", w.tokB, w.x, `{}`, "404 source"},
		{"B on A's contribution, unknown target", w.tokB, w.x, to(unknown), "404 source"},
		{"admin on A's contribution", w.tokC, w.x, g, "404 source"},
		{"admin on A's contribution, malformed body", w.tokC, w.x, `not json`, "404 source"},
		{"admin on A's private item", w.tokC, priv, g, "404 source"},
		{"A on B's waiting contribution", w.tokA, bWait, g, "404 source"},
		{"A on B's private item", w.tokA, bPriv, g, "404 source"},
		{"admin on gear the admin added", w.tokC, adminOwn, g, "404 source"},
		{"admin on gear the admin added, malformed body", w.tokC, adminOwn, `{}`, "404 source"},
		{"A on A's own withdrawn closure", w.tokA, wdID, g, "404 source"},
		{"A on A's own withdrawn closure, malformed body", w.tokA, wdID, `{}`, "404 source"},
		{"A on an unknown ID, malformed body", w.tokA, unknown, `{}`, "404 source"},
		{"B on A's merged ID", w.tokB, mergedID, g, "404 source"},
		{"admin on A's approved contribution", w.tokC, appr, g, "404 source"},

		// The body, after the source (404 before 400).
		{"waiting source, empty object", w.tokA, w.x, `{}`, "400"},
		{"waiting source, null gear_id", w.tokA, w.x, `{"gear_id":null}`, "400"},
		{"waiting source, gear_id as a string", w.tokA, w.x, `{"gear_id":"5"}`, "400"},
		{"waiting source, gear_id fraction", w.tokA, w.x, `{"gear_id":1.5}`, "400"},
		{"waiting source, gear_id boolean", w.tokA, w.x, `{"gear_id":true}`, "400"},
		{"waiting source, gear_id too large", w.tokA, w.x, `{"gear_id":99999999999999999999}`, "400"},
		{"waiting source, array body", w.tokA, w.x, `[]`, "400"},
		{"waiting source, no body", w.tokA, w.x, ``, "400"},
		{"waiting source, not json", w.tokA, w.x, `not json`, "400"},
		{"private source, empty object (400 before the private 409)", w.tokA, priv, `{}`, "400"},
		{"own approved source, empty object (400 before 409)", w.tokA, appr, `{}`, "400"},
		{"own merged source, empty object (400 before 409)", w.tokA, mergedID, `{}`, "400"},

		// The target: unknown, not visible or not approved is the unknown-target 404, before every 409.
		{"unknown target", w.tokA, w.x, to(unknown), "404 target"},
		{"target zero", w.tokA, w.x, to(0), "404 target"},
		{"target negative", w.tokA, w.x, to(-4), "404 target"},
		{"target is A's other waiting contribution", w.tokA, w.x, to(wait2), "404 target"},
		{"target is A's declined contribution", w.tokA, w.x, to(decl), "404 target"},
		{"target is A's private item", w.tokA, w.x, to(priv), "404 target"},
		{"target is the source itself while waiting (not approved)", w.tokA, w.x, to(w.x), "404 target"},
		{"target is B's waiting contribution", w.tokA, w.x, to(bWait), "404 target"},
		{"target is B's private item", w.tokA, w.x, to(bPriv), "404 target"},
		{"target is a withdrawn ID", w.tokA, w.x, to(wdID), "404 target"},
		{"own merged source, unknown target (T-D26)", w.tokA, mergedID, to(unknown), "404 target"},
		{"own approved source, unknown target (T-D26)", w.tokA, appr, to(unknown), "404 target"},
		{"private source, unknown target", w.tokA, priv, to(unknown), "404 target"},

		// The target is the source: only the caller's own approved contribution gets this far.
		{"own approved source, itself (T-D26)", w.tokA, appr, to(appr), "400"},

		// The state of the source, last.
		{"own approved source, approved target (T-D9)", w.tokA, appr, g, "409 closed"},
		{"own merged source, approved target (T-D9)", w.tokA, mergedID, g, "409 closed"},
		{"private source, approved target", w.tokA, priv, g, "409 private"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := w.env.everyTable()
			code, msg := w.replace(c.tok, c.id, c.body)
			got := fmt.Sprintf("%d %s", code, msg)
			switch c.want {
			case "404 source":
				if got != unknownSource {
					t.Errorf("answer %q, want the unknown-source answer %q", got, unknownSource)
				}
			case "404 target":
				if got != unknownTarget {
					t.Errorf("answer %q, want the unknown-target answer %q", got, unknownTarget)
				}
			case "400":
				if code != http.StatusBadRequest {
					t.Errorf("answer %q, want 400", got)
				}
			case "409 closed":
				if code != http.StatusConflict {
					t.Errorf("answer %q, want 409", got)
				}
				if closedAnswer == "" {
					closedAnswer = msg
				}
				if msg != closedAnswer {
					t.Errorf("409 body %q, want the one fixed body %q for an approved and a merged contribution", msg, closedAnswer)
				}
				// The edit and send routes give the same body (BR-034 AC-4).
				if r := w.post(w.tokA, c.id, "update", map[string]any{"gear_name": "zz-x"}); errBody(r) != msg {
					t.Errorf("update says %q, replace says %q", errBody(r), msg)
				}
			case "409 private":
				if code != http.StatusConflict || msg == closedAnswer {
					t.Errorf("answer %q, want a 409 about the private item, not the approved-or-merged body", got)
				}
			}
			sameTables(t, c.name, before, w.env.everyTable())
		})
	}

	// A path that is not an ID is malformed whoever asks, and nothing was stored.
	before := w.env.everyTable()
	for _, id := range []string{"abc", "0", "-3", "1.5"} {
		for _, tok := range []string{w.tokA, w.tokB, w.tokC} {
			if code, msg := w.replace(tok, id, g); code != http.StatusBadRequest {
				t.Errorf("replace with id %q = %d %s, want 400", id, code, msg)
			}
		}
	}
	sameTables(t, "after malformed paths", before, w.env.everyTable())

	// T-D13: an approval that has committed comes before the replace; the contributor gets 409, nothing changes.
	w.approve(w.x, coT14)
	before = w.env.everyTable()
	code, msg := w.replace(w.tokA, w.x, g)
	if code != http.StatusConflict || msg != closedAnswer {
		t.Errorf("replace after an approval = %d %s, want 409 %s", code, msg, closedAnswer)
	}
	sameTables(t, "after the replace that lost to an approval", before, w.env.everyTable())
	if w.storedGear(w.x).State != "approved" {
		t.Errorf("the approval was undone")
	}
}

// Every request needs a signed-in caller, and a failed sign-in stores nothing.
func TestReplaceRoute_RequiresSignIn(t *testing.T) {
	w := newCLWorld(t, "waiting")
	before := w.env.everyTable()
	for _, tok := range []string{"", "garbage"} {
		if code, msg := w.replace(tok, w.x, map[string]any{"gear_id": w.g}); code != http.StatusUnauthorized {
			t.Errorf("token %q = %d %s, want 401", tok, code, msg)
		}
	}
	sameTables(t, "after unauthenticated requests", before, w.env.everyTable())
}

// ARS-001 section 1 "Transactions": every step is all or nothing. A failure
// injected at each step of the write answers a generic 500 that does not leak
// the database message, is logged, and leaves every table as it was; the same
// request then succeeds once the fault is gone.
func TestReplaceRoute_FailureAtEachStepRollsBackAndIsLogged(t *testing.T) {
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
		t.Run(step.name, func(t *testing.T) {
			w := newCLWorld(t, "waiting")
			before := w.env.everyTable()
			w.env.mustExec(strings.NewReplacer("{x}", fmt.Sprint(w.x), "{g}", fmt.Sprint(w.g)).Replace(step.trigger))

			r := w.post(w.tokA, w.x, "replace", map[string]any{"gear_id": w.g})
			expectStatus(t, r, http.StatusInternalServerError)
			if strings.Contains(r.Body.String(), "zz fault") || strings.Contains(r.Body.String(), "zz-cl-x") {
				t.Errorf("the 500 body leaks the database message or the contribution: %s", r.Body.String())
			}
			if n := w.env.Logs.FilterMessageSnippet("contribution replace failed").Len(); n != 1 {
				t.Errorf("logged %d replace failures, want 1", n)
			}
			if n := w.env.Logs.FilterMessageSnippet("contribution replaced").Len(); n != 0 {
				t.Errorf("logged a success for a failed replace")
			}
			sameTables(t, "after the failed replace", before, w.env.everyTable())

			w.env.mustExec(`DROP TRIGGER zz_fault`)
			if got := w.replaceOK(w.tokA, w.x, w.g); got.Registrations != 3 {
				t.Errorf("retry moved %d registrations, want 3", got.Registrations)
			}
			if w.env.Count("gear", "gearId = ?", w.x) != 0 || w.env.Count("gear_contribution_closures", "sourceGearId = ?", w.x) != 1 {
				t.Errorf("the retry did not complete")
			}
		})
	}
}

// BR-034 AC-6 and ARS-001 section 1 between real routes: two replaces of the
// same contribution take effect once and the other is the unknown-ID 404 (the
// second sees the first's withdrawn closure); a replace and an edit of the same
// contribution never fail with 500 and never leave the edit's gear behind. The
// requests overlap but their interleaving is not forced, so each outcome the
// contract allows is accepted and the invariants are asserted.
func TestReplaceRoute_ConcurrentRequestsTakeEffectOnce(t *testing.T) {
	const rounds = 4
	start := func(fns ...func()) {
		gate := make(chan struct{})
		var wg sync.WaitGroup
		for _, fn := range fns {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-gate
				fn()
			}()
		}
		close(gate)
		wg.Wait()
	}

	t.Run("two replaces", func(t *testing.T) {
		for i := 0; i < rounds; i++ {
			w := newCLWorld(t, "waiting")
			var codes [2]int
			var moved [2]int64
			run := func(i int) func() {
				return func() {
					r := w.post(w.tokA, w.x, "replace", map[string]any{"gear_id": w.g})
					codes[i] = r.Code
					if r.Code == http.StatusOK {
						var got replaceReply
						_ = json.Unmarshal(r.Body.Bytes(), &got)
						moved[i] = got.Registrations
					}
				}
			}
			start(run(0), run(1))
			ok, notFound := 0, 0
			for i, c := range codes {
				switch c {
				case http.StatusOK:
					ok++
					if moved[i] != 3 {
						t.Errorf("round %d: the winner moved %d registrations, want 3", i, moved[i])
					}
				case http.StatusNotFound:
					notFound++
				default:
					t.Errorf("round %d: unexpected status %d", i, c)
				}
			}
			if ok != 1 || notFound != 1 {
				t.Fatalf("round %d: %d succeeded and %d were 404, want one each (%v)", i, ok, notFound, codes)
			}
			if w.env.Count("gear_contribution_closures", "") != 1 || w.env.Count("gear", "gearId = ?", w.x) != 0 ||
				w.env.Count("user_gear_registrations", "gearId = ?", w.g) != 4 {
				t.Errorf("round %d: closures=%d, source rows=%d, registrations of the target=%d, want 1, 0, 4", i,
					w.env.Count("gear_contribution_closures", ""), w.env.Count("gear", "gearId = ?", w.x), w.env.Count("user_gear_registrations", "gearId = ?", w.g))
			}
		}
	})

	t.Run("a replace and an edit", func(t *testing.T) {
		for i := 0; i < rounds; i++ {
			w := newCLWorld(t, "waiting")
			var replaceCode, editCode int
			start(
				func() { replaceCode, _ = w.replace(w.tokA, w.x, map[string]any{"gear_id": w.g}) },
				func() { editCode = w.post(w.tokA, w.x, "update", map[string]any{"gear_name": "zz-cl-edited"}).Code },
			)
			if replaceCode != http.StatusOK {
				t.Errorf("round %d: replace = %d, want 200 (an edit cannot make a waiting contribution unreplaceable)", i, replaceCode)
			}
			if editCode != http.StatusOK && editCode != http.StatusNotFound {
				t.Errorf("round %d: edit = %d, want 200 (before) or 404 (after the replace)", i, editCode)
			}
			if w.env.Count("gear", "gearId = ?", w.x) != 0 || w.env.Count("gear", "gearName = 'zz-cl-edited'") != 0 ||
				w.env.Count("gear_contribution_closures", "sourceGearId = ?", w.x) != 1 {
				t.Errorf("round %d: the replaced contribution or its edit survived, or the closure is missing", i)
			}
		}
	})

	t.Run("a replace and the creator's account deletion", func(t *testing.T) {
		for i := 0; i < rounds; i++ {
			w := newCLWorld(t, "waiting")
			e := w.env
			target := e.dumpTable("gear", fmt.Sprintf("gearId = %d", w.g))
			bData := e.dumpTable("user_gear_registrations", fmt.Sprintf("userId = %d", w.b)) + e.dumpTable("loadout_items", fmt.Sprintf("loadoutId = %d", w.bLo))
			var replaceCode, deleteCode int
			start(
				func() { replaceCode, _ = w.replace(w.tokA, w.x, map[string]any{"gear_id": w.g}) },
				func() { deleteCode = e.Do(http.MethodDelete, userPath(w.a, "delete"), w.tokA, nil).Code },
			)
			if deleteCode != http.StatusOK {
				t.Errorf("round %d: account deletion = %d, want 200", i, deleteCode)
			}
			if replaceCode != http.StatusOK && replaceCode != http.StatusNotFound {
				t.Errorf("round %d: replace = %d, want 200 (before the deletion) or 404 (after it)", i, replaceCode)
			}
			// Whichever came first, the end state is the same: nothing of A or of the contribution is left,
			// and nothing of the target or of B changed (BR-009 AC-3, AC-8).
			if e.Count("gear", "gearId = ?", w.x)+e.Count("gear_contribution_closures", "")+e.Count("user_gear_registrations", "userId = ?", w.a)+
				e.Count("manufacture", "manufactureId = ?", w.makerX) != 0 {
				t.Errorf("round %d: data of A or of the contribution is left", i)
			}
			if got := e.dumpTable("gear", fmt.Sprintf("gearId = %d", w.g)); got != target {
				t.Errorf("round %d: the target changed", i)
			}
			if got := e.dumpTable("user_gear_registrations", fmt.Sprintf("userId = %d", w.b)) + e.dumpTable("loadout_items", fmt.Sprintf("loadoutId = %d", w.bLo)); got != bData {
				t.Errorf("round %d: B's data changed", i)
			}
		}
	})
}
