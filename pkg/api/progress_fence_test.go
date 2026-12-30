package endpoints

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/Sea-Shell/gogear-api/pkg/models"
)

// Tests of the progress ordering fence (ADR-007, ARS-001 section 4 "Progress
// ordering fence", BR-025 AC-7). They run the real handlers, the real JWT
// middleware and a file database opened with the production DSN (WAL,
// BEGIN IMMEDIATE, foreign keys on). Every claim is checked for both targets,
// an item tick and a place close, because the two handlers carry the same rule.
// SQL is used only to read stored state, to make the failures of the
// atomicity cases, and to count fence rows.

const (
	fenceClientA = "client-aaaaaaaaaaaaaaaa" // 23 characters
	fenceClientB = "client-bbbbbbbbbbbbbbbb"
)

// fenceKind describes one of the two targets.
type fenceKind struct {
	name         string
	field        string // request body key and stored column
	idKey        string // target ID key of the response
	table        string // fence table
	targetTable  string
	targetColumn string
}

var (
	tickKind  = fenceKind{"tick", "ticked", "loadout_item_id", "loadout_item_tick_fences", "loadout_items", "loadoutItemId"}
	closeKind = fenceKind{"close", "closed", "place_id", "loadout_place_close_fences", "loadout_places", "placeId"}
)

// fenceCase is one target of a fresh fixture: an item of Alice's loadout, or
// her bag. Both start unticked / open.
type fenceCase struct {
	t    *testing.T
	f    *itemFixture
	kind fenceKind
	id   int64
	path string
}

func newFenceCase(t *testing.T, kind fenceKind) *fenceCase {
	f := newItemFixture(t)
	c := &fenceCase{t: t, f: f, kind: kind}
	if kind.name == "tick" {
		c.id = f.newItem(f.tent)
		c.path = itemPath(f.lo, c.id, "tick")
	} else {
		c.id = f.bag
		c.path = pPlacePath(f.lo, c.id, "close")
	}
	return c
}

// eachFenceKind runs fn once per target kind, each on a fresh fixture.
func eachFenceKind(t *testing.T, fn func(t *testing.T, c *fenceCase)) {
	for _, kind := range []fenceKind{tickKind, closeKind} {
		t.Run(kind.name, func(t *testing.T) { fn(t, newFenceCase(t, kind)) })
	}
}

func (c *fenceCase) body(value bool, client string, seq int64) map[string]any {
	b := map[string]any{c.kind.field: value}
	if client != "" {
		b["client_id"], b["client_seq"] = client, seq
	}
	return b
}

func (c *fenceCase) send(tok string, body any) *httptest.ResponseRecorder {
	return c.f.env.Do(http.MethodPost, c.path, tok, body)
}

// fenced sends a valid fenced request as Alice and returns the status and body.
func (c *fenceCase) fenced(client string, seq int64, value bool) (int, string) {
	c.t.Helper()
	w := c.send(c.f.aTok, c.body(value, client, seq))
	return w.Code, w.Body.String()
}

func (c *fenceCase) want(code int, body string, gotCode int, gotBody string) {
	c.t.Helper()
	if gotCode != code || gotBody != body {
		c.t.Fatalf("got %d %q, want %d %q", gotCode, gotBody, code, body)
	}
}

func (c *fenceCase) applied(value bool, seq int64) string {
	return fmt.Sprintf(`{"%s":%d,"%s":%t,"client_seq":%d}`, c.kind.idKey, c.id, c.kind.field, value, seq)
}

func (c *fenceCase) superseded(seq, appliedSeq int64) string {
	return fmt.Sprintf(`{"error":"superseded","%s":%d,"client_seq":%d,"applied_client_seq":%d}`, c.kind.idKey, c.id, seq, appliedSeq)
}

func (c *fenceCase) unfencedBody(value bool) string {
	return fmt.Sprintf(`{"%s":%d,"%s":%t}`, c.kind.idKey, c.id, c.kind.field, value)
}

// stored reads the stored value of the target.
func (c *fenceCase) stored() bool {
	c.t.Helper()
	var n int
	if err := c.f.env.DB.QueryRow(
		fmt.Sprintf(`SELECT %s FROM %s WHERE %s = ?`, c.kind.field, c.kind.targetTable, c.kind.targetColumn), c.id).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n == 1
}

// row reads the fence row of a client for the target.
func (c *fenceCase) row(client string) (seq int64, value int, found bool) {
	c.t.Helper()
	rows, err := c.f.env.DB.Query(
		fmt.Sprintf(`SELECT lastSeq, lastValue FROM %s WHERE %s = ? AND clientId = ?`, c.kind.table, c.kind.targetColumn), c.id, client)
	if err != nil {
		c.t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		return 0, 0, false
	}
	if err := rows.Scan(&seq, &value); err != nil {
		c.t.Fatal(err)
	}
	return seq, value, true
}

func (c *fenceCase) mustRow(client string, seq int64, value int) {
	c.t.Helper()
	if s, v, ok := c.row(client); !ok || s != seq || v != value {
		c.t.Fatalf("fence row of %s = (%d, %d, found=%v), want (%d, %d)", client, s, v, ok, seq, value)
	}
}

func (c *fenceCase) noRow(client string) {
	c.t.Helper()
	if s, v, ok := c.row(client); ok {
		c.t.Fatalf("fence row of %s = (%d, %d), want none", client, s, v)
	}
}

