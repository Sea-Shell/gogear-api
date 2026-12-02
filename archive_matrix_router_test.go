package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The D-8 matrix of ARS-001 section 4 (milestone D), T-D32 to T-D40, through
// the production router: newRouter, its middleware chain, its JWT middleware,
// its route table and the real handlers, on a migrated file database opened
// with utils.SQLiteDSN (WAL, BEGIN IMMEDIATE, foreign keys, every trigger and
// CHECK of 000013 in force). The pkg/api archive tests prove the same rows on
// the harness router.
//
// SQL writes only fixtures: users, base catalog rows, and the makers,
// categories and top categories the archive acts on. Gear, contributions and
// registrations are created through the routes. T-D40's source scan of the six
// reference writers is a structural test of pkg/api (it reads the package
// source) and has no request form; its behavioural parts run here.
//
// The tests that watch which tables a request reads, and the T-D40 races,
// install the process-wide reReadHook, so they do not run in parallel.

const (
	mxArchiveOK     = `{"status":"success"}`
	mxNotFound      = `{"error":"not found"}`
	mxDeleteRefused = `{"error":"makers, categories and top categories cannot be deleted; archive them instead"}`
	mxArchivedMsg   = "an archived maker or category cannot be newly assigned"
	mxGuardLog      = "archived catalog entry refused by the database guard"
	mxTriggerMsg    = "archived catalog entry cannot be newly assigned"
)

// mxRefs are the three references of a gear row.
type mxRefs struct{ top, cat, maker int64 }

// mxEntry is a fresh approved entry. For a top category, sub is a sub-category under it.
type mxEntry struct{ id, sub int64 }

type mxKind struct {
	name, table, idCol, flagCol, flagField string
	make                                   func(w *reWorld, name string) mxEntry
}

func (w *reWorld) newMaker(name string) int64 {
	w.t.Helper()
	w.exec(`INSERT INTO manufacture (manufactureName) VALUES (?)`, name)
	return w.lastID("manufacture", "manufactureId")
}

func (w *reWorld) newTop(name string) int64 {
	w.t.Helper()
	w.exec(`INSERT INTO gear_top_category (topCategoryName, topCategoryIcon) VALUES (?, 'spark')`, name)
	return w.lastID("gear_top_category", "topCategoryId")
}

func (w *reWorld) newCategory(top int64, name string) int64 {
	w.t.Helper()
	w.exec(`INSERT INTO gear_category (categoryTopCategoryId, categoryName) VALUES (?, ?)`, top, name)
	return w.lastID("gear_category", "categoryId")
}

var mxKinds = []mxKind{
	{"manufacture", "manufacture", "manufactureId", "manufactureArchived", "manufacture_is_archived",
		func(w *reWorld, name string) mxEntry { return mxEntry{id: w.newMaker(name)} }},
	{"category", "gear_category", "categoryId", "categoryArchived", "category_is_archived",
		func(w *reWorld, name string) mxEntry { return mxEntry{id: w.newCategory(1, name)} }},
	{"topCategory", "gear_top_category", "topCategoryId", "topCategoryArchived", "top_category_is_archived",
		func(w *reWorld, name string) mxEntry {
			top := w.newTop(name)
			return mxEntry{id: top, sub: w.newCategory(top, name+"-sub")}
		}},
}

// refs are the references of gear that uses entry e and the base catalog (all ID 1) for the rest.
func (k mxKind) refs(e mxEntry) mxRefs {
	switch k.name {
	case "manufacture":
		return mxRefs{top: 1, cat: 1, maker: e.id}
	case "category":
		return mxRefs{top: 1, cat: e.id, maker: 1}
	}
	return mxRefs{top: e.id, cat: e.sub, maker: 1}
}

func (k mxKind) path(id any, op string) string {
	return fmt.Sprintf("/api/v1/%s/%v/%s", k.name, id, op)
}

func (w *reWorld) archive(k mxKind, id any, who string) (int, string) {
	w.t.Helper()
	r := w.req(who, http.MethodPost, k.path(id, "archive"), nil)
	return r.Code, r.Body.String()
}

func (w *reWorld) remove(k mxKind, id any, who string) (int, string) {
	w.t.Helper()
	r := w.req(who, http.MethodDelete, k.path(id, "delete"), nil)
	return r.Code, r.Body.String()
}

func (k mxKind) archived(w *reWorld, id int64) bool {
	w.t.Helper()
	return w.count(k.table+` WHERE `+k.idCol+` = ? AND `+k.flagCol+` = 1`, id) == 1
}

func (k mxKind) mustArchive(w *reWorld, id int64) {
	w.t.Helper()
	if code, body := w.archive(k, id, "C"); code != http.StatusOK || body != mxArchiveOK {
		w.t.Fatalf("archive %s %d = %d %s", k.name, id, code, body)
	}
}

// adminGear creates approved gear through the admin insert route.
func (w *reWorld) adminGear(name string, r mxRefs) int64 {
	w.t.Helper()
	rec := w.must(w.req("C", http.MethodPut, "/api/v1/gear/insert", map[string]any{
		"gear_top_category_id": r.top, "gear_category_id": r.cat, "gear_manufacture_id": r.maker, "gear_name": name, "gear_weight": 100,
	}), http.StatusOK)
	var g struct {
		ID int64 `json:"gear_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &g); err != nil || g.ID == 0 {
		w.t.Fatalf("admin gear insert reply = %s (%v)", rec.Body.String(), err)
	}
	return g.ID
}

// userGear creates a private item or a waiting contribution of who through
// PUT /usergear/new-gear and returns the gear and its registration.
func (w *reWorld) userGear(who, name, state string, r mxRefs) (gear, registration int64) {
	w.t.Helper()
	rec := w.must(w.req(who, http.MethodPut, "/api/v1/usergear/new-gear", map[string]any{
		"gear_name": name, "manufacture_id": r.maker, "gear_category_id": r.cat, "catalog_state": state,
	}), http.StatusCreated)
	var res struct {
		Gear struct {
			ID int64 `json:"gear_id"`
		} `json:"gear"`
		Registration struct {
			ID int64 `json:"usergear_registration_id"`
		} `json:"registration"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		w.t.Fatal(err)
	}
	return res.Gear.ID, res.Registration.ID
}

func (w *reWorld) storedRefs(gear int64) mxRefs {
	w.t.Helper()
	var r mxRefs
	if err := w.db.QueryRow(`SELECT gearTopCategoryId, gearCategoryId, gearManufactureId FROM gear WHERE gearId = ?`, gear).Scan(&r.top, &r.cat, &r.maker); err != nil {
		w.t.Fatalf("read gear %d: %v", gear, err)
	}
	return r
}

