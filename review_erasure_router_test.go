package main

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	models "github.com/Sea-Shell/gogear-api/pkg/models"
	utils "github.com/Sea-Shell/gogear-api/pkg/utils"

	gin "github.com/gin-gonic/gin"
	jwt "github.com/golang-jwt/jwt/v5"
	sqlite3 "github.com/mattn/go-sqlite3"
	zap "go.uber.org/zap"
	zapcore "go.uber.org/zap/zapcore"
	observer "go.uber.org/zap/zaptest/observer"
)

// Review decisions against erasure, through the production router.
//
// ADR-005 D-7 and ARS-001 section 4 (milestone D) say a review decision that
// observed a contribution waiting in round r and then finds neither its row
// nor its closure answers 409 when the round ended before the erasure, and 404
// when the round was still alive; a request that observed nothing waiting
// answers 404 on the same state. The per-route tests in pkg/api prove the rule
// on a harness router. This file proves the same composition on the router
// that main serves, newRouter: its middleware chain, its one erasure evidence
// registry, its real JWT middleware and its route table, with the real review,
// contributor, registration, catalog and account-deletion handlers on a
// migrated file database opened with utils.SQLiteDSN (WAL, BEGIN IMMEDIATE),
// in one process, which is the supported operating model of D-7.
//
// Determinism without a production seam. The review handlers' own test seam
// (reviewObserved) belongs to package endpoints and is not reachable from here,
// and no timing loop is used. Instead the database driver is wrapped: a request
// whose context carries a pauseAtBegin is held on entry to its first
// BeginTx, which for a review decision is the BEGIN IMMEDIATE that follows its
// observation read, the exact point the seam stands at. Everything the
// competing operations do is a real request. Requests without the marker are
// never held.

type pauseAtBegin struct {
	reached chan struct{}
	release chan struct{}
}

type pauseKey struct{}

// pausingConn is a go-sqlite3 connection that holds a tagged transaction begin.
type pausingConn struct{ *sqlite3.SQLiteConn }