// fenceRows counts every row of both fence tables.
func fenceRows(e *authzEnv) int {
	return e.Count("loadout_item_tick_fences", "1 = 1") + e.Count("loadout_place_close_fences", "1 = 1")
}

// F1, F14: a fenced request applies, echoes its sequence, is recorded and is
// what every later read shows.
func TestProgressFence_AppliesEchoesAndIsVisibleToReads(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		code, body := c.fenced(fenceClientA, 1, true)
		c.want(http.StatusOK, c.applied(true, 1), code, body)
		if !c.stored() {
			t.Fatal("the stored value is not set")
		}
		c.mustRow(fenceClientA, 1, 1)

		w := c.f.env.Do(http.MethodGet, loPath(c.f.lo, "full"), c.f.aTok, nil)
		expectStatus(t, w, http.StatusOK)
		var full models.LoadoutFull
		decodeJSON(t, w, &full)
		shown := false
		for _, it := range full.Items {
			if c.kind.name == "tick" && *it.LoadoutItemID == c.id {
				shown = it.Ticked
			}
		}
		for _, p := range full.Places {
			if c.kind.name == "close" && p.PlaceID == c.id {
				shown = p.Closed
			}
		}
		if !shown {
			t.Fatal("/full does not show the fenced change")
		}

		// A higher sequence applies and moves the row on.
		code, body = c.fenced(fenceClientA, 2, false)
		c.want(http.StatusOK, c.applied(false, 2), code, body)
		if c.stored() {
			t.Fatal("the later value was not stored")
		}
		c.mustRow(fenceClientA, 2, 0)
	})
}

// F2: a lower sequence arriving after a higher one is refused and writes
// nothing; the next higher one still applies.
func TestProgressFence_LowerSequenceAfterHigherIsRefused(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		code, body := c.fenced(fenceClientA, 5, true)
		c.want(http.StatusOK, c.applied(true, 5), code, body)

		w := c.send(c.f.aTok, c.body(false, fenceClientA, 4))
		c.want(http.StatusConflict, c.superseded(4, 5), w.Code, w.Body.String())
		if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
			t.Errorf("409 content type = %q", ct)
		}
		if !c.stored() {
			t.Fatal("a refused request changed the stored value")
		}
		c.mustRow(fenceClientA, 5, 1)

		code, body = c.fenced(fenceClientA, 6, false)
		c.want(http.StatusOK, c.applied(false, 6), code, body)
	})
}

// F3: an exact repeat answers as applied and writes nothing, even when another
// client has changed the value in between.
func TestProgressFence_ExactRepeatWritesNothing(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		code, body := c.fenced(fenceClientA, 5, true)
		c.want(http.StatusOK, c.applied(true, 5), code, body)
		code, body = c.fenced(fenceClientB, 1, false)
		c.want(http.StatusOK, c.applied(false, 1), code, body)

		code, body = c.fenced(fenceClientA, 5, true)
		c.want(http.StatusOK, c.applied(true, 5), code, body)
		if c.stored() {
			t.Fatal("the repeat overwrote the other client's later value")
		}
		c.mustRow(fenceClientA, 5, 1)
		c.mustRow(fenceClientB, 1, 0)
	})
}

// F4: the same sequence with another value is refused and names the sequence
// that was applied.
func TestProgressFence_SameSequenceDifferentValueIsRefused(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		c.fenced(fenceClientA, 5, true)
		code, body := c.fenced(fenceClientA, 5, false)
		c.want(http.StatusConflict, c.superseded(5, 5), code, body)
		if !c.stored() {
			t.Fatal("the refused request changed the stored value")
		}
		c.mustRow(fenceClientA, 5, 1)
	})
}

// F5: another client_id is never refused because of this one, in either
// direction, and the value decided last is the stored one.
func TestProgressFence_ClientsAreIndependent(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		code, body := c.fenced(fenceClientA, 9, true)
		c.want(http.StatusOK, c.applied(true, 9), code, body)
		code, body = c.fenced(fenceClientB, 1, false)
		c.want(http.StatusOK, c.applied(false, 1), code, body)
		if c.stored() {
			t.Fatal("the last decided request (client B, sequence 1) is not the stored state")
		}
		// A is still fenced against itself.
		code, body = c.fenced(fenceClientA, 8, false)
		c.want(http.StatusConflict, c.superseded(8, 9), code, body)
		c.mustRow(fenceClientA, 9, 1)
		c.mustRow(fenceClientB, 1, 0)
	})
}

// F6: a request without the pair keeps today's response bytes, reads and
// writes no fence row, is last-decided-wins, and does not unfence anyone.
func TestProgressFence_UnfencedRequestsAreUnchanged(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		for _, value := range []bool{true, true, false} {
			w := c.send(c.f.aTok, c.body(value, "", 0))
			c.want(http.StatusOK, c.unfencedBody(value), w.Code, w.Body.String())
		}
		// Unknown fields stay ignored.
		w := c.send(c.f.aTok, map[string]any{c.kind.field: true, "client_note": "x"})
		c.want(http.StatusOK, c.unfencedBody(true), w.Code, w.Body.String())
		if n := fenceRows(c.f.env); n != 0 {
			t.Fatalf("unfenced requests left %d fence rows", n)
		}

		c.fenced(fenceClientA, 5, true)
		w = c.send(c.f.aTok, c.body(false, "", 0))
		c.want(http.StatusOK, c.unfencedBody(false), w.Code, w.Body.String())
		if c.stored() {
			t.Fatal("the unfenced request was not the last decided")
		}
		c.mustRow(fenceClientA, 5, 1) // untouched by the unfenced write
		code, body := c.fenced(fenceClientA, 4, true)
		c.want(http.StatusConflict, c.superseded(4, 5), code, body)
		code, body = c.fenced(fenceClientA, 6, true)
		c.want(http.StatusOK, c.applied(true, 6), code, body)
	})
}

