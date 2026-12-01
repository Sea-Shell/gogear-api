package endpoints

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	models "github.com/Sea-Shell/gogear-api/pkg/models"

	gin "github.com/gin-gonic/gin"
	sqlite3 "github.com/mattn/go-sqlite3"
	zap "go.uber.org/zap"
)

// Archive of shared makers, sub-categories and top categories (ADR-005 D-8,
// BR-001 AC-9, OC-002 G-6). An archived entry keeps every reference to it and
// stays readable by ID; it is left out of the lists that clients choose from
// and cannot be newly assigned. Nothing clears the flag, and nothing here
// reads gear: neither the archive route nor the delete refusal looks at what
// refers to the entry, so no hidden reference can change their status or body
// (OC-002 G-6 holds by construction).

var (
	// errCatalogNotFound is the 404 of the admin catalog routes: an unknown ID,
	// or a maker that is not approved (ADR-005 D-2).
	errCatalogNotFound = &opError{http.StatusNotFound, "not found"}

	// errArchivedAssignment is the one 409 for a write that would newly assign
	// an archived maker, sub-category or top category (or a sub-category whose
	// top category is archived). One body for all three types, because the
	// database guard cannot tell which one fired.
	errArchivedAssignment = &opError{http.StatusConflict, "an archived maker or category cannot be newly assigned"}

	// errInvalidReferenceOp is the 400 for a write that names a sub-category or
	// top category that does not exist; it comes before the archive check, so
	// the answer does not depend on which guard would fire first.
	errInvalidReferenceOp = &opError{http.StatusBadRequest, errInvalidReference.Error()}

	// taxonomyDeleteRefused is the fixed body of the delete routes (ADR-005
	// D-8): the same for every known entry, whatever refers to it.
	taxonomyDeleteRefused = models.Error{Error: "makers, categories and top categories cannot be deleted; archive them instead"}
)

// archiveTriggerMessage is the message of the 000013 archive triggers.
const archiveTriggerMessage = "archived catalog entry cannot be newly assigned"

// archivable describes one of the three archivable tables. Its fields are
// constants of this package, never request text.
type archivable struct {
	table, idColumn, archivedColumn string
	param                           string // path parameter
	approvedOnly                    bool   // makers: a pending maker is not shared catalog data
}

var (
	archivableMaker       = archivable{"manufacture", "manufactureId", "manufactureArchived", "manufacture", true}
	archivableCategory    = archivable{"gear_category", "categoryId", "categoryArchived", "category", false}
	archivableTopCategory = archivable{"gear_top_category", "topCategoryId", "topCategoryArchived", "topCategory", false}
)

// existsSQL is the existence check of the target of an admin route: the row
// exists and, for a maker, is approved. It reads only that row.
func (a archivable) existsSQL() string {
	cond := "1 = 1"
	if a.approvedOnly {
		cond = makerApprovedSQL(a.table)
	}
	return fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM %s WHERE %s = ? AND %s)", a.table, a.idColumn, cond)
}

// archiveHandler sets the archive flag of the entry in the path (BR-001 AC-9).
// Unknown ID or pending maker: 404. Otherwise 200 with a fixed body, also when
// the entry is already archived. It reads and writes only the target row, in
// one transaction.
func archiveHandler(a archivable) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Content-Type", "application/json")
		log := c.MustGet("logger").(*zap.SugaredLogger)
		db := c.MustGet("db").(*sql.DB)

		id, ok := catalogID(c, a.param)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		err := inTx(ctx, db, func(tx *sql.Tx) error {
			var exists bool
			if err := tx.QueryRowContext(ctx, a.existsSQL(), id).Scan(&exists); err != nil {
				return fmt.Errorf("check %s: %w", a.table, err)
			}
			if !exists {
				return errCatalogNotFound
			}
			if _, err := tx.ExecContext(ctx,
				fmt.Sprintf("UPDATE %s SET %s = 1 WHERE %s = ?", a.table, a.archivedColumn, a.idColumn), id); err != nil {
				return fmt.Errorf("archive %s: %w", a.table, err)
			}
			return nil
		})
		if err != nil {
			respondCatalogRefusal(c, err)
			return
		}
		log.Infow("catalog entry archived", "table", a.table, "id", id)
		c.JSON(http.StatusOK, models.Status{Status: "success"})
	}
}

// deleteRefusedHandler is the delete route of an archivable type. It never
// deletes: an unknown ID or pending maker is 404, every other entry is the one
// fixed 409 and nothing changes. Like the archive route it never reads gear or
// counts references (OC-002 G-6, "a legacy delete request").
func deleteRefusedHandler(a archivable) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Content-Type", "application/json")
		log := c.MustGet("logger").(*zap.SugaredLogger)
		db := c.MustGet("db").(*sql.DB)

		id, ok := catalogID(c, a.param)
		if !ok {
			return
		}
		var exists bool
		if err := db.QueryRowContext(c.Request.Context(), a.existsSQL(), id).Scan(&exists); err != nil {
			respondInternal(c, log, "check "+a.table, err)
			return
		}
		if !exists {
			c.JSON(errCatalogNotFound.status, models.Error{Error: errCatalogNotFound.msg})
			return
		}
		log.Warnw("catalog delete refused: archive instead", "table", a.table, "id", id)
		c.JSON(http.StatusConflict, taxonomyDeleteRefused)
	}
}

// catalogReferences are the maker, sub-category and top category a write
// stores on a gear row, or the stored ones. A nil reference is not part of the
// write. A sub-category creation or change uses only topCategory.
type catalogReferences struct {
	maker, category, topCategory *int64
}

