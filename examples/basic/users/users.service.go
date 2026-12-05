package users

import (
	"context"
	"log/slog"

	"github.com/riteshsaxena/nexgo"
)

type UsersService struct {
	repo UserRepository
	log  *slog.Logger
}

// NewUsersService's parameters are resolved by the DI container.
func NewUsersService(repo UserRepository, log *slog.Logger) *UsersService {
	return &UsersService{repo: repo, log: log}
}

// OnModuleInit is a lifecycle hook, called once after the graph is built.
func (s *UsersService) OnModuleInit(ctx context.Context) error {
	_, err := s.repo.Create(ctx, User{Name: "Ada Lovelace", Email: "ada@example.com", Role: "admin"})
	return err
}

func (s *UsersService) FindAll(ctx context.Context, q ListUsersQuery) ([]User, error) {
	return s.repo.List(ctx, (q.Page-1)*q.Limit, q.Limit)
}

func (s *UsersService) FindOne(ctx context.Context, id int) (User, error) {
	u, ok, err := s.repo.Get(ctx, id)
	if err != nil {
		return User{}, err
	}
	if !ok {
		return User{}, nexgo.NotFound("user not found")
	}
	return u, nil
}

func (s *UsersService) Create(ctx context.Context, dto CreateUserDto) (User, error) {
	if dto.Role == "" {
		dto.Role = "user"
	}
	return s.repo.Create(ctx, User{Name: dto.Name, Email: dto.Email, Role: dto.Role})
}

func (s *UsersService) Remove(ctx context.Context, id int) error {
	ok, err := s.repo.Delete(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return nexgo.NotFound("user not found")
	}
	return nil
}
