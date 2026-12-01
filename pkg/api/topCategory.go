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

const defaultTopCategoryIcon = "spark"

func normalizeTopCategoryIcon(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return defaultTopCategoryIcon
	}
	return trimmed
}

// @Summary		Get top category with ID
// @Description	Get top category spessific to ID. top_category_is_container is its container setting (BR-021).
// @Security		BearerAuth
// @Tags			Top Category
// @Accept			json
// @Produce		json
// @Param			topCategoryID	path		int	true	"Unique ID of top category you want to get"
// @Success		200				{object}	models.GearTopCategory
// @Failure		default			{object}	models.Error
// @Router			/api/v1/topCategory/{topCategory}/get [get]
func GetTopCategory(c *gin.Context) {
	c.Header("Content-Type", "application/json")

	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)
	function := "topCategory"

	urlParameter, err := strconv.Atoi(c.Param(function))
	if err != nil {
		log.Errorf("urlParamter is of wrong type: %#v", err)
		c.IndentedJSON(http.StatusBadRequest, models.Error{Error: err.Error()})
		return
	}

	var extraSQL []string
	// extraSQL = append(extraSQL, " LEFT JOIN manufacture ON gear.gearManufactureId = manufacture.manufactureId ")
	// extraSQL = append(extraSQL, " LEFT JOIN gear_top_category ON gear.gearTopCategoryId = gear_top_category.topCategoryId ")
	// extraSQL = append(extraSQL, "  LEFT JOIN gear_category ON gear.gearCategoryId = gear_category.categoryId ")

	results, err := utils.GenericGet[models.GearTopCategory]("gear_top_category", urlParameter, extraSQL, db)
	if err != nil {
		log.Errorf("Unable to get %s with id: %s. Error: %#v", function, urlParameter, err)
		c.IndentedJSON(http.StatusBadRequest, models.Error{Error: err.Error()})
		return
	}

	log.Infof("Successfully fetched %s with ID %s", function, urlParameter)
	c.IndentedJSON(http.StatusOK, results)
}

