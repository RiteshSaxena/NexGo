package users

import "github.com/riteshsaxena/xenon"

var Module = xenon.Module(xenon.ModuleOptions{
	Name:        "UsersModule",
	Controllers: []any{NewUsersController},
	Providers: []any{
		NewUsersService,
		xenon.Provide[UserRepository](NewMemoryUserRepository),
	},
	Exports: []any{NewUsersService},
})
