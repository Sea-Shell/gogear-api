package endpoints

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// The filtered registration list reads its total and its page from one
// snapshot (BR-034, OC-002 G-4): a merge or replace that repoints a
// registration to gear of another taxonomy and commits between the two reads
// must not give a response whose total belongs to one state and whose page to
// the other.
//
// The seam is the harness driver's read hook: it fires when the page
// statement is prepared, which is after the count statement has run. The
// competing write is the registration repoint that a merge performs, issued on
// its own connection exactly there, and waited for (bounded) so that, against
// a handler that reads count and page separately, it has committed before the
// page is read. Against the snapshot the outcome is the same whatever the
// wait: both reads show the state before the write.
func TestListUserGear_CountAndPageComeFromOneSnapshot(t *testing.T) {
	env := newAuthzEnv(t)
	user := env.SeedUser("zz-snap", "zz-snap@example.test", false)
	catX, catY := env.SeedCategory("zz-snap-x"), env.SeedCategory("zz-snap-y")
	gearIn := func(cat int64, name string) int64 {
		t.Helper()
		res, err := env.DB.Exec(
			`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (1, ?, 1, ?, 100)`, cat, name)
		if err != nil {
			t.Fatalf("seed gear: %v", err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	g1, g2, other := gearIn(catX, "zz-snap-1"), gearIn(catX, "zz-snap-2"), gearIn(catY, "zz-snap-other")
	env.SeedRegistration(user, g1)
	moved := env.SeedRegistration(user, g2)

	path := fmt.Sprintf("/api/v1/usergear/%d/list?category=%d", user, catX)
	tok := env.Token(user, false)
	read := func() (total int, items int) {
		t.Helper()
		r := env.Do(http.MethodGet, path, tok, nil)
		expectStatus(t, r, http.StatusOK)
		var p struct {
			Total int               `json:"total_item_count"`
			Items []json.RawMessage `json:"items"`
		}
		decodeJSON(t, r, &p)
		return p.Total, len(p.Items)
	}
	if total, items := read(); total != 2 || items != 2 {
		t.Fatalf("before the merge: total %d, %d items, want 2 and 2", total, items)
	}

	// The merge-like write, run at the seam on another connection.
	committed := make(chan struct{})
	var writeErr error // set before committed is closed
	var fired atomic.Bool
	onFirstRead(t, "gear", "gearName", func() {
		fired.Store(true)
		go func() {
			defer close(committed)
			_, writeErr = env.DB.Exec(`UPDATE user_gear_registrations SET gearId = ? WHERE userGearRegistrationId = ?`, other, moved)
		}()
		select {
		case <-committed:
		case <-time.After(300 * time.Millisecond):
		}
	})

	total, items := read()
	if !fired.Load() {
		t.Fatal("the seam did not fire: the page statement no longer reads gear.gearName after the count")
	}
	if total != items {
		t.Errorf("the response combines total %d with a page of %d: count and page came from different states", total, items)
	}
	if total != 2 {
		t.Errorf("total %d, want 2: the read began before the merge committed and must show that state", total)
	}

	<-committed
	if writeErr != nil {
		t.Fatalf("the competing write failed: %v", writeErr)
	}
	// After the merge committed, a new read shows the new state, again whole.
	if total, items := read(); total != 1 || items != 1 {
		t.Errorf("after the merge: total %d, %d items, want 1 and 1", total, items)
	}
}
