package web

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The home page shows the newest incidents, at most homeRecentMax, each as the
// incidents page shows it, and links to the whole list. With none it shows
// neither the list nor its heading.
func TestTheHomePageShowsTheNewestIncidents(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	home := do(t, w.home, in{}).body

	incs := w.Engine.Snapshot().Public().Incidents
	if len(incs) == 0 {
		t.Fatal("the fixture has no incident: the test needs one")
	}

	latest := section(home, `id="latest"`)
	mustHave(t, "latest", latest, `href="/incidents/`+strconv.FormatUint(incs[0].ID, 10)+`"`)

	listed := w.listRows(w.Engine.Snapshot().Public(), listFilter{}, w.Now())
	if more := len(listed) - homeRecentMax; more > 0 {
		mustHave(t, "latest", latest, strconv.Itoa(more)+" more incidents")
	}

	week := weekOf(listed, w.Now())
	thisWeek := section(home, `id="week"`)
	mustHave(t, "this week", thisWeek, `<b class="num">`+strconv.Itoa(week.Incidents.Now)+`</b>`, strings.ReplaceAll(week.Incidents.Delta(), "+", "&#43;"), "vs the 7 days before")
	mustHave(t, "this week", thisWeek, `class="week-days"`)

	p := w.page("", "", "/")
	bare := *p.S
	bare.Incidents, p.S = nil, &bare

	body, err := w.html("home", w.homeOf(p))
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(body), `id="latest"`) {
		t.Error("a site with no incident shows a list of the latest")
	}
}

// The list is cut at homeRecentMax, keeps the order of the incidents page and
// leaves out a long-running regional event, which has no row of its own.
func TestTheLatestIncidentsAreCut(t *testing.T) {
	t.Parallel()

	rows := make([]listRow, homeRecentMax+3)
	for i := range rows {
		rows[i].I = &incident.Incident{ID: uint64(i + 1)}
	}

	long := listRow{}
	long.I = &incident.Incident{ID: 99}
	long.I.Detail.LongRunning = true
	rows = append([]listRow{long}, rows...)

	got := latestOf(rows)
	if len(got.Rows) != homeRecentMax || got.Rows[0].I.ID != 1 || got.Rows[homeRecentMax-1].I.ID != uint64(homeRecentMax) {
		t.Errorf("the latest are %d rows from %d", len(got.Rows), got.Rows[0].I.ID)
	}

	// the incidents page lists all nine, the long-running one too: four more than here
	if got.More != 4 {
		t.Errorf("%d more incidents, want 4", got.More)
	}

	if got := latestOf(rows[:3]); len(got.Rows) != 2 || got.More != 1 {
		t.Errorf("two incidents make %d rows and %d more", len(got.Rows), got.More)
	}
}

// "This week" counts the incidents of the last seven days against the seven
// days before: all of them, the major outages and the services they hit. The
// ranking is of the services with the most incidents this week, most first,
// each with its share of the largest; at most homeRankMax. One not begun, and
// a long-running regional event, are in nothing.
func TestThisWeekCountsAgainstTheWeekBefore(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour

	row := func(name string, ago time.Duration, level status.Status) listRow {
		r := listRow{}
		r.Name = name
		r.I = &incident.Incident{Service: name, ServiceName: name, Severity: level, Current: level, StartedAt: now.Add(-ago)}

		return r
	}

	long := row("Long", day, status.Major)
	long.I.Detail.LongRunning = true

	rows := []listRow{
		row("A", time.Hour, status.Major), row("A", 2*day, status.Degraded), row("A", 3*day, status.Partial),
		row("B", 4*day, status.Major), row("B", 5*day, status.Degraded),
		row("C", 6*day, status.Degraded),
		row("D", 6*day+23*time.Hour, status.Degraded),
		row("E", 6*day+23*time.Hour, status.Degraded),
		row("F", 6*day+23*time.Hour, status.Degraded),
		row("Old", 8*day, status.Major), row("Old", 9*day, status.Degraded), // the week before
		row("Older", 15*day, status.Major), // before that: in nothing
		row("Later", -time.Hour, status.Major),
		long,
	}

	w := weekOf(rows, now)

	if w.Incidents != (weekCell{Now: 9, Before: 2}) || w.Major != (weekCell{Now: 2, Before: 1}) || w.Hit != (weekCell{Now: 6, Before: 1}) {
		t.Errorf("the week is %+v %+v %+v", w.Incidents, w.Major, w.Hit)
	}

	if len(w.Rank) != homeRankMax {
		t.Fatalf("%d ranked, want %d", len(w.Rank), homeRankMax)
	}

	if a, b := w.Rank[0], w.Rank[1]; a.Name != "A" || a.N != 3 || a.Share != 100 || b.Name != "B" || b.N != 2 || b.Share != 67 {
		t.Errorf("the ranking starts %+v, %+v", a, b)
	}

	if w.More != 1 {
		t.Errorf("%d more services hit, want 1", w.More)
	}

	// fourteen days, oldest first, each a day back from now: the last seven
	// add up to the week's incidents, the seven before to the week before's.
	if len(w.Days) != 14 {
		t.Fatalf("%d days, want 14", len(w.Days))
	}

	recent, prior := 0, 0
	for i, d := range w.Days {
		if d.Recent != (i >= 7) {
			t.Errorf("day %d recent is %v", i, d.Recent)
		}

		if d.Recent {
			recent += d.N
		} else {
			prior += d.N
		}
	}

	if recent != w.Incidents.Now || prior != w.Incidents.Before {
		t.Errorf("the days add up to %d and %d, want %d and %d", recent, prior, w.Incidents.Now, w.Incidents.Before)
	}

	if last := w.Days[13]; last.N != 1 || !last.End.Equal(now) {
		t.Errorf("the last day is %+v, want the one incident of the last hour, ending now", last)
	}

	if w.Days[0].Share != 0 || w.Days[7].Share != 100 || w.Days[13].Share != 33 || w.Top != 3 {
		t.Errorf("shares %d, %d and %d of a top of %d", w.Days[0].Share, w.Days[7].Share, w.Days[13].Share, w.Top)
	}
}

