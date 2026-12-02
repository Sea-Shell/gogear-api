package endpoints

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"

	models "github.com/Sea-Shell/gogear-api/pkg/models"
	utils "github.com/Sea-Shell/gogear-api/pkg/utils"

	gin "github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	zap "go.uber.org/zap"
)

// @Summary		Get manufacture by ID
// @Description	Get manufacture spessific to ID
// @Security		BearerAuth
// @Tags			Manufacture
// @Accept			json
// @Produce		json
// @Param			manufacture	path		int					true	"Unique ID of manufacture you want to get"
// @Success		200			{object}	models.Manufacture	"desc"
// @Failure		default		{object}	models.Error
// @Router			/api/v1/manufacture/{manufacture}/get [get]
func GetManufacture(c *gin.Context) {
	c.Header("Content-Type", "application/json")

	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)
	function := "manufacture"

	manufacture := c.Param(function)

	var paramManufacturer models.Manufacture
	fields := utils.GetDBFieldNames(reflect.TypeOf(paramManufacturer))

	// A maker the caller cannot see is read as no row: the same response as an
	// unknown ID (OC-002 G-2).
	visible, visibleArgs := makerVisibleSQL("manufacture", c.MustGet("user_id_int64").(int64))
	baseQuery := fmt.Sprintf("SELECT %s FROM manufacture WHERE manufactureID = ? AND %s LIMIT 1", strings.Join(fields, ", "), visible)

	row := db.QueryRow(baseQuery, append([]any{manufacture}, visibleArgs...)...)

	dest, err := utils.GetScanFields(paramManufacturer)
	if err != nil {
		log.Errorf("Error getting destination arguments: %#v", err)
		c.IndentedJSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		return
	}

	err = row.Scan(dest...)
	if err != nil {
		if err == sql.ErrNoRows {
			log.Errorf("gear with id: %v not found", manufacture)
			c.IndentedJSON(http.StatusNotFound, map[string]string{"gearId": manufacture, "error": "No results"})
			return
		}
		log.Errorf("Scan error: %#v", err)
		c.IndentedJSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		return
	}

	for i := 0; i < reflect.TypeOf(paramManufacturer).NumField(); i++ {
		reflect.ValueOf(&paramManufacturer).Elem().Field(i).Set(reflect.ValueOf(dest[i]).Elem())
	}

	log.Infof("successfully fetched ManufactureID: %s, ManufactureName: %s", paramManufacturer.ManufactureID, paramManufacturer.ManufactureName)
	c.IndentedJSON(http.StatusOK, paramManufacturer)
}

