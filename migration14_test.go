package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	migrate "github.com/golang-migrate/migrate/v4"
	"go.uber.org/zap"

	"github.com/Sea-Shell/gogear-api/pkg/models"
)

// Migration 000014 (ADR-007, ARS-001 section 2.4, F11): the two fence tables
// of the progress ordering fence. The tests start from the populated version 13
// database of migration13_test.go.

var fenceTables = []string{"loadout_item_tick_fences", "loadout_place_close_fences"}

func loadoutV14DB(t *testing.T) *sql.DB {
	t.Helper()
	db := loadoutV13DB(t)
	migrateTo(t, db, 14)
	return db
}

// schemaOf lists every table, view, trigger and index name of the database.
func schemaOf(t *testing.T, db *sql.DB) []string {
	t.Helper()
	return table(t, db, `SELECT type || ':' || name FROM sqlite_master ORDER BY 1`)
}

func TestMigration14UpgradeAddsTwoEmptyFenceTablesAndChangesNothingElse(t *testing.T) {
	db := loadoutV13DB(t)
	before := snapshot(t, db)
	beforeSchema := schemaOf(t, db)
	beforeFK := table(t, db, `PRAGMA foreign_key_check`)
	beforeRegs := table(t, db, registrationWeights)
	beforeItems := table(t, db, itemWeights)
	beforeTotals := table(t, db, onBackWeightsV12)

	migrateTo(t, db, 14)

	if v := scalar[int](t, db, `SELECT version FROM schema_migrations`); v != 14 {
		t.Fatalf("version = %d, want 14", v)
	}
	if d := scalar[bool](t, db, `SELECT dirty FROM schema_migrations`); d {
		t.Fatal("migration left the database dirty")
	}
	for _, tbl := range fenceTables {
		if n := scalar[int](t, db, `SELECT COUNT(*) FROM `+tbl); n != 0 {
			t.Errorf("%s holds %d rows after the migration, want 0", tbl, n)
		}
		if sqlText := scalar[string](t, db, `SELECT sql FROM sqlite_master WHERE name = ?`, tbl); !strings.Contains(sqlText, "WITHOUT ROWID") {
			t.Errorf("%s is not WITHOUT ROWID: %s", tbl, sqlText)
		}
	}
	if got := table(t, db, `SELECT name, type, "notnull", pk FROM pragma_table_info('loadout_item_tick_fences') ORDER BY cid`); !reflect.DeepEqual(got,
		[]string{"loadoutItemId|INTEGER|1|1", "clientId|TEXT|1|2", "lastSeq|INTEGER|1|0", "lastValue|INTEGER|1|0"}) {
		t.Errorf("loadout_item_tick_fences columns = %v", got)
	}
	if got := table(t, db, `SELECT name, type, "notnull", pk FROM pragma_table_info('loadout_place_close_fences') ORDER BY cid`); !reflect.DeepEqual(got,
		[]string{"placeId|INTEGER|1|1", "clientId|TEXT|1|2", "lastSeq|INTEGER|1|0", "lastValue|INTEGER|1|0"}) {
		t.Errorf("loadout_place_close_fences columns = %v", got)
	}

	// Nothing else changed: the schema gained exactly the two tables, and every
	// row, view and ID sequence reads as before.
	wantSchema := append(append([]string(nil), beforeSchema...), "table:loadout_item_tick_fences", "table:loadout_place_close_fences")
	if got := schemaOf(t, db); !sameSet(got, wantSchema) {
		t.Errorf("schema after = %v\nwant %v", got, wantSchema)
	}
	if after := snapshot(t, db); !reflect.DeepEqual(after, before) {
		for k := range before {
			if !reflect.DeepEqual(after[k], before[k]) {
				t.Errorf("%s changed:\n got %q\nwant %q", k, after[k], before[k])
			}
		}
	}
	if got := table(t, db, registrationWeights); !reflect.DeepEqual(got, beforeRegs) {
		t.Errorf("registration weights changed: %v", got)
	}
	if got := table(t, db, itemWeights); !reflect.DeepEqual(got, beforeItems) {
		t.Errorf("item weights changed: %v", got)
	}
	if got := table(t, db, onBackWeightsV12); !reflect.DeepEqual(got, beforeTotals) {
		t.Errorf("on-back weights changed: %v", got)
	}
	if got := table(t, db, `PRAGMA integrity_check`); !reflect.DeepEqual(got, []string{"ok"}) {
		t.Errorf("integrity_check = %v", got)
	}
	if got := table(t, db, `PRAGMA foreign_key_check`); !reflect.DeepEqual(got, beforeFK) {
		t.Errorf("foreign_key_check = %v, want %v", got, beforeFK)
	}
}

