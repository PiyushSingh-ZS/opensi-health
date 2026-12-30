//go:build integration

package store

import (
	"context"
	"database/sql"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/usage"
)

func TestUsageOnRealMySQL(t *testing.T) {
	t.Parallel()

	s, db := itStore(t)
	now := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
	day := func(ago int) time.Time { return now.Truncate(24*time.Hour).AddDate(0, 0, -ago) }
	at := func(ago int) string { return T(day(ago).Add(10 * time.Hour)) }

	run := func(q string, args ...any) {
		t.Helper()

		if _, err := db.ExecContext(itCtx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	ops, opsTeam := itTeam(t, s, "ops@firm.dev", "pro")
	ann, annTeam := itTeam(t, s, "ann@people.dev", "free")
	ben, benTeam := itTeam(t, s, "ben@people.dev", "free")
	cat, catTeam := itTeam(t, s, "cat@people.dev", "free")

	for id, ago := range map[uint64]int{ops: 1, ann: 2, ben: 9, cat: 40} {
		run(`UPDATE users SET created_at = ? WHERE id = ?`, at(ago), id)
	}

	// Counts add up, go down again, and never below nought.
	save := func(rows []usage.Row, active []usage.Active) {
		t.Helper()

		if err := s.SaveUsage(itCtx, rows, active); err != nil {
			t.Fatal(err)
		}
	}

	save([]usage.Row{{Day: day(0), What: "visit", N: 5}, {Day: day(8), What: "visit", N: 4}, {Day: day(0), What: "map", N: 0}, {Day: day(0), What: "city", N: -2}}, nil)
	save([]usage.Row{{Day: day(0), What: "visit", N: -2}, {Day: day(6), What: "visit", N: 1}},
		[]usage.Active{{Day: day(8), User: ann}, {Day: day(1), User: ann}, {Day: day(8), User: ben}, {Day: day(8), User: ops}, {Day: day(1), User: ops}, {Day: day(1), User: 999999}})
	save(nil, []usage.Active{{Day: day(1), User: ann}})

	if n := itCount(t, db, `SELECT COUNT(*) FROM usage_people WHERE user_id = 999999`); n != 0 {
		t.Error("a day of somebody who is gone was kept")
	}

	// Alerts: ann's was sent, ben's only as a test, and ours counts for nothing.
	for _, team := range []uint64{annTeam, benTeam, opsTeam} {
		run(`INSERT INTO alert_channels (id, team_id, kind, target, created_at) VALUES (?, ?, 'slack', 'x', ?)`, team, team, at(2))
		run(`INSERT INTO alert_rules (id, team_id, user_id, service_id, channel_ids, created_at) VALUES (?, ?, 1, 1, '[]', ?)`, team, team, at(2))

		event := "opened"
		if team == benTeam {
			event = "test"
		}

		run(`INSERT INTO alert_deliveries (team_id, rule_id, channel_id, event, dedupe_key, status, created_at) VALUES (?, ?, ?, ?, ?, 'sent', ?)`, team, team, team, event, team, at(1))
	}

	// Own services: three accounts name 7, one names 8, and ours don't count.
	for i, team := range []uint64{annTeam, benTeam, catTeam, opsTeam} {
		id, err := s.CreateService(itCtx, svc(team, "secret-name"), 20, true, day(3).Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}

		uses := []uint32{7}
		if i == 0 {
			uses = append(uses, 8)
			run(`INSERT INTO private_outages (target_id, started_at, reason) VALUES (?, ?, 'timeout')`, id, at(0))
		}

		if err := s.SetServiceUses(itCtx, team, id, uses); err != nil {
			t.Fatal(err)
		}
	}

	run(`INSERT INTO subscriptions (team_id, provider, external_id, plan, status, updated_at) VALUES (?, 'dodo', 'sub_1', 'pro', 'active', ?), (?, 'dodo', 'sub_2', 'pro', 'cancelled', ?), (?, 'dodo', 'sub_3', 'pro', 'active', ?)`,
		annTeam, at(1), benTeam, at(1), opsTeam, at(1))
	run(`INSERT INTO subscription_prices (provider, external_id, usd, yearly, sold_at) VALUES ('dodo', 'sub_1', 900, 0, ?), ('dodo', 'sub_3', 900, 0, ?)`, at(1), at(1))
	run(`INSERT INTO waitlist (email, feature, source, created_at) VALUES ('w@people.dev', 'pro', 'x', ?), ('ops@firm.dev', 'pro', 'x', ?)`, at(9), at(1))
	run(`INSERT INTO app_grants (user_id, team_id, client, name, host, created_at, used_at) VALUES (?, ?, 'c', 'Claude', 'claude.ai', ?, ?)`, ann, annTeam, at(1), at(0))

	ask := UsageAsk{Now: now, Days: 7, Paying: []string{"active"}, Ours: func(e string) bool { return strings.HasSuffix(e, "@firm.dev") }}

	u, err := s.Usage(itCtx, ask)
	if err != nil {
		t.Fatal(err)
	}

	is := func(what string, got, want any) {
		t.Helper()

		if got != want {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}

	is("left out", u.Left, 1)
	is("visits", u.Counts["visit"], UsageCount{Pair{4, 4}, day(8)})
	is("the map, which nobody opened", u.Counts["map"], UsageCount{Pair{}, day(0)})
	is("taken back too often", u.Counts["city"].Now, 0)
	is("new accounts", u.Accounts, Pair{1, 1})
	is("accounts with an alert", u.AlertTeams, Pair{2, 0})
	is("in Slack", u.Places["slack"], Pair{1, 0})
	is("first alerts", u.Alerted, Then{2, 1})
	is("paying", u.Paying, 1)
	is("sold", u.Sold, Pair{1, 0})
	is("waitlist", u.Waitlist, Pair{0, 1})
	is("apps", u.Apps, Pair{1, 0})
	is("apps used", u.AppUsed, Then{1, 1})
	is("own services", [4]int{u.Own.Services, u.Own.Accounts, u.Own.Down, u.Own.Added.Now}, [4]int{3, 3, 1, 3})
	is("named by three", len(u.Own.Uses) == 1 && u.Own.Uses[0] == UsageUse{7, 3}, true)
	is("named by fewer", u.Own.OtherUses, 1)
	is("weeks", len(u.Weeks), 1)
	is("who came back", u.Weeks[0], UsageWeek{From: day(13), Active: 2, Back: 1})

	if u, err = s.Usage(itCtx, UsageAsk{Now: now, Days: 90, Paying: []string{"active"}}); err != nil || u.Accounts.Now != 4 || u.Left != 0 {
		t.Errorf("90 days, nobody left out: %+v, %v", u.Accounts, err)
	}

	// Deleting an account takes its days, and time takes the rest.
	if _, gone, err := s.DeleteAccount(itCtx, ben, func(Holdings) error { return nil }); err != nil || !gone {
		t.Fatal(gone, err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM usage_people WHERE user_id = ?`, ben); n != 0 {
		t.Error("the days of a deleted account are still there")
	}

	save([]usage.Row{{Day: day(usage.Keep + 1), What: "visit", N: 1}}, []usage.Active{{Day: day(usage.KeepActive + 1), User: ann}})

	was := []int{itCount(t, db, `SELECT COUNT(*) FROM usage_days`), itCount(t, db, `SELECT COUNT(*) FROM usage_people`)}
	if err := s.PruneUsage(itCtx, now); err != nil {
		t.Fatal(err)
	}

	is("days pruned", was[0]-itCount(t, db, `SELECT COUNT(*) FROM usage_days`), 1)
	is("people pruned", was[1]-itCount(t, db, `SELECT COUNT(*) FROM usage_people`), 1)
}

// Two programs that write the same counts at the same time lose none.
func TestUsageIsAddedByTwo(t *testing.T) {
	t.Parallel()

	s, db := itStore(t)
	rows := []usage.Row{}

	for _, k := range usage.Keys() {
		rows = append(rows, usage.Row{Day: time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC), What: k, N: 1})
	}

	errs := make(chan error)

	for range 2 {
		go func() {
			for range 20 {
				if err := s.SaveUsage(context.Background(), rows, nil); err != nil {
					errs <- err

					return
				}
			}

			errs <- nil
		}()
	}

	for range 2 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}

	got := map[int]bool{}

	each(t, db, `SELECT DISTINCT n FROM usage_days`, func(r *sql.Rows) error {
		var n int
		err := r.Scan(&n)
		got[n] = true

		return err
	})

	if !maps.Equal(got, map[int]bool{40: true}) {
		t.Errorf("counts are %v, want each 40", got)
	}
}

func each(t *testing.T, db *sql.DB, q string, scan func(*sql.Rows) error) {
	t.Helper()

	rows, err := db.QueryContext(itCtx, q)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	for rows.Next() {
		if err := scan(rows); err != nil {
			t.Fatal(err)
		}
	}
}