// F7: validation, ownership and not-found are decided before the fence and
// leave no fence row and no changed value.
func TestProgressFence_RefusalsWriteNothing(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		valid := func(extra string) string {
			return fmt.Sprintf(`{"%s":true,%s}`, c.kind.field, extra)
		}
		id := func(s string) string { return fmt.Sprintf(`"client_id":%q`, s) }
		before := c.f.env.snapshot()
		for _, tc := range []struct{ name, body string }{
			{"client_id only", valid(id(fenceClientA))},
			{"client_seq only", valid(`"client_seq":3`)},
			{"null client_id", valid(`"client_id":null,"client_seq":3`)},
			{"null client_seq", valid(id(fenceClientA) + `,"client_seq":null`)},
			{"both null", valid(`"client_id":null,"client_seq":null`)},
			{"client_id 15 characters", valid(id("client-aaaaaaaa") + `,"client_seq":3`)},
			{"client_id over 64 characters", valid(id(fenceClientA+"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa") + `,"client_seq":3`)},
			{"client_id with a space", valid(id("client aaaaaaaaaaaaaaa") + `,"client_seq":3`)},
			{"client_id with a dot", valid(id("client.aaaaaaaaaaaaaaa") + `,"client_seq":3`)},
			{"client_id with a newline", valid(`"client_id":"client-aaaaaaaaaaaaaaa\n","client_seq":3`)},
			{"client_id a number", valid(`"client_id":1234567890123456,"client_seq":3`)},
			{"client_seq 0", valid(id(fenceClientA) + `,"client_seq":0`)},
			{"client_seq negative", valid(id(fenceClientA) + `,"client_seq":-1`)},
			{"client_seq fraction", valid(id(fenceClientA) + `,"client_seq":1.5`)},
			{"client_seq 3.0", valid(id(fenceClientA) + `,"client_seq":3.0`)},
			{"client_seq exponent", valid(id(fenceClientA) + `,"client_seq":1e2`)},
			{"client_seq a string", valid(id(fenceClientA) + `,"client_seq":"3"`)},
			{"client_seq a boolean", valid(id(fenceClientA) + `,"client_seq":true`)},
			{"client_seq 2^53", valid(id(fenceClientA) + `,"client_seq":9007199254740992`)},
			{"client_seq beyond int64", valid(id(fenceClientA) + `,"client_seq":99999999999999999999`)},
			{"fence without the value", fmt.Sprintf(`{%s,"client_seq":3}`, id(fenceClientA))},
			{"fence with a non-boolean value", fmt.Sprintf(`{"%s":"yes",%s,"client_seq":3}`, c.kind.field, id(fenceClientA))},
		} {
			w := c.send(c.f.aTok, tc.body)
			if w.Code != http.StatusBadRequest {
				t.Errorf("%s: status %d, want 400: %s", tc.name, w.Code, w.Body.String())
			}
		}
		if fenceRows(c.f.env) != 0 || c.f.env.snapshot() != before {
			t.Fatal("a refused request wrote a fence row or changed data")
		}

		// Another user's fenced request, an unknown loadout and a removed target are 404.
		ok := c.body(true, fenceClientA, 3)
		if w := c.send(c.f.bTok, ok); w.Code != http.StatusNotFound {
			t.Errorf("foreign user: status %d, want 404", w.Code)
		}
		if w := c.f.env.Do(http.MethodPost, replaceLoadout(c.path, c.f.lo, 987654), c.f.aTok, ok); w.Code != http.StatusNotFound {
			t.Errorf("unknown loadout: status %d, want 404", w.Code)
		}
		if w := c.f.env.Do(http.MethodPost, replaceLoadout(c.path, c.f.lo, c.f.loBob), c.f.aTok, ok); w.Code != http.StatusNotFound {
			t.Errorf("another user's loadout: status %d, want 404", w.Code)
		}
		// 404 is decided before the body: an invalid fence on a foreign target is 404, not 400.
		if w := c.send(c.f.bTok, valid(`"client_seq":3`)); w.Code != http.StatusNotFound {
			t.Errorf("foreign user, invalid fence: status %d, want 404", w.Code)
		}
		if fenceRows(c.f.env) != 0 || c.f.env.snapshot() != before {
			t.Fatal("a foreign or not-found request wrote a fence row or changed data")
		}

		// Limits that are valid.
		for _, seq := range []int64{1, 9007199254740991} {
			client := fmt.Sprintf("%064d", seq%1000) // 64 characters
			code, body := c.fenced(client, seq, true)
			c.want(http.StatusOK, c.applied(true, seq), code, body)
		}
		code, body := c.fenced("0123456789abcdef", 1, false) // 16 characters
		c.want(http.StatusOK, c.applied(false, 1), code, body)
	})
}

// replaceLoadout swaps the loadout of a route path built for from.
func replaceLoadout(path string, from, to int64) string {
	return fmt.Sprintf("/api/v1/loadout/%d%s", to, path[len(fmt.Sprintf("/api/v1/loadout/%d", from)):])
}

