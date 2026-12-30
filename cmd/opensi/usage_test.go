package main

import (
	"context"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/usage"
)

// The address an agent's account stands on until a person takes it over is
// nobody's: it is no new account and no person on /admin/usage.
func TestAnAgentAloneIsNoVisitorOfOurs(t *testing.T) {
	t.Parallel()

	ours := oursIn(&account.Deps{AdminEmails: []string{"root@opensi.health"}}, "https://opensi.health")

	if !ours("a1b2@" + store.AgentEmailDomain) {
		t.Error("an account that nobody took over is counted")
	}

	if ours("ada@people.dev") {
		t.Error("a person is left out")
	}
}

type savedBy struct{ check func(context.Context) }

func (s savedBy) SaveUsage(ctx context.Context, _ []usage.Row, _ []usage.Active) error {
	s.check(ctx)

	return nil
}

// When the server stops, the count has a short time of its own, also when the
// job's context is gone already.
func TestTheLastCountHasItsOwnShortTime(t *testing.T) {
	gone, cancel := context.WithCancel(t.Context())
	cancel()

	written := false
	err := lastCount(gone, usage.New("https://opensi.health", time.Now), savedBy{func(ctx context.Context) {
		written = true

		end, ok := ctx.Deadline()
		if ctx.Err() != nil || !ok || time.Until(end) > lastCountTime {
			t.Errorf("written on a context with error %v, deadline %v %v", ctx.Err(), end, ok)
		}
	}})

	if err != nil || !written {
		t.Errorf("written %v, %v", written, err)
	}
}