// changedFrom returns the references of a that a write would newly assign:
// those whose value differs from the stored one. With no stored row (a
// create) every reference is new. A reference the write does not name stays
// nil, and an unchanged one is dropped, so keeping an archived entry is never
// a new assignment.
func (a catalogReferences) changedFrom(stored *catalogReferences) catalogReferences {
	if stored == nil {
		return a
	}
	diff := func(assigned, current *int64) *int64 {
		if assigned == nil || (current != nil && *assigned == *current) {
			return nil
		}
		return assigned
	}
	return catalogReferences{
		maker:       diff(a.maker, stored.maker),
		category:    diff(a.category, stored.category),
		topCategory: diff(a.topCategory, stored.topCategory),
	}
}

// storedGearReferences reads the maker, sub-category and top category stored
// on a gear row. A missing row is sql.ErrNoRows.
func storedGearReferences(ctx context.Context, q sqlRunner, gearID int64) (catalogReferences, error) {
	var maker, category, top int64
	if err := q.QueryRowContext(ctx,
		`SELECT gearManufactureId, gearCategoryId, gearTopCategoryId FROM gear WHERE gearId = ?`, gearID).
		Scan(&maker, &category, &top); err != nil {
		return catalogReferences{}, fmt.Errorf("read stored gear references: %w", err)
	}
	return catalogReferences{maker: &maker, category: &category, topCategory: &top}, nil
}

// requireExistingTaxonomy answers errInvalidReferenceOp (400) when a named
// sub-category or top category does not exist. Admin writes call it before the
// archive check, so a missing reference keeps its 400 whether the foreign key
// or the archive trigger would have fired first. Makers are checked by their
// own callers (makerApproved).
func requireExistingTaxonomy(ctx context.Context, q sqlRunner, refs catalogReferences) error {
	for _, r := range []struct {
		id    *int64
		query string
	}{
		{refs.category, `SELECT EXISTS(SELECT 1 FROM gear_category WHERE categoryId = ?)`},
		{refs.topCategory, `SELECT EXISTS(SELECT 1 FROM gear_top_category WHERE topCategoryId = ?)`},
	} {
		if r.id == nil {
			continue
		}
		var exists bool
		if err := q.QueryRowContext(ctx, r.query, *r.id).Scan(&exists); err != nil {
			return fmt.Errorf("check reference: %w", err)
		}
		if !exists {
			return errInvalidReferenceOp
		}
	}
	return nil
}

// refuseArchivedAssignment is the API half of the D-8 assignment rule. refs
// holds only the references the write newly assigns (see changedFrom). A
// newly assigned maker or top category must not be archived, and a newly
// assigned sub-category must be neither archived nor under an archived top
// category. A missing row is not archived: the callers' own checks and the
// foreign keys answer it. The 000013 triggers repeat this rule.
func refuseArchivedAssignment(ctx context.Context, q sqlRunner, refs catalogReferences) error {
	for _, r := range []struct {
		id    *int64
		query string
	}{
		{refs.maker, `SELECT EXISTS(SELECT 1 FROM manufacture WHERE manufactureId = ? AND manufactureArchived = 1)`},
		{refs.topCategory, `SELECT EXISTS(SELECT 1 FROM gear_top_category WHERE topCategoryId = ? AND topCategoryArchived = 1)`},
		{refs.category, `SELECT EXISTS(SELECT 1 FROM gear_category c WHERE c.categoryId = ?
		   AND (c.categoryArchived = 1
		        OR EXISTS (SELECT 1 FROM gear_top_category t WHERE t.topCategoryId = c.categoryTopCategoryId AND t.topCategoryArchived = 1)))`},
	} {
		if r.id == nil {
			continue
		}
		var archived bool
		if err := q.QueryRowContext(ctx, r.query, *r.id).Scan(&archived); err != nil {
			return fmt.Errorf("check archived reference: %w", err)
		}
		if archived {
			return errArchivedAssignment
		}
	}
	return nil
}

// isArchivedAssignmentViolation reports the refusal of a 000013 archive
// trigger: the database repeated the rule because a write path missed the API
// check or an archive committed between the check and the write.
func isArchivedAssignmentViolation(err error) bool {
	var se sqlite3.Error
	return errors.As(err, &se) && se.ExtendedCode == sqlite3.ErrConstraintTrigger &&
		strings.Contains(se.Error(), archiveTriggerMessage)
}

// respondArchivedAssignmentViolation answers a trigger refusal with the same
// 409 as the API check and logs it, because it means a path missed the check
// or lost a race (ARS-001 section 1). It reports whether err was one.
func respondArchivedAssignmentViolation(c *gin.Context, err error) bool {
	if !isArchivedAssignmentViolation(err) {
		return false
	}
	c.MustGet("logger").(*zap.SugaredLogger).Warnw(
		"archived catalog entry refused by the database guard", "method", c.Request.Method, "route", c.FullPath(), "error", err.Error())
	c.JSON(errArchivedAssignment.status, models.Error{Error: errArchivedAssignment.msg})
	return true
}

// respondCatalogRefusal answers an error of an admin catalog write that is not
// run through inTx: a refusal keeps its status, anything else is a logged 500.
func respondCatalogRefusal(c *gin.Context, err error) {
	var oe *opError
	if errors.As(err, &oe) {
		c.JSON(oe.status, models.Error{Error: oe.msg})
		return
	}
	c.MustGet("logger").(*zap.SugaredLogger).Error(err.Error())
	c.JSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
}
