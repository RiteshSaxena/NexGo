package nexgo

import (
	"reflect"
)

// ModuleOptions declares what a module provides, consumes and exposes.
//
//	var UsersModule = nexgo.Module(nexgo.ModuleOptions{
//		Imports:     []*nexgo.ModuleDef{DatabaseModule},
//		Controllers: []any{NewUsersController},
//		Providers:   []any{NewUsersService, NewUsersRepository},
//		Exports:     []any{NewUsersService},
//	})
type ModuleOptions struct {
	// Name is used in logs and error messages. Defaults to "Module#N".
	Name string
	// Imports are other modules whose exported providers become injectable here.
	Imports []*ModuleDef
	// Providers are constructor funcs (func(deps...) T or func(deps...) (T, error)),
	// or Provider values built with Value / Provide.
	Providers []any
	// Controllers are constructor funcs returning a type that implements Controller.
	Controllers []any
	// Exports makes providers visible to importing modules. Entries may be the
	// provider's constructor, a Token[T](), a Provider, or an imported *ModuleDef
	// (re-exports everything that module exports).
	Exports []any
	// Global modules' exports are injectable everywhere without importing them.
	Global bool
}

// ModuleDef is a module definition. Each *ModuleDef is instantiated once per
// application no matter how many modules import it.
type ModuleDef struct {
	opts ModuleOptions
}

// Module declares a module.
func Module(opts ModuleOptions) *ModuleDef {
	return &ModuleDef{opts: opts}
}

// Name returns the module's name.
func (m *ModuleDef) Name() string { return m.opts.Name }

// Provider is an explicit provider definition, for cases a bare constructor
// can't express: plain values, and implementations bound to an interface token.
type Provider struct {
	token reflect.Type
	fn    reflect.Value // constructor, or
	value reflect.Value // ready value
}

// Value registers an already-built value under its own type.
//
//	nexgo.Value(&Config{Port: 3000})
func Value[T any](v T) Provider {
	return Provider{token: reflect.TypeFor[T](), value: reflect.ValueOf(&v).Elem()}
}

// Provide registers ctorOrValue under the token T. Use it to bind an
// implementation to an interface:
//
//	nexgo.Provide[UserRepository](NewPostgresUserRepository)
//	nexgo.Provide[Clock](realClock{})
func Provide[T any](ctorOrValue any) Provider {
	tok := reflect.TypeFor[T]()
	v := reflect.ValueOf(ctorOrValue)
	if v.IsValid() && v.Type().AssignableTo(tok) {
		out := reflect.New(tok).Elem()
		out.Set(v)
		return Provider{token: tok, value: out}
	}
	return Provider{token: tok, fn: v}
}

// Token returns the DI token for T, for use in Exports or overrides.
func Token[T any]() reflect.Type { return reflect.TypeFor[T]() }

// Controller is implemented by every controller. Routes is called once at
// startup to declare routes.
type Controller interface {
	Routes(r *Router)
}

// Lifecycle hooks. Any provider or controller may implement them. Startup:
// OnModuleInit (during Create), then OnApplicationBootstrap (during Init).
// Shutdown, in reverse creation order: OnModuleDestroy,
// BeforeApplicationShutdown, server stop, OnApplicationShutdown.
type (
	OnModuleInit interface {
		OnModuleInit(ctx Context) error
	}
	OnApplicationBootstrap interface {
		OnApplicationBootstrap(ctx Context) error
	}
	OnModuleDestroy interface {
		OnModuleDestroy(ctx Context) error
	}
	BeforeApplicationShutdown interface {
		BeforeApplicationShutdown(ctx Context, signal string) error
	}
	OnApplicationShutdown interface {
		OnApplicationShutdown(ctx Context, signal string) error
	}
)