// F7 (removed targets, place 0).
func TestProgressFence_RemovedTargetAndPlaceZero(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		c.fenced(fenceClientA, 1, true)
		var del string
		if c.kind.name == "tick" {
			del = itemPath(c.f.lo, c.id, "delete")
		} else {
			del = pPlacePath(c.f.lo, c.id, "delete")
		}
		expectStatus(t, c.f.env.Do(http.MethodDelete, del, c.f.aTok, nil), http.StatusOK)
		if n := fenceRows(c.f.env); n != 0 {
			t.Fatalf("%d fence rows remain after the target was removed", n)
		}
		before := c.f.env.snapshot()
		if w := c.send(c.f.aTok, c.body(true, fenceClientA, 2)); w.Code != http.StatusNotFound {
			t.Fatalf("removed target: status %d, want 404: %s", w.Code, w.Body.String())
		}
		if fenceRows(c.f.env) != 0 || c.f.env.snapshot() != before {
			t.Fatal("the request for a removed target wrote data")
		}
	})

	f := newItemFixture(t)
	for _, place := range []string{"0", "abc"} {
		w := f.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/loadout/%d/place/%s/close", f.lo, place), f.aTok,
			map[string]any{"closed": true, "client_id": fenceClientA, "client_seq": 1})
		if w.Code != http.StatusBadRequest {
			t.Errorf("place %s: status %d, want 400", place, w.Code)
		}
	}
	if fenceRows(f.env) != 0 {
		t.Fatal("place 0 wrote a fence row")
	}
}

// F8 (ARS-002 section 2): an unexpected failure of a fenced request, of the
// target write or of the fence upsert, is 500 with a generic body and rolls
// both writes back. The routes' own mapping of a trigger refusal to 409 is for
// the unfenced path only; 409 is reserved for the ordering refusal. Faults are
// made with test triggers on the real tables (the handlers have no fault seam).
func TestProgressFence_UnexpectedFailureIs500AndRollsBackBoth(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		e := c.f.env
		generic500 := func(w *httptest.ResponseRecorder, what string) {
			t.Helper()
			var m map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &m)
			if w.Code != http.StatusInternalServerError || len(m) != 1 || m["error"] != "internal error" {
				t.Fatalf("%s: %d %s, want 500 {\"error\":\"internal error\"}", what, w.Code, w.Body.String())
			}
		}
		code, body := c.fenced(fenceClientA, 5, true)
		c.want(http.StatusOK, c.applied(true, 5), code, body)
		before := e.snapshot()

		// 1. The target write fails (a trigger refuses every update of the target).
		e.mustExec(fmt.Sprintf(`CREATE TRIGGER zz_fence_target BEFORE UPDATE ON %s BEGIN SELECT RAISE(ABORT, 'forced target failure'); END`, c.kind.targetTable))
		generic500(c.send(c.f.aTok, c.body(false, fenceClientA, 6)), "fenced target write failure, row exists")
		generic500(c.send(c.f.aTok, c.body(false, fenceClientB, 1)), "fenced target write failure, first request of a client")
		if e.snapshot() != before || !c.stored() {
			t.Fatal("a failed target write changed the target")
		}
		c.mustRow(fenceClientA, 5, 1)
		c.noRow(fenceClientB)

		// The unfenced path keeps the route's mapping of the same failure: 409 models.Error.
		w := c.send(c.f.aTok, c.body(false, "", 0))
		var m map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		if w.Code != http.StatusConflict || m["error"] == "superseded" || m["error"] == nil {
			t.Fatalf("unfenced target write failure: %d %s, want the existing 409 trigger refusal", w.Code, w.Body.String())
		}
		if e.snapshot() != before {
			t.Fatal("the unfenced failed write changed data")
		}

		// Ordering, validation and ownership stay deterministic while the database is faulty.
		w = c.send(c.f.aTok, c.body(false, fenceClientA, 4))
		c.want(http.StatusConflict, c.superseded(4, 5), w.Code, w.Body.String())
		code, body = c.fenced(fenceClientA, 5, true) // exact repeat: no write is attempted
		c.want(http.StatusOK, c.applied(true, 5), code, body)
		if w := c.send(c.f.aTok, fmt.Sprintf(`{"%s":true,"client_seq":3}`, c.kind.field)); w.Code != http.StatusBadRequest {
			t.Errorf("invalid fence: status %d, want 400", w.Code)
		}
		if w := c.send(c.f.bTok, c.body(false, fenceClientA, 9)); w.Code != http.StatusNotFound {
			t.Errorf("foreign user: status %d, want 404", w.Code)
		}
		if w := c.f.env.Do(http.MethodPost, replaceLoadout(c.path, c.f.lo, 987654), c.f.aTok, c.body(false, fenceClientA, 9)); w.Code != http.StatusNotFound {
			t.Errorf("unknown loadout: status %d, want 404", w.Code)
		}
		e.mustExec(`DROP TRIGGER zz_fence_target`)

		// 1b. The target write affects no row (a trigger skips it): the existing
		// deterministic 404 of that statement is kept, not turned into 500, and no row is written.
		e.mustExec(fmt.Sprintf(`CREATE TRIGGER zz_fence_skip BEFORE UPDATE ON %s BEGIN SELECT RAISE(IGNORE); END`, c.kind.targetTable))
		if w := c.send(c.f.aTok, c.body(false, fenceClientA, 7)); w.Code != http.StatusNotFound {
			t.Errorf("skipped target write: status %d %s, want 404", w.Code, w.Body.String())
		}
		e.mustExec(`DROP TRIGGER zz_fence_skip`)
		if e.snapshot() != before || !c.stored() {
			t.Fatal("a skipped target write changed data")
		}
		c.mustRow(fenceClientA, 5, 1)

		// 2. The fence upsert fails after the target write succeeded, for the
		// insert of a first row and for the update of an existing one.
		for _, tc := range []struct{ name, event, client string }{
			{"insert of a first row", "INSERT", fenceClientB},
			{"update of an existing row", "UPDATE", fenceClientA},
		} {
			e.mustExec(fmt.Sprintf(`CREATE TRIGGER zz_fence_row BEFORE %s ON %s BEGIN SELECT RAISE(ABORT, 'forced fence failure'); END`, tc.event, c.kind.table))
			generic500(c.send(c.f.aTok, c.body(false, tc.client, 10)), "fence upsert failure, "+tc.name)
			e.mustExec(`DROP TRIGGER zz_fence_row`)
			if e.snapshot() != before || !c.stored() {
				t.Fatalf("%s: the target change survived a failed fence write", tc.name)
			}
			c.mustRow(fenceClientA, 5, 1)
			c.noRow(fenceClientB)
		}

		// A CHECK failure of the fence row is 500 too (a stricter copy of the table).
		e.mustExec(`DROP TABLE ` + c.kind.table)
		e.mustExec(fmt.Sprintf(`CREATE TABLE %s (
			%s INTEGER NOT NULL REFERENCES %s(%s) ON DELETE CASCADE,
			clientId TEXT NOT NULL,
			lastSeq INTEGER NOT NULL CHECK (lastSeq < 1000),
			lastValue INTEGER NOT NULL,
			PRIMARY KEY (%s, clientId)) WITHOUT ROWID`,
			c.kind.table, c.kind.targetColumn, c.kind.targetTable, c.kind.targetColumn, c.kind.targetColumn))
		e.mustExec(fmt.Sprintf(`INSERT INTO %s VALUES (?, ?, 5, 1)`, c.kind.table), c.id, fenceClientA)
		generic500(c.send(c.f.aTok, c.body(false, fenceClientA, 1000)), "fence CHECK failure")
		if e.snapshot() != before || !c.stored() {
			t.Fatal("the target change survived a failed fence write")
		}
		c.mustRow(fenceClientA, 5, 1)
	})
}