func (c *pausingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if p, ok := ctx.Value(pauseKey{}).(*pauseAtBegin); ok {
		close(p.reached)
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return c.SQLiteConn.BeginTx(ctx, opts)
}

type pausingDriver struct{ inner sqlite3.SQLiteDriver }

func (d *pausingDriver) Open(dsn string) (driver.Conn, error) {
	c, err := d.inner.Open(dsn)
	if err != nil {
		return nil, err
	}
	return &pausingConn{c.(*sqlite3.SQLiteConn)}, nil
}

const pausingDriverName = "sqlite3_review_erasure_pause"

// reReadHook, when set, is told every table and column a statement reads at
// the moment the statement is prepared (SQLite's authorizer). The archive
// tests use it to prove which tables a route reads and to land a competing
// request at an exact point of another request, without a timing loop.
var reReadHook atomic.Pointer[func(table, column string)]

func init() {
	sql.Register(pausingDriverName, &pausingDriver{inner: sqlite3.SQLiteDriver{ConnectHook: func(c *sqlite3.SQLiteConn) error {
		c.RegisterAuthorizer(func(op int, arg1, arg2, _ string) int {
			if op == sqlite3.SQLITE_READ {
				if h := reReadHook.Load(); h != nil {
					(*h)(arg1, arg2)
				}
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	}}})
}

// reWorld is one newRouter on one file database, with the people of the story:
// A contributes, C, D and E are admins (C holds the decision in flight, D is
// the competing admin, E is the fresh caller), B is another user.
type reWorld struct {
	t      *testing.T
	db     *sql.DB
	router *gin.Engine
	cfg    *models.Config
	logs   *observer.ObservedLogs // everything newRouter's handlers logged
	tok    map[string]string
	id     map[string]int64
	target int64 // approved gear a contribution is merged or replaced into (SQL fixture)
}

func newREWorld(t *testing.T) *reWorld {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := sql.Open(pausingDriverName, utils.SQLiteDSN(filepath.Join(t.TempDir(), "re.db")))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	runMigrate(t, db, migrationsPath(t))

	cfg := &models.Config{
		General: models.General{Hostname: "api.example.com", ListenPort: "8080", LogLevel: "debug"},
		Auth: models.Auth{
			JWTSecret: "re-secret", JWTAudience: "client", JWTAdminAudience: "admin",
			GoogleClientID: "cid", GoogleRedirectURL: "https://api.example.com/cb",
		},
	}
	core, logs := observer.New(zapcore.DebugLevel)
	w := &reWorld{t: t, db: db, cfg: cfg, logs: logs, tok: map[string]string{}, id: map[string]int64{}}
	w.router = newRouter(cfg, db, zap.New(core).Sugar())

	// Fixtures written by SQL: the catalog rows every gear refers to, the users,
	// and one approved gear for merge and replace to name. Everything else is a request.
	for _, q := range []string{
		`INSERT INTO gear_top_category (topCategoryId, topCategoryName, topCategoryIcon) VALUES (1, 'base', 'spark')`,
		`INSERT INTO gear_category (categoryId, categoryTopCategoryId, categoryName) VALUES (1, 1, 'base')`,
		`INSERT INTO manufacture (manufactureId, manufactureName) VALUES (1, 'base')`,
		`INSERT INTO gear (gearTopCategoryId, gearCategoryId, gearManufactureId, gearName, gearWeight) VALUES (1, 1, 1, 're-approved', 500)`,
	} {
		w.exec(q)
	}
	w.target = w.lastID("gear", "gearId")
	for _, u := range []struct {
		name  string
		admin bool
	}{{"A", false}, {"B", false}, {"C", true}, {"D", true}, {"E", true}} {
		a := 0
		if u.admin {
			a = 1
		}
		w.exec(`INSERT INTO users (userUsername, userPassword, userName, userEmail, userIsAdmin, userIsExternal) VALUES (?, 'x', ?, ?, ?, 0)`,
			"re-"+u.name, u.name, "re-"+u.name+"@example.com", a)
		w.id[u.name] = w.lastID("users", "userId")
		aud := cfg.Auth.JWTAudience
		if u.admin {
			aud = cfg.Auth.JWTAdminAudience
		}
		w.tok[u.name] = w.sign(w.id[u.name], aud)
	}
	return w
}

func (w *reWorld) exec(q string, args ...any) {
	w.t.Helper()
	if _, err := w.db.Exec(q, args...); err != nil {
		w.t.Fatalf("%s: %v", q, err)
	}
}

func (w *reWorld) lastID(table, col string) int64 {
	w.t.Helper()
	var id int64
	if err := w.db.QueryRow(fmt.Sprintf(`SELECT MAX(%s) FROM %s`, col, table)).Scan(&id); err != nil {
		w.t.Fatal(err)
	}
	return id
}

func (w *reWorld) sign(user int64, aud string) string {
	w.t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Subject:   fmt.Sprint(user),
		Audience:  jwt.ClaimStrings{aud},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}).SignedString([]byte(w.cfg.Auth.JWTSecret))
	if err != nil {
		w.t.Fatal(err)
	}
	return s
}

// do sends one request through the router and returns the recorded response.
func (w *reWorld) do(ctx context.Context, method, path, who string, body any) *httptest.ResponseRecorder {
	w.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			w.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+w.tok[who])
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

func (w *reWorld) must(rec *httptest.ResponseRecorder, want int) *httptest.ResponseRecorder {
	w.t.Helper()
	if rec.Code != want {
		w.t.Fatalf("status = %d, want %d; body: %s", rec.Code, want, rec.Body.String())
	}
	return rec
}

// contribute is A's waiting contribution, with the registration that goes with it.
func (w *reWorld) contribute(name string) (gearID, registrationID int64) {
	w.t.Helper()
	rec := w.must(w.do(context.Background(), http.MethodPut, "/api/v1/usergear/new-gear", "A", map[string]any{
		"gear_name": name, "new_manufacture_name": "Re" + name, "gear_category_id": 1, "catalog_state": "catalog",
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

func (w *reWorld) review(who, op string, gear int64, body any) *httptest.ResponseRecorder {
	return w.do(context.Background(), http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/%s", gear, op), who, body)
}

// held is a review decision stopped between its observation and its lock.
type held struct {
	w    *reWorld
	p    *pauseAtBegin
	done chan *httptest.ResponseRecorder
}

// hold starts a review decision of who and returns once it has made its
// observation read and stands at the begin of its transaction.
func (w *reWorld) hold(who, op string, gear int64, body any) *held {
	w.t.Helper()
	p := &pauseAtBegin{reached: make(chan struct{}), release: make(chan struct{})}
	h := &held{w: w, p: p, done: make(chan *httptest.ResponseRecorder, 1)}
	ctx := context.WithValue(context.Background(), pauseKey{}, p)
	go func() {
		h.done <- w.do(ctx, http.MethodPost, fmt.Sprintf("/api/v1/contribution/review/%d/%s", gear, op), who, body)
	}()
	select {
	case <-p.reached:
	case <-time.After(10 * time.Second):
		w.t.Fatalf("the %s request for gear %d never reached its transaction", op, gear)
	}
	w.t.Cleanup(func() { // never leave a request parked if the test stops early
		select {
		case <-p.release:
		default:
			close(p.release)
		}
	})
	return h
}

func (h *held) finish() *httptest.ResponseRecorder {
	h.w.t.Helper()
	close(h.p.release)
	select {
	case r := <-h.done:
		return r
	case <-time.After(20 * time.Second):
		h.w.t.Fatalf("the held request never finished")
		return nil
	}
}

// dump is every row of every table, as text, for before-and-after comparison.
func (w *reWorld) dump() map[string]string {
	w.t.Helper()
	names, err := w.db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		w.t.Fatal(err)
	}
	var tables []string
	for names.Next() {
		var n string
		if err := names.Scan(&n); err != nil {
			w.t.Fatal(err)
		}
		tables = append(tables, n)
	}
	names.Close()
	out := map[string]string{}
	for _, tb := range tables {
		rows, err := w.db.Query(`SELECT * FROM "` + tb + `" ORDER BY 1`)
		if err != nil {
			w.t.Fatal(err)
		}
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
			for _, v := range vals {
				sb.WriteString(v.String + "|")
			}
			sb.WriteString("\n")
		}
		rows.Close()
		out[tb] = sb.String()
	}
	return out
}

func (w *reWorld) expectUnchanged(what string, before map[string]string) {
	w.t.Helper()
	after := w.dump()
	for tb, b := range before {
		if after[tb] != b {
			w.t.Errorf("%s changed table %s\nbefore:\n%s\nafter:\n%s", what, tb, b, after[tb])
		}
	}
}

// expectConflict checks the one 409 of the review routes.
func expectReviewConflict(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	var compact bytes.Buffer
	if err := json.Compact(&compact, rec.Body.Bytes()); err != nil {
		t.Errorf("%s: body is not JSON: %s", what, rec.Body.String())
		return
	}
	const want = `{"error":"this contribution is not open for a decision"}`
	if rec.Code != http.StatusConflict || compact.String() != want {
		t.Errorf("%s = %d %s, want 409 %s", what, rec.Code, compact.String(), want)
	}
}

// expectUnknownID checks the answer is exactly the answer for a gear ID that
// never existed.
func (w *reWorld) expectUnknownID(what string, rec *httptest.ResponseRecorder) {
	w.t.Helper()
	unknown := w.review("E", "approve", 987654, nil)
	if unknown.Code != http.StatusNotFound || !strings.Contains(unknown.Body.String(), "Gear not found") {
		w.t.Fatalf("baseline: an unknown ID = %d %s, want 404 Gear not found", unknown.Code, unknown.Body.String())
	}
	if rec.Code != unknown.Code || rec.Body.String() != unknown.Body.String() {
		w.t.Errorf("%s = %d %s, want the unknown-ID answer %d %s", what, rec.Code, rec.Body.String(), unknown.Code, unknown.Body.String())
	}
}

func (w *reWorld) gone(gear int64) {
	w.t.Helper()
	var n int
	if err := w.db.QueryRow(`SELECT (SELECT COUNT(*) FROM gear WHERE gearId = ?) + (SELECT COUNT(*) FROM gear_contribution_closures WHERE sourceGearId = ?)`, gear, gear).Scan(&n); err != nil || n != 0 {
		w.t.Fatalf("fixture: gear %d must leave neither a row nor a closure (rows %d, err %v)", gear, n, err)
	}
}

func (w *reWorld) deleteAccountOfA() {
	w.t.Helper()
	w.must(w.do(context.Background(), http.MethodDelete, fmt.Sprintf("/api/v1/users/%d/delete", w.id["A"]), "A", nil), http.StatusOK)
}

// A decision in flight and a fresh decision on the same final state, through newRouter.
//
// In every case X is A's contribution waiting in round 1, and the decision of
// admin C is held after its observation of "waiting in round 1". The competing
// operations are real requests. Then X is gone: no row and no closure. The same
// state is put to two callers: the held request, which saw the round alive, and
// a fresh request of admin E, which saw nothing. The fresh request is sent
// while the held one is still parked and again after it has finished, so its
// answer cannot depend on the held request's slot.
func TestNewRouter_ReviewInFlightAndFreshOnTheSameErasedContribution(t *testing.T) {
	type tc struct {
		name string
		op   string // the decision held
		body func(w *reWorld) any
		// competing runs while the decision is held and ends with X erased.
		competing func(w *reWorld, x, reg int64)
		// want is the answer of the held request: 409 when the round ended
		// before the erasure, 404 when the contribution was erased alive.
		want int
	}
	cases := []tc{
		{"T-D7 erased while waiting: the round was alive", "approve", nil,
			func(w *reWorld, x, reg int64) { w.deleteAccountOfA() }, http.StatusNotFound},
		{"T-D21 an edit by the contributor, then the account deleted", "approve", nil,
			func(w *reWorld, x, reg int64) {
				w.must(w.do(context.Background(), http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/update", x), "A", map[string]any{"gear_name": "re-x-edited"}), http.StatusOK)
				w.deleteAccountOfA()
			}, http.StatusNotFound},
		{"T-D17 declined by another admin, then the account deleted", "approve", nil,
			func(w *reWorld, x, reg int64) {
				w.must(w.review("D", "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
				w.deleteAccountOfA()
			}, http.StatusConflict},
		{"T-D15 merged by another admin, then the account deleted", "approve", nil,
			func(w *reWorld, x, reg int64) {
				w.must(w.review("D", "merge", x, map[string]any{"gear_id": w.target}), http.StatusOK)
				w.deleteAccountOfA()
			}, http.StatusConflict},
		{"T-D16 replaced by the contributor, then the account deleted", "decline", func(*reWorld) any { return map[string]any{"reason": "late"} },
			func(w *reWorld, x, reg int64) {
				w.must(w.do(context.Background(), http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/replace", x), "A", map[string]any{"gear_id": w.target}), http.StatusOK)
				w.deleteAccountOfA()
			}, http.StatusConflict},
		{"T-D18 declined, resubmitted, then the account deleted", "merge", func(w *reWorld) any { return map[string]any{"gear_id": w.target} },
			func(w *reWorld, x, reg int64) {
				w.must(w.review("D", "decline", x, map[string]any{"reason": "no"}), http.StatusOK)
				w.must(w.do(context.Background(), http.MethodPost, fmt.Sprintf("/api/v1/contribution/%d/submit", x), "A", nil), http.StatusOK)
				w.deleteAccountOfA()
			}, http.StatusConflict},
		{"T-D19 approved, registration deleted, then the admin's catalog delete", "approve", nil,
			func(w *reWorld, x, reg int64) {
				w.must(w.review("D", "approve", x, nil), http.StatusOK)
				w.must(w.do(context.Background(), http.MethodDelete, fmt.Sprintf("/api/v1/usergear/registration/%d/delete", reg), "A", nil), http.StatusOK)
				w.must(w.do(context.Background(), http.MethodDelete, fmt.Sprintf("/api/v1/gear/%d/delete", x), "D", nil), http.StatusOK)
			}, http.StatusConflict},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newREWorld(t)
			x, reg := w.contribute("re-x")
			var body any
			if c.body != nil {
				body = c.body(w)
			}

			inFlight := w.hold("C", c.op, x, body)
			c.competing(w, x, reg)
			w.gone(x)
			before := w.dump()

			// A fresh decision on the same state, while the other is still held.
			w.expectUnknownID("a fresh approve while the other is held", w.review("E", "approve", x, nil))

			got := inFlight.finish()
			if c.want == http.StatusConflict {
				expectReviewConflict(t, "the held "+c.op, got)
			} else {
				w.expectUnknownID("the held "+c.op, got)
			}
			// Neither request wrote anything.
			w.expectUnchanged("the two decisions", before)

			// And again after the held request has gone: a fresh request is still the unknown ID.
			w.expectUnknownID("a fresh approve afterwards", w.review("E", "approve", x, nil))
			w.expectUnknownID("a fresh decline afterwards", w.review("E", "decline", x, map[string]any{"reason": "x"}))
			w.expectUnchanged("the fresh decisions", before)
		})
	}
}

// A decision whose competitor rolled back is not a race it lost: the evidence
// the deleting request captured must not turn a later deletion into a false 409.
// Through newRouter, with the real account deletion failing at its last
// statement by a database trigger, so it rolls back after capturing.
func TestNewRouter_RolledBackErasureCausesNoFalse409(t *testing.T) {
	w := newREWorld(t)
	x, _ := w.contribute("re-rollback")
	inFlight := w.hold("C", "approve", x, nil)

	w.exec(fmt.Sprintf(`CREATE TRIGGER re_fault BEFORE DELETE ON users WHEN OLD.userId = %d BEGIN SELECT RAISE(ABORT, 're fault'); END`, w.id["A"]))
	rec := w.do(context.Background(), http.MethodDelete, fmt.Sprintf("/api/v1/users/%d/delete", w.id["A"]), "A", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("faulted account deletion = %d %s, want 500", rec.Code, rec.Body.String())
	}
	w.exec(`DROP TRIGGER re_fault`)
	w.deleteAccountOfA() // now it commits, with the round still waiting: 404, never 409
	w.gone(x)

	w.expectUnknownID("the held approve after a rolled-back and then a committed erasure", inFlight.finish())
}
