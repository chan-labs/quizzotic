// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/settings"
)

type fakeSettings struct{ settings.Repo }

func (fakeSettings) Get(context.Context, domain.ID) (settings.Overrides, error) {
	return settings.Overrides{}, nil
}

type fakeUsers struct {
	auth.UserRepo
	u auth.User
}

func (f fakeUsers) Get(context.Context, domain.ID) (auth.User, error) { return f.u, nil }

type fakeStore struct {
	Store
	users fakeUsers
}

func (fakeStore) Settings() settings.Repo { return fakeSettings{} }
func (f fakeStore) Users() auth.UserRepo  { return f.users }

// A stored learning step that does not parse must not put its value in the
// error: the error is recorded on trace spans.
func TestParamsErrorOmitsStoredStep(t *testing.T) {
	const sentinel = "step-sentinel-5c2a"
	var u auth.User
	u.Scheduling.LearningSteps = []string{"1m", sentinel}
	p := paramsSource{tx: fakeStore{users: fakeUsers{u: u}}}
	_, err := p.Params(t.Context(), domain.ID{})
	if err == nil {
		t.Fatal("want an error for an unparseable step")
	}
	if strings.Contains(err.Error(), sentinel) {
		t.Errorf("error %q carries the stored value", err)
	}
}