// The CHECKs, the keys and the cascades of both tables. Foreign keys are
// switched on for the connection, as utils.SQLiteDSN does in production.
func TestMigration14FenceTableRules(t *testing.T) {
	db := loadoutV14DB(t)
	mustExec(t, db, `PRAGMA foreign_keys = ON`) // the helper opens one connection, so this holds
	worn := placeID(t, db, 1, "worn")
	const client = "client-aaaaaaaaaaaaaaaa"
	cases := []struct {
		tbl, key string
		target   int64
	}{
		{"loadout_item_tick_fences", "loadoutItemId", 1},
		{"loadout_place_close_fences", "placeId", worn},
	}
	for _, tc := range cases {
		insert := `INSERT INTO ` + tc.tbl + ` (` + tc.key + `, clientId, lastSeq, lastValue) VALUES (?, ?, ?, ?)`
		for _, bad := range []struct {
			name   string
			target int64
			client string
			seq    int64
			value  int
		}{
			{"client id of 15 characters", tc.target, "client-aaaaaaaa", 1, 1},
			{"client id of 65 characters", tc.target, strings.Repeat("a", 65), 1, 1},
			{"sequence 0", tc.target, client, 0, 1},
			{"negative sequence", tc.target, client, -1, 1},
			{"value 2", tc.target, client, 1, 2},
			{"a target that does not exist", 987654, client, 1, 1},
		} {
			if _, err := db.Exec(insert, bad.target, bad.client, bad.seq, bad.value); err == nil {
				t.Errorf("%s: %s accepted", tc.tbl, bad.name)
			}
		}
		for _, ok := range []string{strings.Repeat("a", 16), strings.Repeat("b", 64), client} {
			mustExec(t, db, insert, tc.target, ok, 9007199254740991, 0)
		}
		if _, err := db.Exec(insert, tc.target, client, 2, 1); err == nil {
			t.Errorf("%s: a second row for the same target and client was accepted", tc.tbl)
		}
		if n := scalar[int](t, db, `SELECT COUNT(*) FROM `+tc.tbl); n != 3 {
			t.Errorf("%s holds %d rows, want 3", tc.tbl, n)
		}
	}

	// Cascades: the target's rows go with it.
	mustExec(t, db, `DELETE FROM loadout_items WHERE loadoutItemId = 1`)
	if n := scalar[int](t, db, `SELECT COUNT(*) FROM loadout_item_tick_fences`); n != 0 {
		t.Errorf("item fence rows after the item was deleted = %d, want 0", n)
	}
	mustExec(t, db, `DELETE FROM loadouts WHERE loadoutId = 1`)
	if n := scalar[int](t, db, `SELECT COUNT(*) FROM loadout_place_close_fences`); n != 0 {
		t.Errorf("place fence rows after the loadout was deleted = %d, want 0", n)
	}
}

