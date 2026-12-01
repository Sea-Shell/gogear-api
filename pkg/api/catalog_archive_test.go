package endpoints

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Archive of shared makers, sub-categories and top categories (ADR-005 D-8,
// BR-001 AC-9, OC-002 G-6; ARS-001 section 4, milestone D, tests T-D32 to
// T-D40). Every request goes through the real JWT middleware, the route
// registration main uses and the real handlers, on a migrated file database
// opened with utils.SQLiteDSN (WAL, BEGIN IMMEDIATE, foreign keys, every
// trigger and CHECK of 000013 in force). Gear, contributions and registrations
// are created through the real routes; the few SQL fixtures are named where
// they appear.

const (
	archiveOKBody     = `{"status":"success"}`
	catalogNotFound   = `{"error":"not found"}`
	deleteRefusedBody = `{"error":"makers, categories and top categories cannot be deleted; archive them instead"}`
	archivedMessage   = "an archived maker or category cannot be newly assigned"
	guardLogMessage   = "archived catalog entry refused by the database guard"
)

// archKind is one of the three archivable types.
type archKind struct {
	name, table, idCol, flagCol, flagField string
	make                                   func(w *archWorld, name string) archEntry
}

// archEntry is a fresh approved entry. For a top category, sub is a
// sub-category under it (gear refers to a top category through one).
type archEntry struct{ id, sub int64 }

// refs are the three references of a gear row.
type refs struct{ top, cat, maker int64 }

type archWorld struct{ *coWorld }

func newArchWorld(t *testing.T) *archWorld { return &archWorld{newCOWorld(t)} }

func (w *archWorld) newCategory(top int64, name string) int64 {
	w.env.T.Helper()
	res, err := w.env.DB.Exec(`INSERT INTO gear_category (categoryTopCategoryId, categoryName) VALUES (?, ?)`, top, name)
	if err != nil {
		w.env.T.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

var archKinds = []archKind{
	{"manufacture", "manufacture", "manufactureId", "manufactureArchived", "manufacture_is_archived",
		func(w *archWorld, name string) archEntry { return archEntry{id: w.env.seedManufacturer(name)} }},
	{"category", "gear_category", "categoryId", "categoryArchived", "category_is_archived",
		func(w *archWorld, name string) archEntry { return archEntry{id: w.newCategory(w.top, name)} }},
	{"topCategory", "gear_top_category", "topCategoryId", "topCategoryArchived", "top_category_is_archived",
		func(w *archWorld, name string) archEntry {
			top := w.env.seedTopCategory(name)
			return archEntry{id: top, sub: w.newCategory(top, name+"-sub")}
		}},
}

// refs are the references of gear that uses entry e and the base catalog
// (maker 1, the world's category) for everything else.
func (k archKind) refs(w *archWorld, e archEntry) refs {
	switch k.name {
	case "manufacture":
		return refs{top: w.top, cat: w.cat, maker: e.id}
	case "category":
		return refs{top: w.top, cat: e.id, maker: 1}
	}
	return refs{top: e.id, cat: e.sub, maker: 1}
}

func (k archKind) path(id any, op string) string {
	return fmt.Sprintf("/api/v1/%s/%v/%s", k.name, id, op)
}

func (w *archWorld) archive(k archKind, id any, tok string) (int, string) {
	w.env.T.Helper()
	r := w.env.Do(http.MethodPost, k.path(id, "archive"), tok, nil)
	return r.Code, r.Body.String()
}

func (w *archWorld) remove(k archKind, id any, tok string) (int, string) {
	w.env.T.Helper()
	r := w.env.Do(http.MethodDelete, k.path(id, "delete"), tok, nil)
	return r.Code, r.Body.String()
}

func (k archKind) archived(w *archWorld, id int64) bool {
	w.env.T.Helper()
	return w.env.Count(k.table, k.idCol+" = ? AND "+k.flagCol+" = 1", id) == 1
}

func (k archKind) mustArchive(w *archWorld, id int64) {
	w.env.T.Helper()
	if code, body := w.archive(k, id, w.tokC); code != http.StatusOK || body != archiveOKBody {
		w.env.T.Fatalf("archive %s %d = %d %s", k.name, id, code, body)
	}
}

// adminGear creates approved gear through the admin insert route.
func (w *archWorld) adminGear(name string, r refs) int64 {
	w.env.T.Helper()
	res := w.env.Do(http.MethodPut, "/api/v1/gear/insert", w.tokC, map[string]any{
		"gear_top_category_id": r.top, "gear_category_id": r.cat, "gear_manufacture_id": r.maker, "gear_name": name, "gear_weight": 100,
	})
	expectStatus(w.env.T, res, http.StatusOK)
	var g struct {
		ID int64 `json:"gear_id"`
	}
	decodeJSON(w.env.T, res, &g)
	return g.ID
}

// userGear creates a private item or a waiting contribution of the caller
// through PUT /usergear/new-gear, using an approved maker and a sub-category.
func (w *archWorld) userGear(tok, name, state string, r refs) ngResult {
	w.env.T.Helper()
	return w.create(tok, map[string]any{
		"gear_name": name, "manufacture_id": r.maker, "gear_category_id": r.cat, "catalog_state": state,
	})
}

func (w *archWorld) storedRefs(gear int64) refs {
	w.env.T.Helper()
	var r refs
	if err := w.env.DB.QueryRow(`SELECT gearTopCategoryId, gearCategoryId, gearManufactureId FROM gear WHERE gearId = ?`, gear).
		Scan(&r.top, &r.cat, &r.maker); err != nil {
		w.env.T.Fatalf("read gear %d: %v", gear, err)
	}
	return r
}

// tablesSkipping is the stored state of every table, with one column of one
// table left out (the archive flag the test expects to change).
func (w *archWorld) tablesSkipping(table, column string) map[string]string {
	out := map[string]string{}
	for _, n := range w.env.tableNames() {
		if n == table {
			out[n] = w.env.dumpTable(n, "", column)
		} else {
			out[n] = w.env.dumpTable(n, "")
		}
	}
	return out
}

// recordReads runs fn and returns every table a statement prepared during it
// reads, as the harness driver's authorizer reports.
func recordReads(fn func()) map[string]bool {
	var mu sync.Mutex
	seen := map[string]bool{}
	h := func(table, _ string) {
		mu.Lock()
		seen[table] = true
		mu.Unlock()
	}
	readHook.Store(&h)
	defer readHook.Store(nil)
	fn()
	return seen
}

// ---- T-D32 ------------------------------------------------------------------

// T-D32: the archive routes, each type.
func TestArchive_RoutesEachType(t *testing.T) {
	for _, k := range archKinds {
		t.Run(k.name, func(t *testing.T) {
			w := newArchWorld(t)
			e := k.make(w, "zz-arch")
			before := w.env.everyTable()
			beforeSkippingFlag := w.tablesSkipping(k.table, k.flagCol)
			path := k.path(e.id, "archive")

			expectStatus(t, w.env.Do(http.MethodPost, path, "", nil), http.StatusUnauthorized)
			expectStatus(t, w.env.Do(http.MethodPost, path, w.tokA, nil), http.StatusForbidden)
			sameTables(t, "refused archive", before, w.env.everyTable())
			if k.archived(w, e.id) {
				t.Fatal("a refused request archived the entry")
			}

			// A body is ignored, even one that is not JSON.
			first := w.env.Do(http.MethodPost, path, w.tokC, `{not json`)
			if first.Code != http.StatusOK || first.Body.String() != archiveOKBody {
				t.Fatalf("archive with an ignored body = %d %s", first.Code, first.Body.String())
			}
			if !k.archived(w, e.id) {
				t.Fatal("the entry is not archived")
			}
			// Again: the same 200 and body.
			if code, body := w.archive(k, e.id, w.tokC); code != http.StatusOK || body != archiveOKBody {
				t.Fatalf("archive again = %d %s", code, body)
			}
			// Only the flag of that row changed.
			sameTables(t, "archive", beforeSkippingFlag, w.tablesSkipping(k.table, k.flagCol))

			// Unknown and malformed IDs.
			if code, body := w.archive(k, 987654, w.tokC); code != http.StatusNotFound || body != catalogNotFound {
				t.Errorf("unknown ID = %d %s", code, body)
			}
			for _, bad := range []string{"abc", "0", "-3"} {
				if code, _ := w.archive(k, bad, w.tokC); code != http.StatusBadRequest {
					t.Errorf("path %q = %d, want 400", bad, code)
				}
			}
			// The archived entry stays readable by ID, with the archive field.
			var read map[string]any
			r := w.env.Do(http.MethodGet, k.path(e.id, "get"), w.tokB, nil)
			expectStatus(t, r, http.StatusOK)
			decodeJSON(t, r, &read)
			if read[k.flagField] != true {
				t.Errorf("single read of the archived entry has %s = %v, want true", k.flagField, read[k.flagField])
			}
		})
	}

	t.Run("a pending maker is not found, the admin's own included", func(t *testing.T) {
		w := newArchWorld(t)
		mine := w.env.seedPendingMaker("zz-pending-a", w.a)
		admins := w.env.seedPendingMaker("zz-pending-c", w.c)
		unknown := w.env.Do(http.MethodPost, "/api/v1/manufacture/987654/archive", w.tokC, nil)
		before := w.env.everyTable()
		for _, id := range []int64{mine, admins} {
			r := w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/manufacture/%d/archive", id), w.tokC, nil)
			if r.Code != http.StatusNotFound || r.Body.String() != unknown.Body.String() {
				t.Errorf("archive of pending maker %d = %d %s, want the unknown-ID answer %s", id, r.Code, r.Body.String(), unknown.Body.String())
			}
		}
		sameTables(t, "archive of pending makers", before, w.env.everyTable())
	})
}

// ---- T-D33 ------------------------------------------------------------------

// T-D33: archiving keeps every reference and changes nothing a client reads
// about gear, closets or loadouts.
func TestArchive_KeepsReferences(t *testing.T) {
	for _, k := range archKinds {
		t.Run(k.name, func(t *testing.T) {
			w := newArchWorld(t)
			e := k.make(w, "zz-arch-used")
			r := k.refs(w, e)

			approved := w.adminGear("zz-b-approved", r)
			bReg := w.env.SeedRegistration(w.b, approved)
			private := w.userGear(w.tokA, "zz-a-private", "private", r)
			waiting := w.userGear(w.tokA, "zz-a-waiting", "catalog", r)
			aLoadout := w.env.seedLO(w.a, false, "zz-arch-a")
			w.env.seedRegItem(aLoadout, private.Registration.ID, 0, 1)
			w.env.seedRegItem(aLoadout, waiting.Registration.ID, 0, 1)
			bLoadout := w.env.seedLO(w.b, false, "zz-arch-b")
			w.env.seedRegItem(bLoadout, bReg, 0, 1)

			reads := []struct{ tok, path string }{
				{w.tokB, fmt.Sprintf("/api/v1/gear/%d/get", approved)},
				{w.tokB, fmt.Sprintf("/api/v1/usergear/%d/list", w.b)},
				{w.tokB, fmt.Sprintf("/api/v1/loadout/%d/full", bLoadout)},
				{w.tokA, fmt.Sprintf("/api/v1/gear/%d/get", private.Gear.ID)},
				{w.tokA, fmt.Sprintf("/api/v1/gear/%d/get", waiting.Gear.ID)},
				{w.tokA, fmt.Sprintf("/api/v1/usergear/%d/list", w.a)},
				{w.tokA, fmt.Sprintf("/api/v1/loadout/%d/full", aLoadout)},
				{w.tokA, "/api/v1/contribution/list"},
				{w.tokC, fmt.Sprintf("/api/v1/gear/%d/get", approved)},
			}
			readAll := func() []string {
				out := make([]string, len(reads))
				for i, rd := range reads {
					res := w.env.Do(http.MethodGet, rd.path, rd.tok, nil)
					expectStatus(t, res, http.StatusOK)
					out[i] = res.Body.String()
				}
				return out
			}
			readsBefore := readAll()
			before := w.tablesSkipping(k.table, k.flagCol)

			k.mustArchive(w, e.id)

			sameTables(t, "archive", before, w.tablesSkipping(k.table, k.flagCol))
			for i, got := range readAll() {
				if got != readsBefore[i] {
					t.Errorf("%s changed by the archive:\nbefore: %s\nafter:  %s", reads[i].path, readsBefore[i], got)
				}
			}
			for _, g := range []int64{approved, private.Gear.ID, waiting.Gear.ID} {
				if got := w.storedRefs(g); got != r {
					t.Errorf("gear %d references = %+v, want %+v", g, got, r)
				}
			}
		})
	}
}

// ---- T-D34 ------------------------------------------------------------------

// T-D34, OC-002 G-6: the archive and the delete answer identically whatever
// refers to the entry, and read no gear. Five fixtures, each type, each on a
// fresh database; the delete runs on a second fresh copy of every fixture.
func TestArchive_AnswerDoesNotDependOnHiddenReferences(t *testing.T) {
	type fixture struct {
		name  string
		onlyA []string // hidden gear that only A may see
		seed  func(w *archWorld, r refs)
	}
	fixtures := []fixture{
		{"a: no gear", nil, func(w *archWorld, r refs) {}},
		{"b: only A's private item", []string{"zz-g6-private"}, func(w *archWorld, r refs) { w.userGear(w.tokA, "zz-g6-private", "private", r) }},
		{"c: only A's waiting contribution", []string{"zz-g6-waiting"}, func(w *archWorld, r refs) { w.userGear(w.tokA, "zz-g6-waiting", "catalog", r) }},
		{"d: one approved gear", nil, func(w *archWorld, r refs) { w.adminGear("zz-g6-approved", r) }},
		{"e: approved gear and A's private item", []string{"zz-g6-private"}, func(w *archWorld, r refs) {
			w.adminGear("zz-g6-approved", r)
			w.userGear(w.tokA, "zz-g6-private", "private", r)
		}},
	}
	hidden := []string{"zz-g6-private", "zz-g6-waiting"}
	// The tables an archive or a delete of an entry may read: its own. The
	// JWT middleware and the harness add none of the gear tables.
	forbidden := []string{"gear", "user_gear_registrations", "loadout_items", "loadouts", "gear_contribution_closures", "loadout_places"}

	for _, k := range archKinds {
		t.Run(k.name, func(t *testing.T) {
			var archiveWant, deleteWant string
			for i, f := range fixtures {
				// Archive.
				{
					w := newArchWorld(t)
					e := k.make(w, "zz-g6")
					f.seed(w, k.refs(w, e))
					gearListB := w.env.Do(http.MethodGet, "/api/v1/gear/list?limit=100", w.tokB, nil).Body.String()
					gearListC := w.env.Do(http.MethodGet, "/api/v1/gear/list?limit=100", w.tokC, nil).Body.String()

					var code int
					var body string
					seen := recordReads(func() { code, body = w.archive(k, e.id, w.tokC) })
					got := fmt.Sprintf("%d %s", code, body)
					if i == 0 {
						archiveWant = got
					} else if got != archiveWant {
						t.Errorf("archive in fixture %q = %s, want what fixture a gave: %s", f.name, got, archiveWant)
					}
					for _, tb := range forbidden {
						if seen[tb] {
							t.Errorf("archive in fixture %q read table %s", f.name, tb)
						}
					}
					if code != http.StatusOK || body != archiveOKBody || !k.archived(w, e.id) {
						t.Errorf("archive in fixture %q = %s, archived = %v", f.name, got, k.archived(w, e.id))
					}
					// What B and C see of gear is the same before and after, and hidden gear is still hidden.
					if after := w.env.Do(http.MethodGet, "/api/v1/gear/list?limit=100", w.tokB, nil).Body.String(); after != gearListB {
						t.Errorf("fixture %q: B's gear list changed by the archive", f.name)
					}
					if after := w.env.Do(http.MethodGet, "/api/v1/gear/list?limit=100", w.tokC, nil).Body.String(); after != gearListC {
						t.Errorf("fixture %q: C's gear list changed by the archive", f.name)
					}
					for _, who := range []struct{ name, tok string }{{"B", w.tokB}, {"C", w.tokC}} {
						for _, p := range []string{"/api/v1/gear/list?limit=100", "/api/v1/gear/search?limit=100&searchString=zz-g6",
							"/api/v1/manufacture/list?limit=100", "/api/v1/category/list?limit=100", "/api/v1/topCategory/list?limit=100"} {
							body := w.env.Do(http.MethodGet, p, who.tok, nil).Body.String()
							for _, h := range hidden {
								if strings.Contains(body, h) {
									t.Errorf("fixture %q: %s's GET %s shows %s", f.name, who.name, p, h)
								}
							}
						}
					}
					aList := w.env.Do(http.MethodGet, "/api/v1/gear/list?limit=100", w.tokA, nil).Body.String()
					for _, h := range f.onlyA {
						if !strings.Contains(aList, h) {
							t.Errorf("fixture %q: A no longer sees %s", f.name, h)
						}
					}
				}
				// Delete, on a second fresh copy.
				{
					w := newArchWorld(t)
					e := k.make(w, "zz-g6")
					f.seed(w, k.refs(w, e))
					before := w.env.everyTable()
					var code int
					var body string
					seen := recordReads(func() { code, body = w.remove(k, e.id, w.tokC) })
					got := fmt.Sprintf("%d %s", code, body)
					if i == 0 {
						deleteWant = got
					} else if got != deleteWant {
						t.Errorf("delete in fixture %q = %s, want what fixture a gave: %s", f.name, got, deleteWant)
					}
					if code != http.StatusConflict || body != deleteRefusedBody {
						t.Errorf("delete in fixture %q = %s", f.name, got)
					}
					for _, tb := range forbidden {
						if seen[tb] {
							t.Errorf("delete in fixture %q read table %s", f.name, tb)
						}
					}
					sameTables(t, "refused delete in fixture "+f.name, before, w.env.everyTable())
				}
			}
		})
	}
}

// ---- T-D35 ------------------------------------------------------------------

// T-D35: the delete routes never delete. Gear delete is unchanged.
func TestArchive_DeleteRoutesNeverDelete(t *testing.T) {
	for _, k := range archKinds {
		t.Run(k.name, func(t *testing.T) {
			w := newArchWorld(t)
			unused, archived := k.make(w, "zz-unused"), k.make(w, "zz-archived")
			k.mustArchive(w, archived.id)
			before := w.env.everyTable()
			for name, id := range map[string]int64{"unused": unused.id, "archived": archived.id} {
				if code, body := w.remove(k, id, w.tokC); code != http.StatusConflict || body != deleteRefusedBody {
					t.Errorf("delete of the %s entry = %d %s", name, code, body)
				}
			}
			sameTables(t, "refused delete", before, w.env.everyTable())
			if w.env.Count(k.table, k.idCol+" IN (?, ?)", unused.id, archived.id) != 2 {
				t.Fatal("a delete removed a row")
			}
			expectStatus(t, w.env.Do(http.MethodDelete, k.path(unused.id, "delete"), w.tokA, nil), http.StatusForbidden)
			expectStatus(t, w.env.Do(http.MethodDelete, k.path(unused.id, "delete"), "", nil), http.StatusUnauthorized)
			if code, body := w.remove(k, 987654, w.tokC); code != http.StatusNotFound || body != catalogNotFound {
				t.Errorf("delete of an unknown ID = %d %s", code, body)
			}
			if code, _ := w.remove(k, "abc", w.tokC); code != http.StatusBadRequest {
				t.Errorf("delete of path abc = %d, want 400", code)
			}
		})
	}

	t.Run("a pending maker is not found", func(t *testing.T) {
		w := newArchWorld(t)
		pending := w.env.seedPendingMaker("zz-pending", w.a)
		unknown := w.env.Do(http.MethodDelete, "/api/v1/manufacture/987654/delete", w.tokC, nil)
		r := w.env.Do(http.MethodDelete, fmt.Sprintf("/api/v1/manufacture/%d/delete", pending), w.tokC, nil)
		if r.Code != http.StatusNotFound || r.Body.String() != unknown.Body.String() {
			t.Errorf("delete of a pending maker = %d %s, want the unknown-ID answer", r.Code, r.Body.String())
		}
		if w.env.Count("manufacture", "manufactureId = ?", pending) != 1 {
			t.Fatal("the pending maker was deleted")
		}
	})

	t.Run("gear delete is unchanged", func(t *testing.T) {
		w := newArchWorld(t)
		unused := w.adminGear("zz-unused-gear", refs{w.top, w.cat, 1})
		used := w.adminGear("zz-used-gear", refs{w.top, w.cat, 1})
		w.env.SeedRegistration(w.b, used)
		hidden := w.userGear(w.tokA, "zz-hidden-gear", "private", refs{w.top, w.cat, 1})
		expectStatus(t, w.env.Do(http.MethodDelete, fmt.Sprintf("/api/v1/gear/%d/delete", unused), w.tokC, nil), http.StatusOK)
		expectStatus(t, w.env.Do(http.MethodDelete, fmt.Sprintf("/api/v1/gear/%d/delete", used), w.tokC, nil), http.StatusConflict)
		expectStatus(t, w.env.Do(http.MethodDelete, fmt.Sprintf("/api/v1/gear/%d/delete", hidden.Gear.ID), w.tokC, nil), http.StatusNotFound)
		if w.env.Count("gear", "gearId = ?", unused) != 0 || w.env.Count("gear", "gearId IN (?, ?)", used, hidden.Gear.ID) != 2 {
			t.Fatal("gear delete changed behavior")
		}
	})
}

// ---- T-D36 ------------------------------------------------------------------

type listPayload struct {
	Total int              `json:"total_item_count"`
	Items []map[string]any `json:"items"`
}

func (w *archWorld) listAll(tok, path string, limit int) (items []map[string]any, total int) {
	w.env.T.Helper()
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; page < 50; page++ {
		var p listPayload
		r := w.env.Do(http.MethodGet, fmt.Sprintf("%s%slimit=%d&page=%d", path, sep, limit, page), tok, nil)
		expectStatus(w.env.T, r, http.StatusOK)
		decodeJSON(w.env.T, r, &p)
		total = p.Total
		items = append(items, p.Items...)
		if len(p.Items) == 0 || len(items) >= p.Total {
			break
		}
	}
	return items, total
}

func idsOf(items []map[string]any, key string) []int64 {
	var out []int64
	for _, it := range items {
		out = append(out, int64(it[key].(float64)))
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func contains(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// T-D36: the lists leave archived entries out, with paging and totals that
// agree; single reads keep them with the archive field; gear and registration
// filters by an archived ID still work.
func TestArchive_SelectorsLeaveArchivedEntriesOut(t *testing.T) {
	w := newArchWorld(t)
	maker := archKinds[0].make(w, "zz-m")
	otherMaker := archKinds[0].make(w, "zz-m-other")
	top := archKinds[2].make(w, "zz-t") // top category with one sub-category
	top2sub := w.newCategory(top.id, "zz-t-sub2")
	k := archKinds[1].make(w, "zz-k") // in another top category (the world's)

	gm := w.adminGear("zz-gear-of-m", refs{w.top, w.cat, maker.id})
	gk := w.adminGear("zz-gear-of-k", refs{w.top, k.id, 1})
	gt := w.adminGear("zz-gear-of-t", refs{top.id, top.sub, 1})
	gc := w.adminGear("zz-gear-control", refs{w.top, w.cat, 1}) // matches none of the three filters
	for _, g := range []int64{gm, gk, gt, gc} {
		w.env.SeedRegistration(w.b, g)
	}
	// Totals before: the lists offer everything.
	_, makersBefore := w.listAll(w.tokB, "/api/v1/manufacture/list", 100)

	archKinds[0].mustArchive(w, maker.id)
	archKinds[1].mustArchive(w, k.id)
	archKinds[2].mustArchive(w, top.id)

	for _, limit := range []int{1, 2, 100} {
		makers, total := w.listAll(w.tokB, "/api/v1/manufacture/list", limit)
		ids := idsOf(makers, "manufacture_id")
		if contains(ids, maker.id) || !contains(ids, otherMaker.id) || len(ids) != total || total != makersBefore-1 {
			t.Errorf("limit %d: manufacture list = %v of %d (before: %d)", limit, ids, total, makersBefore)
		}
		for _, it := range makers {
			if it["manufacture_is_archived"] != false {
				t.Errorf("list item %v: manufacture_is_archived is not false", it)
			}
		}
		tops, total := w.listAll(w.tokB, "/api/v1/topCategory/list", limit)
		ids = idsOf(tops, "top_category_id")
		if contains(ids, top.id) || !contains(ids, w.top) || len(ids) != total {
			t.Errorf("limit %d: top category list = %v of %d", limit, ids, total)
		}
		for _, it := range tops {
			if it["top_category_is_archived"] != false {
				t.Errorf("list item %v: top_category_is_archived is not false", it)
			}
		}
		cats, total := w.listAll(w.tokB, "/api/v1/category/list", limit)
		ids = idsOf(cats, "category_id")
		for _, hiddenCat := range []int64{k.id, top.sub, top2sub} {
			if contains(ids, hiddenCat) {
				t.Errorf("limit %d: category list offers %d: %v", limit, hiddenCat, ids)
			}
		}
		if !contains(ids, w.cat) || !contains(ids, w.box) || len(ids) != total {
			t.Errorf("limit %d: category list = %v of %d, want the active ones with a matching total", limit, ids, total)
		}
		for _, it := range cats {
			if it["category_is_archived"] != false || it["top_category_is_archived"] != false {
				t.Errorf("list item %v reports an archive flag", it)
			}
		}
	}
	// The sub-categories of the archived top category are not offered even when asked for by their top category or by ID.
	for _, p := range []string{fmt.Sprintf("/api/v1/category/list?topCategory=%d", top.id), fmt.Sprintf("/api/v1/category/list?category=%d", top.sub),
		fmt.Sprintf("/api/v1/category/list?category=%d", k.id), fmt.Sprintf("/api/v1/topCategory/list?topCategory=%d", top.id),
		fmt.Sprintf("/api/v1/manufacture/list?manufacture=%d", maker.id)} {
		var got listPayload
		r := w.env.Do(http.MethodGet, p, w.tokB, nil)
		expectStatus(t, r, http.StatusOK)
		decodeJSON(t, r, &got)
		if got.Total != 0 || len(got.Items) != 0 {
			t.Errorf("GET %s = %d of %d items, want none", p, len(got.Items), got.Total)
		}
	}

	// Single reads keep archived entries, with the read-only archive field.
	for _, tc := range []struct {
		path string
		want map[string]bool
	}{
		{fmt.Sprintf("/api/v1/manufacture/%d/get", maker.id), map[string]bool{"manufacture_is_archived": true}},
		{fmt.Sprintf("/api/v1/manufacture/%d/get", otherMaker.id), map[string]bool{"manufacture_is_archived": false}},
		{fmt.Sprintf("/api/v1/topCategory/%d/get", top.id), map[string]bool{"top_category_is_archived": true}},
		{fmt.Sprintf("/api/v1/topCategory/%d/get", w.top), map[string]bool{"top_category_is_archived": false}},
		{fmt.Sprintf("/api/v1/category/%d/get", k.id), map[string]bool{"category_is_archived": true, "top_category_is_archived": false}},
		{fmt.Sprintf("/api/v1/category/%d/get", top.sub), map[string]bool{"category_is_archived": false, "top_category_is_archived": true}},
		{fmt.Sprintf("/api/v1/category/%d/get", w.cat), map[string]bool{"category_is_archived": false, "top_category_is_archived": false}},
	} {
		var got map[string]any
		r := w.env.Do(http.MethodGet, tc.path, w.tokB, nil)
		expectStatus(t, r, http.StatusOK)
		decodeJSON(t, r, &got)
		for field, want := range tc.want {
			if got[field] != want {
				t.Errorf("GET %s: %s = %v, want %v", tc.path, field, got[field], want)
			}
		}
	}

	// Filters by an archived ID are reads: gear and the closet still answer.
	// The Catalog list names its maker filter manufacturer and the registration
	// list names it manufacture; category and topCategory are the same on both.
	// Each filter must return exactly its match: gc and the base gear are seeded
	// controls that a filter must exclude, so a filter that is ignored or
	// misspelled fails.
	all, allTotal := w.listAll(w.tokB, "/api/v1/gear/list", 100)
	if allTotal < 4 || !contains(idsOf(all, "gear_id"), gc) {
		t.Fatalf("fixture: the unfiltered Catalog list has %d gear, want the controls too", allTotal)
	}
	for _, tc := range []struct {
		catalog, registration string // the query of each list
		gear                  int64
	}{
		{fmt.Sprintf("manufacturer=%d", maker.id), fmt.Sprintf("manufacture=%d", maker.id), gm},
		{fmt.Sprintf("category=%d", k.id), fmt.Sprintf("category=%d", k.id), gk},
		{fmt.Sprintf("topCategory=%d", top.id), fmt.Sprintf("topCategory=%d", top.id), gt},
	} {
		items, total := w.listAll(w.tokB, "/api/v1/gear/list?"+tc.catalog, 100)
		if ids := idsOf(items, "gear_id"); total != 1 || len(ids) != 1 || ids[0] != tc.gear {
			t.Errorf("Catalog list filtered by %s = %v of %d, want exactly [%d]", tc.catalog, ids, total, tc.gear)
		}
		items, total = w.listAll(w.tokB, fmt.Sprintf("/api/v1/usergear/%d/list?%s", w.b, tc.registration), 100)
		if ids := idsOf(items, "usergear_gear_id"); total != 1 || len(ids) != 1 || ids[0] != tc.gear {
			t.Errorf("registration list filtered by %s = %v of %d, want exactly [%d]", tc.registration, ids, total, tc.gear)
		}
	}
}

// ---- T-D37 ------------------------------------------------------------------

// archivedAssignmentWorld has an archived maker M, an archived sub-category K,
// an archived top category T with a sub-category K2 that is not archived
// itself, and gear of the base catalog.
type archivedAssignmentWorld struct {
	*archWorld
	m, k, t, k2      int64
	gear             int64    // approved, base references
	private, waiting ngResult // A's, base references
}

func newArchivedAssignmentWorld(t *testing.T) *archivedAssignmentWorld {
	t.Helper()
	w := &archivedAssignmentWorld{archWorld: newArchWorld(t)}
	base := refs{w.top, w.cat, 1}
	w.m = archKinds[0].make(w.archWorld, "zz-arch-m").id
	w.k = archKinds[1].make(w.archWorld, "zz-arch-k").id
	top := archKinds[2].make(w.archWorld, "zz-arch-t")
	w.t, w.k2 = top.id, top.sub
	w.gear = w.adminGear("zz-base-gear", base)
	w.private = w.userGear(w.tokA, "zz-base-private", "private", base)
	w.waiting = w.userGear(w.tokA, "zz-base-waiting", "catalog", base)
	archKinds[0].mustArchive(w.archWorld, w.m)
	archKinds[1].mustArchive(w.archWorld, w.k)
	archKinds[2].mustArchive(w.archWorld, w.t)
	return w
}

// T-D37: a new assignment by ID is refused with the fixed body, by every path
// that assigns, and nothing is written or created.
func TestArchive_NewAssignmentIsRefused(t *testing.T) {
	w := newArchivedAssignmentWorld(t)
	type attempt struct {
		name, method, path, tok string
		body                    any
	}
	var attempts []attempt
	add := func(name, method, path, tok string, body any) {
		attempts = append(attempts, attempt{name, method, path, tok, body})
	}
	refsOf := map[string]refs{
		"archived maker":                       {w.top, w.cat, w.m},
		"archived sub-category":                {w.top, w.k, 1},
		"archived top category":                {w.t, w.cat, 1},
		"sub-category of an archived top cat.": {w.top, w.k2, 1},
	}
	for name, r := range refsOf {
		add("admin gear insert, "+name, http.MethodPut, "/api/v1/gear/insert", w.tokC, map[string]any{
			"gear_top_category_id": r.top, "gear_category_id": r.cat, "gear_manufacture_id": r.maker, "gear_name": "zz-refused"})
		body := map[string]any{}
		switch name {
		case "archived maker":
			body["gear_manufacture_id"] = r.maker
		case "archived top category":
			body["gear_top_category_id"] = r.top
		default:
			body["gear_category_id"] = r.cat
		}
		add("admin gear update, "+name, http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", w.gear), w.tokC, body)
		if name != "archived top category" { // a top category is derived from the sub-category on the user routes
			for _, state := range []string{"catalog", "private"} {
				add("new-gear "+state+" by A, "+name, http.MethodPut, "/api/v1/usergear/new-gear", w.tokA, map[string]any{
					"gear_name": "zz-refused", "manufacture_id": r.maker, "gear_category_id": r.cat, "catalog_state": state})
			}
			add("new-gear catalog by the admin, "+name, http.MethodPut, "/api/v1/usergear/new-gear", w.tokC, map[string]any{
				"gear_name": "zz-refused", "manufacture_id": r.maker, "gear_category_id": r.cat, "catalog_state": "catalog"})
			if name != "archived maker" { // a new maker is pending and cannot be archived
				add("new-gear with a new maker name, "+name, http.MethodPut, "/api/v1/usergear/new-gear", w.tokA, map[string]any{
					"gear_name": "zz-refused", "new_manufacture_name": "zz-no-pending-maker", "gear_category_id": r.cat, "catalog_state": "private"})
			}
			for _, g := range []ngResult{w.private, w.waiting} {
				body := map[string]any{"gear_category_id": r.cat}
				if name == "archived maker" {
					body = map[string]any{"manufacture_id": r.maker}
				}
				add(fmt.Sprintf("contribution update of %s, %s", g.Gear.State, name), http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/update", g.Gear.ID), w.tokA, body)
			}
		}
	}
	add("category insert under the archived top category", http.MethodPut, "/api/v1/category/insert", w.tokC,
		map[string]any{"category_top_category_id": w.t, "category_name": "zz-refused"})
	add("category update into the archived top category", http.MethodPost, fmt.Sprintf("/api/v1/category/%d/update", w.cat), w.tokC,
		map[string]any{"category_top_category_id": w.t})
	sort.Slice(attempts, func(i, j int) bool { return attempts[i].name < attempts[j].name })

	for _, a := range attempts {
		before := w.env.everyTable()
		r := w.env.Do(a.method, a.path, a.tok, a.body)
		if r.Code != http.StatusConflict {
			t.Errorf("%s = %d %s, want 409", a.name, r.Code, r.Body.String())
			continue
		}
		var e struct {
			Error string `json:"error"`
		}
		decodeJSON(t, r, &e)
		if e.Error != archivedMessage {
			t.Errorf("%s: body %q, want the fixed archive message", a.name, e.Error)
		}
		sameTables(t, a.name, before, w.env.everyTable())
	}
	if len(attempts) != 27 {
		t.Fatalf("only %d attempts ran: the matrix lost cases", len(attempts))
	}
	// The API caught each one itself: the database guard did not have to.
	if n := w.env.Logs.FilterMessage(guardLogMessage).Len(); n != 0 {
		t.Errorf("the database guard fired %d times: a path missed the API check", n)
	}
}

// ---- T-D38 ------------------------------------------------------------------

// T-D38: keeping an archived reference is not a new assignment.
func TestArchive_KeepingIsNotAssigning(t *testing.T) {
	w := newArchWorld(t)
	m := archKinds[0].make(w, "zz-keep-m").id
	k := archKinds[1].make(w, "zz-keep-k").id
	tp := archKinds[2].make(w, "zz-keep-t")
	used := refs{tp.id, tp.sub, m} // maker M, sub-category in T; K is used below

	// Everything is created while nothing is archived.
	adminGear := w.adminGear("zz-keep-admin", used)
	adminK := w.adminGear("zz-keep-admin-k", refs{w.top, k, 1})
	contribution := w.userGear(w.tokA, "zz-keep-contribution", "catalog", used)            // waiting; uses M and a sub-category of T
	contributionK := w.userGear(w.tokA, "zz-keep-waiting-k", "catalog", refs{w.top, k, 1}) // waiting; uses K
	declined := w.userGear(w.tokA, "zz-keep-declined", "catalog", used)
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/decline", declined.Gear.ID), w.tokC, map[string]any{"reason": "zz-reason"}), http.StatusOK)
	merging := w.userGear(w.tokA, "zz-keep-merging", "catalog", refs{w.top, w.cat, 1})

	archKinds[0].mustArchive(w, m)
	archKinds[1].mustArchive(w, k)
	archKinds[2].mustArchive(w, tp.id)

	stillUses := func(what string, gear int64, want refs) {
		t.Helper()
		if got := w.storedRefs(gear); got != want {
			t.Errorf("%s: stored references = %+v, want %+v", what, got, want)
		}
	}

	// Admin gear update that sends back every reference it read, with a new name.
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", adminGear), w.tokC, map[string]any{
		"gear_top_category_id": used.top, "gear_category_id": used.cat, "gear_manufacture_id": used.maker, "gear_name": "zz-keep-admin-renamed"}), http.StatusOK)
	stillUses("admin gear update", adminGear, used)
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", adminK), w.tokC, map[string]any{
		"gear_category_id": k, "gear_name": "zz-keep-admin-k-renamed"}), http.StatusOK)
	stillUses("admin gear update of gear in K", adminK, refs{w.top, k, 1})

	// Contribution update with the unchanged archived maker and sub-category.
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/update", contribution.Gear.ID), w.tokA, map[string]any{
		"manufacture_id": used.maker, "gear_category_id": used.cat, "gear_name": "zz-keep-contribution-renamed"}), http.StatusOK)
	stillUses("contribution update", contribution.Gear.ID, used)

	// Approve a waiting contribution whose K was archived after submission.
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/approve", contributionK.Gear.ID), w.tokC, nil), http.StatusOK)
	stillUses("approval", contributionK.Gear.ID, refs{w.top, k, 1})
	if state := w.storedGear(contributionK.Gear.ID).State; state != "approved" {
		t.Errorf("approved contribution is %q", state)
	}

	// Submit a declined contribution that uses M.
	expectStatus(t, w.post(w.tokA, declined.Gear.ID, "submit", nil), http.StatusOK)
	stillUses("submit", declined.Gear.ID, used)

	// Merge a contribution into gear that uses M.
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/merge", merging.Gear.ID), w.tokC, map[string]any{"gear_id": adminGear}), http.StatusOK)
	stillUses("merge target", adminGear, used)

	// A registration of gear that uses M, and the rename of a sub-category of T.
	if r := w.env.Do(http.MethodPut, "/api/v1/usergear/insert", w.tokB, map[string]any{"usergear_gear_id": adminGear}); r.Code >= 300 {
		t.Errorf("registration of gear that uses an archived maker = %d %s", r.Code, r.Body.String())
	}
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/category/%d/update", tp.sub), w.tokC, map[string]any{"category_name": "zz-keep-sub-renamed"}), http.StatusOK)
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/category/%d/update", tp.sub), w.tokC, map[string]any{"category_top_category_id": tp.id, "category_name": "zz-keep-sub-again"}), http.StatusOK)
	if got := w.env.Count("gear_category", "categoryId = ? AND categoryTopCategoryId = ? AND categoryName = 'zz-keep-sub-again'", tp.sub, tp.id); got != 1 {
		t.Errorf("the sub-category of the archived top category was not renamed in place")
	}
	// Renaming and re-iconing archived entries themselves is an ordinary admin update (BR-001 AC-2).
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/manufacture/%d/update", m), w.tokC, map[string]any{"manufacture_name": "zz-keep-m-renamed"}), http.StatusOK)
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/topCategory/%d/update", tp.id), w.tokC, map[string]any{"top_category_name": "zz-keep-t-renamed", "top_category_icon": "tent"}), http.StatusOK)
	if !archKinds[0].archived(w, m) || !archKinds[2].archived(w, tp.id) {
		t.Error("an ordinary update cleared an archive flag")
	}
	if n := w.env.Logs.FilterMessage(guardLogMessage).Len(); n != 0 {
		t.Errorf("the database guard fired %d times", n)
	}
}

