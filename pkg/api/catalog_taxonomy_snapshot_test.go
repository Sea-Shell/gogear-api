package endpoints

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// The category and top category selectors read their total and their page from
// one snapshot (ADR-005 D-8, OC-002 G-4): an archive that commits between the
// two reads must not give a response whose total belongs to one state and whose
// page to the other. The selectors filter on the archive flag of the row and,
// for sub-categories, of its top category, so either archive tears them.
//
// The seam is the harness driver's read hook: it fires when the page statement
// is prepared, which is after the count statement has run. The competing write
// is the real archive route, called on its own connection exactly there and
// waited for (bounded) so that, against a handler that counts and pages in
// separate statements, it has committed before the page is read. Against the
// snapshot the outcome is the same whatever the wait: both reads show the state
// before the archive.
func TestTaxonomySelectors_CountAndPageComeFromOneSnapshot(t *testing.T) {
	// world: top categories 1 (base), 2 and 3; sub-categories base (under 1)
	// and sub-a, sub-b (under 2). Unfiltered, the top list has 3 entries and
	// the category list 3.
	type world struct {
		env           *authzEnv
		reader, admin string
		top2, top3    int64
		subA, subB    int64
	}
	newWorld := func(t *testing.T) *world {
		t.Helper()
		env := newAuthzEnv(t)
		w := &world{env: env}
		w.reader = env.Token(env.SeedUser("zz-tax-reader", "zz-tax-reader@example.test", false), false)
		w.admin = env.Token(env.SeedUser("zz-tax-admin", "zz-tax-admin@example.test", true), true)
		insert := func(q string, args ...any) int64 {
			t.Helper()
			res, err := env.DB.Exec(q, args...)
			if err != nil {
				t.Fatalf("seed taxonomy: %v", err)
			}
			id, _ := res.LastInsertId()
			return id
		}
		w.top2 = insert(`INSERT INTO gear_top_category (topCategoryName, topCategoryIcon) VALUES ('zz-top-2', 'spark')`)
		w.top3 = insert(`INSERT INTO gear_top_category (topCategoryName, topCategoryIcon) VALUES ('zz-top-3', 'spark')`)
		w.subA = insert(`INSERT INTO gear_category (categoryTopCategoryId, categoryName) VALUES (?, 'zz-sub-a')`, w.top2)
		w.subB = insert(`INSERT INTO gear_category (categoryTopCategoryId, categoryName) VALUES (?, 'zz-sub-b')`, w.top2)
		return w
	}

	cases := []struct {
		name string
		list string
		// readsTable.readsColumn is a column only the page statement reads, so
		// the hook fires after the count.
		readsTable, readsColumn string
		archive                 func(w *world) string
		before, after           int
	}{
		{
			name: "category list, a sub-category archived between the count and the page",
			list: "/api/v1/category/list?limit=100", readsTable: "gear_category", readsColumn: "categoryName",
			archive: func(w *world) string { return fmt.Sprintf("/api/v1/category/%d/archive", w.subA) },
			before:  3, after: 2,
		},
		{
			name: "category list, a top category archived between the count and the page",
			list: "/api/v1/category/list?limit=100", readsTable: "gear_category", readsColumn: "categoryName",
			archive: func(w *world) string { return fmt.Sprintf("/api/v1/topCategory/%d/archive", w.top2) },
			before:  3, after: 1,
		},
		{
			name: "top category list, a top category archived between the count and the page",
			list: "/api/v1/topCategory/list?limit=100", readsTable: "gear_top_category", readsColumn: "topCategoryName",
			archive: func(w *world) string { return fmt.Sprintf("/api/v1/topCategory/%d/archive", w.top3) },
			before:  3, after: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			read := func() (total, items int) {
				t.Helper()
				r := w.env.Do(http.MethodGet, tc.list, w.reader, nil)
				expectStatus(t, r, http.StatusOK)
				var p struct {
					Total int               `json:"total_item_count"`
					Items []json.RawMessage `json:"items"`
				}
				decodeJSON(t, r, &p)
				return p.Total, len(p.Items)
			}
			if total, items := read(); total != tc.before || items != tc.before {
				t.Fatalf("before the archive: total %d, %d items, want %d and %d", total, items, tc.before, tc.before)
			}

			archived := make(chan struct{})
			var archiveCode int // set before archived is closed
			var fired atomic.Bool
			onFirstRead(t, tc.readsTable, tc.readsColumn, func() {
				fired.Store(true)
				go func() {
					defer close(archived)
					archiveCode = w.env.Do(http.MethodPost, tc.archive(w), w.admin, nil).Code
				}()
				select {
				case <-archived:
				case <-time.After(300 * time.Millisecond):
				}
			})

			total, items := read()
			if !fired.Load() {
				t.Fatalf("the seam did not fire: the page statement no longer reads %s.%s after the count", tc.readsTable, tc.readsColumn)
			}
			if total != items {
				t.Errorf("the response combines total %d with a page of %d: count and page came from different states", total, items)
			}
			if total != tc.before {
				t.Errorf("total %d, want %d: the read began before the archive committed and must show that state", total, tc.before)
			}

			<-archived
			if archiveCode != http.StatusOK {
				t.Fatalf("the competing archive answered %d, want 200", archiveCode)
			}
			// After the archive committed, a new read shows the new state, again whole.
			readHook.Store(nil)
			if total, items := read(); total != tc.after || items != tc.after {
				t.Errorf("after the archive: total %d, %d items, want %d and %d", total, items, tc.after, tc.after)
			}
		})
	}
}