// @Summary		List manufacture
// @Description	Get a list of manufacturers. Archived makers are left out (single reads still return them, with manufacture_is_archived).
// @Security		BearerAuth
// @Tags			Manufacture
// @Accept			json
// @Produce		json
// @Param			page			query		int		false	"Page number"				default(1)
// @Param			limit			query		int		false	"Number of items per page"	default(30)
// @Param			manufacture		query		string	false	"search by manufacturename (this is case insensitive and wildcard)"
// @Param			manufacturename	query		string	false	"search by manufactures full name (this is case insensitive and wildcard)"
// @Success		200				{object}	models.ResponsePayload{items=[]models.Manufacture}
// @Failure		default			{object}	models.Error
// @Router			/api/v1/manufacture/list [get]
func ListManufacture(c *gin.Context) {
	c.Header("Content-Type", "application/json")

	currentQueryParameters := c.Request.URL.Query()

	page := c.Query("page")
	limit := c.Query("limit")
	manufacturers := c.QueryArray("manufacture")

	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)

	log.Debugf("Request parameters: %#v", c.Request.URL.Query())

	if limit == "" {
		limit = "30"
	}

	if page == "" || page == "0" {
		page = "1"
	}

	pageInt, err := strconv.Atoi(page)
	if err != nil {
		log.Errorf("Error setting page to int: %#v", err)
		c.IndentedJSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		return
	}

	limitInt, err := strconv.Atoi(limit)
	if err != nil {
		log.Errorf("Error setting limit to int: %#v", err)
		c.IndentedJSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		return
	}

	if pageInt <= 0 {
		log.Errorf("Error page is less than 0: %#v", err)
		c.IndentedJSON(http.StatusBadRequest, models.Error{Error: "Invalid page number"})
		return
	}

	if limitInt <= 0 {
		log.Errorf("Error limit is less than 0: %#v", err)
		c.IndentedJSON(http.StatusBadRequest, models.Error{Error: "Invalid limit number"})
		return
	}

	conditions := []string{}
	manufactureParams := []interface{}{}

	for _, manufacture := range manufacturers {
		// Only accept valid integer manufacture IDs
		if _, err := strconv.Atoi(manufacture); err == nil {
			conditions = append(conditions, "manufacture.manufactureId = ?")
			manufactureParams = append(manufactureParams, manufacture)
		} else {
			log.Warnf("Skipping invalid manufacture id: %v", manufacture)
		}
	}

	// The visibility rule is always applied; the requested IDs narrow it. An
	// archived maker is never offered (ADR-005 D-8): the count and the page
	// share this filter.
	visible, visibleArgs := makerVisibleSQL("manufacture", c.MustGet("user_id_int64").(int64))
	whereClause := " WHERE " + visible + " AND manufacture.manufactureArchived = 0"
	if len(conditions) > 0 {
		whereClause += " AND (" + strings.Join(conditions, " OR ") + ")"
	}
	manufactureParams = append(visibleArgs, manufactureParams...)

	var manufactureList []models.Manufacture
	var totalCount int
	var paramManufacturer models.Manufacture
	fields := utils.GetDBFieldNames(reflect.TypeOf(paramManufacturer))
	start := (pageInt - 1) * limitInt

	// The count and the page come from one snapshot (OC-002 G-4).
	err = readSnapshot(c.Request.Context(), db, func(q sqlRunner) error {
		if err := q.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM manufacture"+whereClause, manufactureParams...).Scan(&totalCount); err != nil {
			return fmt.Errorf("count manufacture: %w", err)
		}
		query := fmt.Sprintf("SELECT %s FROM manufacture", strings.Join(fields, ", ")) + whereClause + " ORDER BY manufacture.manufactureId LIMIT ?, ?"
		rows, err := q.QueryContext(c.Request.Context(), query, append(manufactureParams[:len(manufactureParams):len(manufactureParams)], start, limitInt)...)
		if err != nil {
			return fmt.Errorf("list manufacture: %w", err)
		}
		defer rows.Close()

		dest, err := utils.GetScanFields(paramManufacturer)
		if err != nil {
			return err
		}
		for rows.Next() {
			if err := rows.Scan(dest...); err != nil {
				return fmt.Errorf("scan manufacture: %w", err)
			}
			for i := 0; i < reflect.TypeOf(paramManufacturer).NumField(); i++ {
				reflect.ValueOf(&paramManufacturer).Elem().Field(i).Set(reflect.ValueOf(dest[i]).Elem())
			}
			manufactureList = append(manufactureList, paramManufacturer)
		}
		return rows.Err()
	})
	if err != nil {
		log.Errorf("Error reading manufacture list: %#v", err)
		c.IndentedJSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		return
	}
	totalPages := int(math.Ceil(float64(totalCount) / float64(limitInt)))

	payload := models.ResponsePayload{
		TotalItemCount: totalCount,
		CurrentPage:    pageInt,
		ItemLimit:      limitInt,
		TotalPages:     totalPages,
		Items:          manufactureList,
	}

	if pageInt < totalPages {
		currentQueryParameters.Set("page", strconv.Itoa(pageInt+1))
		nextPage := url.URL{
			Path:     c.Request.URL.Path,
			RawQuery: currentQueryParameters.Encode(),
		}
		payload.NextPage = new(string)
		*payload.NextPage = nextPage.String()
	}

	if pageInt > 1 {
		currentQueryParameters.Set("page", strconv.Itoa(pageInt-1))
		prevPage := url.URL{
			Path:     c.Request.URL.Path,
			RawQuery: currentQueryParameters.Encode(),
		}
		payload.PrevPage = new(string)
		*payload.PrevPage = prevPage.String()
	}

	c.IndentedJSON(http.StatusOK, payload)
}

