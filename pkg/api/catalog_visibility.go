package endpoints

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
)

// Gear and maker visibility (OC-002, ADR-005 D-2). One rule, built here and
// nowhere else: gear is visible to a user if it is approved, or if that user
// created it and it is not approved; a maker is visible if it is approved or
// the user created it. Being an admin changes nothing. Every operation that
// returns gear or makers, or accepts a gear or maker ID, goes through these
// functions, so a route that forgets the rule is a missing call, not a second
// copy of the rule that drifted. The route-table test (catalog_visibility_test.go)
// lists every registered route and fails on one that is not classified.
//
// Scope of this file: the ordinary catalog, maker, registration, loadout and
// public-view reads and the references they accept. Review, contribution,
// erasure and account-deletion routes are not here.

// gearVisibleSQL returns the SQL condition that holds when the gear row aliased
// alias is visible to caller, and its argument. alias is a table name or alias
// written by this package, never request text.
func gearVisibleSQL(alias string, caller int64) (string, []any) {
	return "(" + alias + ".gearCatalogState = 'approved' OR (" +
		alias + ".gearCreatorUserId = ? AND " + alias + ".gearCatalogState <> 'approved'))", []any{caller}
}

// gearApprovedSQL is the public rule: no caller, so approved gear only
// (OC-002 G-5). It is also the rule for the admin catalog routes that change
// or delete gear by ID: creating, changing and sending unapproved gear go
// through the owner's routes, never through the admin catalog routes, even for
// an admin's own gear (ADR-005 D-1, BR-037 AC-8).
func gearApprovedSQL(alias string) string {
	return alias + ".gearCatalogState = 'approved'"
}

// makerApprovedSQL is gearApprovedSQL for makers.
func makerApprovedSQL(alias string) string {
	return alias + ".manufactureState = 'approved'"
}

// makerVisibleSQL is gearVisibleSQL for the maker row aliased alias.
func makerVisibleSQL(alias string, caller int64) (string, []any) {
	return "(" + alias + ".manufactureState = 'approved' OR " + alias + ".manufactureCreatorUserId = ?)", []any{caller}
}

// gearVisibleTo reports whether gearID exists and is visible to caller. A
// missing and a hidden gear both give false, so a caller cannot tell them
// apart (OC-002 G-2, G-3).
func gearVisibleTo(ctx context.Context, q sqlRunner, gearID, caller int64) (bool, error) {
	cond, args := gearVisibleSQL("g", caller)
	var ok bool
	err := q.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM gear g WHERE g.gearId = ? AND `+cond+`)`, append([]any{gearID}, args...)...).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("check gear visibility: %w", err)
	}
	return ok, nil
}

// makerVisibleTo reports whether makerID exists and is visible to caller
// (approved, or the caller's own pending maker). A missing and a hidden maker
// both give false.
func makerVisibleTo(ctx context.Context, q sqlRunner, makerID, caller int64) (bool, error) {
	cond, args := makerVisibleSQL("m", caller)
	var ok bool
	err := q.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM manufacture m WHERE m.manufactureId = ? AND `+cond+`)`, append([]any{makerID}, args...)...).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("check maker visibility: %w", err)
	}
	return ok, nil
}

// makerApproved reports whether makerID exists and is approved. An admin
// catalog write names a maker only if it is approved: approved gear that named
// a pending maker would publish the maker's name (OC-002 G-3). A missing and a
// pending maker both give false.
func makerApproved(ctx context.Context, q sqlRunner, makerID int64) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM manufacture m WHERE m.manufactureId = ? AND `+makerApprovedSQL("m")+`)`, makerID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("check maker state: %w", err)
	}
	return ok, nil
}

// readSnapshot runs fn against one read snapshot of the database, so a list's
// count and its page describe the same state even when an approval commits
// between them (OC-002 G-4, "each read shows X either fully or not at all").
//
// db.BeginTx is not used: utils.SQLiteDSN makes every transaction BEGIN
// IMMEDIATE, which would take the write lock for a read. A plain deferred BEGIN
// on one connection starts a WAL read transaction at its first read, and the
// transaction ends with ROLLBACK because nothing is written. A connection whose
// ROLLBACK fails is dropped from the pool rather than returned with the
// transaction still open.
func readSnapshot(ctx context.Context, db *sql.DB, fn func(q sqlRunner) error) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("get read connection: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		return fmt.Errorf("begin read snapshot: %w", err)
	}
	defer func() {
		// The request context may already be cancelled; the snapshot must
		// still end.
		if _, rerr := conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK"); rerr != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			if err == nil {
				err = fmt.Errorf("end read snapshot: %w", rerr)
			}
		}
	}()
	return fn(conn)
}
