package endpoints

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	docs "github.com/Sea-Shell/gogear-api/pkg/docs"
	"github.com/golang-migrate/migrate/v4"
	sqlite3driver "github.com/golang-migrate/migrate/v4/database/sqlite3"
)

// A registration whose gear row does not exist is legacy data from before
// foreign keys were enforced. Migration 000013 keeps it (it deletes and
// rewrites nothing), so the owner's reads must still return it, without a
// state: gear_catalog_state is one of the four states or absent, never "" and
// never a state borrowed from other gear (ARS-001 section 3; Loom QA 5d16d491,
// GitHub review thread r4762411409). The field is left out of the response
// rather than sent as null: Swagger 2.0 has no null, and a present null fails
// a strict validator against the four-value enum. The owner list, the owner
// get and the container contents share one projection; each is read through
// its real handler on a database that was upgraded from version 12 with the
// legacy row.

type legacyReg struct {
	ID     int64   `json:"usergear_registration_id"`
	GearID int64   `json:"gear_id"`
	Name   string  `json:"gear_name"`
	State  *string `json:"gear_catalog_state"`
	Reason *string `json:"gear_state_reason"`
}

type legacyOrphanWorld struct {
	env               *authzEnv
	a, b              int64
	tokA, tokB        string
	box, tent, orphan int64 // a's container, a's ordinary registration, a's legacy one
	private, bOrphan  int64 // a's registration of a private item, b's legacy one
	declined, waiting int64 // a's registrations of declined and waiting gear
	gone              int64 // a gear ID that has no row
}

func newLegacyOrphanWorld(t *testing.T) *legacyOrphanWorld {
	t.Helper()
	w := &legacyOrphanWorld{gone: 424242}
	w.env = newAuthzEnvPrepared(t, harnessAuth(), func(db *sql.DB) {
		w.prepareV12(t, db)
		runMigrate(t, db) // 12 to 13, the real upgrade over the legacy rows
	})
	e := w.env
	w.tokA, w.tokB = e.Token(w.a, false), e.Token(w.b, false)
	var n int
	if err := e.DB.QueryRow(`SELECT COUNT(*) FROM gear WHERE gearId = ?`, w.gone).Scan(&n); err != nil || n != 0 {
		t.Fatalf("gear %d must not exist after the upgrade: %d, %v", w.gone, n, err)
	}

	// Gear that is hidden from everyone but its owner exists only from 000013
	// on, so the owner's own states are seeded after the upgrade.
	waiting := e.seedVisGear("zz-lo-waiting", 100, w.a, "waiting", 1, nil, 1)
	declined := e.seedVisGear("zz-lo-declined", 100, w.a, "not_approved", 1, "too vague", 1)
	private := e.seedVisGear("zz-lo-private", 100, w.a, "private", 0, nil, 1)
	w.waiting = e.SeedRegistration(w.a, waiting)
	w.declined = e.SeedRegistration(w.a, declined)
	w.private = e.SeedRegistration(w.a, private)
	return w
}