// ---- T-D39 ------------------------------------------------------------------

// T-D39: the refusal order. Existing 404 and 400 answers come before the
// archive 409, and the contributor-route state 409 is not the archive body.
func TestArchive_RefusalOrder(t *testing.T) {
	w := newArchivedAssignmentWorld(t)
	pending := w.env.seedPendingMaker("zz-order-pending", w.a)
	aMaker := w.env.seedPendingMaker("zz-order-a-maker", w.a)
	before := w.env.everyTable()

	// Admin gear insert: a missing sub-category with an archived maker is 400.
	r := w.env.Do(http.MethodPut, "/api/v1/gear/insert", w.tokC, map[string]any{
		"gear_top_category_id": w.top, "gear_category_id": 987654, "gear_manufacture_id": w.m, "gear_name": "zz-order"})
	expectStatus(t, r, http.StatusBadRequest)
	// ... and so is a missing top category, and a pending maker with an archived sub-category.
	expectStatus(t, w.env.Do(http.MethodPut, "/api/v1/gear/insert", w.tokC, map[string]any{
		"gear_top_category_id": 987654, "gear_category_id": w.k, "gear_manufacture_id": 1, "gear_name": "zz-order"}), http.StatusBadRequest)
	expectStatus(t, w.env.Do(http.MethodPut, "/api/v1/gear/insert", w.tokC, map[string]any{
		"gear_top_category_id": w.top, "gear_category_id": w.k, "gear_manufacture_id": pending, "gear_name": "zz-order"}), http.StatusBadRequest)

	// Admin gear update: unknown target 404, body ID mismatch 400, no field 400, all before 409.
	expectStatus(t, w.env.Do(http.MethodPost, "/api/v1/gear/987654/update", w.tokC, map[string]any{"gear_manufacture_id": w.m}), http.StatusNotFound)
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", w.gear), w.tokC, map[string]any{"gear_id": w.gear + 99, "gear_manufacture_id": w.m}), http.StatusBadRequest)
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", w.gear), w.tokC, map[string]any{"gear_category_id": 987654}), http.StatusBadRequest)
	expectStatus(t, w.env.Do(http.MethodPost, "/api/v1/category/987654/update", w.tokC, map[string]any{"category_top_category_id": w.t}), http.StatusNotFound)
	expectStatus(t, w.env.Do(http.MethodPut, "/api/v1/category/insert", w.tokC, map[string]any{"category_top_category_id": 987654, "category_name": "zz"}), http.StatusBadRequest)

	// new-gear: a maker B cannot see (A's pending maker) with an archived sub-category is 404.
	expectStatus(t, w.env.Do(http.MethodPut, "/api/v1/usergear/new-gear", w.tokB, map[string]any{
		"gear_name": "zz-order", "manufacture_id": aMaker, "gear_category_id": w.k, "catalog_state": "private"}), http.StatusNotFound)
	// ... and a missing sub-category with an archived maker is invalid input:
	// 400, not the 404 of a hidden target and not the archive 409 (BR-032 AC-1).
	expectStatus(t, w.env.Do(http.MethodPut, "/api/v1/usergear/new-gear", w.tokB, map[string]any{
		"gear_name": "zz-order", "manufacture_id": w.m, "gear_category_id": 987654, "catalog_state": "private"}), http.StatusBadRequest)
	// A missing sub-category with a hidden maker is still the maker's 404.
	expectStatus(t, w.env.Do(http.MethodPut, "/api/v1/usergear/new-gear", w.tokB, map[string]any{
		"gear_name": "zz-order", "manufacture_id": aMaker, "gear_category_id": 987654, "catalog_state": "private"}), http.StatusNotFound)
	// A field error is 400 before the archive 409.
	expectStatus(t, w.env.Do(http.MethodPut, "/api/v1/usergear/new-gear", w.tokB, map[string]any{
		"gear_name": " ", "manufacture_id": w.m, "gear_category_id": w.cat, "catalog_state": "private"}), http.StatusBadRequest)

	// Contribution update: another user's gear is 404 before anything else; a field error is 400.
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/update", w.private.Gear.ID), w.tokB, map[string]any{"manufacture_id": w.m}), http.StatusNotFound)
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/update", w.private.Gear.ID), w.tokA, map[string]any{"gear_name": " ", "manufacture_id": w.m}), http.StatusBadRequest)
	sameTables(t, "the refused requests", before, w.env.everyTable())

	// A merged contribution naming an archived maker is the closed-contribution 409, not the archive body.
	merging := w.userGear(w.tokA, "zz-order-merging", "catalog", refs{w.top, w.cat, 1})
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/merge", merging.Gear.ID), w.tokC, map[string]any{"gear_id": w.gear}), http.StatusOK)
	closed := w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/update", merging.Gear.ID), w.tokA, map[string]any{"manufacture_id": w.m})
	expectStatus(t, closed, http.StatusConflict)
	if strings.Contains(closed.Body.String(), "archived") || !strings.Contains(closed.Body.String(), errContributionClosed.msg) {
		t.Errorf("a closed contribution answered %s, want the contribution-closed body", closed.Body.String())
	}
	// An approved one is the same.
	expectStatus(t, w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/approve", w.waiting.Gear.ID), w.tokC, nil), http.StatusOK)
	closed = w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/update", w.waiting.Gear.ID), w.tokA, map[string]any{"manufacture_id": w.m})
	expectStatus(t, closed, http.StatusConflict)
	if !strings.Contains(closed.Body.String(), errContributionClosed.msg) {
		t.Errorf("an approved contribution answered %s", closed.Body.String())
	}
}

// ---- T-D40 ------------------------------------------------------------------

// T-D40: the admin gear update checks the archive flags, reads the stored
// references and writes in one BEGIN IMMEDIATE transaction, so an archive
// cannot commit between the check and the write. An archive started at that
// exact point waits for the update, which therefore sees the entry as it was
// when the request began: 200 and the new reference stored, and the archive
// then succeeds (a later assignment is refused, T-D37). The database guard
// (TestArchive_DirectWritesAreRefusedByTheDatabase) stays as the second line
// for writers outside this path.
func TestArchive_AnArchiveCannotLandBetweenTheCheckAndTheAdminUpdate(t *testing.T) {
	w := newArchWorld(t)
	m := archKinds[0].make(w, "zz-race-m").id
	k := archKinds[1].make(w, "zz-race-k").id
	g := w.adminGear("zz-race-gear", refs{w.top, w.cat, 1})

	for _, tc := range []struct {
		name  string
		kind  archKind
		id    int64
		body  any
		check func() bool // the update was written
	}{
		{"maker", archKinds[0], m, map[string]any{"gear_manufacture_id": m}, func() bool { return w.storedRefs(g).maker == m }},
		{"sub-category", archKinds[1], k, map[string]any{"gear_category_id": k}, func() bool { return w.storedRefs(g).cat == k }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The API check reads the archive column when its statement is
			// prepared; the write's statement, which compiles the guard
			// trigger, reads it a second time. Archive on that second read:
			// after the check passed, before the write.
			var reads atomic.Int32
			var fired atomic.Bool
			archived := make(chan int, 1)
			h := func(table, column string) {
				if table == tc.kind.table && column == tc.kind.flagCol && reads.Add(1) == 2 && fired.CompareAndSwap(false, true) {
					go func() {
						code, _ := w.archive(tc.kind, tc.id, w.tokC)
						archived <- code
					}()
				}
			}
			readHook.Store(&h)
			t.Cleanup(func() { readHook.Store(nil) })

			r := w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", g), w.tokC, tc.body)
			readHook.Store(nil)
			if !fired.Load() {
				t.Fatal("the seam did not fire: the write statement no longer reads the archive column after the API check")
			}
			expectStatus(t, r, http.StatusOK)
			if !tc.check() {
				t.Error("the update that passed its check was not written")
			}
			if code := <-archived; code != http.StatusOK {
				t.Errorf("the archive that waited for the update = %d, want 200", code)
			}
			if !tc.kind.archived(w, tc.id) {
				t.Error("the waiting archive was lost")
			}
			if n := w.env.Logs.FilterMessage(guardLogMessage).Len(); n != 0 {
				t.Errorf("the database guard fired %d times: the check and the write were not one unit", n)
			}
			w.env.Logs.TakeAll()
			// Back to base for the next case.
			w.env.mustExec(`UPDATE gear SET gearManufactureId = 1, gearCategoryId = ? WHERE gearId = ?`, w.cat, g)
		})
	}
}