func TestMigration14DownDropsOnlyTheFenceTablesAndUpRunsAgain(t *testing.T) {
	db := loadoutV13DB(t)
	before := snapshot(t, db)
	beforeSchema := schemaOf(t, db)
	migrateTo(t, db, 14)
	mustExec(t, db, `INSERT INTO loadout_item_tick_fences (loadoutItemId, clientId, lastSeq, lastValue) VALUES (1, 'client-aaaaaaaaaaaaaaaa', 3, 1)`)
	mustExec(t, db, `UPDATE loadout_items SET ticked = 1 WHERE loadoutItemId = 1`)
	ticked := table(t, db, `SELECT loadoutItemId, ticked FROM loadout_items ORDER BY 1`)

	stepMigrate(t, db, migrationsPath(t), func(m *migrate.Migrate) error { return m.Steps(-1) })

	if v := scalar[int](t, db, `SELECT version FROM schema_migrations`); v != 13 {
		t.Fatalf("version after down = %d, want 13", v)
	}
	if d := scalar[bool](t, db, `SELECT dirty FROM schema_migrations`); d {
		t.Fatal("down left the database dirty")
	}
	if got := schemaOf(t, db); !sameSet(got, beforeSchema) {
		t.Errorf("schema after down = %v\nwant the version 13 schema %v", got, beforeSchema)
	}
	// Targets and their values are not touched: only the one change made above differs.
	if got := table(t, db, `SELECT loadoutItemId, ticked FROM loadout_items ORDER BY 1`); !reflect.DeepEqual(got, ticked) {
		t.Errorf("ticks after down = %v, want %v", got, ticked)
	}
	mustExec(t, db, `UPDATE loadout_items SET ticked = 0 WHERE loadoutItemId = 1`)
	if after := snapshot(t, db); !reflect.DeepEqual(after, before) {
		t.Error("the down migration changed data of other tables")
	}

	migrateTo(t, db, 14)
	for _, tbl := range fenceTables {
		if n := scalar[int](t, db, `SELECT COUNT(*) FROM `+tbl); n != 0 {
			t.Errorf("%s holds %d rows after up again, want 0", tbl, n)
		}
	}
}

// BR-038: upgrading a real version 13 database through the application's own
// startup writes the verified pre-migration backup first, and the backup is
// the version 13 database (no fence tables); the upgrade then ends at 14.
func TestMigration14StartupBacksUpVersion13BeforeUpgrading(t *testing.T) {
	t.Setenv(restoreEnv, "")
	file := filepath.Join(t.TempDir(), "gogear.db")
	raw, err := sql.Open("sqlite3", file)
	if err != nil {
		t.Fatal(err)
	}
	stepMigrate(t, raw, migrationsPath(t), func(m *migrate.Migrate) error { return m.Migrate(13) })
	mustExec(t, raw, `INSERT INTO users (userId, userUsername, userPassword, userEmail) VALUES (1, 'a', '', 'a@example.com')`)
	raw.Close()
	cfg := &models.Config{}
	cfg.Database.File = file
	cfg.General.ListenPort = "0"

	reached := false
	listen := func(*gin.Engine) error {
		reached = true
		backups, _ := filepath.Glob(filepath.Join(filepath.Dir(file), "backups", "gogear-*-premigration-schema13-app*.db"))
		if len(backups) != 1 {
			t.Errorf("backups = %v when the listener opened, want one verified schema-13 backup", backups)
			return nil
		}
		bdb, err := sql.Open("sqlite3", "file:"+backups[0]+"?mode=ro")
		if err != nil {
			t.Error(err)
			return nil
		}
		defer bdb.Close()
		if v := scalar[int](t, bdb, `SELECT version FROM schema_migrations`); v != 13 {
			t.Errorf("backup schema = %d, want 13", v)
		}
		if n := scalar[int](t, bdb, `SELECT COUNT(*) FROM sqlite_master WHERE name IN ('loadout_item_tick_fences', 'loadout_place_close_fences')`); n != 0 {
			t.Errorf("the backup holds %d fence tables: it was taken after the migration", n)
		}
		if n := scalar[int](t, bdb, `SELECT COUNT(*) FROM users`); n != 1 {
			t.Errorf("the backup holds %d users, want 1", n)
		}
		return nil
	}
	if err := serve(context.Background(), cfg, zap.NewNop().Sugar(), listen); err != nil {
		t.Fatalf("serve: %v", err)
	}
	if !reached {
		t.Fatal("the listener was never reached")
	}
	if v := schemaVersion(t, file); v != latestMigration(t) || v < 14 {
		t.Errorf("schema = %d after startup, want the latest (>= 14)", v)
	}
}
