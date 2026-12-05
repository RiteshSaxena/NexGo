package users

import (
	"github.com/riteshsaxena/nexgo"
	"github.com/riteshsaxena/nexgo/examples/basic/auth"
)

type UsersController struct {
	users *UsersService
}

func NewUsersController(users *UsersService) *UsersController {
	return &UsersController{users: users}
}

// Routes declares the controller's prefix, routes and guards.
func (c *UsersController) Routes(r *nexgo.Router) {
	r.Prefix("/users")

	r.Get("/", nexgo.Handle(c.findAll))
	r.Get("/:id", nexgo.Handle(c.findOne))

	r.Group("", func(admin *nexgo.Router) {
		admin.UseGuards(auth.NewAuthGuard, auth.RolesGuard)
		admin.Post("/", nexgo.Handle(c.create), auth.Roles("admin"))
		admin.Delete("/:id", nexgo.Handle(c.remove), auth.Roles("admin"), nexgo.HTTPCode(204))
	})
}

func (c *UsersController) findAll(ctx *nexgo.Ctx, q ListUsersQuery) ([]User, error) {
	return c.users.FindAll(ctx.Context(), q)
}

func (c *UsersController) findOne(ctx *nexgo.Ctx, p UserIDParam) (User, error) {
	return c.users.FindOne(ctx.Context(), p.ID)
}

func (c *UsersController) create(ctx *nexgo.Ctx, dto CreateUserDto) (User, error) {
	return c.users.Create(ctx.Context(), dto)
}

func (c *UsersController) remove(ctx *nexgo.Ctx, p UserIDParam) (struct{}, error) {
	return struct{}{}, c.users.Remove(ctx.Context(), p.ID)
}
