package endpoints

import "github.com/gin-gonic/gin"

// RegisterUserRoutes wires the user endpoints onto the given group (normally
// /api/v1/users, behind the JWT middleware). main and the authorization test
// harness share this function so tests exercise the real route table.
func RegisterUserRoutes(g *gin.RouterGroup) {
	g.GET("/list", ListUser)
	g.GET("/:user/get", GetUser)
	g.POST("/:user/update", UpdateUser)
	g.DELETE("/:user/delete", DeleteUser)
	g.POST("/:user/admin", SetUserAdmin)
	g.POST("/:user/email-edited/clear", ClearUserEmailEdited)
	g.PUT("/insert", InsertUser)
}

// RegisterLoadoutRoutes wires the authenticated loadout and loadout-item
// endpoints onto the given group (normally /api/v1/loadout, behind the JWT
// middleware).
func RegisterLoadoutRoutes(g *gin.RouterGroup) {
	g.PUT("/insert", InsertLoadout)
	g.GET("/list", ListLoadouts)
	g.GET("/:loadout/get", GetLoadout)
	g.GET("/:loadout/full", GetLoadoutFull)
	g.POST("/:loadout/update", UpdateLoadout)
	g.POST("/:loadout/copy", CopyLoadout)
	g.DELETE("/:loadout/delete", DeleteLoadout)

	g.PUT("/:loadout/item/insert", InsertLoadoutItem)
	g.GET("/:loadout/item/list", ListLoadoutItems)
	g.POST("/:loadout/item/:item/update", UpdateLoadoutItem)
	g.POST("/:loadout/item/:item/tick", TickLoadoutItem)
	g.DELETE("/:loadout/item/:item/delete", DeleteLoadoutItem)

	g.PUT("/:loadout/place/insert", InsertLoadoutPlace)
	g.POST("/:loadout/place/order", OrderLoadoutPlaces)
	g.POST("/:loadout/place/:place/update", UpdateLoadoutPlace)
	g.POST("/:loadout/place/:place/close", CloseLoadoutPlace)
	g.DELETE("/:loadout/place/:place/delete", DeleteLoadoutPlace)
}

// RegisterPublicLoadoutRoutes wires the unauthenticated, read-only public
// loadout endpoints onto the given group (normally /api/v1/public, without the
// JWT middleware).
func RegisterPublicLoadoutRoutes(g *gin.RouterGroup) {
	g.GET("/loadout/:slug", GetPublicLoadout)
	g.GET("/loadout/:slug/items", GetPublicLoadoutItems)
}

// RegisterUserGearRoutes wires the gear registration (inventory) endpoints onto
// the given group (normally /api/v1/usergear, behind the JWT middleware).
func RegisterUserGearRoutes(g *gin.RouterGroup) {
	g.GET("/:user/list", ListUserGear)
	g.GET("/registration/:usergear/get", GetUserGear)
	g.POST("/registration/:usergear/update", UpdateUserGear)
	g.DELETE("/registration/:usergear/delete", DeleteUserGearRegistration)
	g.PUT("/insert", InsertUserGear)
	g.PUT("/new-gear", InsertNewGear)
}

// RegisterContributionRoutes wires the contributor endpoints onto the given
// group (normally /api/v1/contribution, behind the JWT middleware): any
// authenticated user, but each route reaches only the caller's own gear. The
// admins' review routes are under /review and go through RequireAdmin, which
// answers 403 before any review handler runs (BR-033 AC-1).
func RegisterContributionRoutes(g *gin.RouterGroup) {
	g.GET("/list", ListContributions)
	g.POST("/:gear/update", UpdateContribution)
	g.POST("/:gear/submit", SubmitContribution)
	g.POST("/:gear/replace", ReplaceContribution)

	review := g.Group("/review", RequireAdmin())
	review.GET("/list", ListContributionReview)
	review.POST("/:gear/approve", ApproveContribution)
	review.POST("/:gear/merge", MergeContribution)
	review.POST("/:gear/decline", DeclineContribution)
}

// RegisterContainerRoutes wires the container link endpoints onto the given
// group (normally /api/v1/container, behind the JWT middleware).
func RegisterContainerRoutes(g *gin.RouterGroup) {
	g.GET("/:container/list", ListUserGearInContainer)
	g.PUT("/insert", InsertContainer)
	g.DELETE("/:container/delete", DeleteContainerRegistration)
}
