package endpoints

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	models "github.com/Sea-Shell/gogear-api/pkg/models"

	gin "github.com/gin-gonic/gin"
	zap "go.uber.org/zap"
)

// RequireAdmin refuses the request with 403 unless the real JWT middleware
// marked the caller as admin (user_is_admin). It runs before the handler, so a
// handler behind it never sees a non-admin and cannot forget the check.
func RequireAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		if isAdmin, _ := c.Get("user_is_admin"); isAdmin != true {
			if logger, ok := c.Get("logger"); ok {
				if l, ok := logger.(*zap.SugaredLogger); ok {
					l.Warnw("catalog change refused: admin privileges required", "method", c.Request.Method, "route", c.FullPath())
				}
			}
			c.AbortWithStatusJSON(http.StatusForbidden, models.Error{Error: "admin privileges required"})
			return
		}
		c.Next()
	}
}

// RegisterCatalogRoutes wires the gear, manufacture, top category and category
// endpoints onto the given group (normally /api/v1, behind the JWT middleware).
// Reads are open to every authenticated user; create, update, archive and
// delete go through RequireAdmin (BR-001). The delete routes of makers,
// sub-categories and top categories stay registered but never delete: they
// refuse, and the archive routes retire an entry instead (ADR-005 D-8).
// main and the authorization tests share this.
func RegisterCatalogRoutes(v1 *gin.RouterGroup) {
	gear := v1.Group("/gear")
	gear.GET("/list", ListGear)
	gear.GET("/search", SearchGear)
	gear.GET("/:gear/get", GetGear)
	gearAdmin := gear.Group("", RequireAdmin())
	gearAdmin.POST("/:gear/update", UpdateGear)
	gearAdmin.DELETE("/:gear/delete", DeleteGear)
	gearAdmin.PUT("/insert", InsertGear)

	top := v1.Group("/topCategory")
	top.GET("/list", ListTopCategory)
	top.GET("/:topCategory/get", GetTopCategory)
	topAdmin := top.Group("", RequireAdmin())
	topAdmin.POST("/:topCategory/update", UpdateTopCategory)
	topAdmin.DELETE("/:topCategory/delete", DeleteTopCategory)
	topAdmin.POST("/:topCategory/archive", ArchiveTopCategory)
	topAdmin.PUT("/insert", InsertTopCategory)

	cat := v1.Group("/category")
	cat.GET("/list", ListCategory)
	cat.GET("/:category/get", GetCategory)
	catAdmin := cat.Group("", RequireAdmin())
	catAdmin.POST("/:category/update", UpdateCategory)
	catAdmin.DELETE("/:category/delete", DeleteCategory)
	catAdmin.POST("/:category/archive", ArchiveCategory)
	catAdmin.PUT("/insert", InsertCategory)

	man := v1.Group("/manufacture")
	man.GET("/list", ListManufacture)
	man.GET("/:manufacture/get", GetManufacture)
	manAdmin := man.Group("", RequireAdmin())
	manAdmin.POST("/:manufacture/update", UpdateManufacture)
	manAdmin.DELETE("/:manufacture/delete", DeleteManufature)
	manAdmin.POST("/:manufacture/archive", ArchiveManufacture)
	manAdmin.PUT("/insert", InsertManufacture)
}

// catalogUpdate is one explicit partial UPDATE of a catalog row. The target is
// always the path ID; the body can never name it (BR-017). Only the columns in
// set are written.
type catalogUpdate struct {
	table, idColumn string
	set             []string // column names
	values          []any
	// refsApproved, when set, runs after the target, body ID and field checks
	// and before the write. False means the request names a record that is not
	// approved catalog data, which is answered as an unknown reference
	// (OC-002 G-3).
	refsApproved func(ctx context.Context, q sqlRunner) (bool, error)
	// assignable, when set, runs after refsApproved and before the write. It
	// answers 400 for a named sub-category or top category that does not
	// exist and 409 for an archived one that the write newly assigns (ADR-005
	// D-8). A trigger refusal at the write itself gets the same 409.
	assignable func(ctx context.Context, q sqlRunner) error
}

// catalogRowApproved is the condition on the target row of an admin catalog
// update or gear delete by ID (ADR-005 D-2): gear and makers that are not approved
// are answered 404, exactly as for an unknown ID (OC-002 G-1), the admin's own
// included, because they are not catalog data (BR-037 AC-8). Categories and
// top categories have no such state.
func catalogRowApproved(table string) string {
	switch table {
	case "gear":
		return gearApprovedSQL("gear")
	case "manufacture":
		return makerApprovedSQL("manufacture")
	}
	return "1 = 1"
}

func (u *catalogUpdate) add(column string, value any) {
	u.set = append(u.set, column+" = ?")
	u.values = append(u.values, value)
}

// readCatalogBody reads the request body and decodes it into dst. On failure
// it writes the response and returns false.
func readCatalogBody(c *gin.Context, dst any) bool {
	log := c.MustGet("logger").(*zap.SugaredLogger)
	data, err := io.ReadAll(c.Request.Body)
	if err != nil {
		log.Error(err.Error())
		c.JSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		return false
	}
	if err := json.Unmarshal(data, dst); err != nil {
		c.JSON(http.StatusBadRequest, models.Error{Error: "invalid JSON body: " + err.Error()})
		return false
	}
	return true
}

var errInvalidReference = errors.New("a referenced record does not exist")