// F9: 50 concurrent requests of one client for one target with shuffled
// sequences, on the WAL file database. No 500; the highest sequence wins; a
// refusal always names a sequence that was really applied. Odd sequences are
// sent in format 2 and even ones in format 1, so the run also holds the two
// formats to one order under contention.
func TestProgressFence_ConcurrentShuffledSequences(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		const n = 50
		value := func(seq int64) bool { return seq%2 == 1 } // sequence 50 is false
		c.f.env.mustExec(fmt.Sprintf(`UPDATE %s SET %s = 1 WHERE %s = %d`, c.kind.targetTable, c.kind.field, c.kind.targetColumn, c.id))

		order := make([]int64, n)
		for i := range order {
			order[i] = int64((i*37)%n + 1) // 37 is coprime to 50: a fixed permutation of 1..50
		}
		type result struct {
			seq  int64
			code int
			body string
		}
		results := make([]result, n)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i, seq := range order {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				body := c.body(value(seq), fenceClientA, seq)
				if seq%2 == 1 {
					body = c.body2(value(seq), fenceClientA, seq)
				}
				w := c.send(c.f.aTok, body)
				results[i] = result{seq, w.Code, w.Body.String()}
			}()
		}
		close(start)
		wg.Wait()

		won := map[int64]bool{}
		for _, r := range results {
			switch r.code {
			case http.StatusOK:
				won[r.seq] = true
				if want := c.applied(value(r.seq), r.seq); r.body != want {
					t.Errorf("sequence %d: 200 %s, want %s", r.seq, r.body, want)
				}
			case http.StatusConflict:
			default:
				t.Errorf("sequence %d: status %d %s", r.seq, r.code, r.body)
			}
		}
		if !won[n] {
			t.Fatal("the highest sequence was not applied")
		}
		for _, r := range results {
			if r.code != http.StatusConflict {
				continue
			}
			var m struct {
				Error   string `json:"error"`
				Applied int64  `json:"applied_client_seq"`
			}
			if err := json.Unmarshal([]byte(r.body), &m); err != nil || m.Error != "superseded" || m.Applied <= r.seq || !won[m.Applied] {
				t.Errorf("sequence %d: refusal %s does not name a higher applied sequence of this run", r.seq, r.body)
			}
		}
		c.mustRow(fenceClientA, n, 0)
		if c.stored() {
			t.Fatal("the stored value is not the value of the highest sequence")
		}
		var applied []int64
		for s := range won {
			applied = append(applied, s)
		}
		sort.Slice(applied, func(i, j int) bool { return applied[i] < applied[j] })
		t.Logf("%s: %d of %d requests were applied: %v", c.kind.name, len(applied), n, applied)
	})
}

