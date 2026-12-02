package main

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"

	migrate "github.com/golang-migrate/migrate/v4"
	sqlite3 "github.com/golang-migrate/migrate/v4/database/sqlite3"
)

// Migration 000013 (ARS-001 section 2.3, ADR-005 D-1, D-4 step 5, D-5, D-6,
// D-7; BR-032 to BR-034, BR-037, OC-002). The tests start from the populated
// version 12 database of migration12_test.go (users 1 and 2; gear 1 to 4;
// registrations 1 to 6, of which 6 names the missing gear 99; loadouts 1 to 3;
// a bag; items). Rows added by a test are named in that test.
//
// Not tested here, because the specification leaves it open or it needs the
// handlers: a fresh admin decision on another user's contribution (Loom
// 26789a61); deleting a maker, category or top category that only hidden gear
// uses (Loom 8b62ea71), where only the unchanged foreign keys are checked;
// every API-level rule (state machine, refusal order, races).

// Every column of gear and of manufacture that existed at version 12.
const (
	gearV12Columns         = `gearId, gearTopCategoryId, gearCategoryId, gearManufactureId, gearIsContainerLegacy, gearSizeDefinition, gearName, gearWeight, gearHeight, gearLength, gearWidth, gearStatus`
	manufactureV12Columns  = `manufactureId, manufactureName`
	gearBaseInsert         = `INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight, gearCatalogState, gearCreatorUserId, gearReviewRound) VALUES (1, 1, 1, ?, ?, ?, ?, ?)`
	roundMessage           = "gear review round must advance by one exactly when gear enters waiting"
	notVisibleMessage      = "gear is not visible to the registration owner"
	downRefusedMessagePart = "cannot roll back 000013"
)

// Tables that 000013 must not change at all, row for row. The two taxonomy
// tables gain only their archive flag (D-8) and are compared by their version
// 12 columns in snapshot.
var tablesUntouchedBy13 = []string{
	"users", "user_gear_registrations",
	"user_container_registration", "loadouts", "loadout_places", "loadout_items",
}

func loadoutV12DB(t *testing.T) *sql.DB {
	t.Helper()
	db := loadoutV11DBWithBag(t)
	migrateTo(t, db, 12)
	return db
}

func loadoutV13DB(t *testing.T) *sql.DB {
	t.Helper()
	db := loadoutV12DB(t)
	migrateTo(t, db, 13)
	return db
}

// snapshot returns every row of the tables that 000013 leaves alone, the
// version 12 columns of gear and manufacture, and the ID sequences.
func snapshot(t *testing.T, db *sql.DB) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, tbl := range tablesUntouchedBy13 {
		out[tbl] = table(t, db, `SELECT * FROM `+tbl+` ORDER BY 1`)
	}
	out["gear_top_category"] = table(t, db, `SELECT topCategoryId, topCategoryName, topCategoryIcon, topCategoryIsContainer FROM gear_top_category ORDER BY 1`)
	out["gear_category"] = table(t, db, `SELECT categoryId, categoryTopCategoryId, categoryName, categoryIsContainer FROM gear_category ORDER BY 1`)
	out["gear"] = table(t, db, `SELECT `+gearV12Columns+` FROM gear ORDER BY gearId`)
	out["manufacture"] = table(t, db, `SELECT `+manufactureV12Columns+` FROM manufacture ORDER BY manufactureId`)
	out["sqlite_sequence"] = table(t, db, `SELECT name, seq FROM sqlite_sequence ORDER BY name`)
	return out
}

