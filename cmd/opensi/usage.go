package main

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/usage"
)

// The count of what people use (package usage) and its page, /admin/usage.

var errNoDatabase = errors.New("no database")

// lastCountTime is what the count of what is used gets when the server stops.
const lastCountTime = 3 * time.Second

// lastCount writes what was counted and not yet written, on a deadline of its
// own: the one of what was written before it may have run out.
func lastCount(job context.Context, used *usage.Counter, to usage.Saver) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(job), lastCountTime)
	defer cancel()

	return used.Flush(ctx, to)
}

// siteHost is the host of a site's address, without its port.
func siteHost(baseURL string) string {
	if u, err := url.Parse(baseURL); err == nil {
		return u.Hostname()
	}

	return ""
}

// oursIn tells an operator's or a test's address from a visitor's.
func oursIn(d *account.Deps, baseURL string) func(string) bool {
	site := siteHost(baseURL)

	return func(email string) bool { return usage.Ours(email, d.AdminEmails, site) }
}

// usedBy reads the page.
func usedBy(st *store.Store, ours func(string) bool, now func() time.Time) func(context.Context, int) (store.Usage, error) {
	return func(ctx context.Context, days int) (store.Usage, error) {
		if st.DB == nil {
			return store.Usage{}, errNoDatabase
		}

		return st.Usage(ctx, store.UsageAsk{Now: now(), Days: days, Ours: ours, Paying: account.PayingStatuses()})
	}
}

// whoIsHere tells the count who is behind a request.
func whoIsHere(count *usage.Counter, ours func(string) bool) func(context.Context, *account.Session, bool) {
	return func(ctx context.Context, s *account.Session, app bool) {
		count.Person(ctx, s.UserID, ours(s.Email), app)
	}
}