// F10: fence rows go with their item, place, loadout and user, and a copied
// loadout has none.
func TestProgressFence_RowsFollowTheirTargetAndAreNotCopied(t *testing.T) {
	f := newItemFixture(t)
	e := f.env
	item := f.newItem(f.tent)
	item2 := f.newItem(f.sleepRegLow)
	send := func(path string, body map[string]any) {
		t.Helper()
		expectStatus(t, e.Do(http.MethodPost, path, f.aTok, body), http.StatusOK)
	}
	fence := func(field string, value bool, seq int64) map[string]any {
		return map[string]any{field: value, "client_id": fenceClientA, "client_seq": seq}
	}
	send(itemPath(f.lo, item, "tick"), fence("ticked", true, 1))
	send(itemPath(f.lo, item2, "tick"), fence("ticked", true, 1))
	send(pPlacePath(f.lo, f.bag, "close"), fence("closed", true, 1))
	send(pPlacePath(f.lo, f.lm, "close"), fence("closed", true, 1))
	if got := fenceRows(e); got != 4 {
		t.Fatalf("fence rows = %d, want 4", got)
	}

	// Copy: ticks and closed states are never copied, and no fence row is.
	w := e.Do(http.MethodPost, loPath(f.lo, "copy"), f.aTok, copyBody("copy", true, false))
	expectStatus(t, w, http.StatusCreated)
	var res models.LoadoutCopyResult
	decodeJSON(t, w, &res)
	if got := fenceRows(e); got != 4 {
		t.Fatalf("fence rows after a copy = %d, want 4", got)
	}
	if n := e.Count("loadout_item_tick_fences", "loadoutItemId IN (SELECT loadoutItemId FROM loadout_items WHERE loadoutId = ?)", res.Loadout.LoadoutID); n != 0 {
		t.Errorf("the copy has %d item fence rows", n)
	}
	if n := e.Count("loadout_place_close_fences", "placeId IN (SELECT placeId FROM loadout_places WHERE loadoutId = ?)", res.Loadout.LoadoutID); n != 0 {
		t.Errorf("the copy has %d place fence rows", n)
	}
	if n := e.Count("loadout_items", "loadoutId = ? AND ticked = 1", res.Loadout.LoadoutID); n != 0 {
		t.Errorf("the copy has %d ticked items", n)
	}

	// Removing an item and a place removes their rows only.
	expectStatus(t, e.Do(http.MethodDelete, itemPath(f.lo, item, "delete"), f.aTok, nil), http.StatusOK)
	expectStatus(t, e.Do(http.MethodDelete, pPlacePath(f.lo, f.lm, "delete"), f.aTok, nil), http.StatusOK)
	if got := e.Count("loadout_item_tick_fences", "1 = 1"); got != 1 {
		t.Errorf("item fence rows = %d, want 1", got)
	}
	if got := e.Count("loadout_place_close_fences", "1 = 1"); got != 1 {
		t.Errorf("place fence rows = %d, want 1", got)
	}

	// Removing the loadout removes the rest.
	expectStatus(t, e.Do(http.MethodDelete, loPath(f.lo, "delete"), f.aTok, nil), http.StatusOK)
	if got := fenceRows(e); got != 0 {
		t.Errorf("fence rows after the loadout was removed = %d, want 0", got)
	}

	// Deleting the account removes the rows of its other loadouts.
	lo2 := e.seedLO(f.alice, false, "alice-lo-2")
	item3 := e.seedItem(lo2, f.tentGear, 1)
	send(itemPath(lo2, item3, "tick"), fence("ticked", true, 1))
	if got := fenceRows(e); got != 1 {
		t.Fatalf("fence rows = %d, want 1", got)
	}
	expectStatus(t, e.Do(http.MethodDelete, userPath(f.alice, "delete"), f.aTok, nil), http.StatusOK)
	if got := fenceRows(e); got != 0 {
		t.Errorf("fence rows after the account was deleted = %d, want 0", got)
	}
}

