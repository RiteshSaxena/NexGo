package users

import "github.com/riteshsaxena/nexgo"

var Module = nexgo.Module(nexgo.ModuleOptions{
	Name:        "UsersModule",
	Controllers: []any{NewUsersController},
	Providers: []any{
		NewUsersService,
		nexgo.Provide[UserRepository](NewMemoryUserRepository),
	},
	Exports: []any{NewUsersService},
})