// A week with no incident at all still has its fourteen days, every one at
// zero: zero is the answer, not a missing chart.
func TestAQuietWeekHasItsDays(t *testing.T) {
	t.Parallel()

	w := weekOf(nil, time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC))
	if len(w.Days) != 14 || w.Top != 0 || w.Days[13].Share != 0 || len(w.Rank) != 0 || w.More != 0 {
		t.Errorf("a quiet week is %+v", w)
	}
}

// A change is a direction, drawn as an arrow, and a signed size; no change is
// "flat", with no sign.
func TestAWeekCellSaysItsChange(t *testing.T) {
	t.Parallel()

	for c, want := range map[weekCell][2]string{
		{Now: 9, Before: 2}: {"up", "+7"},
		{Now: 2, Before: 5}: {"down", "−3"},
		{Now: 4, Before: 4}: {"flat", "flat"},
	} {
		if dir, delta := c.Dir(), c.Delta(); dir != want[0] || delta != want[1] {
			t.Errorf("%+v says %q %q, want %q %q", c, dir, delta, want[0], want[1])
		}
	}
}

// A day of the bars says its date and its count with the noun in the right
// number, and stands as high as its share: a quiet day has no bar at all.
func TestADayOfTheWeekSaysItself(t *testing.T) {
	t.Parallel()

	end := time.Date(2026, 12, 23, 9, 30, 0, 0, time.UTC)
	for d, want := range map[weekDay]string{
		{End: end, N: 0}:             "22 Dec, 0 incidents",
		{End: end, N: 1, Share: 25}:  "22 Dec, 1 incident",
		{End: end, N: 4, Share: 100}: "22 Dec, 4 incidents",
	} {
		if got := d.Says(); got != want {
			t.Errorf("%+v says %q, want %q", d, got, want)
		}

		if d.Y() != 100-d.Share {
			t.Errorf("%+v stands at %d", d, d.Y())
		}
	}

	// a day is named by the date it starts on: the 24 hours up to 09:30 on 23 Dec
	if got := (weekDay{End: end}).Label(); got != "22 Dec" {
		t.Errorf("the label is %q", got)
	}
}

// The week counts an incident from where the incidents list and the monthly
// report count it: its counted start. One the provider opened before we saw
// it counts in neither week. The edges: exactly now and exactly 7 days back
// are this week, a moment before 7 days back is the week before, exactly 14
// days back is the week before, and a moment before that is in nothing. An
// open incident that was major counts as major.
func TestTheWeekCountsFromTheCountedStart(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	week, prior := now.Add(-7*24*time.Hour), now.Add(-14*24*time.Hour)

	row := func(name string, at time.Time, level status.Status) listRow {
		r := listRow{}
		r.Name = name
		r.I = &incident.Incident{Service: name, ServiceName: name, Severity: level, Current: level, StartedAt: at}

		return r
	}

	already := row("Already", now.Add(-time.Hour), status.Major)
	already.I.Detail.AlreadyOpen = true

	eased := row("Eased", now.Add(-2*time.Hour), status.Major)
	eased.I.Current = status.Degraded

	w := weekOf([]listRow{
		row("Now", now, status.Degraded), row("Edge", week, status.Degraded),
		row("Before", week.Add(-time.Nanosecond), status.Degraded), row("Far", prior, status.Degraded),
		row("Gone", prior.Add(-time.Nanosecond), status.Degraded), already, eased,
	}, now)

	if w.Incidents != (weekCell{Now: 3, Before: 2}) || w.Major != (weekCell{Now: 1, Before: 0}) {
		t.Errorf("the week is %+v, major %+v", w.Incidents, w.Major)
	}

	if w.Days[13].N != 2 || w.Days[7].N != 1 || w.Days[6].N != 1 || w.Days[0].N != 1 {
		t.Errorf("the edges fall in days %d %d %d %d", w.Days[13].N, w.Days[7].N, w.Days[6].N, w.Days[0].N)
	}
}
