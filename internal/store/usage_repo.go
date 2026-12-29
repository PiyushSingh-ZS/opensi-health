package store

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/usage"
)

// How the site is used, for /admin/usage. Every statement here is system: it
// counts across accounts, and hands on numbers alone. What people keep to
// themselves (the name and address of their own services, whom an alert goes
// to) is not read.

// SaveUsage adds counts to their day's rows, and the days on which accounts
// were used. An account that is gone meanwhile is left out.
func (s *Store) SaveUsage(ctx context.Context, rows []usage.Row, active []usage.Active) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		for _, part := range parts(rows, 200) {
			args := make([]any, 0, len(part)*3)
			for _, r := range part {
				args = append(args, r.Day.UTC().Format(dayLayout), r.What, r.N)
			}

			if _, err := tx.ExecContext(ctx, `INSERT INTO usage_days (day, what, n) VALUES `+strings.TrimSuffix(strings.Repeat("(?,?,?),", len(part)), ",")+
				` AS new ON DUPLICATE KEY UPDATE n = usage_days.n + new.n`, args...); err != nil {
				return err
			}
		}

		for _, part := range parts(active, 200) {
			args := make([]any, 0, len(part)*2)
			for _, a := range part {
				args = append(args, a.Day.UTC().Format(dayLayout), a.User)
			}

			if _, err := tx.ExecContext(ctx, `INSERT IGNORE INTO usage_people (day, user_id) VALUES `+
				strings.TrimSuffix(strings.Repeat("(?,?),", len(part)), ","), args...); err != nil {
				return err
			}
		}

		return nil
	})
}

func parts[T any](all []T, size int) [][]T {
	var out [][]T
	for len(all) > size {
		out, all = append(out, all[:size]), all[size:]
	}

	if len(all) > 0 {
		out = append(out, all)
	}

	return out
}