// catalogInsertFailed answers a failed catalog insert: 400 when a referenced
// record (top category, category, manufacturer) does not exist, else 500.
func catalogInsertFailed(c *gin.Context, log *zap.SugaredLogger, err error) {
	if respondArchivedAssignmentViolation(c, err) {
		return
	}
	if isForeignKeyViolation(err) {
		c.JSON(http.StatusBadRequest, models.Error{Error: errInvalidReference.Error()})
		return
	}
	c.JSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
	log.Error(err.Error())
}

// catalogID parses the path parameter as a positive ID, or answers 400.
func catalogID(c *gin.Context, param string) (int64, bool) {
	id, err := strconv.ParseInt(c.Param(param), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, models.Error{Error: "invalid " + param + " ID"})
		return 0, false
	}
	return id, true
}

// apply runs the update and answers: 404 when no row has the path ID (checked
// first, as for every other resource), then 400 when the body ID conflicts
// with the path or the body names no field, 500 on database errors, else 200.
//
// The target check, the reference checks (including the stored references
// that decide what is "newly assigned", ADR-005 D-8) and the write run in one
// BEGIN IMMEDIATE transaction. A concurrent archive, reference change or
// delete therefore cannot land between the stored-reference read and the
// write: an unchanged reference is judged against the state it is written
// over, and a changed one against the archive flags it is written under. The
// archive triggers of 000013 stay as the second guard for writers that do
// not use this path.
func (u *catalogUpdate) apply(c *gin.Context, id int64, bodyID *int64) {
	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)

	approved := catalogRowApproved(u.table)
	ctx := c.Request.Context()
	err := inTx(ctx, db, func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM %s WHERE %s = ? AND %s)", u.table, u.idColumn, approved), id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errCatalogNotFound
		}

		// Provisional default P-2 (BR-017 AC-2): a body ID that differs from the
		// path is refused; a matching or absent one has no effect of its own.
		if bodyID != nil && *bodyID != id {
			return badRequest("ID in body does not match ID in path")
		}
		if len(u.set) == 0 {
			return badRequest("no updatable fields in request body")
		}
		if u.refsApproved != nil {
			ok, err := u.refsApproved(ctx, tx)
			if err != nil {
				return err
			}
			if !ok {
				return errInvalidReferenceOp
			}
		}
		if u.assignable != nil {
			if err := u.assignable(ctx, tx); err != nil {
				return err
			}
		}
		query := fmt.Sprintf("UPDATE %s SET %s WHERE %s = ? AND %s", u.table, strings.Join(u.set, ", "), u.idColumn, approved)
		res, err := tx.ExecContext(ctx, query, append(u.values, id)...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return errCatalogNotFound
		}
		return nil
	})
	switch {
	case err == nil:
		c.JSON(http.StatusOK, map[string]string{"status": "success"})
	case respondArchivedAssignmentViolation(c, err):
	case isForeignKeyViolation(err):
		c.JSON(http.StatusBadRequest, models.Error{Error: errInvalidReference.Error()})
	default:
		if errors.As(err, new(*opError)) {
			respondCatalogRefusal(c, err)
			return
		}
		log.Error(err.Error())
		c.JSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
	}
}

// deleteCatalogRow deletes the approved gear in the path in a transaction and
// reports its name. It is for gear only: makers, sub-categories and top
// categories are archived, never deleted (ADR-005 D-8). It reads only the
// name, so NULL in other columns cannot break it, and answers 404 when no
// approved gear has the ID (hidden gear is not found, as for an unknown ID).
func deleteCatalogRow(c *gin.Context) {
	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)

	id, ok := catalogID(c, "gear")
	if !ok {
		return
	}

	fail := func(err error) {
		log.Error(err.Error())
		c.JSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
	}

	tx, err := db.Begin()
	if err != nil {
		fail(err)
		return
	}
	defer tx.Rollback()

	approved := catalogRowApproved("gear")
	var name string
	err = tx.QueryRow("SELECT gearName FROM gear WHERE gearId = ? AND "+approved, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		c.JSON(http.StatusNotFound, models.Error{Error: "not found"})
		return
	}
	if err != nil {
		fail(err)
		return
	}
	// Deleting gear erases the proof of how a review round ended: capture it
	// for the review decisions in flight before this transaction writes
	// (ADR-005 D-7).
	if err := erasureRegistryOf(c).captureGearDeletion(c.Request.Context(), tx, id); err != nil {
		fail(err)
		return
	}
	res, err := tx.Exec("DELETE FROM gear WHERE gearId = ? AND "+approved, id)
	if isForeignKeyViolation(err) {
		// Gear is referenced by registrations and loadout items without ON
		// DELETE CASCADE: the row stays, and the admin is told why.
		c.JSON(http.StatusConflict, models.Error{Error: fmt.Sprintf("Gear with ID %d is still referenced by other records and cannot be deleted", id)})
		return
	}
	if err != nil {
		fail(err)
		return
	}
	if n, err := res.RowsAffected(); err != nil {
		fail(err)
		return
	} else if n == 0 {
		c.JSON(http.StatusNotFound, models.Error{Error: "not found"})
		return
	}
	if err := tx.Commit(); err != nil {
		fail(err)
		return
	}

	msg := fmt.Sprintf("success! Gear with ID %d and name %s was deleted", id, name)
	log.Info(msg)
	c.JSON(http.StatusOK, map[string]string{"status": msg})
}