// A reference the request sends back unchanged is never a new assignment,
// even when the stored value and its archive flag change while the request is
// in flight (OC-002 G-6 with ADR-005 D-8). Gear uses maker 1; the request
// sends maker B. At the first archive check, another admin sets B on the gear
// and archives B. Serialized, the request either ran first (B was not archived
// when it was assigned) or ran after (B is the stored value, so nothing is
// newly assigned): 200 either way. Reading the stored references and writing
// in separate statements could instead compare B with the stale stored value
// and refuse it as a new assignment of an archived maker.
//
// The competing admin is waited for, bounded, at the seam so that a handler
// without the transaction has seen it commit before it checks; with the
// transaction the competing admin waits for the lock and the outcome is the
// same whatever the wait.
func TestArchive_AnUnchangedReferenceIsNotRefusedWhenItChangesInFlight(t *testing.T) {
	w := newArchWorld(t)
	b := archKinds[0].make(w, "zz-inflight-m").id
	g := w.adminGear("zz-inflight-gear", refs{w.top, w.cat, 1})

	var fired atomic.Bool
	finished := make(chan struct{})
	var setCode, archiveCode int
	onFirstRead(t, "manufacture", "manufactureArchived", func() {
		fired.Store(true)
		go func() {
			defer close(finished)
			// The other admin: assign B (allowed, B is not archived), then archive it.
			res := w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", g), w.tokC, map[string]any{"gear_manufacture_id": b})
			setCode = res.Code
			archiveCode, _ = w.archive(archKinds[0], b, w.tokC)
		}()
		select {
		case <-finished:
		case <-time.After(300 * time.Millisecond):
		}
	})

	r := w.env.Do(http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", g), w.tokC, map[string]any{"gear_manufacture_id": b})
	if !fired.Load() {
		t.Fatal("the seam did not fire: the archive check no longer reads the archive column")
	}
	<-finished
	expectStatus(t, r, http.StatusOK)
	if setCode != http.StatusOK || archiveCode != http.StatusOK {
		t.Errorf("the other admin got %d and %d, want 200 and 200", setCode, archiveCode)
	}
	if got := w.storedRefs(g).maker; got != b {
		t.Errorf("gear uses maker %d, want %d", got, b)
	}
	if !archKinds[0].archived(w, b) {
		t.Error("the archive of the maker was lost")
	}
	if n := w.env.Logs.FilterMessage(guardLogMessage).Len(); n != 0 {
		t.Errorf("the database guard fired %d times", n)
	}
}

// Direct SQL naming archived entries is refused by the database itself, with
// the message the handlers map to the fixed 409.
func TestArchive_DirectWritesAreRefusedByTheDatabase(t *testing.T) {
	w := newArchivedAssignmentWorld(t)
	db := w.env.DB
	for name, stmt := range map[string]string{
		"gear insert, maker":         fmt.Sprintf(`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (%d, %d, %d, 'x', 1)`, w.top, w.cat, w.m),
		"gear insert, sub-category":  fmt.Sprintf(`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (%d, %d, 1, 'x', 1)`, w.top, w.k),
		"gear insert, top category":  fmt.Sprintf(`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (%d, %d, 1, 'x', 1)`, w.t, w.cat),
		"gear insert, under top cat": fmt.Sprintf(`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (%d, %d, 1, 'x', 1)`, w.top, w.k2),
		"gear update, maker":         fmt.Sprintf(`UPDATE gear SET gearManufactureId = %d WHERE gearId = %d`, w.m, w.gear),
		"gear update, sub-category":  fmt.Sprintf(`UPDATE gear SET gearCategoryId = %d WHERE gearId = %d`, w.k, w.gear),
		"gear update, under top cat": fmt.Sprintf(`UPDATE gear SET gearCategoryId = %d WHERE gearId = %d`, w.k2, w.gear),
		"gear update, top category":  fmt.Sprintf(`UPDATE gear SET gearTopCategoryId = %d WHERE gearId = %d`, w.t, w.gear),
		"category insert":            fmt.Sprintf(`INSERT INTO gear_category (categoryTopCategoryId, categoryName) VALUES (%d, 'x')`, w.t),
		"category update":            fmt.Sprintf(`UPDATE gear_category SET categoryTopCategoryId = %d WHERE categoryId = %d`, w.t, w.cat),
	} {
		if _, err := db.Exec(stmt); err == nil || !strings.Contains(err.Error(), archiveTriggerMessage) {
			t.Errorf("%s: error = %v, want the trigger message %q", name, err, archiveTriggerMessage)
		}
	}
}

// T-D40 structural: every statement in pkg/api that writes a gear's maker,
// sub-category or top category, or a sub-category's top category, sits in a
// function that applies the assignment helper first. A new writer fails here
// until it is listed with its check.
func TestArchive_EveryReferenceWriterAppliesTheAssignmentRule(t *testing.T) {
	columns := []string{"gearManufactureId", "gearCategoryId", "gearTopCategoryId", "categoryTopCategoryId"}
	known := map[string]bool{ // the six routes of ARS-001 section 4, milestone D
		"InsertGear": true, "UpdateGear": true, "InsertNewGear": true, "UpdateContribution": true, "InsertCategory": true, "UpdateCategory": true,
	}
	writes := func(lit string) bool {
		s := strings.Trim(lit, "`\"")
		for _, c := range columns {
			if s == c {
				return true // add("gearCategoryId", ...) and the update lists
			}
		}
		up := strings.ToUpper(s)
		if !(strings.Contains(up, "INSERT INTO GEAR") || strings.Contains(up, "UPDATE GEAR")) { // gear and gear_category
			return false
		}
		for _, c := range columns {
			if strings.Contains(s, c) {
				return true
			}
		}
		return false
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var firstCheck, firstWrite token.Pos
			note := func(p *token.Pos, at token.Pos) {
				if *p == 0 || at < *p {
					*p = at
				}
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "refuseArchivedAssignment" {
						note(&firstCheck, n.Pos())
					}
					// utils.GenericInsert[models.GearInput]("gear", ...) writes gear without naming a column.
					if ix, ok := n.Fun.(*ast.IndexExpr); ok {
						if sel, ok := ix.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "GenericInsert" && len(n.Args) > 0 {
							if lit, ok := n.Args[0].(*ast.BasicLit); ok && (lit.Value == `"gear"` || lit.Value == `"gear_category"`) {
								note(&firstWrite, n.Pos())
							}
						}
					}
				case *ast.BasicLit:
					if n.Kind == token.STRING && writes(n.Value) {
						note(&firstWrite, n.Pos())
					}
				}
				return true
			})
			if firstWrite == 0 {
				continue
			}
			found[fn.Name.Name] = true
			switch {
			case !known[fn.Name.Name]:
				t.Errorf("%s (%s) writes a maker, sub-category or top category reference and is not on the list: apply refuseArchivedAssignment first, then list it", fn.Name.Name, file)
			case firstCheck == 0 || firstCheck > firstWrite:
				t.Errorf("%s (%s) writes a reference before it applies the assignment rule", fn.Name.Name, file)
			}
		}
	}
	var missing []string
	for name := range known {
		if !found[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("listed writers not found (renamed or no longer writing references?): %v", missing)
	}
}