// PruneUsage deletes what is older than package usage says it is kept.
func (s *Store) PruneUsage(ctx context.Context, now time.Time) error {
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM usage_days WHERE day < ?`, now.UTC().AddDate(0, 0, -usage.Keep).Format(dayLayout)); err != nil {
		return err
	}

	_, err := s.DB.ExecContext(ctx, `DELETE FROM usage_people WHERE day < ?`, now.UTC().AddDate(0, 0, -usage.KeepActive).Format(dayLayout))

	return err
}

// Pair is a figure of the period and of the one before it.
type Pair struct{ Now, Before int }

// Then is how many of some went one step further, by now.
type Then struct{ Of, Got int }

// UsageCount is a measure of package usage, with the first day it was counted.
type UsageCount struct {
	Pair
	Since time.Time
}

// UsageWeek is the people who used their account in the seven days from From,
// and how many of them did again in the seven days after.
type UsageWeek struct {
	From         time.Time
	Active, Back int
}

// UsageUse is a listed service that people's own services depend on, by its
// ID, and how many accounts say so.
type UsageUse struct {
	Service  uint32
	Accounts int
}

// UsageOwn is about people's own services: sums alone, over all accounts.
type UsageOwn struct {
	Services, Accounts   int // that there are now
	Down, Paused         int
	Added                Pair
	AddedBy, Removed     Pair // accounts that added one, services removed
	Every                map[time.Duration]int
	Uses                 []UsageUse
	OtherUses            int // listed services that too few name to say which
	WithUses, UsesByTeam int // services and accounts that name any
}

// usesLeast is how many accounts have to name a listed service before it is
// said which: of fewer, somebody who knows them could pick one out.
const usesLeast = 3

// Usage is all of the page.
type Usage struct {
	From   time.Time // the first day of the period; the one before is as long
	Counts map[string]UsageCount
	Left   int // accounts left out: operators' and tests'

	Accounts   Pair // new ones
	AlertTeams Pair // that set an alert
	Own        UsageOwn
	Paying     int  // teams that pay now
	Sold       Pair // plans sold

	Places   map[string]Pair // teams that got an alert, by the kind of place
	OwnTeams Pair            // teams whose services were checked
	Apps     Pair            // people who connected an AI app
	AppsOn   int             // people who have one connected
	Weekly   Pair            // who signed up for the weekly email
	WeeklyOn int
	Sites    Pair // pages made with Add your app
	Letters  Pair // written messages
	Waitlist Pair

	Alerted  Then // teams that set their first alert, and have had one
	AppUsed  Then // connections made, and used since
	Checked  Then // services added, and checked since
	SiteMine Then // pages made, and shown to be their owner's

	Weeks []UsageWeek // the newest last
}

// UsageAsk is what the page is asked for.
type UsageAsk struct {
	Now  time.Time
	Days int
	// Ours reports whether an address is an operator's or a test's.
	Ours func(email string) bool
	// Paying are the statuses of a subscription that pays.
	Paying []string
}

// Usage reads the page. It runs when an operator opens it and at no other
// time.
func (s *Store) Usage(ctx context.Context, ask UsageAsk) (Usage, error) {
	today := ask.Now.UTC().Truncate(24 * time.Hour)
	from := today.AddDate(0, 0, 1-ask.Days)
	before := from.AddDate(0, 0, -ask.Days)

	u := Usage{From: from, Counts: map[string]UsageCount{}, Places: map[string]Pair{}}
	u.Own.Every = map[time.Duration]int{}

	r := usageReader{Store: s, ctx: ctx, from: from, before: before}
	r.ours(ask.Ours)
	u.Left = len(r.users)

	r.counts(u.Counts)

	// Accounts, and what they set up. notUser and notTeam leave out ours.
	r.pair(&u.Accounts, `COUNT(IF(t.created_at >= ?, 1, NULL)), COUNT(IF(t.created_at < ?, 1, NULL)) FROM users t WHERE t.created_at >= ?`+r.notUser("t.id"))
	r.pair(&u.AlertTeams, `COUNT(DISTINCT IF(t.created_at >= ?, t.team_id, NULL)), COUNT(DISTINCT IF(t.created_at < ?, t.team_id, NULL)) FROM alert_rules t WHERE t.created_at >= ?`+r.notTeam("t.team_id"))
	r.pair(&u.Own.Added, `COUNT(IF(t.created_at >= ?, 1, NULL)), COUNT(IF(t.created_at < ?, 1, NULL)) FROM private_targets t WHERE t.created_at >= ? AND t.service = 1`+r.notTeam("t.team_id"))
	r.pair(&u.Own.AddedBy, `COUNT(DISTINCT IF(t.created_at >= ?, t.team_id, NULL)), COUNT(DISTINCT IF(t.created_at < ?, t.team_id, NULL)) FROM private_targets t WHERE t.created_at >= ? AND t.service = 1`+r.notTeam("t.team_id"))
	r.pair(&u.Own.Removed, `COUNT(IF(t.at >= ?, 1, NULL)), COUNT(IF(t.at < ?, 1, NULL)) FROM audit_log t WHERE t.at >= ? AND t.action = 'service.delete' AND t.outcome = 'ok'`+r.notTeam("t.team_id"))
	r.pair(&u.Sold, `COUNT(DISTINCT IF(t.sold_at >= ?, p.team_id, NULL)), COUNT(DISTINCT IF(t.sold_at < ?, p.team_id, NULL)) FROM subscription_prices t
		JOIN subscriptions p ON p.provider = t.provider AND p.external_id = t.external_id WHERE t.sold_at >= ?`+r.notTeam("p.team_id"))
	r.pair(&u.OwnTeams, `COUNT(DISTINCT IF(d.day >= DATE(?), t.team_id, NULL)), COUNT(DISTINCT IF(d.day < DATE(?), t.team_id, NULL)) FROM private_days d
		JOIN private_targets t ON t.id = d.target_id WHERE d.day >= DATE(?) AND t.service = 1`+r.notTeam("t.team_id"))
	r.pair(&u.Apps, `COUNT(DISTINCT IF(t.created_at >= ?, t.user_id, NULL)), COUNT(DISTINCT IF(t.created_at < ?, t.user_id, NULL)) FROM app_grants t WHERE t.created_at >= ?`+r.notUser("t.user_id"))
	r.pair(&u.Weekly, `COUNT(IF(t.confirmed_at >= ?, 1, NULL)), COUNT(IF(t.confirmed_at < ?, 1, NULL)) FROM newsletter_subscribers t WHERE t.confirmed_at >= ?`+r.notMail("t.email"))
	r.pair(&u.Sites, `COUNT(IF(t.created_at >= ?, 1, NULL)), COUNT(IF(t.created_at < ?, 1, NULL)) FROM sites t WHERE t.created_at >= ?`)
	r.pair(&u.Letters, `COUNT(IF(t.created_at >= ?, 1, NULL)), COUNT(IF(t.created_at < ?, 1, NULL)) FROM issue_reports t WHERE t.created_at >= ?`+r.notMail("t.email"))
	r.pair(&u.Waitlist, `COUNT(DISTINCT IF(t.created_at >= ?, t.email, NULL)), COUNT(DISTINCT IF(t.created_at < ?, t.email, NULL)) FROM waitlist t WHERE t.created_at >= ?`+r.notMail("t.email"))
	r.places(u.Places)

	r.one(`SELECT COUNT(DISTINCT t.team_id) FROM subscriptions t WHERE t.status IN (`+placeholders(len(ask.Paying))+`)`+r.notTeam("t.team_id"), texts(ask.Paying), &u.Paying)
	r.one(`SELECT COUNT(DISTINCT t.user_id) FROM app_grants t WHERE 1 = 1`+r.notUser("t.user_id"), nil, &u.AppsOn)
	r.one(`SELECT COUNT(*) FROM newsletter_subscribers t WHERE t.confirmed_at IS NOT NULL AND t.unsubscribed_at IS NULL`+r.notMail("t.email"), nil, &u.WeeklyOn)

	// What came of what began in the period. The last step can have been
	// taken on any day since.
	start := []any{T(from)}
	r.one(`SELECT COUNT(*), COALESCE(SUM(EXISTS (SELECT 1 FROM alert_deliveries d WHERE d.team_id = f.team_id AND d.created_at >= f.since AND d.event <> 'test' AND d.status IN ('sent', 'digested'))), 0)
		FROM (SELECT t.team_id, MIN(t.created_at) AS since FROM alert_rules t GROUP BY t.team_id) f WHERE f.since >= ?`+r.notTeam("f.team_id"), start, &u.Alerted.Of, &u.Alerted.Got)
	r.one(`SELECT COUNT(*), COUNT(t.used_at) FROM app_grants t WHERE t.created_at >= ?`+r.notUser("t.user_id"), start, &u.AppUsed.Of, &u.AppUsed.Got)
	r.one(`SELECT COUNT(*), COUNT(l.last_at) FROM private_targets t LEFT JOIN private_live l ON l.target_id = t.id WHERE t.service = 1 AND t.created_at >= ?`+r.notTeam("t.team_id"), start, &u.Checked.Of, &u.Checked.Got)
	r.one(`SELECT COUNT(*), COUNT(t.owner_at) FROM sites t WHERE t.created_at >= ?`, start, &u.SiteMine.Of, &u.SiteMine.Got)

	r.own(&u.Own)
	u.Weeks = r.weeks(today, max(1, (ask.Days+2)/7))

	return u, r.err
}

// usageReader reads one part after the other, and stops at the first error.
type usageReader struct {
	*Store
	ctx          context.Context
	from, before time.Time
	users        []any // the accounts left out
	mails        []any // and their addresses
	args         []any // of the statement being written
	err          error
}

func texts(list []string) []any {
	out := make([]any, len(list))
	for i, v := range list {
		out[i] = v
	}

	return out
}

func (r *usageReader) each(q string, args []any, scan func(scanner) error) {
	left := r.args
	r.args = nil

	if r.err != nil {
		return
	}

	rows, err := r.DB.QueryContext(r.ctx, q, append(args, left...)...)
	if err != nil {
		r.err = err

		return
	}
	defer rows.Close()

	for rows.Next() {
		if r.err = scan(rows); r.err != nil {
			return
		}
	}

	r.err = rows.Err()
}

func (r *usageReader) one(q string, args []any, into ...any) {
	r.each(q, args, func(row scanner) error { return row.Scan(into...) })
}

// pair reads a figure of the period and of the one before.
func (r *usageReader) pair(p *Pair, q string) {
	r.one(`SELECT `+q, []any{T(r.from), T(r.from), T(r.before)}, &p.Now, &p.Before)
}

func (r *usageReader) not(column string, list []any) string {
	if len(list) == 0 {
		return ""
	}

	r.args = append(r.args, list...)

	return ` AND ` + column + ` NOT IN (` + placeholders(len(list)) + `)`
}

func (r *usageReader) notUser(column string) string { return r.not(column, r.users) }
func (r *usageReader) notMail(column string) string { return r.not(column, r.mails) }

// notTeam leaves out the teams that one of ours owns. A team that nobody
// owns, whose alerts were set up without an account, stays.
func (r *usageReader) notTeam(column string) string {
	if len(r.users) == 0 {
		return ""
	}

	r.args = append(r.args, r.users...)

	return ` AND ` + column + ` NOT IN (SELECT o.id FROM teams o WHERE o.owner_id IN (` + placeholders(len(r.users)) + `))`
}

// ours finds the accounts that are left out.
func (r *usageReader) ours(is func(string) bool) {
	r.each(`SELECT id, email FROM users`, nil, func(row scanner) error {
		var (
			id    uint64
			email string
		)

		if err := row.Scan(&id, &email); err != nil {
			return err
		}

		if is != nil && is(email) {
			r.users, r.mails = append(r.users, id), append(r.mails, email)
		}

		return nil
	})
}

func (r *usageReader) counts(into map[string]UsageCount) {
	from, before := r.from.Format(dayLayout), r.before.Format(dayLayout)

	r.each(`SELECT what, DATE_FORMAT(MIN(day), '%Y-%m-%d'), CAST(SUM(IF(day >= ?, n, 0)) AS SIGNED), CAST(SUM(IF(day >= ? AND day < ?, n, 0)) AS SIGNED)
		FROM usage_days GROUP BY what`, []any{from, before, from}, func(row scanner) error {
		var (
			what, since string
			c           UsageCount
		)

		if err := row.Scan(&what, &since, &c.Now, &c.Before); err != nil {
			return err
		}

		at, err := time.Parse(dayLayout, since)
		if err != nil {
			return err
		}

		// Taken back can be more than was written: a write in between failed.
		c.Now, c.Before, c.Since = max(0, c.Now), max(0, c.Before), at
		into[what] = c

		return nil
	})
}

// places is how many teams got an alert by each kind of place.
func (r *usageReader) places(into map[string]Pair) {
	q := `SELECT c.kind, COUNT(DISTINCT IF(d.created_at >= ?, d.team_id, NULL)), COUNT(DISTINCT IF(d.created_at < ?, d.team_id, NULL))
		FROM alert_deliveries d JOIN alert_channels c ON c.id = d.channel_id
		WHERE d.status IN ('sent', 'digested') AND d.created_at >= ? AND d.event <> 'test'` + r.notTeam("d.team_id") + ` GROUP BY c.kind`

	r.each(q, []any{T(r.from), T(r.from), T(r.before)}, func(row scanner) error {
		var (
			kind string
			p    Pair
		)

		if err := row.Scan(&kind, &p.Now, &p.Before); err != nil {
			return err
		}

		into[kind] = p

		return nil
	})
}

// own sums up people's own services. No name, address or account is read.
func (r *usageReader) own(o *UsageOwn) {
	r.one(`SELECT COUNT(*), COUNT(DISTINCT t.team_id), COUNT(t.paused_at) FROM private_targets t WHERE t.service = 1`+r.notTeam("t.team_id"), nil, &o.Services, &o.Accounts, &o.Paused)
	r.one(`SELECT COUNT(DISTINCT t.id) FROM private_outages o JOIN private_targets t ON t.id = o.target_id
		WHERE o.ended_at IS NULL AND t.service = 1 AND t.paused_at IS NULL`+r.notTeam("t.team_id"), nil, &o.Down)

	r.each(`SELECT t.every_s, COUNT(*) FROM private_targets t WHERE t.service = 1 AND t.paused_at IS NULL`+r.notTeam("t.team_id")+` GROUP BY t.every_s`, nil, func(row scanner) error {
		var every, n int
		if err := row.Scan(&every, &n); err != nil {
			return err
		}

		o.Every[time.Duration(every)*time.Second] += n

		return nil
	})

	named, teams := map[uint32]map[uint64]bool{}, map[uint64]bool{}

	r.each(`SELECT t.team_id, u.services FROM private_uses u JOIN private_targets t ON t.id = u.target_id WHERE t.service = 1`+r.notTeam("t.team_id"), nil, func(row scanner) error {
		var (
			team uint64
			list string
		)

		if err := row.Scan(&team, &list); err != nil {
			return err
		}

		ids := usesOf(list)
		if len(ids) == 0 {
			return nil
		}

		o.WithUses++
		teams[team] = true

		for _, id := range ids {
			if named[id] == nil {
				named[id] = map[uint64]bool{}
			}

			named[id][team] = true
		}

		return nil
	})

	o.UsesByTeam = len(teams)

	for id, by := range named {
		if len(by) < usesLeast {
			o.OtherUses++

			continue
		}

		o.Uses = append(o.Uses, UsageUse{Service: id, Accounts: len(by)})
	}

	sort.Slice(o.Uses, func(i, j int) bool {
		if o.Uses[i].Accounts != o.Uses[j].Accounts {
			return o.Uses[i].Accounts > o.Uses[j].Accounts
		}

		return o.Uses[i].Service < o.Uses[j].Service
	})
}

// weeks tells who came back: for each of the n weeks before the last seven
// days, how many used their account in it and again in the week after. Until
// the days of use were counted only sign-ins and changes say so, from the log
// of what accounts do.
func (r *usageReader) weeks(today time.Time, n int) []UsageWeek {
	first := today.AddDate(0, 0, 1-7*(n+1))
	used := make([]map[uint64]bool, n+1) // 0 is the last seven days

	for i := range used {
		used[i] = map[uint64]bool{}
	}

	q := `SELECT DISTINCT a.who, FLOOR(DATEDIFF(?, a.day) / 7) FROM (
			SELECT user_id AS who, day FROM usage_people WHERE day >= ?
			UNION SELECT actor_user_id, DATE(at) FROM audit_log WHERE at >= ? AND actor_user_id <> 0 AND outcome = 'ok'
		) a WHERE a.day <= ?` + r.notUser("a.who")
	last := today.Format(dayLayout)

	r.each(q, []any{last, first.Format(dayLayout), T(first), last}, func(row scanner) error {
		var (
			who  uint64
			week int
		)

		if err := row.Scan(&who, &week); err != nil {
			return err
		}

		if week >= 0 && week <= n {
			used[week][who] = true
		}

		return nil
	})

	out := make([]UsageWeek, 0, n)

	for i := n; i > 0; i-- {
		w := UsageWeek{From: today.AddDate(0, 0, 1-7*(i+1)), Active: len(used[i])}
		for who := range used[i] {
			if used[i-1][who] {
				w.Back++
			}
		}

		out = append(out, w)
	}

	return out
}
