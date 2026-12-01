package endpoints

import (
	"net/http"
	"time"

	"github.com/Sea-Shell/gogear-api/pkg/models"
	"github.com/gin-gonic/gin"
)

// DevVersion is what a build without an assigned release version reports.
const DevVersion = "dev"

// ReturnHealth answers GET /health. version is the running build's embedded
// release tag (main.appVersion). It is fixed when the handler is built, never
// read from the environment at request time, so the response identifies the
// build and not the launch settings (BR-039 AC-1). An empty version reports
// "dev" rather than an empty string (BR-039 AC-2).
//
// @Summary		Get application health
// @Description	Get health status of application and the version of the running build. version is the release tag embedded in the image, or "dev" for a development build.
// @Tags			Health
// @Accept			json
// @Produce		json
// @Success		200	{object}	models.Health	"desc"
// @Router			/health [get]
func ReturnHealth(version string) gin.HandlerFunc {
	if version == "" {
		version = DevVersion
	}
	return func(c *gin.Context) {
		c.IndentedJSON(http.StatusOK, models.Health{
			Status:        "ok",
			Name:          "GoGear-api",
			Updated:       time.Now().Format("02.01.2006 15:04:05"),
			Documentation: "https://github.com/Sea-Shell/gogear-api",
			Version:       version,
		})
	}
}