// @Summary		Update manufacture with ID
// @Description	Update manufacture identified by ID. Requires a JWT issued with the admin audience. Only the name changes. manufacture_is_archived is read-only: it is ignored when sent, and only the archive route sets it. An unknown ID, or a maker that is not approved, is 404.
// @Security		BearerAuth
// @Tags			Manufacture
// @Accept			json
// @Produce		json
// @Param			manufacture	path		int					true	"Unique ID of manufacture you want to update"
// @Param			request		body		models.Manufacture	true	"query params"	test
// @Success		200			{object}	models.Status		"status: success when all goes well"
// @Failure		default		{object}	models.Error
// @Failure		400		{object}	models.Error
// @Failure		403		{object}	models.Error	"admin privileges required"
// @Failure		404		{object}	models.Error
// @Router			/api/v1/manufacture/{manufacture}/update [post]
func UpdateManufacture(c *gin.Context) {
	c.Header("Content-Type", "application/json")

	id, ok := catalogID(c, "manufacture")
	if !ok {
		return
	}
	var body struct {
		ID   *int64  `json:"manufacture_id"`
		Name *string `json:"manufacture_name"`
	}
	if !readCatalogBody(c, &body) {
		return
	}
	u := catalogUpdate{table: "manufacture", idColumn: "manufactureId"}
	if body.Name != nil {
		u.add("manufactureName", *body.Name)
	}
	u.apply(c, id, body.ID)
}

// @Summary		Insert new manufacture
// @Description	Insert new manufacture with corresponding values. Requires a JWT issued with the admin audience. manufacture_is_archived is read-only: it is ignored when sent, a new maker is never archived, and only the archive route archives one.
// @Security		BearerAuth
// @Tags			Manufacture
// @Accept			json
// @Produce		json
// @Param			request	body		models.Manufacture	true	"query params"	test
// @Success		200		{object}	models.Manufacture	"status: success when all goes well"
// @Failure		default	{object}	models.Error
// @Failure		403		{object}	models.Error	"admin privileges required"
// @Router			/api/v1/manufacture/insert [put]
func InsertManufacture(c *gin.Context) {
	c.Header("Content-Type", "application/json")

	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)

	data, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		log.Error(err.Error())
		return
	}

	// manufacture_is_archived is read-only: a new maker is never archived,
	// whatever the body says (ADR-005 D-8).
	var body models.Manufacture
	if err := json.Unmarshal(data, &body); err != nil {
		c.JSON(http.StatusBadRequest, models.Error{Error: err.Error()})
		log.Error(err.Error())
		return
	}
	body.ManufactureIsArchived = false
	data, err = json.Marshal(body)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		log.Error(err.Error())
		return
	}

	createdObject, err := utils.GenericInsert[models.Manufacture]("manufacture", data, db)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		log.Error(err.Error())
		return
	}

	c.JSON(http.StatusOK, createdObject)
}

// @Summary		Delete manufacture with ID (never deletes)
// @Description	A maker is archived, never deleted: every known maker is refused with 409 and nothing changes, whether or not gear uses it. An unknown ID is 404. Requires a JWT issued with the admin audience. Use the archive route.
// @Security		BearerAuth
// @Tags			Manufacture
// @Accept			json
// @Produce		json
// @Param			manufacture	path		int	true	"Unique ID of manufacture"
// @Failure		400		{object}	models.Error
// @Failure		403		{object}	models.Error	"admin privileges required"
// @Failure		404		{object}	models.Error
// @Failure		409		{object}	models.Error	"makers, categories and top categories cannot be deleted; archive them instead"
// @Failure		default	{object}	models.Error
// @Router			/api/v1/manufacture/{manufacture}/delete [delete]
func DeleteManufature(c *gin.Context) {
	deleteRefusedHandler(archivableMaker)(c)
}

// @Summary		Archive manufacture with ID
// @Description	Archives a maker: its gear keeps it and still reports it, but it is left out of the maker list and can no longer be newly assigned to gear (409). The answer does not depend on what uses the maker. Archiving an archived maker is 200 again. A body is ignored. Nothing restores an archived maker. Requires a JWT issued with the admin audience.
// @Security		BearerAuth
// @Tags			Manufacture
// @Produce		json
// @Param			manufacture	path		int	true	"Unique ID of manufacture you want to archive"
// @Success		200		{object}	models.Status	"status: success"
// @Failure		400		{object}	models.Error
// @Failure		403		{object}	models.Error	"admin privileges required"
// @Failure		404		{object}	models.Error
// @Failure		default	{object}	models.Error
// @Router			/api/v1/manufacture/{manufacture}/archive [post]
func ArchiveManufacture(c *gin.Context) {
	archiveHandler(archivableMaker)(c)
}