// dumpSkipping is the stored state of every table, with one column of one
// table left out (the archive flag the test expects to change).
func (w *reWorld) dumpSkipping(table, column string) map[string]string {
	w.t.Helper()
	out := w.dump()
	rows, err := w.db.Query(fmt.Sprintf(`SELECT * FROM "%s" ORDER BY 1`, table))
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var sb strings.Builder
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			w.t.Fatal(err)
		}
		for i, v := range vals {
			if cols[i] != column {
				sb.WriteString(v.String + "|")
			}
		}
		sb.WriteString("\n")
	}
	out[table] = sb.String()
	return out
}

func (w *reWorld) sameTables(what string, want, got map[string]string) {
	w.t.Helper()
	for tb, b := range want {
		if got[tb] != b {
			w.t.Errorf("%s changed table %s\nbefore:\n%s\nafter:\n%s", what, tb, b, got[tb])
		}
	}
}

// recordReads runs fn and returns every table a statement prepared during it reads.
func recordReads(fn func()) map[string]bool {
	var mu sync.Mutex
	seen := map[string]bool{}
	h := func(table, _ string) {
		mu.Lock()
		seen[table] = true
		mu.Unlock()
	}
	reReadHook.Store(&h)
	defer reReadHook.Store(nil)
	fn()
	return seen
}

func (w *reWorld) guardFired() int { return w.logs.FilterMessage(mxGuardLog).Len() }

// ---- T-D32 -------------------------------------------------------------------------