func addGear(t *testing.T, db *sql.DB, name, state string, creator any, round int) int64 {
	t.Helper()
	id, err := mustExec(t, db, gearBaseInsert, name, 150, state, creator, round).LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func addUser(t *testing.T, db *sql.DB, id int) {
	t.Helper()
	mustExec(t, db, `INSERT INTO users (userId, userUsername, userPassword, userEmail) VALUES (?, ?, '', ?)`,
		id, fmt.Sprintf("u%d", id), fmt.Sprintf("u%d@example.com", id))
}

func addRegistration(t *testing.T, db *sql.DB, gear int64, user int) int64 {
	t.Helper()
	id, err := mustExec(t, db, `INSERT INTO user_gear_registrations (gearId, userId) VALUES (?, ?)`, gear, user).LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// A database that is upgraded with data: every existing gear row is approved,
// round 0, with no creator; every existing maker is approved; nothing else of
// version 12 changes (rows, ID sequences, views, the delete trigger, FK state).
func TestMigration13UpgradeKeepsPopulatedV12AndBackfillsApproved(t *testing.T) {
	db := loadoutV12DB(t)
	before := snapshot(t, db)
	beforeRegs := table(t, db, registrationWeights)
	beforeItems := table(t, db, itemWeights)
	beforeTotals := table(t, db, onBackWeightsV12)
	beforeCapability := table(t, db, `SELECT gearId, isContainer FROM gear_container_capability ORDER BY gearId`)
	beforeObjects := table(t, db, dependentObjects)
	beforeFK := table(t, db, `PRAGMA foreign_key_check`) // registration 6 names the missing gear 99
	if len(beforeFK) == 0 {
		t.Fatal("the seed should carry its pre-existing orphan registration")
	}
	if got := table(t, db, `SELECT seq FROM sqlite_sequence WHERE name = 'gear'`); len(got) != 1 {
		t.Fatalf("gear has no ID sequence before the migration: %v", got)
	}

	migrateTo(t, db, 13)

	if v := scalar[int](t, db, `SELECT version FROM schema_migrations`); v != 13 {
		t.Fatalf("version = %d, want 13", v)
	}
	if d := scalar[bool](t, db, `SELECT dirty FROM schema_migrations`); d {
		t.Fatal("migration left the database dirty")
	}
	// Approved backfill: state, round and creator of every gear row and maker that existed.
	if got := table(t, db, `SELECT gearId, gearCatalogState, gearReviewRound, gearCreatorUserId, gearStateReason, gearStateChangedAt, gearCreatedAt, gearWeightSource FROM gear ORDER BY gearId`); !reflect.DeepEqual(got, []string{
		"1|approved|0|NULL|NULL|NULL|NULL|NULL", "2|approved|0|NULL|NULL|NULL|NULL|NULL",
		"3|approved|0|NULL|NULL|NULL|NULL|NULL", "4|approved|0|NULL|NULL|NULL|NULL|NULL"}) {
		t.Errorf("gear after migration = %v", got)
	}
	if got := table(t, db, `SELECT manufactureId, manufactureState, manufactureCreatorUserId FROM manufacture ORDER BY 1`); !reflect.DeepEqual(got, []string{"1|approved|NULL"}) {
		t.Errorf("manufacture after migration = %v", got)
	}
	if n := scalar[int](t, db, `SELECT COUNT(*) FROM gear_contribution_closures`); n != 0 {
		t.Errorf("closure rows after migration = %d, want 0", n)
	}
	// ADR-005 D-8: every existing maker, sub-category and top category is not archived.
	for _, tc := range []struct{ tbl, column string }{
		{"manufacture", "manufactureArchived"}, {"gear_category", "categoryArchived"}, {"gear_top_category", "topCategoryArchived"},
	} {
		if n := scalar[int](t, db, `SELECT COUNT(*) FROM `+tc.tbl); n == 0 {
			t.Fatalf("%s has no rows to check the archive default on", tc.tbl)
		}
		if n := scalar[int](t, db, `SELECT COUNT(*) FROM `+tc.tbl+` WHERE `+tc.column+` <> 0`); n != 0 {
			t.Errorf("%s rows with %s set after migration = %d, want 0", tc.tbl, tc.column, n)
		}
	}

	// Nothing of version 12 changed: every user-owned row, every original gear
	// and maker column, and every ID sequence except one: the gear sequence rose
	// from 4 to 99, the largest gear ID that registration 6 names although that
	// gear does not exist (section 5b; TestMigration13ReservesLegacyReferencedIDs).
	wantSeq, raised := append([]string(nil), before["sqlite_sequence"]...), 0
	for i, row := range wantSeq {
		if row == "gear|4" {
			wantSeq[i], raised = "gear|99", raised+1
		}
	}
	if raised != 1 {
		t.Fatalf("the seed's gear sequence is not 4: %v", before["sqlite_sequence"])
	}
	before["sqlite_sequence"] = wantSeq
	if after := snapshot(t, db); !reflect.DeepEqual(after, before) {
		for k := range before {
			if !reflect.DeepEqual(after[k], before[k]) {
				t.Errorf("%s changed:\n got %q\nwant %q", k, after[k], before[k])
			}
		}
	}
	// Views and the objects that name gear report what they reported.
	if got := table(t, db, registrationWeights); !reflect.DeepEqual(got, beforeRegs) {
		t.Errorf("registration weights changed:\n got %q\nwant %q", got, beforeRegs)
	}
	if got := table(t, db, itemWeights); !reflect.DeepEqual(got, beforeItems) {
		t.Errorf("item weights changed:\n got %q\nwant %q", got, beforeItems)
	}
	if got := table(t, db, onBackWeightsV12); !reflect.DeepEqual(got, beforeTotals) {
		t.Errorf("on-back weights changed:\n got %q\nwant %q", got, beforeTotals)
	}
	if got := table(t, db, `SELECT gearId, isContainer FROM gear_container_capability ORDER BY gearId`); !reflect.DeepEqual(got, beforeCapability) {
		t.Errorf("container capability changed:\n got %q\nwant %q", got, beforeCapability)
	}
	if got := table(t, db, dependentObjects); !reflect.DeepEqual(got, beforeObjects) {
		t.Errorf("objects after migration = %v, want %v", got, beforeObjects)
	}
	// Existing registrations stay writable, including the one that names the missing gear 99.
	mustExec(t, db, `UPDATE user_gear_registrations SET closetCount = 3 WHERE userGearRegistrationId IN (1, 6)`)
	// The delete trigger of 000011 still snapshots (registration 2 backs item 2).
	mustExec(t, db, `DELETE FROM user_gear_registrations WHERE userGearRegistrationId = 2`)
	if got := table(t, db, `SELECT detachedReason, detachedGearName, detachedUnitWeight, detachedWeightSource FROM loadout_items WHERE loadoutItemId = 2`); !reflect.DeepEqual(got, []string{"registration_deleted|g2|200|catalog"}) {
		t.Errorf("snapshot after migration = %v", got)
	}
	if got := table(t, db, `PRAGMA integrity_check`); !reflect.DeepEqual(got, []string{"ok"}) {
		t.Errorf("integrity_check = %v", got)
	}
	if got := table(t, db, `PRAGMA foreign_key_check`); !reflect.DeepEqual(got, beforeFK) {
		t.Errorf("foreign_key_check = %v, want what it was before the migration: %v", got, beforeFK)
	}
}

// ARS-001 section 2.3 fixes that 000013 changes no reference from gear to its
// maker, category or top category, and no foreign-key action on those tables:
// ADR-005 D-8 retires entries with an archive flag, not with a changed delete
// rule. The only new references are the two creator columns, both to users
// with ON DELETE SET NULL.
func TestMigration13LeavesTaxonomyReferencesAlone(t *testing.T) {
	db := loadoutV12DB(t)
	const fkList = `SELECT "table", "from", "to", on_update, on_delete FROM pragma_foreign_key_list(?) ORDER BY "table", "from"`
	before := map[string][]string{}
	tbls := []string{"gear", "manufacture", "gear_category", "gear_top_category"}
	for _, tbl := range tbls {
		before[tbl] = table(t, db, fkList, tbl)
	}
	migrateTo(t, db, 13)

	for _, tbl := range []string{"gear_category", "gear_top_category"} {
		if got := table(t, db, fkList, tbl); !reflect.DeepEqual(got, before[tbl]) {
			t.Errorf("%s references changed:\n got %q\nwant %q", tbl, got, before[tbl])
		}
	}
	wantGear := append([]string{"users|gearCreatorUserId|userId|NO ACTION|SET NULL"}, before["gear"]...)
	if got := table(t, db, fkList, "gear"); !sameSet(got, wantGear) {
		t.Errorf("gear references = %q, want the old ones plus gearCreatorUserId -> users SET NULL: %q", got, wantGear)
	}
	wantManufacture := append([]string{"users|manufactureCreatorUserId|userId|NO ACTION|SET NULL"}, before["manufacture"]...)
	if got := table(t, db, fkList, "manufacture"); !sameSet(got, wantManufacture) {
		t.Errorf("manufacture references = %q, want %q", got, wantManufacture)
	}
	// No other table was given a reference to the taxonomy tables, and no new
	// object names them: the closure table references users and gear only.
	if got := table(t, db, fkList, "gear_contribution_closures"); !sameSet(got, []string{
		"gear|targetGearId|gearId|NO ACTION|SET NULL", "users|contributorUserId|userId|NO ACTION|CASCADE"}) {
		t.Errorf("closure references = %q", got)
	}
}

func sameSet(a, b []string) bool {
	x, y := append([]string(nil), a...), append([]string(nil), b...)
	sortStrings(x)
	sortStrings(y)
	return reflect.DeepEqual(x, y)
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// ADR-005 D-1, ARS-001 section 2.3: the CHECK constraints of the gear columns.
func TestMigration13GearColumnRules(t *testing.T) {
	db := loadoutV13DB(t)
	ok := func(state string, creator any, round int) {
		t.Helper()
		addGear(t, db, "ok", state, creator, round)
	}
	bad := func(want, state string, creator any, round any) {
		t.Helper()
		mustFail(t, db, want, gearBaseInsert, "bad", 150, state, creator, round)
	}

	// The states and their creator and round rules.
	ok("approved", nil, 0)
	ok("approved", 1, 0)            // approved by an admin's own add, or an approved contribution before account deletion
	ok("approved", nil, 3)          // an approved contribution after its creator's account was deleted (D-6)
	ok("private", 1, 0)             // a private item was never sent
	ok("waiting", 1, 1)             // a contribution in its first round
	ok("not_approved", 2, 4)        // declined in a later round
	bad("CHECK", "private", nil, 0) // a non-approved row needs its creator
	bad("CHECK", "waiting", nil, 1)
	bad("CHECK", "not_approved", nil, 1)
	bad("CHECK", "waiting", 1, 0)      // 'waiting' is round >= 1
	bad("CHECK", "not_approved", 1, 0) // 'not_approved' is round >= 1
	bad("CHECK", "private", 1, 1)      // a private item has never been waiting
	bad("CHECK", "merged", 1, 1)       // merged gear is deleted, never kept with a state (ADR-005 S-C)
	bad("CHECK", "withdrawn", 1, 1)
	bad("CHECK", "Approved", nil, 0) // exact spelling
	bad("CHECK", "approved", nil, -1)
	bad("CHECK", "approved", nil, 1.5)
	bad("CHECK", "approved", nil, "'1'") // text that looks like a number
	mustFail(t, db, "NOT NULL", gearBaseInsert, "bad", 150, nil, nil, 0)
	mustFail(t, db, "NOT NULL", gearBaseInsert, "bad", 150, "approved", nil, nil)
	mustFail(t, db, "FOREIGN KEY", gearBaseInsert, "bad", 150, "private", 999, 0) // the creator must exist

	// The creator's weight source.
	for _, v := range []string{"'maker'", "'weighed'", "NULL"} {
		mustExec(t, db, `UPDATE gear SET gearWeightSource = `+v+` WHERE gearId = 1`)
	}
	for _, v := range []string{"'guess'", "'catalog'", "''", "'Maker'"} {
		mustFail(t, db, "CHECK", `UPDATE gear SET gearWeightSource = `+v+` WHERE gearId = 1`)
	}

	// Makers: 'pending' needs its creator.
	mustExec(t, db, `INSERT INTO manufacture (manufactureName, manufactureState, manufactureCreatorUserId) VALUES ('new maker', 'pending', 1)`)
	mustExec(t, db, `INSERT INTO manufacture (manufactureName, manufactureState, manufactureCreatorUserId) VALUES ('approved maker', 'approved', 1)`)
	mustExec(t, db, `INSERT INTO manufacture (manufactureName) VALUES ('plain maker')`)
	mustFail(t, db, "CHECK", `INSERT INTO manufacture (manufactureName, manufactureState) VALUES ('orphan', 'pending')`)
	mustFail(t, db, "CHECK", `INSERT INTO manufacture (manufactureName, manufactureState, manufactureCreatorUserId) VALUES ('x', 'waiting', 1)`)
	mustFail(t, db, "NOT NULL", `INSERT INTO manufacture (manufactureName, manufactureState) VALUES ('x', NULL)`)
	mustFail(t, db, "FOREIGN KEY", `INSERT INTO manufacture (manufactureName, manufactureState, manufactureCreatorUserId) VALUES ('x', 'pending', 999)`)
	mustFail(t, db, "CHECK", `UPDATE manufacture SET manufactureState = 'pending' WHERE manufactureName = 'plain maker'`) // no creator recorded
	mustExec(t, db, `UPDATE manufacture SET manufactureState = 'approved' WHERE manufactureName = 'new maker'`)           // becomes approved with the gear
}

// BR-034 AC-1: gearContributedName is the name an approved contribution had at
// approval. It is NULL for every pre-existing row, only an approved
// contribution (round >= 1) can hold one, and once written it never changes or
// clears (trg_gear_contributed_name_frozen), whatever else is updated.
func TestMigration13ContributedName(t *testing.T) {
	db := loadoutV13DB(t)
	if n := scalar[int](t, db, `SELECT COUNT(*) FROM gear WHERE gearContributedName IS NOT NULL`); n != 0 {
		t.Fatalf("%d gear rows have a contributed name straight after the migration", n)
	}
	set := func(id int64, v string) error {
		_, err := db.Exec(`UPDATE gear SET gearContributedName = `+v+` WHERE gearId = ?`, id)
		return err
	}
	// Only an approved contribution can hold one.
	for name, id := range map[string]int64{
		"an approved row that was never a contribution": 1,
		"a private item":          addGear(t, db, "p", "private", 1, 0),
		"a waiting contribution":  addGear(t, db, "w", "waiting", 1, 1),
		"a declined contribution": addGear(t, db, "d", "not_approved", 1, 1),
	} {
		if err := set(id, `'x'`); err == nil || !strings.Contains(err.Error(), "CHECK") {
			t.Errorf("%s accepted a contributed name: %v", name, err)
		}
	}
	// It is written once, at approval, and then frozen.
	id := addGear(t, db, "contribution", "waiting", 1, 1)
	mustExec(t, db, `UPDATE gear SET gearCatalogState = 'approved', gearContributedName = gearName WHERE gearId = ?`, id)
	if got := scalar[string](t, db, `SELECT gearContributedName FROM gear WHERE gearId = ?`, id); got != "contribution" {
		t.Errorf("contributed name = %q", got)
	}
	mustExec(t, db, `UPDATE gear SET gearName = 'renamed by an admin' WHERE gearId = ?`, id)
	mustExec(t, db, `UPDATE gear SET gearContributedName = 'contribution' WHERE gearId = ?`, id) // unchanged value is not a change
	for _, v := range []string{`'forged'`, `NULL`, `''`} {
		if err := set(id, v); err == nil || !strings.Contains(err.Error(), "contributed name") {
			t.Errorf("changing it to %s = %v, want the guard", v, err)
		}
	}
	if got := scalar[string](t, db, `SELECT gearContributedName || '|' || gearName FROM gear WHERE gearId = ?`, id); got != "contribution|renamed by an admin" {
		t.Errorf("names after the rename and the refused writes = %q", got)
	}
}

// ADR-005 D-1 and D-7, ARS-001 trg_gear_review_round.
func TestMigration13ReviewRoundTrigger(t *testing.T) {
	db := loadoutV13DB(t)
	set := func(id int64, state string, round int) error {
		_, err := db.Exec(`UPDATE gear SET gearCatalogState = ?, gearReviewRound = ? WHERE gearId = ?`, state, round, id)
		return err
	}
	mustSet := func(id int64, state string, round int) {
		t.Helper()
		if err := set(id, state, round); err != nil {
			t.Fatalf("%s round %d: %v", state, round, err)
		}
	}
	refused := func(id int64, state string, round int) {
		t.Helper()
		err := set(id, state, round)
		if err == nil || !strings.Contains(err.Error(), roundMessage) {
			t.Errorf("-> %s round %d: err = %v, want %q", state, round, err, roundMessage)
		}
	}
	state := func(id int64) string {
		return scalar[string](t, db, `SELECT gearCatalogState || '|' || gearReviewRound FROM gear WHERE gearId = ?`, id)
	}

	// A private item that is sent: entering 'waiting' adds exactly one.
	p := addGear(t, db, "p", "private", 1, 0)
	refused(p, "waiting", 0) // the round stays
	refused(p, "waiting", 2) // the round jumps
	mustSet(p, "waiting", 1)

	// Deciding keeps the round; nothing else may move it.
	refused(p, "not_approved", 2)
	refused(p, "not_approved", 0)
	refused(p, "approved", 0) // moving back
	refused(p, "waiting", 2)  // waiting again in place is not an entry
	refused(p, "waiting", 0)
	mustSet(p, "not_approved", 1)

	// A declined contribution sent again: the next number, never a repeat.
	refused(p, "waiting", 1)
	refused(p, "waiting", 3)
	mustSet(p, "waiting", 2)
	mustSet(p, "approved", 2)
	if got := state(p); got != "approved|2" {
		t.Fatalf("after the full cycle = %s", got)
	}

	// An approved contribution keeps its round; only another entry into 'waiting' could change it, and approved gear never enters it.
	refused(p, "approved", 3)
	refused(p, "approved", 1)
	refused(p, "approved", 0)
	refused(p, "waiting", 2) // approved -> waiting is no entry of the specified flow; it must not repeat round 2
	refused(p, "waiting", 3)
	if got := state(p); got != "approved|2" {
		t.Errorf("refused updates changed the row: %s", got)
	}

	// A new contribution starts in round 1 and is decided in it.
	w := addGear(t, db, "w", "waiting", 1, 1)
	mustSet(w, "not_approved", 1)
	refused(w, "waiting", 1)
	mustSet(w, "waiting", 2)
	mustSet(w, "approved", 2)

	// Editing fields in any state, and writing a state or round to its current value, is not an entry.
	for _, st := range []struct {
		state string
		round int
	}{{"private", 0}, {"waiting", 1}, {"not_approved", 1}, {"approved", 0}, {"approved", 2}} {
		id := addGear(t, db, "e", st.state, 1, st.round)
		mustExec(t, db, `UPDATE gear SET gearName = 'edited', gearWeight = 99, gearStateReason = 'r', gearStateChangedAt = '2026-11-25T10:00:00Z' WHERE gearId = ?`, id)
		mustExec(t, db, `UPDATE gear SET gearCatalogState = gearCatalogState, gearReviewRound = gearReviewRound WHERE gearId = ?`, id)
		if got := state(id); got != fmt.Sprintf("%s|%d", st.state, st.round) {
			t.Errorf("%s: row after edits = %s", st.state, got)
		}
	}

	// An update of a catalog row that names neither column is not guarded (admin catalog edits, ADR-005 D-1).
	mustExec(t, db, `UPDATE gear SET gearName = 'renamed' WHERE gearId = 1`)

	// The two rounds of two rows are independent.
	a := addGear(t, db, "a", "private", 2, 0)
	mustSet(a, "waiting", 1)
	if got := state(w); got != "approved|2" {
		t.Errorf("another row's round moved: %s", got)
	}
}

// ADR-005 D-4 step 5, ARS-001 section 2.3: the closure table.
func TestMigration13ClosureRules(t *testing.T) {
	db := loadoutV13DB(t)
	insert := func(id int, user int, outcome string, name, target, targetName any) error {
		_, err := db.Exec(`INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, contributedGearName, targetGearId, targetGearName, closedAt)
			VALUES (?, ?, ?, ?, ?, ?, '2026-11-25T10:00:00Z')`, id, user, outcome, name, target, targetName)
		return err
	}
	good := func(id int, user int, outcome string, name, target, targetName any) {
		t.Helper()
		if err := insert(id, user, outcome, name, target, targetName); err != nil {
			t.Fatalf("closure %d (%s): %v", id, outcome, err)
		}
	}
	refused := func(id int, user int, outcome string, name, target, targetName any) {
		t.Helper()
		if err := insert(id, user, outcome, name, target, targetName); err == nil || !strings.Contains(err.Error(), "CHECK") {
			t.Errorf("closure %d (%s, %v, %v, %v): err = %v, want a CHECK failure", id, outcome, name, target, targetName, err)
		}
	}

	good(500, 1, "merged", "Nano Puff", 2, "g2") // the source row is gone: no foreign key on sourceGearId
	good(501, 1, "withdrawn", nil, nil, nil)     // a replace keeps no names
	good(502, 2, "merged", "Other", nil, "g2")   // the target was deleted later: SET NULL keeps the name
	refused(503, 1, "merged", nil, 2, "g2")      // a merge keeps the contributed name
	refused(503, 1, "merged", "x", 2, nil)       // and the target's name
	refused(503, 1, "withdrawn", "x", nil, nil)  // a withdrawal has no names
	refused(503, 1, "withdrawn", nil, 2, nil)    // and no target
	refused(503, 1, "withdrawn", nil, nil, "g2")
	refused(503, 1, "rejected", "x", 2, "g2") // two outcomes only
	mustFail(t, db, "UNIQUE", `INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, contributedGearName, targetGearId, targetGearName, closedAt)
		VALUES (500, 2, 'withdrawn', NULL, NULL, NULL, 'x')`) // one closure per deleted gear ID
	mustFail(t, db, "NOT NULL", `INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, closedAt) VALUES (504, NULL, 'withdrawn', 'x')`)
	mustFail(t, db, "NOT NULL", `INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome) VALUES (504, 1, 'withdrawn')`)
	mustFail(t, db, "FOREIGN KEY", `INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, closedAt) VALUES (504, 999, 'withdrawn', 'x')`)
	mustFail(t, db, "FOREIGN KEY", `INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, contributedGearName, targetGearId, targetGearName, closedAt)
		VALUES (504, 1, 'merged', 'x', 999, 'y', 'z')`) // a live target must exist

	// A closure never blocks deleting its target; the stored name survives (BR-034 AC-1).
	good(505, 1, "merged", "Pad", 3, "g3")
	mustExec(t, db, `DELETE FROM user_gear_registrations WHERE gearId = 3`)
	mustExec(t, db, `DELETE FROM gear WHERE gearId = 3`)
	if got := table(t, db, `SELECT sourceGearId, outcome, contributedGearName, targetGearId, targetGearName FROM gear_contribution_closures WHERE sourceGearId = 505`); !reflect.DeepEqual(got, []string{"505|merged|Pad|NULL|g3"}) {
		t.Errorf("closure after its target was deleted = %v", got)
	}

	// The closures of a deleted user cascade, as the backstop of D-6, and only theirs.
	mustExec(t, db, `DELETE FROM user_gear_registrations WHERE userId = 2`)
	mustExec(t, db, `DELETE FROM loadouts WHERE userId = 2`)
	mustExec(t, db, `DELETE FROM users WHERE userId = 2`)
	if got := table(t, db, `SELECT sourceGearId FROM gear_contribution_closures ORDER BY 1`); !reflect.DeepEqual(got, []string{"500", "501", "505"}) {
		t.Errorf("closures after deleting user 2 = %v", got)
	}
}

// ADR-005 D-4 step 5, revisit trigger: gear IDs are never reused, so a closure
// keyed by a deleted ID cannot meet a live row. 000013 adds columns only, so the
// sequence of gear is carried through the upgrade and the downgrade.
func TestMigration13GearIDsAreNeverReused(t *testing.T) {
	db := loadoutV12DB(t)
	seqBefore := scalar[int](t, db, `SELECT seq FROM sqlite_sequence WHERE name = 'gear'`)
	maxBefore := scalar[int](t, db, `SELECT MAX(gearId) FROM gear`)
	if seqBefore < maxBefore {
		t.Fatalf("seed sequence %d below max ID %d", seqBefore, maxBefore)
	}
	// An ID issued and deleted before the migration stays burnt, even above the
	// ID that registration 6 names (99): the floor of section 5b never lowers a sequence.
	mustExec(t, db, `INSERT INTO gear (gearId, gearTopCategoryId, gearCategoryId, gearManufactureId, gearName) VALUES (120, 1, 1, 1, 'burnt')`)
	const burnt = 120
	mustExec(t, db, `DELETE FROM gear WHERE gearId = ?`, burnt)

	migrateTo(t, db, 13)
	if got := scalar[int](t, db, `SELECT seq FROM sqlite_sequence WHERE name = 'gear'`); got != burnt {
		t.Fatalf("gear sequence after the migration = %d, want %d", got, burnt)
	}
	next := addGear(t, db, "n1", "private", 1, 0)
	if int(next) <= burnt {
		t.Fatalf("new gear ID %d is not above the deleted ID %d", next, burnt)
	}
	// insert, delete, insert: with a closure written for the deleted ID.
	mustExec(t, db, `DELETE FROM gear WHERE gearId = ?`, next)
	mustExec(t, db, `INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, closedAt) VALUES (?, 1, 'withdrawn', 'x')`, next)
	again := addGear(t, db, "n2", "private", 1, 0)
	if again <= next {
		t.Errorf("gear ID %d reuses or precedes the deleted ID %d", again, next)
	}
	if n := scalar[int](t, db, `SELECT COUNT(*) FROM gear WHERE gearId IN (SELECT sourceGearId FROM gear_contribution_closures)`); n != 0 {
		t.Errorf("%d live gear rows share an ID with a closure", n)
	}

	// Down and up again carry the sequence too.
	mustExec(t, db, `DELETE FROM gear WHERE gearId = ?`, again)
	mustExec(t, db, `DELETE FROM gear_contribution_closures`)
	stepMigrate(t, db, migrationsPath(t), func(m *migrate.Migrate) error { return m.Steps(-1) })
	migrateTo(t, db, 13)
	if got := addGear(t, db, "n3", "private", 1, 0); got <= again {
		t.Errorf("after down and up the new ID %d is not above %d", got, again)
	}
}

// withForeignKeysOff runs fn on one connection with enforcement off, as a
// database written before foreign keys were enforced would hold such rows,
// and turns enforcement back on.
func withForeignKeysOff(t *testing.T, db *sql.DB, fn func(exec func(q string, args ...any))) {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`PRAGMA foreign_keys = OFF`)
	fn(exec)
	exec(`PRAGMA foreign_keys = ON`)
}

// ADR-005 D-4 step 5 and OC-002 G-3, G-5, ARS-001 section 2.3 (section 5b of
// the migration): an ID that a legacy row already names, though no such gear
// or maker exists, is never issued afterwards, so the old reference cannot
// come to name gear or a maker that someone else created and nobody approved.
// The legacy rows themselves are neither changed nor deleted.
func TestMigration13ReservesLegacyReferencedIDs(t *testing.T) {
	db := loadoutV12DB(t)
	withForeignKeysOff(t, db, func(exec func(string, ...any)) {
		exec(`INSERT INTO user_gear_registrations (userGearRegistrationId, gearId, userId) VALUES (50, 140, 2)`) // gear missing, above the seed's 99
		exec(`INSERT INTO loadout_items (loadoutItemId, loadoutId, detachedReason, detachedGearId, detachedGearName, detachedUnitWeight, detachedWeightSource)
			VALUES (60, 1, 'legacy', 180, 'old', NULL, NULL)`) // a detached item naming missing gear 180
		exec(`INSERT INTO gear (gearId, gearTopCategoryId, gearCategoryId, gearManufactureId, gearName) VALUES (200, 1, 1, 77, 'old gear of a missing maker')`)
		exec(`INSERT INTO user_gear_registrations (userGearRegistrationId, gearId, userId) VALUES (51, 'not-an-id', 2)`) // text matches no ID
	})
	// A sequence row exists only once a table has issued an ID; model a maker table that never did.
	mustExec(t, db, `DELETE FROM sqlite_sequence WHERE name = 'manufacture'`)
	regsBefore := table(t, db, `SELECT * FROM user_gear_registrations ORDER BY 1`)
	itemsBefore := table(t, db, `SELECT * FROM loadout_items ORDER BY 1`)

	migrateTo(t, db, 13)

	if got := scalar[int](t, db, `SELECT seq FROM sqlite_sequence WHERE name = 'gear'`); got != 200 {
		t.Errorf("gear sequence = %d, want 200 (the largest of: registration 140, detached item 180, existing gear 200)", got)
	}
	if got := table(t, db, `SELECT seq FROM sqlite_sequence WHERE name = 'manufacture'`); !reflect.DeepEqual(got, []string{"77"}) {
		t.Errorf("manufacture sequence rows = %v, want one row at 77, the maker the legacy gear names", got)
	}
	if got := table(t, db, `SELECT * FROM user_gear_registrations ORDER BY 1`); !reflect.DeepEqual(got, regsBefore) {
		t.Errorf("registrations changed:\n got %q\nwant %q", got, regsBefore)
	}
	if got := table(t, db, `SELECT * FROM loadout_items ORDER BY 1`); !reflect.DeepEqual(got, itemsBefore) {
		t.Errorf("loadout items changed:\n got %q\nwant %q", got, itemsBefore)
	}

	// New rows land above every legacy reference; the legacy ones still name nothing.
	g := addGear(t, db, "later", "private", 1, 0)
	if g != 201 {
		t.Errorf("new gear ID = %d, want 201", g)
	}
	mustExec(t, db, `INSERT INTO manufacture (manufactureName, manufactureState, manufactureCreatorUserId) VALUES ('later maker', 'pending', 1)`)
	if m := scalar[int](t, db, `SELECT MAX(manufactureId) FROM manufacture`); m != 78 {
		t.Errorf("new maker ID = %d, want 78", m)
	}
	for _, q := range []string{
		`SELECT COUNT(*) FROM user_gear_registrations r JOIN gear g ON g.gearId = r.gearId WHERE r.userGearRegistrationId IN (6, 50, 51)`,
		`SELECT COUNT(*) FROM loadout_items li JOIN gear g ON g.gearId = li.detachedGearId WHERE li.loadoutItemId = 60`,
		`SELECT COUNT(*) FROM gear g JOIN manufacture m ON m.manufactureId = g.gearManufactureId WHERE g.gearId = 200`,
	} {
		if n := scalar[int](t, db, q); n != 0 {
			t.Errorf("a legacy reference now reaches a row created after it: %s", q)
		}
	}
	if got := table(t, db, `PRAGMA integrity_check`); !reflect.DeepEqual(got, []string{"ok"}) {
		t.Errorf("integrity_check = %v", got)
	}
}

// Edge of the same rule: a legacy reference at the largest 64-bit integer
// leaves no ID to issue, so the next insert fails instead of reusing it. The
// reference itself stays untouched. Removing the dangling reference afterwards
// does not give the ID back: the sequence stays at the largest ID and the next
// insert still fails.
func TestMigration13LegacyReferenceAtTheLargestIDLeavesNoIDToIssue(t *testing.T) {
	db := loadoutV12DB(t)
	const largest = int64(9223372036854775807)
	withForeignKeysOff(t, db, func(exec func(string, ...any)) {
		exec(`INSERT INTO user_gear_registrations (userGearRegistrationId, gearId, userId) VALUES (50, ?, 2)`, largest)
	})
	migrateTo(t, db, 13)
	if got := scalar[int64](t, db, `SELECT seq FROM sqlite_sequence WHERE name = 'gear'`); got != largest {
		t.Errorf("gear sequence = %d, want %d", got, largest)
	}
	mustFail(t, db, "full", gearBaseInsert, "later", 150, "private", 1, 0)
	if n := scalar[int](t, db, `SELECT COUNT(*) FROM gear WHERE gearId > 4`); n != 0 {
		t.Errorf("%d gear rows were issued above the reserved ID", n)
	}
	if got := scalar[int64](t, db, `SELECT gearId FROM user_gear_registrations WHERE userGearRegistrationId = 50`); got != largest {
		t.Errorf("the legacy registration now names %d", got)
	}

	// Delete the dangling reference after the upgrade: the reservation stays.
	mustExec(t, db, `DELETE FROM user_gear_registrations WHERE userGearRegistrationId = 50`)
	if n := scalar[int](t, db, `SELECT COUNT(*) FROM user_gear_registrations WHERE gearId = ?`, largest); n != 0 {
		t.Fatalf("fixture: %d registrations still name the largest ID after the delete", n)
	}
	if got := scalar[int64](t, db, `SELECT seq FROM sqlite_sequence WHERE name = 'gear'`); got != largest {
		t.Errorf("gear sequence after deleting the reference = %d, want it unchanged at %d", got, largest)
	}
	mustFail(t, db, "full", gearBaseInsert, "after the delete", 150, "private", 1, 0)
	if n := scalar[int](t, db, `SELECT COUNT(*) FROM gear WHERE gearId > 4`); n != 0 {
		t.Errorf("%d gear rows were issued after the reference was deleted", n)
	}
	if got := scalar[int64](t, db, `SELECT seq FROM sqlite_sequence WHERE name = 'gear'`); got != largest {
		t.Errorf("gear sequence after the refused insert = %d, want %d", got, largest)
	}
}

// OC-002 G-3, ADR-005 D-5: a registration names only gear that is approved or
// that its owner created, whatever the writer.
func TestMigration13RegistrationVisibilityGuard(t *testing.T) {
	db := loadoutV13DB(t)
	addUser(t, db, 3)
	mustExec(t, db, `UPDATE users SET userIsAdmin = 1 WHERE userId = 3`)

	private := addGear(t, db, "private", "private", 1, 0)
	waiting := addGear(t, db, "waiting", "waiting", 1, 1)
	declined := addGear(t, db, "declined", "not_approved", 1, 1)
	hidden := []int64{private, waiting, declined}
	regs := scalar[int](t, db, `SELECT COUNT(*) FROM user_gear_registrations`)

	// The creator registers their own gear in every state.
	mine := map[int64]int64{}
	for _, g := range hidden {
		mine[g] = addRegistration(t, db, g, 1)
	}
	// Approved gear is for everyone, including a gear row whose creator is gone.
	addRegistration(t, db, 1, 2)
	orphaned := addGear(t, db, "approved contribution", "approved", nil, 2)
	addRegistration(t, db, orphaned, 2)
	regs += len(hidden) + 2

	// Other users, an admin among them, are refused as for gear that does not exist.
	for _, user := range []int{2, 3} {
		for _, g := range hidden {
			mustFail(t, db, notVisibleMessage, `INSERT INTO user_gear_registrations (gearId, userId) VALUES (?, ?)`, g, user)
		}
	}
	mustFail(t, db, "FOREIGN KEY", `INSERT INTO user_gear_registrations (gearId, userId) VALUES (777, 2)`) // gear that does not exist stays the foreign key's refusal, which the handlers map to 404
	// A write that moves a registration to gear, or to an owner, that cannot see it.
	reg2 := addRegistration(t, db, 1, 2)
	regs++
	for _, g := range hidden {
		mustFail(t, db, notVisibleMessage, `UPDATE user_gear_registrations SET gearId = ? WHERE userGearRegistrationId = ?`, g, reg2)
	}
	mustFail(t, db, "", `UPDATE user_gear_registrations SET userId = 2 WHERE userGearRegistrationId = ?`, mine[private])
	mustFail(t, db, notVisibleMessage, `UPDATE user_gear_registrations SET gearId = ?, userId = 2 WHERE userGearRegistrationId = ?`, private, reg2)
	if n := scalar[int](t, db, `SELECT COUNT(*) FROM user_gear_registrations`); n != regs {
		t.Fatalf("refused writes changed the registrations: %d, want %d", n, regs)
	}
	if got := scalar[int](t, db, `SELECT gearId FROM user_gear_registrations WHERE userGearRegistrationId = ?`, reg2); got != 1 {
		t.Errorf("registration %d now names gear %d", reg2, got)
	}

	// A merge or a replace only repoints (ADR-005 D-4 step 2): the owner's other values stay.
	mustExec(t, db, `UPDATE user_gear_registrations SET measuredWeight = 298, measuredWeightSource = 'weighed', closetCount = 3, maxContainerWeight = 900 WHERE gearId = ?`, waiting)
	mustExec(t, db, `UPDATE user_gear_registrations SET gearId = 1 WHERE gearId = ?`, waiting)
	if got := table(t, db, `SELECT gearId, userId, measuredWeight, measuredWeightSource, closetCount, maxContainerWeight FROM user_gear_registrations WHERE userGearRegistrationId = ?`, mine[waiting]); !reflect.DeepEqual(got, []string{"1|1|298|weighed|3|900"}) {
		t.Errorf("merged registration = %v", got)
	}
	// Repointing to another user's non-approved gear is refused even for an UPDATE that touches nothing else.
	theirs := addGear(t, db, "theirs", "private", 2, 0)
	mustFail(t, db, notVisibleMessage, `UPDATE user_gear_registrations SET gearId = ? WHERE userGearRegistrationId = ?`, theirs, mine[waiting])

	// Visibility follows the state of the gear: after approval everyone can register it.
	mustExec(t, db, `UPDATE gear SET gearCatalogState = 'waiting', gearReviewRound = 1 WHERE gearId = ?`, private)
	mustFail(t, db, notVisibleMessage, `INSERT INTO user_gear_registrations (gearId, userId) VALUES (?, 2)`, private)
	mustExec(t, db, `UPDATE gear SET gearCatalogState = 'approved' WHERE gearId = ?`, private)
	addRegistration(t, db, private, 2)
	// Deleting the creator's account (registrations first, as the handler does) keeps approved gear registrable.
	mustExec(t, db, `DELETE FROM user_gear_registrations WHERE userId = 1`)
	mustExec(t, db, `DELETE FROM gear WHERE gearCreatorUserId = 1 AND gearCatalogState <> 'approved'`)
	mustExec(t, db, `DELETE FROM loadouts WHERE userId = 1`)
	mustExec(t, db, `DELETE FROM users WHERE userId = 1`)
	if got := table(t, db, `SELECT gearCatalogState, gearReviewRound, gearCreatorUserId FROM gear WHERE gearId = ?`, private); !reflect.DeepEqual(got, []string{"approved|1|NULL"}) {
		t.Errorf("approved contribution after its creator's deletion = %v", got)
	}
	addRegistration(t, db, private, 3)

	// Pre-existing registrations are not re-checked, only registrations that are written.
	// (Registration 6 of the seed names the missing gear 99; unrelated writes to it still pass.)
	mustExec(t, db, `UPDATE user_gear_registrations SET closetCount = 2 WHERE userGearRegistrationId = 6`)
}

// ADR-005 D-6: a missed delete of a user's hidden gear fails the account
// deletion instead of publishing the gear or the maker.
func TestMigration13DeletingAUserWithHiddenGearIsRefused(t *testing.T) {
	db := loadoutV13DB(t)
	hiddenGear := addGear(t, db, "hidden", "private", 2, 0)
	mustExec(t, db, `INSERT INTO manufacture (manufactureName, manufactureState, manufactureCreatorUserId) VALUES ('pending maker', 'pending', 2)`)
	approved := addGear(t, db, "contributed", "approved", 2, 1)
	mustExec(t, db, `INSERT INTO manufacture (manufactureName, manufactureState, manufactureCreatorUserId) VALUES ('approved maker', 'approved', 2)`)
	mustExec(t, db, `DELETE FROM user_gear_registrations WHERE userId = 2`)
	mustExec(t, db, `DELETE FROM loadouts WHERE userId = 2`)
	before := snapshot(t, db)

	mustFail(t, db, "CHECK", `DELETE FROM users WHERE userId = 2`)
	if n := scalar[int](t, db, `SELECT COUNT(*) FROM users WHERE userId = 2`); n != 1 {
		t.Fatal("the refused account deletion removed the user")
	}
	if got := scalar[string](t, db, `SELECT gearCatalogState FROM gear WHERE gearId = ?`, hiddenGear); got != "private" {
		t.Errorf("hidden gear after the refused deletion = %s", got)
	}

	// With the hidden gear gone the maker still blocks: a pending maker without a creator is impossible too.
	mustExec(t, db, `DELETE FROM gear WHERE gearId = ?`, hiddenGear)
	mustFail(t, db, "CHECK", `DELETE FROM users WHERE userId = 2`)
	mustExec(t, db, `DELETE FROM manufacture WHERE manufactureState = 'pending'`)
	mustExec(t, db, `DELETE FROM users WHERE userId = 2`)

	// What stays is approved and loses only its creator; its round stays (D-6).
	if got := table(t, db, `SELECT gearId, gearCatalogState, gearReviewRound, gearCreatorUserId FROM gear WHERE gearId = ?`, approved); !reflect.DeepEqual(got, []string{fmt.Sprintf("%d|approved|1|NULL", approved)}) {
		t.Errorf("approved contribution = %v", got)
	}
	if got := table(t, db, `SELECT manufactureState, manufactureCreatorUserId FROM manufacture WHERE manufactureName = 'approved maker'`); !reflect.DeepEqual(got, []string{"approved|NULL"}) {
		t.Errorf("approved maker = %v", got)
	}
	after := snapshot(t, db)
	for _, k := range []string{"gear_top_category", "gear_category", "user_gear_registrations", "loadout_items"} {
		if !reflect.DeepEqual(after[k], before[k]) {
			t.Errorf("%s changed by the user deletion", k)
		}
	}
}

// A registration of hidden gear keeps working through the views and the
// delete trigger of earlier migrations: they name gear columns that did not move.
func TestMigration13HiddenGearInViewsAndDeleteTrigger(t *testing.T) {
	db := loadoutV13DB(t)
	g := addGear(t, db, "trail mix", "private", 1, 0) // 150 g
	reg := addRegistration(t, db, g, 1)
	mustExec(t, db, `INSERT INTO loadout_items (loadoutId, registrationId, quantity) VALUES (1, ?, 2)`, reg)
	item := scalar[int](t, db, `SELECT MAX(loadoutItemId) FROM loadout_items`)

	if got := table(t, db, `SELECT catalogWeight, unitWeight, weightSource FROM registration_effective_weight WHERE registrationId = ?`, reg); !reflect.DeepEqual(got, []string{"150|150|catalog"}) {
		t.Errorf("effective weight = %v", got)
	}
	if got := table(t, db, `SELECT isContainer FROM gear_container_capability WHERE gearId = ?`, g); !reflect.DeepEqual(got, []string{"0"}) {
		t.Errorf("capability = %v", got)
	}
	mustExec(t, db, `UPDATE gear SET gearCatalogState = 'waiting', gearReviewRound = 1 WHERE gearId = ?`, g)
	mustExec(t, db, `UPDATE user_gear_registrations SET measuredWeight = 300, measuredWeightSource = 'weighed' WHERE userGearRegistrationId = ?`, reg)
	mustExec(t, db, `DELETE FROM user_gear_registrations WHERE userGearRegistrationId = ?`, reg)
	if got := table(t, db, `SELECT detachedReason, detachedGearId, detachedGearName, detachedUnitWeight, detachedWeightSource FROM loadout_items WHERE loadoutItemId = ?`, item); !reflect.DeepEqual(got, []string{fmt.Sprintf("registration_deleted|%d|trail mix|300|weighed", g)}) {
		t.Errorf("snapshot of a registration of hidden gear = %v", got)
	}
	// An item that detached from hidden gear still names it, so the gear delete is refused as for any detached item (000011).
	mustFail(t, db, "FOREIGN KEY", `DELETE FROM gear WHERE gearId = ?`, g)
}

// 000013 down: the columns, closures and guards go; the data of version 12
// stays; 000013 applies again with defaults.
func TestMigration13DownRestoresVersion12Shape(t *testing.T) {
	db := loadoutV12DB(t)
	before := snapshot(t, db)
	beforeTables := schemaNames(t, db, "table")
	beforeTriggers := schemaNames(t, db, "trigger")
	beforeViews := schemaNames(t, db, "view")
	beforeIndexes := schemaNames(t, db, "index")
	beforeFK := table(t, db, `PRAGMA foreign_key_check`)

	migrateTo(t, db, 13)
	// Approved data that only version 13 knows: a contribution and a closure.
	mustExec(t, db, `UPDATE gear SET gearCreatorUserId = 1, gearWeightSource = 'maker', gearCreatedAt = 'x' WHERE gearId = 1`)
	contributed := addGear(t, db, "approved contribution", "approved", 1, 2)
	mustExec(t, db, `UPDATE gear SET gearContributedName = 'as contributed' WHERE gearId = ?`, contributed)
	mustExec(t, db, `INSERT INTO gear_contribution_closures (sourceGearId, contributorUserId, outcome, closedAt) VALUES (50, 1, 'withdrawn', 'x')`)
	mustExec(t, db, `INSERT INTO manufacture (manufactureName, manufactureCreatorUserId) VALUES ('m2', 1)`)

	stepMigrate(t, db, migrationsPath(t), func(m *migrate.Migrate) error { return m.Steps(-1) })

	if v := scalar[int](t, db, `SELECT version FROM schema_migrations`); v != 12 {
		t.Fatalf("version after down = %d, want 12", v)
	}
	if d := scalar[bool](t, db, `SELECT dirty FROM schema_migrations`); d {
		t.Fatal("down left the database dirty")
	}
	for tbl, cols := range map[string][]string{
		"gear":              {"gearCreatorUserId", "gearCatalogState", "gearReviewRound", "gearStateReason", "gearStateChangedAt", "gearCreatedAt", "gearWeightSource", "gearContributedName"},
		"manufacture":       {"manufactureCreatorUserId", "manufactureState", "manufactureArchived"},
		"gear_category":     {"categoryArchived"},
		"gear_top_category": {"topCategoryArchived"},
	} {
		for _, c := range cols {
			if n := scalar[int](t, db, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, tbl, c); n != 0 {
				t.Errorf("%s.%s still exists after down", tbl, c)
			}
		}
	}
	for kind, want := range map[string]map[string]bool{"table": beforeTables, "trigger": beforeTriggers, "view": beforeViews, "index": beforeIndexes} {
		if got := schemaNames(t, db, kind); !reflect.DeepEqual(got, want) {
			t.Errorf("%ss after down = %v, want those of version 12: %v", kind, got, want)
		}
	}
	// Gear and makers added at version 13 stay as ordinary rows and their IDs stay burnt; the rest is what version 12 had.
	after := snapshot(t, db)
	if got := after["gear"]; len(got) != 5 || !reflect.DeepEqual(got[:4], before["gear"]) {
		t.Errorf("gear after down = %q, want the four of version 12 and the added one", got)
	}
	if n := len(after["manufacture"]); n != len(before["manufacture"])+1 {
		t.Errorf("manufacture rows after down = %d", n)
	}
	// The sequence stays where up left it: past the legacy reference to gear 99
	// (section 5b), and past the gear added at version 13.
	if got := scalar[int](t, db, `SELECT seq FROM sqlite_sequence WHERE name = 'gear'`); got != 100 {
		t.Errorf("gear sequence after down = %d, want 100", got)
	}
	for _, k := range []string{"gear", "manufacture", "sqlite_sequence"} {
		after[k], before[k] = nil, nil
	}
	if !reflect.DeepEqual(after, before) {
		for k := range before {
			if !reflect.DeepEqual(after[k], before[k]) {
				t.Errorf("%s after down:\n got %q\nwant %q", k, after[k], before[k])
			}
		}
	}
	if got := table(t, db, registrationWeights); len(got) != 6 {
		t.Errorf("registration weights after down = %v", got)
	}
	if got := table(t, db, `PRAGMA integrity_check`); !reflect.DeepEqual(got, []string{"ok"}) {
		t.Errorf("integrity_check = %v", got)
	}
	if got := table(t, db, `PRAGMA foreign_key_check`); !reflect.DeepEqual(got, beforeFK) {
		t.Errorf("foreign_key_check = %v, want %v", got, beforeFK)
	}

	// And up again: defaults, no trace of the earlier values.
	migrateTo(t, db, 13)
	if got := table(t, db, `SELECT gearId, gearCatalogState, gearReviewRound, gearCreatorUserId, gearWeightSource FROM gear WHERE gearId = 1`); !reflect.DeepEqual(got, []string{"1|approved|0|NULL|NULL"}) {
		t.Errorf("gear after up again = %v", got)
	}
	if n := scalar[int](t, db, `SELECT COUNT(*) FROM gear_contribution_closures`); n != 0 {
		t.Errorf("closures after up again = %d", n)
	}
}

// Rolling back must not publish what the columns hid: while gear is private,
// waiting or declined, or a maker is pending, the down migration refuses and
// changes nothing.
func TestMigration13DownRefusesWhileHiddenDataExists(t *testing.T) {
	for name, seed := range map[string]func(*testing.T, *sql.DB){
		"private gear":  func(t *testing.T, db *sql.DB) { addGear(t, db, "x", "private", 1, 0) },
		"waiting gear":  func(t *testing.T, db *sql.DB) { addGear(t, db, "x", "waiting", 1, 1) },
		"declined gear": func(t *testing.T, db *sql.DB) { addGear(t, db, "x", "not_approved", 1, 1) },
		"pending maker": func(t *testing.T, db *sql.DB) {
			mustExec(t, db, `INSERT INTO manufacture (manufactureName, manufactureState, manufactureCreatorUserId) VALUES ('m', 'pending', 1)`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			db := loadoutV13DB(t)
			seed(t, db)
			before := table(t, db, `SELECT * FROM gear ORDER BY gearId`)
			beforeM := table(t, db, `SELECT * FROM manufacture ORDER BY manufactureId`)
			schemaBefore := table(t, db, `SELECT type, name, sql FROM sqlite_master ORDER BY type, name`)

			err := stepDown(t, db)
			if err == nil || !strings.Contains(err.Error(), downRefusedMessagePart) {
				t.Fatalf("down error = %v, want it to mention %q", err, downRefusedMessagePart)
			}
			if got := table(t, db, `SELECT * FROM gear ORDER BY gearId`); !reflect.DeepEqual(got, before) {
				t.Errorf("gear changed by the refused down:\n got %q\nwant %q", got, before)
			}
			if got := table(t, db, `SELECT * FROM manufacture ORDER BY manufactureId`); !reflect.DeepEqual(got, beforeM) {
				t.Errorf("manufacture changed by the refused down")
			}
			if got := table(t, db, `SELECT type, name, sql FROM sqlite_master ORDER BY type, name`); !reflect.DeepEqual(got, schemaBefore) {
				t.Errorf("the schema changed by the refused down (the temporary guard may have leaked)")
			}
		})
	}
}

// stepDown runs the next down migration and returns its error.
func stepDown(t *testing.T, db *sql.DB) error {
	t.Helper()
	driver, err := sqlite3.WithInstance(db, &sqlite3.Config{})
	if err != nil {
		t.Fatalf("driver init: %v", err)
	}
	m, err := migrate.NewWithDatabaseInstance("file://"+migrationsPath(t), "sqlite3", driver)
	if err != nil {
		t.Fatalf("migrate instance: %v", err)
	}
	return m.Steps(-1)
}

const archiveMessage = "archived catalog entry cannot be newly assigned"

// archiveFixture is a version 13 database with a second maker, sub-category
// and top category beside the seeded ones (all ID 1), and one approved gear
// that uses the seeded ones.
type archiveFixture struct {
	db                         *sql.DB
	maker2, cat2, top2         int64
	cat1UnderTop2, gearOnIDOne int64
}

func newArchiveFixture(t *testing.T) *archiveFixture {
	t.Helper()
	db := loadoutV13DB(t)
	f := &archiveFixture{db: db}
	f.top2 = lastID(t, mustExec(t, db, `INSERT INTO gear_top_category (topCategoryName) VALUES ('t2')`))
	f.cat2 = lastID(t, mustExec(t, db, `INSERT INTO gear_category (categoryTopCategoryId, categoryName) VALUES (1, 'c2')`))
	f.cat1UnderTop2 = lastID(t, mustExec(t, db, `INSERT INTO gear_category (categoryTopCategoryId, categoryName) VALUES (?, 'c-under-t2')`, f.top2))
	f.maker2 = lastID(t, mustExec(t, db, `INSERT INTO manufacture (manufactureName) VALUES ('m2')`))
	f.gearOnIDOne = addGear(t, db, "on-one", "approved", nil, 0)
	return f
}

func lastID(t *testing.T, res sql.Result) int64 {
	t.Helper()
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *archiveFixture) archive(t *testing.T, tbl, column, idColumn string, id int64) {
	t.Helper()
	mustExec(t, f.db, fmt.Sprintf(`UPDATE %s SET %s = 1 WHERE %s = ?`, tbl, column, idColumn), id)
}

func (f *archiveFixture) archiveMaker(t *testing.T, id int64) {
	f.archive(t, "manufacture", "manufactureArchived", "manufactureId", id)
}
func (f *archiveFixture) archiveCategory(t *testing.T, id int64) {
	f.archive(t, "gear_category", "categoryArchived", "categoryId", id)
}
func (f *archiveFixture) archiveTop(t *testing.T, id int64) {
	f.archive(t, "gear_top_category", "topCategoryArchived", "topCategoryId", id)
}

// ADR-005 D-8, ARS-001 section 2.3: the archive flags accept only 0 and 1,
// and only an approved maker can be archived.
func TestMigration13ArchiveColumnRules(t *testing.T) {
	f := newArchiveFixture(t)
	db := f.db
	f.archiveMaker(t, f.maker2)
	f.archiveCategory(t, f.cat2)
	f.archiveTop(t, f.top2)
	// The schema itself does not forbid clearing a flag; only the API offers
	// no way to (ADR-005 D-8 has no restore).
	mustExec(t, db, `UPDATE manufacture SET manufactureArchived = 0 WHERE manufactureId = ?`, f.maker2)

	mustFail(t, db, "CHECK", `UPDATE manufacture SET manufactureArchived = 2 WHERE manufactureId = ?`, f.maker2)
	mustFail(t, db, "CHECK", `UPDATE manufacture SET manufactureArchived = -1 WHERE manufactureId = ?`, f.maker2)
	mustFail(t, db, "CHECK", `UPDATE gear_category SET categoryArchived = 2 WHERE categoryId = ?`, f.cat2)
	mustFail(t, db, "CHECK", `UPDATE gear_top_category SET topCategoryArchived = 2 WHERE topCategoryId = ?`, f.top2)
	mustFail(t, db, "NOT NULL", `UPDATE gear_category SET categoryArchived = NULL WHERE categoryId = ?`, f.cat2)

	// A pending maker is not shared catalog data and cannot be archived, at
	// creation or later.
	mustFail(t, db, "CHECK", `INSERT INTO manufacture (manufactureName, manufactureState, manufactureCreatorUserId, manufactureArchived) VALUES ('p', 'pending', 1, 1)`)
	pending := lastID(t, mustExec(t, db, `INSERT INTO manufacture (manufactureName, manufactureState, manufactureCreatorUserId) VALUES ('p', 'pending', 1)`))
	mustFail(t, db, "CHECK", `UPDATE manufacture SET manufactureArchived = 1 WHERE manufactureId = ?`, pending)
	// An archived maker cannot be made pending either.
	f.archiveMaker(t, f.maker2)
	mustFail(t, db, "CHECK", `UPDATE manufacture SET manufactureState = 'pending', manufactureCreatorUserId = 1 WHERE manufactureId = ?`, f.maker2)
}

// ADR-005 D-8, ARS-001 section 2.3: the four archive triggers refuse exactly
// the assignment rule, comparing NEW with OLD so that an unchanged reference
// passes.
func TestMigration13ArchiveTriggers(t *testing.T) {
	f := newArchiveFixture(t)
	db := f.db
	insert := `INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (?, ?, ?, 'g', 1)`

	// Nothing archived: every write passes.
	mustExec(t, db, insert, 1, 1, 1)

	f.archiveMaker(t, f.maker2)
	f.archiveCategory(t, f.cat2)
	f.archiveTop(t, f.top2) // also makes cat1UnderTop2 unassignable, without archiving it itself
	if n := scalar[int](t, db, `SELECT categoryArchived FROM gear_category WHERE categoryId = ?`, f.cat1UnderTop2); n != 0 {
		t.Fatal("archiving a top category must not archive its sub-categories")
	}

	t.Run("insert of gear refuses each archived reference", func(t *testing.T) {
		mustFail(t, db, archiveMessage, insert, 1, 1, f.maker2)
		mustFail(t, db, archiveMessage, insert, f.top2, 1, 1)
		mustFail(t, db, archiveMessage, insert, 1, f.cat2, 1)
		mustFail(t, db, archiveMessage, insert, 1, f.cat1UnderTop2, 1) // the sub-category is not archived; its top category is
		mustExec(t, db, insert, 1, 1, 1)
	})

	t.Run("update of gear refuses a changed reference to each", func(t *testing.T) {
		g := addGear(t, db, "mover", "approved", nil, 0)
		mustFail(t, db, archiveMessage, `UPDATE gear SET gearManufactureId = ? WHERE gearId = ?`, f.maker2, g)
		mustFail(t, db, archiveMessage, `UPDATE gear SET gearTopCategoryId = ? WHERE gearId = ?`, f.top2, g)
		mustFail(t, db, archiveMessage, `UPDATE gear SET gearCategoryId = ? WHERE gearId = ?`, f.cat2, g)
		mustFail(t, db, archiveMessage, `UPDATE gear SET gearCategoryId = ? WHERE gearId = ?`, f.cat1UnderTop2, g)
		if got := table(t, db, `SELECT gearManufactureId, gearTopCategoryId, gearCategoryId FROM gear WHERE gearId = ?`, g); !reflect.DeepEqual(got, []string{"1|1|1"}) {
			t.Errorf("a refused update changed the gear: %v", got)
		}
	})

	t.Run("keeping an archived reference is not an assignment", func(t *testing.T) {
		// Gear that used the entries before they were archived.
		kdb := loadoutV13DB(t)
		top := lastID(t, mustExec(t, kdb, `INSERT INTO gear_top_category (topCategoryName) VALUES ('kt')`))
		cat := lastID(t, mustExec(t, kdb, `INSERT INTO gear_category (categoryTopCategoryId, categoryName) VALUES (?, 'kc')`, top))
		maker := lastID(t, mustExec(t, kdb, `INSERT INTO manufacture (manufactureName) VALUES ('km')`))
		keeper := lastID(t, mustExec(t, kdb, `INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (?, ?, ?, 'keeper', 1)`, top, cat, maker))
		mustExec(t, kdb, `UPDATE manufacture SET manufactureArchived = 1 WHERE manufactureId = ?`, maker)
		mustExec(t, kdb, `UPDATE gear_category SET categoryArchived = 1 WHERE categoryId = ?`, cat)
		mustExec(t, kdb, `UPDATE gear_top_category SET topCategoryArchived = 1 WHERE topCategoryId = ?`, top)

		// Writing the stored values back, changing other columns, and every
		// state change (submit, decline, send again, approve) pass.
		mustExec(t, kdb, `UPDATE gear SET gearManufactureId = ?, gearCategoryId = ?, gearTopCategoryId = ? WHERE gearId = ?`, maker, cat, top, keeper)
		mustExec(t, kdb, `UPDATE gear SET gearName = 'renamed', gearWeight = 7 WHERE gearId = ?`, keeper)
		mustExec(t, kdb, `UPDATE gear SET gearCreatorUserId = 1, gearCatalogState = 'private' WHERE gearId = ?`, keeper)
		mustExec(t, kdb, `UPDATE gear SET gearCatalogState = 'waiting', gearReviewRound = 1 WHERE gearId = ?`, keeper)
		mustExec(t, kdb, `UPDATE gear SET gearCatalogState = 'not_approved' WHERE gearId = ?`, keeper)
		mustExec(t, kdb, `UPDATE gear SET gearCatalogState = 'waiting', gearReviewRound = 2 WHERE gearId = ?`, keeper)
		mustExec(t, kdb, `UPDATE gear SET gearCatalogState = 'approved' WHERE gearId = ?`, keeper)
		if got := table(t, kdb, `SELECT gearManufactureId = ?, gearCategoryId = ?, gearTopCategoryId = ? FROM gear WHERE gearId = ?`, maker, cat, top, keeper); !reflect.DeepEqual(got, []string{"1|1|1"}) {
			t.Errorf("stored references changed: %v", got)
		}
		// Changing one reference away is allowed, and changing it back to the
		// archived one is a new assignment again.
		mustExec(t, kdb, `UPDATE gear SET gearManufactureId = 1 WHERE gearId = ?`, keeper)
		mustFail(t, kdb, archiveMessage, `UPDATE gear SET gearManufactureId = ? WHERE gearId = ?`, maker, keeper)
	})

	t.Run("sub-categories", func(t *testing.T) {
		mustFail(t, db, archiveMessage, `INSERT INTO gear_category (categoryTopCategoryId, categoryName) VALUES (?, 'x')`, f.top2)
		mustFail(t, db, archiveMessage, `UPDATE gear_category SET categoryTopCategoryId = ? WHERE categoryId = ?`, f.top2, f.cat2)
		// A sub-category of an archived top category can still be renamed, re-iconed
		// or have its container setting changed, and a move to a top category
		// that is not archived passes.
		mustExec(t, db, `UPDATE gear_category SET categoryName = 'renamed' WHERE categoryId = ?`, f.cat1UnderTop2)
		mustExec(t, db, `UPDATE gear_category SET categoryTopCategoryId = categoryTopCategoryId WHERE categoryId = ?`, f.cat1UnderTop2)
		mustExec(t, db, `UPDATE gear_category SET categoryTopCategoryId = 1 WHERE categoryId = ?`, f.cat1UnderTop2)
		mustExec(t, db, `INSERT INTO gear_category (categoryTopCategoryId, categoryName) VALUES (1, 'fine')`)
	})

	t.Run("a missing reference is the foreign key's case", func(t *testing.T) {
		mustFail(t, db, "FOREIGN KEY", insert, 1, 1, 9999)
		mustFail(t, db, "FOREIGN KEY", insert, 1, 9999, 1)
		mustFail(t, db, "FOREIGN KEY", insert, 9999, 1, 1)
	})
}

// ADR-005 D-8: the down migration drops the archive objects and does not
// refuse because of archived entries; archived entries alone expose nothing.
func TestMigration13DownWithArchivedEntries(t *testing.T) {
	f := newArchiveFixture(t)
	db := f.db
	f.archiveMaker(t, f.maker2)
	f.archiveCategory(t, f.cat2)
	f.archiveTop(t, f.top2)
	gearBefore := table(t, db, `SELECT `+gearV12Columns+` FROM gear ORDER BY gearId`)

	if err := stepDown(t, db); err != nil {
		t.Fatalf("down with archived entries and no hidden data = %v, want success", err)
	}
	if got := table(t, db, `SELECT gearId FROM gear ORDER BY gearId`); len(got) != len(gearBefore) {
		t.Errorf("down changed the gear rows: %v", got)
	}
	for tbl, col := range map[string]string{"manufacture": "manufactureArchived", "gear_category": "categoryArchived", "gear_top_category": "topCategoryArchived"} {
		if n := scalar[int](t, db, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, tbl, col); n != 0 {
			t.Errorf("%s.%s still exists after down", tbl, col)
		}
	}
	if n := scalar[int](t, db, `SELECT COUNT(*) FROM sqlite_master WHERE name LIKE 'trg_%archive%'`); n != 0 {
		t.Errorf("%d archive triggers remain after down", n)
	}
	migrateTo(t, db, 13)
	for _, q := range []string{
		`SELECT COUNT(*) FROM manufacture WHERE manufactureArchived <> 0`,
		`SELECT COUNT(*) FROM gear_category WHERE categoryArchived <> 0`,
		`SELECT COUNT(*) FROM gear_top_category WHERE topCategoryArchived <> 0`,
	} {
		if n := scalar[int](t, db, q); n != 0 {
			t.Errorf("%s = %d after up again, want every flag 0", q, n)
		}
	}
}

// Down is still refused, with nothing changed, when archived entries coexist
// with hidden gear: the refusal is about the hidden data, as before.
func TestMigration13DownStillRefusedWithArchivedEntriesAndHiddenGear(t *testing.T) {
	f := newArchiveFixture(t)
	db := f.db
	f.archiveMaker(t, f.maker2)
	addGear(t, db, "x", "private", 1, 0)
	schemaBefore := table(t, db, `SELECT type, name, sql FROM sqlite_master ORDER BY type, name`)
	err := stepDown(t, db)
	if err == nil || !strings.Contains(err.Error(), downRefusedMessagePart) {
		t.Fatalf("down error = %v, want it to mention %q", err, downRefusedMessagePart)
	}
	if got := table(t, db, `SELECT type, name, sql FROM sqlite_master ORDER BY type, name`); !reflect.DeepEqual(got, schemaBefore) {
		t.Error("the schema changed by the refused down")
	}
	if n := scalar[int](t, db, `SELECT manufactureArchived FROM manufacture WHERE manufactureId = ?`, f.maker2); n != 1 {
		t.Error("the refused down cleared an archive flag")
	}
}
