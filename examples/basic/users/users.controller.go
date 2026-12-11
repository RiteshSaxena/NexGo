package users

import (
	"github.com/riteshsaxena/xenon"
	"github.com/riteshsaxena/xenon/examples/basic/auth"
)

type UsersController struct {
	users *UsersService
}

func NewUsersController(users *UsersService) *UsersController {
	return &UsersController{users: users}
}

// Routes declares the controller's prefix, routes and guards.
func (c *UsersController) Routes(r *xenon.Router) {
	r.Prefix("/users")

	r.Get("/", xenon.Handle(c.findAll), xenon.Summary("List users"))
	r.Get("/:id", xenon.Handle(c.findOne), xenon.Summary("Get a user"), xenon.Returns(404, xenon.ErrorBody{}))

	r.Group("", func(admin *xenon.Router) {
		admin.UseGuards(auth.NewAuthGuard, auth.RolesGuard)
		admin.Post("/", xenon.Handle(c.create), auth.Roles("admin"), xenon.Summary("Create a user"))
		admin.Delete("/:id", xenon.Handle(c.remove), auth.Roles("admin"), xenon.HTTPCode(204),
			xenon.Summary("Delete a user"), xenon.Returns(404, xenon.ErrorBody{}))
	})
}

func (c *UsersController) findAll(ctx *xenon.Ctx, q ListUsersQuery) ([]User, error) {
	return c.users.FindAll(ctx.Context(), q)
}

func (c *UsersController) findOne(ctx *xenon.Ctx, p UserIDParam) (User, error) {
	return c.users.FindOne(ctx.Context(), p.ID)
}

func (c *UsersController) create(ctx *xenon.Ctx, dto CreateUserDto) (User, error) {
	return c.users.Create(ctx.Context(), dto)
}

func (c *UsersController) remove(ctx *xenon.Ctx, p UserIDParam) (struct{}, error) {
	return struct{}{}, c.users.Remove(ctx.Context(), p.ID)
}
