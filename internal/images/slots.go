// SPDX-License-Identifier: Apache-2.0

package images

import (
	"context"
	"sync"

	"github.com/chan-labs/quizzotic/internal/domain"
)

// slots bounds how many files are held in memory, in total and per user.
type slots struct {
	total   chan struct{}
	perUser int

	mu    sync.Mutex
	users map[domain.ID]*userSlots
}

type userSlots struct {
	ch   chan struct{}
	refs int
}

func newSlots(total, perUser int) *slots {
	return &slots{total: make(chan struct{}, total), perUser: perUser, users: map[domain.ID]*userSlots{}}
}

// acquire takes a slot for user, waiting until ctx is done. release must be
// called exactly once.
func (s *slots) acquire(ctx context.Context, user domain.ID) (release func(), err error) {
	s.mu.Lock()
	u := s.users[user]
	if u == nil {
		u = &userSlots{ch: make(chan struct{}, s.perUser)}
		s.users[user] = u
	}
	u.refs++
	s.mu.Unlock()
	forget := func() {
		s.mu.Lock()
		if u.refs--; u.refs == 0 {
			delete(s.users, user)
		}
		s.mu.Unlock()
	}
	// The user's slot first, so a user's queue does not hold shared slots.
	select {
	case u.ch <- struct{}{}:
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	}
	select {
	case s.total <- struct{}{}:
	case <-ctx.Done():
		<-u.ch
		forget()
		return nil, ctx.Err()
	}
	return func() {
		<-s.total
		<-u.ch
		forget()
	}, nil
}