// @Summary		List top categories
// @Description	Get a list of top category items. Archived top categories are left out (single reads still return them, with top_category_is_archived).
// @Security		BearerAuth
// @Tags			Top Category
// @Accept			json
// @Produce		json
// @Param			page		query		int		false	"Page number"				default(1)
// @Param			limit		query		int		false	"Number of items per page"	default(30)
// @Param			topCategory	query		[]int	false	"top categories"			collectionFormat(multi)
// @Success		200			{object}	models.ResponsePayload{items=[]models.GearTopCategory}
// @Failure		default		{object}	models.Error
// @Router			/api/v1/topCategory/list [get]
func ListTopCategory(c *gin.Context) {
	c.Header("Content-Type", "application/json")

	currentQueryParameters := c.Request.URL.Query()

	page := c.Query("page")
	limit := c.Query("limit")
	topCategories := c.QueryArray("topCategory")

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
	params := []interface{}{}

	for _, category := range topCategories {
		conditions = append(conditions, "gear_top_category.topCategoryId = ?")
		params = append(params, category)
	}

	// Archived top categories are never offered (ADR-005 D-8): the count and
	// the page share this filter.
	whereClause := " WHERE gear_top_category.topCategoryArchived = 0"
	if len(conditions) > 0 {
		whereClause += " AND (" + strings.Join(conditions, " OR ") + ")"
	}

	baseCountQuery := "SELECT COUNT(*) FROM gear_top_category"
	countQuery := baseCountQuery + whereClause

	var totalCount int
	err = db.QueryRow(countQuery, params...).Scan(&totalCount)
	if err != nil {
		log.Errorf("Error getting GearCount database: %#v", err)
		c.IndentedJSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		return
	}

	start := strconv.Itoa((pageInt - 1) * limitInt)
	totalPages := int(math.Ceil(float64(totalCount) / float64(limitInt)))

	startInt, err := strconv.Atoi(start)
	if err != nil {
		c.IndentedJSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		return
	}

	var paramTopCategory models.GearTopCategory
	fields := utils.GetDBFieldNames(reflect.TypeOf(paramTopCategory))

	baseQuery := fmt.Sprintf(`SELECT %s FROM gear_top_category`, strings.Join(fields, ", "))

	queryLimit := fmt.Sprintf(" LIMIT %v, %v", startInt, limitInt)

	query := baseQuery + whereClause + queryLimit

	log.Debugf("Query: %s", query)

	rows, err := db.Query(query, params...)
	if err != nil {
		log.Errorf("Query error: %#v", err.Error())
		c.IndentedJSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		return
	}
	defer rows.Close()

	dest, err := utils.GetScanFields(paramTopCategory)
	if err != nil {
		log.Errorf("Error getting destination arguments: %#v", err)
		c.IndentedJSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		return
	}

	var gearTopCategoryList []models.GearTopCategory

	for rows.Next() {
		err = rows.Scan(dest...)
		if err != nil {
			if err == sql.ErrNoRows {
				log.Errorf("No gear found")
				c.IndentedJSON(http.StatusNotFound, models.Error{Error: "No results"})
				return
			}
			log.Errorf("Scan error: %#v", err)
			c.IndentedJSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
			return
		}

		for i := 0; i < reflect.TypeOf(paramTopCategory).NumField(); i++ {
			reflect.ValueOf(&paramTopCategory).Elem().Field(i).Set(reflect.ValueOf(dest[i]).Elem())
		}

		gearTopCategoryList = append(gearTopCategoryList, paramTopCategory)
	}

	if err := rows.Err(); err != nil {
		log.Errorf("Row iteration error: %#v", err)
		c.IndentedJSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		return
	}

	payload := models.ResponsePayload{
		TotalItemCount: totalCount,
		CurrentPage:    pageInt,
		ItemLimit:      limitInt,
		TotalPages:     totalPages,
		Items:          gearTopCategoryList,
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

// @Summary		Update top category with ID
// @Description	Update top category identified by ID. Requires a JWT issued with the admin audience. top_category_is_container sets the container setting; absent or null leaves it unchanged. top_category_is_archived is read-only: it is ignored when sent, and only the archive route sets it.
// @Security		BearerAuth
// @Tags			Top Category
// @Accept			json
// @Produce		json
// @Param			topCategoryID	path		int						true	"Unique ID of top category you want to update"
// @Param			request			body		models.GearTopCategory	true	"Request body"
// @Success		200				{object}	models.Status			"status: success when all goes well"
// @Failure		default			{object}	models.Error
// @Failure		400		{object}	models.Error
// @Failure		403		{object}	models.Error	"admin privileges required"
// @Router			/api/v1/topCategory/{topCategory}/update [post]
func UpdateTopCategory(c *gin.Context) {
	c.Header("Content-Type", "application/json")

	id, ok := catalogID(c, "topCategory")
	if !ok {
		return
	}
	var body struct {
		ID          *int64  `json:"top_category_id"`
		Name        *string `json:"top_category_name"`
		Icon        *string `json:"top_category_icon"`
		IsContainer *bool   `json:"top_category_is_container"`
	}
	if !readCatalogBody(c, &body) {
		return
	}
	u := catalogUpdate{table: "gear_top_category", idColumn: "topCategoryId"}
	if body.Name != nil {
		u.add("topCategoryName", *body.Name)
	}
	if body.Icon != nil {
		u.add("topCategoryIcon", normalizeTopCategoryIcon(*body.Icon))
	}
	if body.IsContainer != nil {
		u.add("topCategoryIsContainer", *body.IsContainer)
	}
	u.apply(c, id, body.ID)
}

// @Summary		Insert new top category
// @Description	Insert new top category with corresponding values. Requires a JWT issued with the admin audience. A new top category is not a container category unless top_category_is_container is true. top_category_is_archived is read-only: it is ignored when sent, a new top category is never archived, and only the archive route archives one.
// @Security		BearerAuth
// @Tags			Top Category
// @Accept			json
// @Produce		json
// @Param			request	body		models.GearTopCategory	true	"Request body"
// @Success		200		{object}	models.Status			"status: success when all goes well"
// @Failure		default	{object}	models.Error
// @Failure		400		{object}	models.Error	"a setting is not a boolean"
// @Failure		403		{object}	models.Error	"admin privileges required"
// @Router			/api/v1/topCategory/insert [put]
func InsertTopCategory(c *gin.Context) {
	c.Header("Content-Type", "application/json")

	log := c.MustGet("logger").(*zap.SugaredLogger)
	db := c.MustGet("db").(*sql.DB)

	data, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		log.Error(err.Error())
		return
	}

	var payload models.GearTopCategory
	if err := json.Unmarshal(data, &payload); err != nil {
		c.JSON(http.StatusBadRequest, models.Error{Error: err.Error()})
		log.Error(err.Error())
		return
	}

	payload.TopCategoryIcon = normalizeTopCategoryIcon(payload.TopCategoryIcon)
	// top_category_is_archived is read-only: a new top category is never
	// archived, whatever the body says (ADR-005 D-8).
	payload.TopCategoryIsArchived = false

	normalizedPayload, err := json.Marshal(payload)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		log.Error(err.Error())
		return
	}

	_, err = utils.GenericInsert[models.GearTopCategory]("gear_top_category", normalizedPayload, db)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.Error{Error: err.Error()})
		log.Error(err.Error())
		return
	}

	c.JSON(http.StatusOK, map[string]string{"status": "success"})
}

// @Summary		Delete topCategory with ID (never deletes)
// @Description	A top category is archived, never deleted: every known top category is refused with 409 and nothing changes, whether or not gear or sub-categories use it. An unknown ID is 404. Requires a JWT issued with the admin audience. Use the archive route.
// @Security		BearerAuth
// @Tags			Top Category
// @Accept			json
// @Produce		json
// @Param			topCategory	path		int	true	"Unique ID of topCategory"
// @Failure		400		{object}	models.Error
// @Failure		403		{object}	models.Error	"admin privileges required"
// @Failure		404		{object}	models.Error
// @Failure		409		{object}	models.Error	"makers, categories and top categories cannot be deleted; archive them instead"
// @Failure		default	{object}	models.Error
// @Router			/api/v1/topCategory/{topCategory}/delete [delete]
func DeleteTopCategory(c *gin.Context) {
	deleteRefusedHandler(archivableTopCategory)(c)
}

// @Summary		Archive topCategory with ID
// @Description	Archives a top category: gear and sub-categories keep it and still report it, but it is left out of the top category list, sub-categories under it are left out of the category list, and neither it nor a sub-category under it can be newly assigned (409). Its sub-categories are not archived themselves. The answer does not depend on what uses it. Archiving an archived top category is 200 again. A body is ignored. Nothing restores an archived top category. Requires a JWT issued with the admin audience.
// @Security		BearerAuth
// @Tags			Top Category
// @Produce		json
// @Param			topCategory	path		int	true	"Unique ID of topCategory you want to archive"
// @Success		200		{object}	models.Status	"status: success"
// @Failure		400		{object}	models.Error
// @Failure		403		{object}	models.Error	"admin privileges required"
// @Failure		404		{object}	models.Error
// @Failure		default	{object}	models.Error
// @Router			/api/v1/topCategory/{topCategory}/archive [post]
func ArchiveTopCategory(c *gin.Context) {
	archiveHandler(archivableTopCategory)(c)
}
