package users

type User struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

// CreateUserDto is bound from the JSON body and validated before the handler runs.
type CreateUserDto struct {
	Name  string `json:"name"  validate:"required,min=2,max=50"`
	Email string `json:"email" validate:"required,email"`
	Role  string `json:"role"  validate:"omitempty,oneof=admin user"`
}

// UserIDParam binds and converts the :id path parameter.
type UserIDParam struct {
	ID int `param:"id" validate:"min=1"`
}

// ListUsersQuery binds query-string values with defaults.
type ListUsersQuery struct {
	Page  int `query:"page"  default:"1"  validate:"min=1"`
	Limit int `query:"limit" default:"20" validate:"min=1,max=100"`
}
