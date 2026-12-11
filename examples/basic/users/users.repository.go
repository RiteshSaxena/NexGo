package users

import (
	"context"
	"sort"
	"sync"
)

// UserRepository is an interface token: the module binds an implementation to
// it with xenon.Provide[UserRepository](...), and tests can override it.
type UserRepository interface {
	List(ctx context.Context, offset, limit int) ([]User, error)
	Get(ctx context.Context, id int) (User, bool, error)
	Create(ctx context.Context, u User) (User, error)
	Delete(ctx context.Context, id int) (bool, error)
}

type memoryUserRepository struct {
	mu    sync.RWMutex
	users map[int]User
	next  int
}

func NewMemoryUserRepository() *memoryUserRepository {
	return &memoryUserRepository{users: map[int]User{}, next: 1}
}

func (r *memoryUserRepository) List(_ context.Context, offset, limit int) ([]User, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	all := make([]User, 0, len(r.users))
	for _, u := range r.users {
		all = append(all, u)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	if offset >= len(all) {
		return []User{}, nil
	}
	return all[offset:min(offset+limit, len(all))], nil
}

func (r *memoryUserRepository) Get(_ context.Context, id int) (User, bool, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	u, ok := r.users[id]
	return u, ok, nil
}

func (r *memoryUserRepository) Create(_ context.Context, u User) (User, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u.ID = r.next
	r.next++
	r.users[u.ID] = u
	return u, nil
}

func (r *memoryUserRepository) Delete(_ context.Context, id int) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.users[id]
	delete(r.users, id)
	return ok, nil
}