func TestNewRouterD8_T_D32_ArchiveRoutesEachType(t *testing.T) {
	for _, k := range mxKinds {
		t.Run(k.name, func(t *testing.T) {
			w := newREWorld(t)
			e := k.make(w, "mx-arch")
			before := w.dump()
			beforeSkippingFlag := w.dumpSkipping(k.table, k.flagCol)
			path := k.path(e.id, "archive")

			w.must(w.req("", http.MethodPost, path, nil), http.StatusUnauthorized)
			w.must(w.req("A", http.MethodPost, path, nil), http.StatusForbidden)
			w.expectUnchanged("the refused archive", before)
			if k.archived(w, e.id) {
				t.Fatal("a refused request archived the entry")
			}

			// A body is ignored, even one that is not JSON.
			first := w.req("C", http.MethodPost, path, `{not json`)
			if first.Code != http.StatusOK || first.Body.String() != mxArchiveOK {
				t.Fatalf("archive with an ignored body = %d %s", first.Code, first.Body.String())
			}
			if !k.archived(w, e.id) {
				t.Fatal("the entry is not archived")
			}
			if code, body := w.archive(k, e.id, "C"); code != http.StatusOK || body != mxArchiveOK {
				t.Fatalf("archive again = %d %s, want the same 200", code, body)
			}
			w.sameTables("the archive", beforeSkippingFlag, w.dumpSkipping(k.table, k.flagCol))

			if code, body := w.archive(k, 987654, "C"); code != http.StatusNotFound || body != mxNotFound {
				t.Errorf("unknown ID = %d %s", code, body)
			}
			for _, bad := range []string{"abc", "0", "-3"} {
				if code, _ := w.archive(k, bad, "C"); code != http.StatusBadRequest {
					t.Errorf("path %q = %d, want 400", bad, code)
				}
			}
			var read map[string]any
			r := w.must(w.req("B", http.MethodGet, k.path(e.id, "get"), nil), http.StatusOK)
			if err := json.Unmarshal(r.Body.Bytes(), &read); err != nil || read[k.flagField] != true {
				t.Errorf("single read of the archived entry has %s = %v (%v), want true", k.flagField, read[k.flagField], err)
			}
		})
	}

	t.Run("a pending maker is not found, the admin's own included", func(t *testing.T) {
		w := newREWorld(t)
		// A's pending maker comes from a contribution with a new maker name; the
		// admin's own pending maker is a SQL fixture, as no route leaves one pending.
		w.contributeBy("A", "mx-pending-a")
		w.exec(`INSERT INTO manufacture (manufactureName, manufactureState, manufactureCreatorUserId) VALUES ('mx-pending-c', 'pending', ?)`, w.id["C"])
		var pendings []int64
		rows, err := w.db.Query(`SELECT manufactureId FROM manufacture WHERE manufactureState = 'pending' ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			pendings = append(pendings, id)
		}
		rows.Close()
		if len(pendings) != 2 {
			t.Fatalf("fixture: %d pending makers, want 2 (A's and the admin's own)", len(pendings))
		}
		unknown := w.req("C", http.MethodPost, "/api/v1/manufacture/987654/archive", nil)
		before := w.dump()
		for _, id := range pendings {
			r := w.req("C", http.MethodPost, fmt.Sprintf("/api/v1/manufacture/%d/archive", id), nil)
			if r.Code != http.StatusNotFound || r.Body.String() != unknown.Body.String() {
				t.Errorf("archive of pending maker %d = %d %s, want the unknown-ID answer %s", id, r.Code, r.Body.String(), unknown.Body.String())
			}
		}
		w.expectUnchanged("the archive of pending makers", before)
	})
}

// ---- T-D33 -------------------------------------------------------------------------

// Archiving keeps every reference and changes nothing a client reads about
// gear, closets or loadouts.
func TestNewRouterD8_T_D33_ArchiveKeepsReferences(t *testing.T) {
	for _, k := range mxKinds {
		t.Run(k.name, func(t *testing.T) {
			w := newREWorld(t)
			e := k.make(w, "mx-arch-used")
			r := k.refs(e)

			approved := w.adminGear("mx-b-approved", r)
			w.must(w.req("B", http.MethodPut, "/api/v1/usergear/insert", map[string]any{"usergear_gear_id": approved}), http.StatusOK)
			bReg := w.lastID("user_gear_registrations", "userGearRegistrationId")
			private, privateReg := w.userGear("A", "mx-a-private", "private", r)
			waiting, waitingReg := w.userGear("A", "mx-a-waiting", "catalog", r)
			loadout := func(user string, regs ...int64) int64 {
				w.exec(`INSERT INTO loadouts (userId, loadoutName, loadoutDescription, loadoutIsPublic) VALUES (?, ?, '', 0)`, w.id[user], "mx-"+user)
				lo := w.lastID("loadouts", "loadoutId")
				for _, reg := range regs {
					w.exec(`INSERT INTO loadout_items (loadoutId, registrationId, quantity, notes) VALUES (?, ?, 1, 'n')`, lo, reg)
				}
				return lo
			}
			aLoadout, bLoadout := loadout("A", privateReg, waitingReg), loadout("B", bReg)

			reads := []struct{ who, path string }{
				{"B", fmt.Sprintf("/api/v1/gear/%d/get", approved)},
				{"B", fmt.Sprintf("/api/v1/usergear/%d/list", w.id["B"])},
				{"B", fmt.Sprintf("/api/v1/loadout/%d/full", bLoadout)},
				{"A", fmt.Sprintf("/api/v1/gear/%d/get", private)},
				{"A", fmt.Sprintf("/api/v1/gear/%d/get", waiting)},
				{"A", fmt.Sprintf("/api/v1/usergear/%d/list", w.id["A"])},
				{"A", fmt.Sprintf("/api/v1/loadout/%d/full", aLoadout)},
				{"A", "/api/v1/contribution/list"},
				{"C", fmt.Sprintf("/api/v1/gear/%d/get", approved)},
			}
			readAll := func() []string {
				out := make([]string, len(reads))
				for i, rd := range reads {
					out[i] = w.must(w.req(rd.who, http.MethodGet, rd.path, nil), http.StatusOK).Body.String()
				}
				return out
			}
			readsBefore := readAll()
			before := w.dumpSkipping(k.table, k.flagCol)

			k.mustArchive(w, e.id)

			w.sameTables("the archive", before, w.dumpSkipping(k.table, k.flagCol))
			for i, got := range readAll() {
				if got != readsBefore[i] {
					t.Errorf("%s changed by the archive:\nbefore: %s\nafter:  %s", reads[i].path, readsBefore[i], got)
				}
			}
			for _, g := range []int64{approved, private, waiting} {
				if got := w.storedRefs(g); got != r {
					t.Errorf("gear %d references = %+v, want %+v", g, got, r)
				}
			}
		})
	}
}

// ---- T-D34 -------------------------------------------------------------------------

// OC-002 G-6: the archive and the delete answer identically whatever refers to
// the entry, and read no gear. Five fixtures, each type, each on a fresh
// database; the delete runs on a second fresh copy of every fixture.
func TestNewRouterD8_T_D34_AnswerDoesNotDependOnHiddenReferences(t *testing.T) {
	type fixture struct {
		name  string
		onlyA []string // hidden gear that only A may see
		seed  func(w *reWorld, r mxRefs)
	}
	fixtures := []fixture{
		{"a: no gear", nil, func(w *reWorld, r mxRefs) {}},
		{"b: only A's private item", []string{"mx-g6-private"}, func(w *reWorld, r mxRefs) { w.userGear("A", "mx-g6-private", "private", r) }},
		{"c: only A's waiting contribution", []string{"mx-g6-waiting"}, func(w *reWorld, r mxRefs) { w.userGear("A", "mx-g6-waiting", "catalog", r) }},
		{"d: one approved gear", nil, func(w *reWorld, r mxRefs) { w.adminGear("mx-g6-approved", r) }},
		{"e: approved gear and A's private item", []string{"mx-g6-private"}, func(w *reWorld, r mxRefs) {
			w.adminGear("mx-g6-approved", r)
			w.userGear("A", "mx-g6-private", "private", r)
		}},
	}
	hidden := []string{"mx-g6-private", "mx-g6-waiting"}
	// The tables an archive or a delete of an entry must not read: everything about gear.
	forbidden := []string{"gear", "user_gear_registrations", "loadout_items", "loadouts", "gear_contribution_closures", "loadout_places"}

	for _, k := range mxKinds {
		t.Run(k.name, func(t *testing.T) {
			var archiveWant, deleteWant string
			for i, f := range fixtures {
				{ // Archive.
					w := newREWorld(t)
					e := k.make(w, "mx-g6")
					f.seed(w, k.refs(e))
					listB := w.req("B", http.MethodGet, "/api/v1/gear/list?limit=100", nil).Body.String()
					listC := w.req("C", http.MethodGet, "/api/v1/gear/list?limit=100", nil).Body.String()

					var code int
					var body string
					seen := recordReads(func() { code, body = w.archive(k, e.id, "C") })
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
					if code != http.StatusOK || body != mxArchiveOK || !k.archived(w, e.id) {
						t.Errorf("archive in fixture %q = %s, archived = %v", f.name, got, k.archived(w, e.id))
					}
					if after := w.req("B", http.MethodGet, "/api/v1/gear/list?limit=100", nil).Body.String(); after != listB {
						t.Errorf("fixture %q: B's gear list changed by the archive", f.name)
					}
					if after := w.req("C", http.MethodGet, "/api/v1/gear/list?limit=100", nil).Body.String(); after != listC {
						t.Errorf("fixture %q: C's gear list changed by the archive", f.name)
					}
					for _, who := range []string{"B", "C"} {
						for _, p := range []string{"/api/v1/gear/list?limit=100", "/api/v1/gear/search?limit=100&searchString=mx-g6",
							"/api/v1/manufacture/list?limit=100", "/api/v1/category/list?limit=100", "/api/v1/topCategory/list?limit=100"} {
							out := w.req(who, http.MethodGet, p, nil).Body.String()
							for _, h := range hidden {
								if strings.Contains(out, h) {
									t.Errorf("fixture %q: %s's GET %s shows %s", f.name, who, p, h)
								}
							}
						}
					}
					aList := w.req("A", http.MethodGet, "/api/v1/gear/list?limit=100", nil).Body.String()
					for _, h := range f.onlyA {
						if !strings.Contains(aList, h) {
							t.Errorf("fixture %q: A no longer sees %s", f.name, h)
						}
					}
				}
				{ // Delete, on a second fresh copy.
					w := newREWorld(t)
					e := k.make(w, "mx-g6")
					f.seed(w, k.refs(e))
					before := w.dump()
					var code int
					var body string
					seen := recordReads(func() { code, body = w.remove(k, e.id, "C") })
					got := fmt.Sprintf("%d %s", code, body)
					if i == 0 {
						deleteWant = got
					} else if got != deleteWant {
						t.Errorf("delete in fixture %q = %s, want what fixture a gave: %s", f.name, got, deleteWant)
					}
					if code != http.StatusConflict || body != mxDeleteRefused {
						t.Errorf("delete in fixture %q = %s", f.name, got)
					}
					for _, tb := range forbidden {
						if seen[tb] {
							t.Errorf("delete in fixture %q read table %s", f.name, tb)
						}
					}
					w.expectUnchanged("the refused delete in fixture "+f.name, before)
				}
			}
		})
	}
}

// ---- T-D35 -------------------------------------------------------------------------

func TestNewRouterD8_T_D35_DeleteRoutesNeverDelete(t *testing.T) {
	for _, k := range mxKinds {
		t.Run(k.name, func(t *testing.T) {
			w := newREWorld(t)
			unused, archived := k.make(w, "mx-unused"), k.make(w, "mx-archived")
			k.mustArchive(w, archived.id)
			before := w.dump()
			for name, id := range map[string]int64{"unused": unused.id, "archived": archived.id} {
				if code, body := w.remove(k, id, "C"); code != http.StatusConflict || body != mxDeleteRefused {
					t.Errorf("delete of the %s entry = %d %s", name, code, body)
				}
			}
			w.expectUnchanged("the refused deletes", before)
			if w.count(k.table+` WHERE `+k.idCol+` IN (?, ?)`, unused.id, archived.id) != 2 {
				t.Fatal("a delete removed a row")
			}
			w.must(w.req("A", http.MethodDelete, k.path(unused.id, "delete"), nil), http.StatusForbidden)
			w.must(w.req("", http.MethodDelete, k.path(unused.id, "delete"), nil), http.StatusUnauthorized)
			if code, body := w.remove(k, 987654, "C"); code != http.StatusNotFound || body != mxNotFound {
				t.Errorf("delete of an unknown ID = %d %s", code, body)
			}
			if code, _ := w.remove(k, "abc", "C"); code != http.StatusBadRequest {
				t.Errorf("delete of path abc = %d, want 400", code)
			}
		})
	}

	t.Run("a pending maker is not found", func(t *testing.T) {
		w := newREWorld(t)
		w.contributeBy("A", "mx-pending")
		var pending int64
		if err := w.db.QueryRow(`SELECT manufactureId FROM manufacture WHERE manufactureState = 'pending'`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		unknown := w.req("C", http.MethodDelete, "/api/v1/manufacture/987654/delete", nil)
		r := w.req("C", http.MethodDelete, fmt.Sprintf("/api/v1/manufacture/%d/delete", pending), nil)
		if r.Code != http.StatusNotFound || r.Body.String() != unknown.Body.String() {
			t.Errorf("delete of a pending maker = %d %s, want the unknown-ID answer", r.Code, r.Body.String())
		}
		if w.count(`manufacture WHERE manufactureId = ?`, pending) != 1 {
			t.Fatal("the pending maker was deleted")
		}
	})

	t.Run("gear delete is unchanged", func(t *testing.T) {
		w := newREWorld(t)
		base := mxRefs{1, 1, 1}
		unused := w.adminGear("mx-unused-gear", base)
		used := w.adminGear("mx-used-gear", base)
		w.must(w.req("B", http.MethodPut, "/api/v1/usergear/insert", map[string]any{"usergear_gear_id": used}), http.StatusOK)
		hidden, _ := w.userGear("A", "mx-hidden-gear", "private", base)
		w.must(w.req("C", http.MethodDelete, fmt.Sprintf("/api/v1/gear/%d/delete", unused), nil), http.StatusOK)
		w.must(w.req("C", http.MethodDelete, fmt.Sprintf("/api/v1/gear/%d/delete", used), nil), http.StatusConflict)
		w.must(w.req("C", http.MethodDelete, fmt.Sprintf("/api/v1/gear/%d/delete", hidden), nil), http.StatusNotFound)
		if w.count(`gear WHERE gearId = ?`, unused) != 0 || w.count(`gear WHERE gearId IN (?, ?)`, used, hidden) != 2 {
			t.Fatal("gear delete changed behavior")
		}
	})
}

// ---- T-D36 -------------------------------------------------------------------------

type mxListPayload struct {
	Total int              `json:"total_item_count"`
	Items []map[string]any `json:"items"`
}

func (w *reWorld) listAll(who, path string, limit int) (items []map[string]any, total int) {
	w.t.Helper()
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; page < 50; page++ {
		var p mxListPayload
		r := w.must(w.req(who, http.MethodGet, fmt.Sprintf("%s%slimit=%d&page=%d", path, sep, limit, page), nil), http.StatusOK)
		if err := json.Unmarshal(r.Body.Bytes(), &p); err != nil {
			w.t.Fatal(err)
		}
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

func hasID(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// The lists leave archived entries out, with paging and totals that agree;
// single reads keep them with the archive field; gear and registration
// filters by an archived ID still work.
func TestNewRouterD8_T_D36_SelectorsLeaveArchivedEntriesOut(t *testing.T) {
	w := newREWorld(t)
	maker := mxKinds[0].make(w, "mx-m")
	otherMaker := mxKinds[0].make(w, "mx-m-other")
	top := mxKinds[2].make(w, "mx-t") // top category with one sub-category
	top2sub := w.newCategory(top.id, "mx-t-sub2")
	k := mxKinds[1].make(w, "mx-k") // in another top category (the base one)

	gm := w.adminGear("mx-gear-of-m", mxRefs{1, 1, maker.id})
	gk := w.adminGear("mx-gear-of-k", mxRefs{1, k.id, 1})
	gt := w.adminGear("mx-gear-of-t", mxRefs{top.id, top.sub, 1})
	gc := w.adminGear("mx-gear-control", mxRefs{1, 1, 1}) // matches none of the three filters
	for _, g := range []int64{gm, gk, gt, gc} {
		w.must(w.req("B", http.MethodPut, "/api/v1/usergear/insert", map[string]any{"usergear_gear_id": g}), http.StatusOK)
	}
	_, makersBefore := w.listAll("B", "/api/v1/manufacture/list", 100)

	mxKinds[0].mustArchive(w, maker.id)
	mxKinds[1].mustArchive(w, k.id)
	mxKinds[2].mustArchive(w, top.id)

	for _, limit := range []int{1, 2, 100} {
		makers, total := w.listAll("B", "/api/v1/manufacture/list", limit)
		ids := idsOf(makers, "manufacture_id")
		if hasID(ids, maker.id) || !hasID(ids, otherMaker.id) || len(ids) != total || total != makersBefore-1 {
			t.Errorf("limit %d: manufacture list = %v of %d (before: %d)", limit, ids, total, makersBefore)
		}
		for _, it := range makers {
			if it["manufacture_is_archived"] != false {
				t.Errorf("list item %v: manufacture_is_archived is not false", it)
			}
		}
		tops, total := w.listAll("B", "/api/v1/topCategory/list", limit)
		ids = idsOf(tops, "top_category_id")
		if hasID(ids, top.id) || !hasID(ids, 1) || len(ids) != total {
			t.Errorf("limit %d: top category list = %v of %d", limit, ids, total)
		}
		for _, it := range tops {
			if it["top_category_is_archived"] != false {
				t.Errorf("list item %v: top_category_is_archived is not false", it)
			}
		}
		cats, total := w.listAll("B", "/api/v1/category/list", limit)
		ids = idsOf(cats, "category_id")
		for _, hiddenCat := range []int64{k.id, top.sub, top2sub} {
			if hasID(ids, hiddenCat) {
				t.Errorf("limit %d: category list offers %d: %v", limit, hiddenCat, ids)
			}
		}
		if !hasID(ids, 1) || len(ids) != total {
			t.Errorf("limit %d: category list = %v of %d, want the active ones with a matching total", limit, ids, total)
		}
		for _, it := range cats {
			if it["category_is_archived"] != false || it["top_category_is_archived"] != false {
				t.Errorf("list item %v reports an archive flag", it)
			}
		}
	}
	// Asking for an archived entry by ID, or for the sub-categories of an archived top category, offers nothing.
	for _, p := range []string{fmt.Sprintf("/api/v1/category/list?topCategory=%d", top.id), fmt.Sprintf("/api/v1/category/list?category=%d", top.sub),
		fmt.Sprintf("/api/v1/category/list?category=%d", k.id), fmt.Sprintf("/api/v1/topCategory/list?topCategory=%d", top.id),
		fmt.Sprintf("/api/v1/manufacture/list?manufacture=%d", maker.id)} {
		var got mxListPayload
		r := w.must(w.req("B", http.MethodGet, p, nil), http.StatusOK)
		if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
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
		{"/api/v1/topCategory/1/get", map[string]bool{"top_category_is_archived": false}},
		{fmt.Sprintf("/api/v1/category/%d/get", k.id), map[string]bool{"category_is_archived": true, "top_category_is_archived": false}},
		{fmt.Sprintf("/api/v1/category/%d/get", top.sub), map[string]bool{"category_is_archived": false, "top_category_is_archived": true}},
		{"/api/v1/category/1/get", map[string]bool{"category_is_archived": false, "top_category_is_archived": false}},
	} {
		var got map[string]any
		r := w.must(w.req("B", http.MethodGet, tc.path, nil), http.StatusOK)
		if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		for field, want := range tc.want {
			if got[field] != want {
				t.Errorf("GET %s: %s = %v, want %v", tc.path, field, got[field], want)
			}
		}
	}

	// Filters by an archived ID are reads: the gear list and the closet still answer.
	// The Catalog list names its maker filter manufacturer and the registration
	// list names it manufacture; category and topCategory are the same on both.
	// Each filter must return exactly its match: gc and the base gear (maker,
	// sub-category and top category of the base catalog) are seeded controls that
	// a filter must exclude, so a filter that is ignored or misspelled fails.
	all, allTotal := w.listAll("B", "/api/v1/gear/list", 100)
	if allTotal < 4 || !hasID(idsOf(all, "gear_id"), gc) {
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
		items, total := w.listAll("B", "/api/v1/gear/list?"+tc.catalog, 100)
		if ids := idsOf(items, "gear_id"); total != 1 || len(ids) != 1 || ids[0] != tc.gear {
			t.Errorf("Catalog list filtered by %s = %v of %d, want exactly [%d]", tc.catalog, ids, total, tc.gear)
		}
		items, total = w.listAll("B", fmt.Sprintf("/api/v1/usergear/%d/list?%s", w.id["B"], tc.registration), 100)
		if ids := idsOf(items, "usergear_gear_id"); total != 1 || len(ids) != 1 || ids[0] != tc.gear {
			t.Errorf("registration list filtered by %s = %v of %d, want exactly [%d]", tc.registration, ids, total, tc.gear)
		}
	}
}

// ---- T-D37 -------------------------------------------------------------------------

// mxArchivedWorld has an archived maker M, an archived sub-category K, an
// archived top category T with a sub-category K2 that is not archived itself,
// and gear on the base catalog.
type mxArchivedWorld struct {
	*reWorld
	m, k, t, k2      int64
	gear             int64 // approved, base references
	private, waiting int64 // A's, base references
}

func newMXArchivedWorld(t *testing.T) *mxArchivedWorld {
	t.Helper()
	w := &mxArchivedWorld{reWorld: newREWorld(t)}
	base := mxRefs{1, 1, 1}
	w.m = mxKinds[0].make(w.reWorld, "mx-arch-m").id
	w.k = mxKinds[1].make(w.reWorld, "mx-arch-k").id
	top := mxKinds[2].make(w.reWorld, "mx-arch-t")
	w.t, w.k2 = top.id, top.sub
	w.gear = w.adminGear("mx-base-gear", base)
	w.private, _ = w.userGear("A", "mx-base-private", "private", base)
	w.waiting, _ = w.userGear("A", "mx-base-waiting", "catalog", base)
	mxKinds[0].mustArchive(w.reWorld, w.m)
	mxKinds[1].mustArchive(w.reWorld, w.k)
	mxKinds[2].mustArchive(w.reWorld, w.t)
	return w
}

// A new assignment by ID is refused with the fixed body, by every path that
// assigns, and nothing is written or created.
func TestNewRouterD8_T_D37_NewAssignmentIsRefused(t *testing.T) {
	w := newMXArchivedWorld(t)
	type attempt struct {
		name, method, path, who string
		body                    any
	}
	var attempts []attempt
	add := func(name, method, path, who string, body any) {
		attempts = append(attempts, attempt{name, method, path, who, body})
	}
	refsOf := map[string]mxRefs{
		"archived maker":                       {1, 1, w.m},
		"archived sub-category":                {1, w.k, 1},
		"archived top category":                {w.t, 1, 1},
		"sub-category of an archived top cat.": {1, w.k2, 1},
	}
	for name, r := range refsOf {
		add("admin gear insert, "+name, http.MethodPut, "/api/v1/gear/insert", "C", map[string]any{
			"gear_top_category_id": r.top, "gear_category_id": r.cat, "gear_manufacture_id": r.maker, "gear_name": "mx-refused"})
		body := map[string]any{}
		switch name {
		case "archived maker":
			body["gear_manufacture_id"] = r.maker
		case "archived top category":
			body["gear_top_category_id"] = r.top
		default:
			body["gear_category_id"] = r.cat
		}
		add("admin gear update, "+name, http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", w.gear), "C", body)
		if name != "archived top category" { // a top category is derived from the sub-category on the user routes
			for _, state := range []string{"catalog", "private"} {
				add("new-gear "+state+" by A, "+name, http.MethodPut, "/api/v1/usergear/new-gear", "A", map[string]any{
					"gear_name": "mx-refused", "manufacture_id": r.maker, "gear_category_id": r.cat, "catalog_state": state})
			}
			add("new-gear catalog by the admin, "+name, http.MethodPut, "/api/v1/usergear/new-gear", "C", map[string]any{
				"gear_name": "mx-refused", "manufacture_id": r.maker, "gear_category_id": r.cat, "catalog_state": "catalog"})
			if name != "archived maker" { // a new maker is pending and cannot be archived
				add("new-gear with a new maker name, "+name, http.MethodPut, "/api/v1/usergear/new-gear", "A", map[string]any{
					"gear_name": "mx-refused", "new_manufacture_name": "mx-no-pending-maker", "gear_category_id": r.cat, "catalog_state": "private"})
			}
			for _, g := range []int64{w.private, w.waiting} {
				body := map[string]any{"gear_category_id": r.cat}
				if name == "archived maker" {
					body = map[string]any{"manufacture_id": r.maker}
				}
				add(fmt.Sprintf("contribution update of gear %d, %s", g, name), http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/update", g), "A", body)
			}
		}
	}
	add("category insert under the archived top category", http.MethodPut, "/api/v1/category/insert", "C",
		map[string]any{"category_top_category_id": w.t, "category_name": "mx-refused"})
	add("category update into the archived top category", http.MethodPost, "/api/v1/category/1/update", "C",
		map[string]any{"category_top_category_id": w.t})
	sort.Slice(attempts, func(i, j int) bool { return attempts[i].name < attempts[j].name })
	if len(attempts) != 27 {
		t.Fatalf("only %d attempts were built: the matrix lost cases", len(attempts))
	}

	for _, a := range attempts {
		before := w.dump()
		r := w.req(a.who, a.method, a.path, a.body)
		if r.Code != http.StatusConflict {
			t.Errorf("%s = %d %s, want 409", a.name, r.Code, r.Body.String())
			continue
		}
		var e struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(r.Body.Bytes(), &e); err != nil || e.Error != mxArchivedMsg {
			t.Errorf("%s: body %q (%v), want the fixed archive message", a.name, e.Error, err)
		}
		w.expectUnchanged(a.name, before)
	}
	// The API caught each one itself: the database guard did not have to.
	if n := w.guardFired(); n != 0 {
		t.Errorf("the database guard fired %d times: a path missed the API check", n)
	}
}

// ---- T-D38 -------------------------------------------------------------------------

// Keeping an archived reference is not a new assignment.
func TestNewRouterD8_T_D38_KeepingIsNotAssigning(t *testing.T) {
	w := newREWorld(t)
	m := mxKinds[0].make(w, "mx-keep-m").id
	k := mxKinds[1].make(w, "mx-keep-k").id
	tp := mxKinds[2].make(w, "mx-keep-t")
	used := mxRefs{tp.id, tp.sub, m} // maker M, sub-category in T; K is used below

	// Everything is created while nothing is archived.
	adminGear := w.adminGear("mx-keep-admin", used)
	adminK := w.adminGear("mx-keep-admin-k", mxRefs{1, k, 1})
	contribution, _ := w.userGear("A", "mx-keep-contribution", "catalog", used)          // waiting; uses M and a sub-category of T
	contributionK, _ := w.userGear("A", "mx-keep-waiting-k", "catalog", mxRefs{1, k, 1}) // waiting; uses K
	declined, _ := w.userGear("A", "mx-keep-declined", "catalog", used)
	w.must(w.review("C", "decline", declined, map[string]any{"reason": "mx-reason"}), http.StatusOK)
	merging, _ := w.userGear("A", "mx-keep-merging", "catalog", mxRefs{1, 1, 1})

	mxKinds[0].mustArchive(w, m)
	mxKinds[1].mustArchive(w, k)
	mxKinds[2].mustArchive(w, tp.id)

	stillUses := func(what string, gear int64, want mxRefs) {
		t.Helper()
		if got := w.storedRefs(gear); got != want {
			t.Errorf("%s: stored references = %+v, want %+v", what, got, want)
		}
	}
	// Admin gear update that sends back every reference it read, with a new name.
	w.must(w.req("C", http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", adminGear), map[string]any{
		"gear_top_category_id": used.top, "gear_category_id": used.cat, "gear_manufacture_id": used.maker, "gear_name": "mx-keep-admin-renamed"}), http.StatusOK)
	stillUses("admin gear update", adminGear, used)
	w.must(w.req("C", http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", adminK), map[string]any{
		"gear_category_id": k, "gear_name": "mx-keep-admin-k-renamed"}), http.StatusOK)
	stillUses("admin gear update of gear in K", adminK, mxRefs{1, k, 1})

	// Contribution update with the unchanged archived maker and sub-category.
	w.must(w.contrib("A", contribution, "update", map[string]any{
		"manufacture_id": used.maker, "gear_category_id": used.cat, "gear_name": "mx-keep-contribution-renamed"}), http.StatusOK)
	stillUses("contribution update", contribution, used)

	// Approve a waiting contribution whose K was archived after submission.
	w.must(w.review("C", "approve", contributionK, nil), http.StatusOK)
	stillUses("approval", contributionK, mxRefs{1, k, 1})
	w.wantState(contributionK, "approved", 1)

	// Submit a declined contribution that uses M.
	w.must(w.contrib("A", declined, "submit", nil), http.StatusOK)
	stillUses("submit", declined, used)

	// Merge a contribution into gear that uses M.
	w.must(w.review("C", "merge", merging, map[string]any{"gear_id": adminGear}), http.StatusOK)
	stillUses("merge target", adminGear, used)

	// A registration of gear that uses M, and the rename of a sub-category of T.
	if r := w.req("B", http.MethodPut, "/api/v1/usergear/insert", map[string]any{"usergear_gear_id": adminGear}); r.Code >= 300 {
		t.Errorf("registration of gear that uses an archived maker = %d %s", r.Code, r.Body.String())
	}
	w.must(w.req("C", http.MethodPost, fmt.Sprintf("/api/v1/category/%d/update", tp.sub), map[string]any{"category_name": "mx-keep-sub-renamed"}), http.StatusOK)
	w.must(w.req("C", http.MethodPost, fmt.Sprintf("/api/v1/category/%d/update", tp.sub), map[string]any{"category_top_category_id": tp.id, "category_name": "mx-keep-sub-again"}), http.StatusOK)
	if w.count(`gear_category WHERE categoryId = ? AND categoryTopCategoryId = ? AND categoryName = 'mx-keep-sub-again'`, tp.sub, tp.id) != 1 {
		t.Errorf("the sub-category of the archived top category was not renamed in place")
	}
	// Renaming and re-iconing archived entries themselves is an ordinary admin update (BR-001 AC-2).
	w.must(w.req("C", http.MethodPost, fmt.Sprintf("/api/v1/manufacture/%d/update", m), map[string]any{"manufacture_name": "mx-keep-m-renamed"}), http.StatusOK)
	w.must(w.req("C", http.MethodPost, fmt.Sprintf("/api/v1/topCategory/%d/update", tp.id), map[string]any{"top_category_name": "mx-keep-t-renamed", "top_category_icon": "tent"}), http.StatusOK)
	if !mxKinds[0].archived(w, m) || !mxKinds[2].archived(w, tp.id) {
		t.Error("an ordinary update cleared an archive flag")
	}
	if n := w.guardFired(); n != 0 {
		t.Errorf("the database guard fired %d times", n)
	}
}

// ---- T-D39 -------------------------------------------------------------------------

// The refusal order: existing 404 and 400 answers come before the archive
// 409, and the contributor-route state 409 is not the archive body.
func TestNewRouterD8_T_D39_RefusalOrder(t *testing.T) {
	w := newMXArchivedWorld(t)
	// A's pending maker (a contribution with a new maker name) is a maker B cannot see.
	w.contributeBy("A", "mx-order-pending")
	var aMaker int64
	if err := w.db.QueryRow(`SELECT manufactureId FROM manufacture WHERE manufactureState = 'pending'`).Scan(&aMaker); err != nil {
		t.Fatal(err)
	}
	before := w.dump()

	// Admin gear insert: a missing sub-category with an archived maker is 400, so are a missing top category and a pending maker.
	w.must(w.req("C", http.MethodPut, "/api/v1/gear/insert", map[string]any{
		"gear_top_category_id": 1, "gear_category_id": 987654, "gear_manufacture_id": w.m, "gear_name": "mx-order"}), http.StatusBadRequest)
	w.must(w.req("C", http.MethodPut, "/api/v1/gear/insert", map[string]any{
		"gear_top_category_id": 987654, "gear_category_id": w.k, "gear_manufacture_id": 1, "gear_name": "mx-order"}), http.StatusBadRequest)
	w.must(w.req("C", http.MethodPut, "/api/v1/gear/insert", map[string]any{
		"gear_top_category_id": 1, "gear_category_id": w.k, "gear_manufacture_id": aMaker, "gear_name": "mx-order"}), http.StatusBadRequest)

	// Admin gear update: unknown target 404, body ID mismatch 400, no field 400, all before the 409.
	w.must(w.req("C", http.MethodPost, "/api/v1/gear/987654/update", map[string]any{"gear_manufacture_id": w.m}), http.StatusNotFound)
	w.must(w.req("C", http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", w.gear), map[string]any{"gear_id": w.gear + 99, "gear_manufacture_id": w.m}), http.StatusBadRequest)
	w.must(w.req("C", http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", w.gear), map[string]any{"gear_category_id": 987654}), http.StatusBadRequest)
	w.must(w.req("C", http.MethodPost, "/api/v1/category/987654/update", map[string]any{"category_top_category_id": w.t}), http.StatusNotFound)
	w.must(w.req("C", http.MethodPut, "/api/v1/category/insert", map[string]any{"category_top_category_id": 987654, "category_name": "mx"}), http.StatusBadRequest)

	// new-gear: a maker B cannot see with an archived sub-category is 404; a missing sub-category with an
	// archived maker is invalid input (400), and with a hidden maker still the maker's 404; a field error is 400.
	w.must(w.req("B", http.MethodPut, "/api/v1/usergear/new-gear", map[string]any{
		"gear_name": "mx-order", "manufacture_id": aMaker, "gear_category_id": w.k, "catalog_state": "private"}), http.StatusNotFound)
	w.must(w.req("B", http.MethodPut, "/api/v1/usergear/new-gear", map[string]any{
		"gear_name": "mx-order", "manufacture_id": w.m, "gear_category_id": 987654, "catalog_state": "private"}), http.StatusBadRequest)
	w.must(w.req("B", http.MethodPut, "/api/v1/usergear/new-gear", map[string]any{
		"gear_name": "mx-order", "manufacture_id": aMaker, "gear_category_id": 987654, "catalog_state": "private"}), http.StatusNotFound)
	w.must(w.req("B", http.MethodPut, "/api/v1/usergear/new-gear", map[string]any{
		"gear_name": " ", "manufacture_id": w.m, "gear_category_id": 1, "catalog_state": "private"}), http.StatusBadRequest)

	// Contribution update: another user's gear is 404 before anything else; a field error is 400.
	w.must(w.contrib("B", w.private, "update", map[string]any{"manufacture_id": w.m}), http.StatusNotFound)
	w.must(w.contrib("A", w.private, "update", map[string]any{"gear_name": " ", "manufacture_id": w.m}), http.StatusBadRequest)
	w.expectUnchanged("the refused requests", before)

	// A closed contribution naming an archived maker is the closed-contribution 409, not the archive body.
	merging, _ := w.userGear("A", "mx-order-merging", "catalog", mxRefs{1, 1, 1})
	w.must(w.review("C", "merge", merging, map[string]any{"gear_id": w.gear}), http.StatusOK)
	closed := w.must(w.contrib("A", merging, "update", map[string]any{"manufacture_id": w.m}), http.StatusConflict)
	if strings.Contains(closed.Body.String(), "archived") {
		t.Errorf("a merged contribution answered %s, want the contribution-closed body", closed.Body.String())
	}
	w.must(w.review("C", "approve", w.waiting, nil), http.StatusOK)
	approved := w.must(w.contrib("A", w.waiting, "update", map[string]any{"manufacture_id": w.m}), http.StatusConflict)
	if strings.Contains(approved.Body.String(), "archived") || approved.Body.String() != closed.Body.String() {
		t.Errorf("an approved contribution answered %s, want the same contribution-closed body as a merged one: %s", approved.Body.String(), closed.Body.String())
	}
}

// ---- T-D40 -------------------------------------------------------------------------

// The admin gear update checks the archive flags, reads the stored references
// and writes in one BEGIN IMMEDIATE transaction, so an archive cannot commit
// between the check and the write. An archive started at that exact point
// waits for the update, which therefore sees the entry as it was when the
// request began: 200 and the new reference stored; the archive then succeeds.
func TestNewRouterD8_T_D40_AnArchiveCannotLandBetweenTheCheckAndTheAdminUpdate(t *testing.T) {
	w := newREWorld(t)
	m := mxKinds[0].make(w, "mx-race-m").id
	k := mxKinds[1].make(w, "mx-race-k").id
	g := w.adminGear("mx-race-gear", mxRefs{1, 1, 1})

	for _, tc := range []struct {
		name  string
		kind  mxKind
		id    int64
		body  any
		check func() bool // the update was written
	}{
		{"maker", mxKinds[0], m, map[string]any{"gear_manufacture_id": m}, func() bool { return w.storedRefs(g).maker == m }},
		{"sub-category", mxKinds[1], k, map[string]any{"gear_category_id": k}, func() bool { return w.storedRefs(g).cat == k }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The API check reads the archive column when its statement is
			// prepared; the write's statement, which compiles the guard trigger,
			// reads it a second time. Archive on that second read: after the
			// check passed, before the write.
			var reads atomic.Int32
			var fired atomic.Bool
			archived := make(chan int, 1)
			h := func(table, column string) {
				if table == tc.kind.table && column == tc.kind.flagCol && reads.Add(1) == 2 && fired.CompareAndSwap(false, true) {
					go func() {
						code, _ := w.archive(tc.kind, tc.id, "C")
						archived <- code
					}()
				}
			}
			reReadHook.Store(&h)
			t.Cleanup(func() { reReadHook.Store(nil) })

			r := w.req("C", http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", g), tc.body)
			reReadHook.Store(nil)
			if !fired.Load() {
				t.Fatal("the seam did not fire: the write statement no longer reads the archive column after the API check")
			}
			w.must(r, http.StatusOK)
			if !tc.check() {
				t.Error("the update that passed its check was not written")
			}
			select {
			case code := <-archived:
				if code != http.StatusOK {
					t.Errorf("the archive that waited for the update = %d, want 200", code)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the archive that waited for the update never finished")
			}
			if !tc.kind.archived(w, tc.id) {
				t.Error("the waiting archive was lost")
			}
			if n := w.guardFired(); n != 0 {
				t.Errorf("the database guard fired %d times: the check and the write were not one unit", n)
			}
			// Back to base for the next case.
			w.exec(`UPDATE gear SET gearManufactureId = 1, gearCategoryId = 1 WHERE gearId = ?`, g)
		})
	}
}

// A reference the request sends back unchanged is never a new assignment, even
// when the stored value and its archive flag change while the request is in
// flight. Gear uses maker 1; the request sends maker B. At the first archive
// check another admin sets B on the gear and archives B. Serialized, the
// request either ran first (B was not archived when it was assigned) or ran
// after (B is the stored value, so nothing is newly assigned): 200 either way.
func TestNewRouterD8_T_D40_AnUnchangedReferenceIsNotRefusedWhenItChangesInFlight(t *testing.T) {
	w := newREWorld(t)
	b := mxKinds[0].make(w, "mx-inflight-m").id
	g := w.adminGear("mx-inflight-gear", mxRefs{1, 1, 1})

	var fired atomic.Bool
	finished := make(chan struct{})
	var setCode, archiveCode int
	h := func(table, column string) {
		if table == "manufacture" && column == "manufactureArchived" && fired.CompareAndSwap(false, true) {
			go func() {
				defer close(finished)
				setCode = w.req("C", http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", g), map[string]any{"gear_manufacture_id": b}).Code
				archiveCode, _ = w.archive(mxKinds[0], b, "C")
			}()
			select {
			case <-finished:
			case <-time.After(300 * time.Millisecond):
			}
		}
	}
	reReadHook.Store(&h)
	t.Cleanup(func() { reReadHook.Store(nil) })

	r := w.req("C", http.MethodPost, fmt.Sprintf("/api/v1/gear/%d/update", g), map[string]any{"gear_manufacture_id": b})
	reReadHook.Store(nil)
	if !fired.Load() {
		t.Fatal("the seam did not fire: the archive check no longer reads the archive column")
	}
	select {
	case <-finished:
	case <-time.After(20 * time.Second):
		t.Fatal("the competing admin never finished")
	}
	w.must(r, http.StatusOK)
	if setCode != http.StatusOK || archiveCode != http.StatusOK {
		t.Errorf("the other admin got %d and %d, want 200 and 200", setCode, archiveCode)
	}
	if got := w.storedRefs(g).maker; got != b {
		t.Errorf("gear uses maker %d, want %d", got, b)
	}
	if !mxKinds[0].archived(w, b) {
		t.Error("the archive of the maker was lost")
	}
	if n := w.guardFired(); n != 0 {
		t.Errorf("the database guard fired %d times", n)
	}
}

// Direct SQL naming archived entries is refused by the database itself, with
// the message the handlers map to the fixed 409. The archive state was made by
// the archive routes of newRouter.
func TestNewRouterD8_T_D40_DirectWritesAreRefusedByTheDatabase(t *testing.T) {
	w := newMXArchivedWorld(t)
	for name, stmt := range map[string]string{
		"gear insert, maker":         fmt.Sprintf(`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (1, 1, %d, 'x', 1)`, w.m),
		"gear insert, sub-category":  fmt.Sprintf(`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (1, %d, 1, 'x', 1)`, w.k),
		"gear insert, top category":  fmt.Sprintf(`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (%d, 1, 1, 'x', 1)`, w.t),
		"gear insert, under top cat": fmt.Sprintf(`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (1, %d, 1, 'x', 1)`, w.k2),
		"gear update, maker":         fmt.Sprintf(`UPDATE gear SET gearManufactureId = %d WHERE gearId = %d`, w.m, w.gear),
		"gear update, sub-category":  fmt.Sprintf(`UPDATE gear SET gearCategoryId = %d WHERE gearId = %d`, w.k, w.gear),
		"gear update, under top cat": fmt.Sprintf(`UPDATE gear SET gearCategoryId = %d WHERE gearId = %d`, w.k2, w.gear),
		"gear update, top category":  fmt.Sprintf(`UPDATE gear SET gearTopCategoryId = %d WHERE gearId = %d`, w.t, w.gear),
		"category insert":            fmt.Sprintf(`INSERT INTO gear_category (categoryTopCategoryId, categoryName) VALUES (%d, 'x')`, w.t),
		"category update":            fmt.Sprintf(`UPDATE gear_category SET categoryTopCategoryId = %d WHERE categoryId = 1`, w.t),
	} {
		if _, err := w.db.Exec(stmt); err == nil || !strings.Contains(err.Error(), mxTriggerMsg) {
			t.Errorf("%s: error = %v, want the trigger message %q", name, err, mxTriggerMsg)
		}
	}
}