// F12, F28: /full advertises the fence as the integer 1 and, additively, the
// fenced body formats this build accepts.
func TestProgressFence_FullAdvertisesCapability(t *testing.T) {
	f := newItemFixture(t)
	w := f.env.Do(http.MethodGet, loPath(f.lo, "full"), f.aTok, nil)
	expectStatus(t, w, http.StatusOK)
	var raw map[string]json.RawMessage
	decodeJSON(t, w, &raw)
	if got := string(raw["progress_fence"]); got != "1" {
		t.Fatalf("progress_fence = %q, want 1", got)
	}
	var formats []int
	if err := json.Unmarshal(raw["progress_fence_formats"], &formats); err != nil || !reflect.DeepEqual(formats, []int{1, 2}) {
		t.Fatalf("progress_fence_formats = %s (%v), want [1, 2]", raw["progress_fence_formats"], err)
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if want := []string{"items", "loadout", "places", "progress_fence", "progress_fence_formats"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("/full keys = %v, want %v", keys, want)
	}
}

// Fenced body format 2 (ADR-007 addendum, ARS-001 section 4): the value is sent
// as "value" instead of "ticked" / "closed", with the fence pair required. The
// tests below hold it to the same ordering, responses and failure behavior as
// format 1, and refuse every body an older build could apply without the fence.

// body2 is a format 2 body.
func (c *fenceCase) body2(value bool, client string, seq int64) map[string]any {
	return map[string]any{"value": value, "client_id": client, "client_seq": seq}
}

// fenced2 sends a valid format 2 request as Alice.
func (c *fenceCase) fenced2(client string, seq int64, value bool) (int, string) {
	c.t.Helper()
	w := c.send(c.f.aTok, c.body2(value, client, seq))
	return w.Code, w.Body.String()
}

// F25: format 2 applies, echoes, repeats and supersedes exactly as format 1
// does, answers with the route's own value key, and is visible to reads.
func TestProgressFence_Format2AppliesEchoesRepeatsAndSupersedes(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		code, body := c.fenced2(fenceClientA, 1, true)
		c.want(http.StatusOK, c.applied(true, 1), code, body)
		if !c.stored() {
			t.Fatal("the stored value is not set")
		}
		c.mustRow(fenceClientA, 1, 1)

		// A higher sequence applies and moves the row on.
		code, body = c.fenced2(fenceClientA, 5, true)
		c.want(http.StatusOK, c.applied(true, 5), code, body)

		// A lower sequence is refused with the existing body and writes nothing.
		w := c.send(c.f.aTok, c.body2(false, fenceClientA, 4))
		c.want(http.StatusConflict, c.superseded(4, 5), w.Code, w.Body.String())
		if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
			t.Errorf("409 content type = %q", ct)
		}
		if !c.stored() {
			t.Fatal("a refused request changed the stored value")
		}
		c.mustRow(fenceClientA, 5, 1)

		// The same sequence with another value is refused.
		code, body = c.fenced2(fenceClientA, 5, false)
		c.want(http.StatusConflict, c.superseded(5, 5), code, body)
		c.mustRow(fenceClientA, 5, 1)

		// An exact repeat answers as applied and writes nothing, even after
		// another client decided later.
		code, body = c.fenced2(fenceClientB, 1, false)
		c.want(http.StatusOK, c.applied(false, 1), code, body)
		code, body = c.fenced2(fenceClientA, 5, true)
		c.want(http.StatusOK, c.applied(true, 5), code, body)
		if c.stored() {
			t.Fatal("the repeat overwrote the other client's later value")
		}
		c.mustRow(fenceClientA, 5, 1)
		c.mustRow(fenceClientB, 1, 0)

		// The next higher sequence still applies; the read shows it.
		code, body = c.fenced2(fenceClientA, 6, true)
		c.want(http.StatusOK, c.applied(true, 6), code, body)
		w = c.f.env.Do(http.MethodGet, loPath(c.f.lo, "full"), c.f.aTok, nil)
		expectStatus(t, w, http.StatusOK)
		var full models.LoadoutFull
		decodeJSON(t, w, &full)
		shown := false
		for _, it := range full.Items {
			if c.kind.name == "tick" && *it.LoadoutItemID == c.id {
				shown = it.Ticked
			}
		}
		for _, p := range full.Places {
			if c.kind.name == "close" && p.PlaceID == c.id {
				shown = p.Closed
			}
		}
		if !shown {
			t.Fatal("/full does not show the format 2 change")
		}
	})
}

// F26: formats 1 and 2 of one client_id share one sequence order, in both
// directions; the same sequence and value in the other format is a repeat.
func TestProgressFence_Format1And2ShareOneOrder(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		// Format 1 seq 5, then format 2 seq 4 is refused.
		code, body := c.fenced(fenceClientA, 5, true)
		c.want(http.StatusOK, c.applied(true, 5), code, body)
		code, body = c.fenced2(fenceClientA, 4, false)
		c.want(http.StatusConflict, c.superseded(4, 5), code, body)
		// The same sequence and value in format 2 is a repeat: nothing changes.
		code, body = c.fenced(fenceClientB, 1, false)
		c.want(http.StatusOK, c.applied(false, 1), code, body)
		code, body = c.fenced2(fenceClientA, 5, true)
		c.want(http.StatusOK, c.applied(true, 5), code, body)
		if c.stored() {
			t.Fatal("a format 2 repeat of a format 1 request wrote")
		}
		// The same sequence with another value is refused.
		code, body = c.fenced2(fenceClientA, 5, false)
		c.want(http.StatusConflict, c.superseded(5, 5), code, body)
		c.mustRow(fenceClientA, 5, 1)
		// A higher sequence in format 2 applies and moves the shared row.
		code, body = c.fenced2(fenceClientA, 7, false)
		c.want(http.StatusOK, c.applied(false, 7), code, body)
		c.mustRow(fenceClientA, 7, 0)

		// Format 2 seq 10, then format 1 seq 9 is refused.
		code, body = c.fenced2(fenceClientA, 10, true)
		c.want(http.StatusOK, c.applied(true, 10), code, body)
		code, body = c.fenced(fenceClientA, 9, false)
		c.want(http.StatusConflict, c.superseded(9, 10), code, body)
		if !c.stored() {
			t.Fatal("a refused format 1 request changed the stored value")
		}
		c.mustRow(fenceClientA, 10, 1)

		// One row per target and client: the formats never made a second one.
		if n := c.f.env.Count(c.kind.table, "clientId = '"+fenceClientA+"'"); n != 1 {
			t.Fatalf("fence rows of one client = %d, want 1", n)
		}
	})
}