// prepareV12 brings db to schema version 12 and writes the legacy data of two
// owners with foreign keys off, as it was written before they were enforced.
func (w *legacyOrphanWorld) prepareV12(t *testing.T, db *sql.DB) {
	t.Helper()
	driver, err := sqlite3driver.WithInstance(db, &sqlite3driver.Config{})
	if err != nil {
		t.Fatalf("driver init: %v", err)
	}
	m, err := migrate.NewWithDatabaseInstance("file://"+migrationsPath(t), "sqlite3", driver)
	if err != nil {
		t.Fatalf("migrate instance: %v", err)
	}
	if err := m.Migrate(12); err != nil {
		t.Fatalf("migrate to 12: %v", err)
	}
	seedCatalogBase(t, db)

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	// Foreign keys are a per-connection setting: put it back before the
	// connection returns to the pool.
	defer func() {
		if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`); err != nil {
			t.Errorf("restore foreign keys: %v", err)
		}
	}()
	exec := func(q string, args ...any) int64 {
		res, err := conn.ExecContext(ctx, q, args...)
		if err != nil {
			t.Fatalf("seed legacy data: %v\n%s", err, q)
		}
		id, _ := res.LastInsertId()
		return id
	}
	user := func(name string) int64 {
		return exec(`INSERT INTO users (userUsername, userPassword, userName, userEmail, userIsAdmin, userIsExternal) VALUES (?, 'x', ?, ?, 0, 0)`,
			name, name, name+"@example.com")
	}
	w.a, w.b = user("legacy-a"), user("legacy-b")
	boxCategory := exec(`INSERT INTO gear_category (categoryTopCategoryId, categoryName, categoryIsContainer) VALUES (1, 'legacy box', 1)`)
	box := exec(`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (1, ?, 1, 'zz-lo-box', 300)`, boxCategory)
	tent := exec(`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (1, 1, 1, 'zz-lo-tent', 1200)`)
	reg := func(owner, gear int64) int64 {
		return exec(`INSERT INTO user_gear_registrations (gearId, userId) VALUES (?, ?)`, gear, owner)
	}
	w.box, w.tent = reg(w.a, box), reg(w.a, tent)
	w.orphan = reg(w.a, w.gone)
	w.bOrphan = reg(w.b, w.gone+1)
	exec(`INSERT INTO user_container_registration (userContainerId, userGearRegistrationId) VALUES (?, ?)`, w.box, w.tent)
	exec(`INSERT INTO user_container_registration (userContainerId, userGearRegistrationId) VALUES (?, ?)`, w.box, w.orphan)

	var violations int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil || violations != 2 {
		t.Fatalf("the legacy seed should hold two registrations of missing gear, got %d (%v)", violations, err)
	}
}

func expectLegacyState(t *testing.T, where string, got legacyReg, want *string, wantReason *string) {
	t.Helper()
	switch {
	case want == nil && got.State != nil:
		t.Errorf("%s: registration %d reports state %q, want none (key left out)", where, got.ID, *got.State)
	case want != nil && (got.State == nil || *got.State != *want):
		t.Errorf("%s: registration %d reports state %v, want %q", where, got.ID, got.State, *want)
	}
	switch {
	case wantReason == nil && got.Reason != nil:
		t.Errorf("%s: registration %d reports reason %q, want null", where, got.ID, *got.Reason)
	case wantReason != nil && (got.Reason == nil || *got.Reason != *wantReason):
		t.Errorf("%s: registration %d reports reason %v, want %q", where, got.ID, got.Reason, *wantReason)
	}
}

func strp(s string) *string { return &s }

func TestLegacyRegistrationWithoutGear_IsReadWithoutAState(t *testing.T) {
	w := newLegacyOrphanWorld(t)
	e := w.env

	var list struct {
		Items []legacyReg `json:"items"`
	}
	r := e.Do(http.MethodGet, ugList(w.a, ""), w.tokA, nil)
	expectStatus(t, r, http.StatusOK)
	decodeJSON(t, r, &list)
	listed := map[int64]legacyReg{}
	for _, it := range list.Items {
		listed[it.ID] = it
	}

	// Every registration of a is listed: the legacy one is neither dropped nor
	// refused, and the ordinary and hidden-gear ones keep their real states.
	want := map[int64]*string{
		w.box: strp("approved"), w.tent: strp("approved"), w.orphan: nil,
		w.waiting: strp("waiting"), w.declined: strp("not_approved"), w.private: strp("private"),
	}
	if len(list.Items) != len(want) {
		t.Fatalf("owner list has %d registrations, want %d: %+v", len(list.Items), len(want), list.Items)
	}
	for id, state := range want {
		got, ok := listed[id]
		if !ok {
			t.Fatalf("owner list lacks registration %d: %+v", id, list.Items)
		}
		var reason *string
		if id == w.declined {
			reason = strp("too vague")
		}
		expectLegacyState(t, "list", got, state, reason)
	}
	if o := listed[w.orphan]; o.GearID != 0 || o.Name != "" {
		t.Errorf("the legacy registration reports gear %d %q, want the empty gear it has", o.GearID, o.Name)
	}

	// The same registration through get and through its container's contents.
	var one legacyReg
	r = e.Do(http.MethodGet, ugPath(w.orphan, "get"), w.tokA, nil)
	expectStatus(t, r, http.StatusOK)
	decodeJSON(t, r, &one)
	expectLegacyState(t, "get", one, nil, nil)
	if one.ID != w.orphan {
		t.Errorf("get returned registration %d, want %d", one.ID, w.orphan)
	}
	var okOne legacyReg
	r = e.Do(http.MethodGet, ugPath(w.tent, "get"), w.tokA, nil)
	expectStatus(t, r, http.StatusOK)
	decodeJSON(t, r, &okOne)
	expectLegacyState(t, "get (ordinary)", okOne, strp("approved"), nil)

	var contents struct {
		Items []legacyReg `json:"items"`
	}
	r = e.Do(http.MethodGet, ctList(w.box, ""), w.tokA, nil)
	expectStatus(t, r, http.StatusOK)
	decodeJSON(t, r, &contents)
	if len(contents.Items) != 2 {
		t.Fatalf("container holds %d registrations, want 2: %+v", len(contents.Items), contents.Items)
	}
	for _, it := range contents.Items {
		switch it.ID {
		case w.orphan:
			expectLegacyState(t, "contents", it, nil, nil)
		case w.tent:
			expectLegacyState(t, "contents", it, strp("approved"), nil)
		default:
			t.Errorf("container holds unexpected registration %d", it.ID)
		}
	}

	// On the wire, against the generated contract: the legacy registration has
	// no gear_catalog_state key (not "" and not null), every other registration
	// has one of the four states of the Swagger enum, and the property is
	// optional there, so the absence validates.
	contract := userGearStateContract(t)
	var rawOrphan, rawOrdinary map[string]json.RawMessage
	r = e.Do(http.MethodGet, ugPath(w.orphan, "get"), w.tokA, nil)
	decodeJSON(t, r, &rawOrphan)
	if v, ok := rawOrphan["gear_state_reason"]; !ok || string(v) != "null" {
		t.Errorf("gear_state_reason on the legacy registration = %s (present %v), want null as for every registration that is not not_approved", v, ok)
	}
	r = e.Do(http.MethodGet, ugPath(w.tent, "get"), w.tokA, nil)
	decodeJSON(t, r, &rawOrdinary)
	contract.expect(t, "get (ordinary)", rawOrdinary, true)
	contract.expect(t, "get (legacy)", rawOrphan, false)
	for name, path := range map[string]string{"list": ugList(w.a, ""), "contents": ctList(w.box, "")} {
		var page struct {
			Items []map[string]json.RawMessage `json:"items"`
		}
		r = e.Do(http.MethodGet, path, w.tokA, nil)
		expectStatus(t, r, http.StatusOK)
		decodeJSON(t, r, &page)
		for _, item := range page.Items {
			var id int64
			if err := json.Unmarshal(item["usergear_registration_id"], &id); err != nil {
				t.Fatal(err)
			}
			contract.expect(t, name, item, id != w.orphan)
		}
	}

	// Privacy: the other owner's legacy registration is theirs alone, and a's
	// reads show nothing of it.
	r = e.Do(http.MethodGet, ugPath(w.bOrphan, "get"), w.tokA, nil)
	expectStatus(t, r, http.StatusNotFound)
	r = e.Do(http.MethodGet, ugList(w.b, ""), w.tokA, nil)
	expectStatus(t, r, http.StatusForbidden)
	var bList struct {
		Items []legacyReg `json:"items"`
	}
	r = e.Do(http.MethodGet, ugList(w.b, ""), w.tokB, nil)
	expectStatus(t, r, http.StatusOK)
	decodeJSON(t, r, &bList)
	if len(bList.Items) != 1 || bList.Items[0].ID != w.bOrphan {
		t.Fatalf("b's list = %+v, want only b's legacy registration %d", bList.Items, w.bOrphan)
	}
	expectLegacyState(t, "b's list", bList.Items[0], nil, nil)
}

// userGearStateContractT is what the generated Swagger says about
// UserGear.gear_catalog_state: its enum, with nothing requiring it.
type userGearStateContractT struct{ enum []string }

func userGearStateContract(t *testing.T) userGearStateContractT {
	t.Helper()
	var doc struct {
		Definitions map[string]struct {
			Required   []string `json:"required"`
			Properties map[string]struct {
				Type     string   `json:"type"`
				Enum     []string `json:"enum"`
				Nullable *bool    `json:"x-nullable"`
			} `json:"properties"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal([]byte(docs.SwaggerInfo.ReadDoc()), &doc); err != nil {
		t.Fatalf("embedded Swagger: %v", err)
	}
	def, ok := doc.Definitions["models.UserGear"]
	if !ok {
		t.Fatal("embedded Swagger has no models.UserGear")
	}
	prop, ok := def.Properties["gear_catalog_state"]
	if !ok || prop.Type != "string" {
		t.Fatalf("models.UserGear.gear_catalog_state in the embedded Swagger = %+v (present %v), want a string", prop, ok)
	}
	if want := []string{"approved", "private", "waiting", "not_approved"}; !slices.Equal(prop.Enum, want) {
		t.Fatalf("gear_catalog_state enum = %v, want %v", prop.Enum, want)
	}
	if slices.Contains(def.Required, "gear_catalog_state") {
		t.Fatal("gear_catalog_state is required in the Swagger, so a registration without gear cannot omit it")
	}
	if prop.Nullable != nil {
		t.Fatal("gear_catalog_state carries x-nullable: the contract is omission, not null")
	}
	return userGearStateContractT{enum: prop.Enum}
}

// expect checks one registration object against the contract: with gear it
// has a state of the enum; without gear it has no such key.
func (c userGearStateContractT) expect(t *testing.T, where string, obj map[string]json.RawMessage, hasGear bool) {
	t.Helper()
	raw, present := obj["gear_catalog_state"]
	if !hasGear {
		if present {
			t.Errorf("%s: a registration without gear has gear_catalog_state %s, want the key left out", where, raw)
		}
		return
	}
	var state string
	if !present || json.Unmarshal(raw, &state) != nil || !slices.Contains(c.enum, state) {
		t.Errorf("%s: gear_catalog_state = %s (present %v), want one of %v", where, raw, present, c.enum)
	}
}