// F27: a format 2 body without a boolean value, without the fence pair, with a
// bad pair, or with any case variant of the route's own key (null included) is
// 400 and writes nothing, so a body an older build could apply never reaches a
// path without the fence. 404 is still decided first.
func TestProgressFence_Format2RefusalsWriteNothing(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		key := c.kind.field // "ticked" or "closed"
		pair := fmt.Sprintf(`"client_id":%q,"client_seq":3`, fenceClientA)
		variants := []string{key, strings.ToUpper(key), strings.ToUpper(key[:1]) + key[1:], key[:2] + strings.ToUpper(key[2:3]) + key[3:]}
		type bad struct{ name, body string }
		var cases []bad
		for _, v := range variants {
			for _, val := range []string{"true", "false", "null", `"yes"`} {
				cases = append(cases, bad{fmt.Sprintf("value with %s:%s", v, val), fmt.Sprintf(`{"value":true,%q:%s,%s}`, v, val, pair)})
			}
			cases = append(cases, bad{fmt.Sprintf("%s before value", v), fmt.Sprintf(`{%q:false,"value":true,%s}`, v, pair)})
			cases = append(cases, bad{fmt.Sprintf("later null %s after a value", v), fmt.Sprintf(`{%q:true,"value":true,%q:null,%s}`, key, v, pair)})
		}
		cases = append(cases,
			bad{"no pair", `{"value":true}`},
			bad{"client_id only", fmt.Sprintf(`{"value":true,"client_id":%q}`, fenceClientA)},
			bad{"client_seq only", `{"value":true,"client_seq":3}`},
			bad{"null pair", `{"value":true,"client_id":null,"client_seq":null}`},
			bad{"null value", `{"value":null,` + pair + `}`},
			bad{"string value", `{"value":"true",` + pair + `}`},
			bad{"number value", `{"value":1,` + pair + `}`},
			bad{"object value", `{"value":{},` + pair + `}`},
			bad{"array value", `{"value":[true],` + pair + `}`},
			bad{"case variant of value null", `{"VALUE":null,` + pair + `}`},
			bad{"client_id 15 characters", `{"value":true,"client_id":"client-aaaaaaaa","client_seq":3}`},
			bad{"client_id with a dot", `{"value":true,"client_id":"client.aaaaaaaaaaaaaaa","client_seq":3}`},
			bad{"client_seq 0", fmt.Sprintf(`{"value":true,"client_id":%q,"client_seq":0}`, fenceClientA)},
			bad{"client_seq fraction", fmt.Sprintf(`{"value":true,"client_id":%q,"client_seq":1.5}`, fenceClientA)},
			bad{"client_seq string", fmt.Sprintf(`{"value":true,"client_id":%q,"client_seq":"3"}`, fenceClientA)},
			bad{"client_seq 2^53", fmt.Sprintf(`{"value":true,"client_id":%q,"client_seq":9007199254740992}`, fenceClientA)},
			bad{"not an object", `[true]`},
		)
		before := c.f.env.snapshot()
		for _, tc := range cases {
			w := c.send(c.f.aTok, tc.body)
			if w.Code != http.StatusBadRequest {
				t.Errorf("%s: status %d, want 400: %s", tc.name, w.Code, w.Body.String())
			}
		}
		if fenceRows(c.f.env) != 0 || c.f.env.snapshot() != before {
			t.Fatal("a refused format 2 request wrote a fence row or changed data")
		}

		// 404 is decided before the body, as for every fenced request.
		if w := c.send(c.f.bTok, `{"value":true}`); w.Code != http.StatusNotFound {
			t.Errorf("foreign user, invalid format 2: status %d, want 404", w.Code)
		}
		if w := c.send(c.f.bTok, c.body2(true, fenceClientA, 3)); w.Code != http.StatusNotFound {
			t.Errorf("foreign user, valid format 2: status %d, want 404", w.Code)
		}
		if fenceRows(c.f.env) != 0 || c.f.env.snapshot() != before {
			t.Fatal("a foreign format 2 request wrote a fence row or changed data")
		}

		// The legacy key alone, and value alone with the pair, still work.
		code, body := c.fenced(fenceClientA, 1, true)
		c.want(http.StatusOK, c.applied(true, 1), code, body)
		code, body = c.fenced2(fenceClientA, 2, false)
		c.want(http.StatusOK, c.applied(false, 2), code, body)
	})
}

// F30: if the fence cannot run, a format 2 request is 500 and writes nothing.
// It is never applied without the fence, while an unfenced request, which
// needs no fence, still is.
func TestProgressFence_Format2WithoutFenceTablesFailsClosed(t *testing.T) {
	eachFenceKind(t, func(t *testing.T, c *fenceCase) {
		e := c.f.env
		code, body := c.fenced2(fenceClientA, 1, true)
		c.want(http.StatusOK, c.applied(true, 1), code, body)
		e.mustExec(`DROP TABLE ` + c.kind.table)
		before := e.snapshot()

		for _, seq := range []int64{1, 2} {
			w := c.send(c.f.aTok, c.body2(false, fenceClientA, seq))
			var m map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &m)
			if w.Code != http.StatusInternalServerError || len(m) != 1 || m["error"] != "internal error" {
				t.Fatalf("format 2 seq %d without the table: %d %s, want 500 {\"error\":\"internal error\"}", seq, w.Code, w.Body.String())
			}
		}
		if e.snapshot() != before || !c.stored() {
			t.Fatal("a format 2 request without the fence table changed the target")
		}
		// Invalid format 2 is still 400 and unfenced still applies.
		if w := c.send(c.f.aTok, `{"value":true}`); w.Code != http.StatusBadRequest {
			t.Errorf("invalid format 2: status %d, want 400", w.Code)
		}
		w := c.send(c.f.aTok, c.body(false, "", 0))
		c.want(http.StatusOK, c.unfencedBody(false), w.Code, w.Body.String())
	})
}
