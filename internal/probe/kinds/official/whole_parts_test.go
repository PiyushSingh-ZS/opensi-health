package official

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// readAs reads a body as the official monitor m would, at a set time.
func readAs(t *testing.T, m *catalog.Monitor, body string, now time.Time) *probe.OfficialState {
	t.Helper()

	m.ID, m.Target = 1, "https://status.example.com/summary.json"
	r := New(probe.Deps{Client: probe.NewClient(answers{200, body}), Getenv: os.Getenv, Now: func() time.Time { return now }}).
		Probe(context.Background(), m)

	if r.Official == nil {
		t.Fatalf("not read: %s", r.Class)
	}

	return r.Official
}

// One part out, whatever the page's headline says of it, is not all of a
// platform out.
func TestOnePartOutIsNotAllOfAPlatformOut(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	summary := func(a, b string) string {
		return `{"status":{"indicator":"critical","description":"Major Service Outage"},` +
			`"components":[{"name":"Scout","status":"` + a + `"},{"name":"Hub","status":"` + b + `"}],` +
			`"incidents":[{"id":"1","name":"Scout is down","status":"investigating","impact":"critical","components":[{"name":"Scout"}]}]}`
	}
	instatus := `{"page":{"status":"HASISSUES"},"activeIncidents":[{"id":"1","name":"Region down","impact":"MAJOROUTAGE","status":"INVESTIGATING"}]}`

	docker := func() *catalog.Monitor {
		return &catalog.Monitor{Format: "incidentio", Whole: true, MajorIfAllOut: true}
	}

	for name, c := range map[string]struct {
		m    *catalog.Monitor
		body string
		want string
	}{
		"one part out":                {docker(), summary("major_outage", "operational"), probe.OfficialPartial},
		"a part marked less":          {docker(), summary("major_outage", "degraded_performance"), probe.OfficialPartial},
		"every part out":              {docker(), summary("major_outage", "major_outage"), probe.OfficialMajor},
		"instatus":                    {&catalog.Monitor{Format: "instatus", Whole: true}, instatus, probe.OfficialPartial},
		"instatus, not whole":         {&catalog.Monitor{Format: "instatus"}, instatus, probe.OfficialMajor},
		"a platform listed as it was": {&catalog.Monitor{Format: "statuspage", Whole: true}, summary("major_outage", "operational"), probe.OfficialMajor},
	} {
		st := readAs(t, c.m, c.body, now)
		if st.State != c.want {
			t.Errorf("%s: %s, want %s", name, st.State, c.want)
		}

		for _, n := range probe.UnpackNotices(st.Notices) {
			if severity[n.State] > severity[c.want] {
				t.Errorf("%s: its incident is %s, want at most %s", name, n.State, c.want)
			}
		}
	}
}

// The shipped services this is for are marked so.
func TestTheNewPlatformsAreNeverAllOutForOnePart(t *testing.T) {
	want := map[string]bool{"docker": true, "bubble": true, "extend": true, "legora": true, "hebbia": true, "deno-deploy": true,
		"mathpix": true, "copyleaks": true, "elicit": true, "graphite": true, "descope": true, "recraft": true, "soniox": true}

	files, err := opensi.ConfigFS.ReadDir("catalog")
	if err != nil {
		t.Fatal(err)
	}

	seen := 0

	for _, f := range files {
		b, err := opensi.ConfigFS.ReadFile("catalog/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}

		for _, block := range strings.Split(string(b), "\n- slug: ") {
			slug, _, _ := strings.Cut(block, "\n")
			if !want[strings.Trim(slug, `"`)] {
				continue
			}

			seen++

			held := strings.Contains(block, "format: instatus") && strings.Contains(block, "whole: true") ||
				strings.Contains(block, "major_if_all_out: true")
			if !held {
				t.Errorf("%s can read as all out for one part", slug)
			}
		}
	}

	// Docker is in the group of the other big services.
	if seen < len(want)-1 {
		t.Errorf("found %d of the services", seen)
	}
}

// On the feed of a whole platform an open incident comes before maintenance,
// and the maintenance of one place is not the platform's.
func TestMaintenanceOfOnePlaceIsNotThePlatforms(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	item := func(n, title, text, at string) string {
		return `<item><title>` + title + `</title><description>` + text + `</description><pubDate>` + at + `</pubDate>` +
			`<link>https://status.example.com/incidents/` + n + `</link></item>`
	}
	window := item("2", "Scheduled maintenance in Sydney", "In progress: we are working on the Sydney region.", "Tue, 29 Dec 2026 11:00:00 +0000")
	all := item("3", "Scheduled maintenance", "In progress: all services will be unavailable.", "Tue, 29 Dec 2026 11:00:00 +0000")
	incident := item("1", "Errors when saving", "We are seeing errors.", "Tue, 29 Dec 2026 10:00:00 +0000")

	for name, c := range map[string]struct {
		items string
		whole bool
		want  string
	}{
		"maintenance of one place":          {window, true, probe.OfficialOperational},
		"with an open incident":             {window + incident, true, probe.OfficialDegraded},
		"maintenance of all, with incident": {all + incident, true, probe.OfficialDegraded},
		"maintenance of all":                {all, true, probe.OfficialMaintenance},
		"a service that is no platform":     {window, false, probe.OfficialMaintenance},
	} {
		st := readAs(t, &catalog.Monitor{Format: "rss", Whole: c.whole}, `<rss><channel>`+c.items+`</channel></rss>`, now)
		if st.State != c.want {
			t.Errorf("%s: %s %q, want %s", name, st.State, st.Description, c.want)
		}
	}
}

// On a whole platform's feed an entry that speaks of maintenance and tells of
// a fault is an incident, and one that says the service is out is not left
// out.
func TestAFaultBesideMaintenanceIsNotLost(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	for _, c := range []struct{ title, text, category, want string }{
		{"Errors during scheduled maintenance", "Investigating - customers cannot log in", "", probe.OfficialDegraded},
		{"Service outage following maintenance", "Identified - all of Jira is down", "", probe.OfficialPartial},
		{"Emergency maintenance", "In progress - Jira is unavailable", "", probe.OfficialMaintenance},
		{"Emergency maintenance", "In progress - we are working on it", "", probe.OfficialMaintenance},
		{"Scheduled maintenance", "In progress - Jira will be unavailable", "", probe.OfficialMaintenance},
		{"Scheduled maintenance", "In progress - Jira’s database is moving. Jira is offline.", "", probe.OfficialMaintenance},
		{"Maintenance follow-up", "Monitoring - a fix is in place", "", probe.OfficialDegraded},
		{"Scheduled maintenance with expected downtime", "In progress - one region", "", probe.OfficialOperational},
		{"Scheduled maintenance, no downtime or errors expected", "In progress - one region", "", probe.OfficialOperational},
		{"Scheduled maintenance", "In progress - all services remain available", "", probe.OfficialOperational},
		{"Database maintenance to fix errors", "In progress - one region", "maintenance", probe.OfficialOperational},
	} {
		body := `<rss><channel><item><title>` + c.title + `</title><description>` + c.text + `</description><category>` + c.category +
			`</category><pubDate>Tue, 29 Dec 2026 11:00:00 +0000</pubDate><link>https://status.example.com/incidents/1</link></item></channel></rss>`
		st := readAs(t, &catalog.Monitor{Format: "rss", Whole: true, Calls: []string{"Jira"}}, body, now)

		if st.State != c.want || (c.want != probe.OfficialOperational) != (st.IncidentTitle != "") {
			t.Errorf("%q, %q: %s %q, want %s", c.title, c.text, st.State, st.IncidentTitle, c.want)
		}
	}
}

// The state of the newest update says whether an entry is work that was
// planned or an incident; without one the title's words do.
func TestPlannedWorkIsNoIncident(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	read := func(title, text string) *probe.OfficialState {
		body := `<rss><channel><item><title>` + title + `</title><description>` + text +
			`</description><pubDate>Tue, 29 Dec 2026 11:00:00 +0000</pubDate><link>https://status.example.com/incidents/1</link></item></channel></rss>`

		return readAs(t, &catalog.Monitor{Format: "rss", Whole: true, Calls: []string{"Jira"}}, body, now)
	}

	const running, later, none = "In progress - we are working on it", "Scheduled - we will do this work", "We are doing this work"

	for _, c := range []struct{ title, text string }{
		{"Scheduled maintenance: Jira unavailable", running},
		{"Scheduled maintenance: Jira unavailable", later},
		{"Scheduled maintenance, Jira will be down", running},
		{"Planned outage for scheduled maintenance", running},
		{"Scheduled maintenance - brief outage expected", running},
		{"Scheduled maintenance to fix known issues", running},
		{"Maintenance without errors or outages", running},
		{"Zero-downtime maintenance, no user-facing issues expected", running},
		{"Maintenance: errors are not expected", running},
		{"Maintenance without errors or outages", none},
		{"Zero-downtime maintenance, no user-facing issues expected", none},
		{"Maintenance: errors are not expected", none},
		{"Planned outage for scheduled maintenance", none},
		{"Scheduled maintenance: Jira unavailable", none},
		{"Errors during scheduled maintenance", "Completed - the work is done"},
		{"Scheduled maintenance, Jira will be down", none},
		{"Scheduled maintenance to fix known issues", none},
		{"Planned maintenance: users cannot log in for 10 minutes", none},
	} {
		if st := read(c.title, c.text); st.State != probe.OfficialOperational && st.State != probe.OfficialMaintenance || st.Notices != "" {
			t.Errorf("%q, %q: an incident: %s %q", c.title, c.text, st.State, st.IncidentTitle)
		}
	}

	for _, c := range []struct{ title, text string }{
		{"Errors during scheduled maintenance", "Investigating - customers cannot log in"},
		{"Service outage following maintenance", "Identified - all of Jira is down"},
		{"Login failures during maintenance", "Update - customers cannot log in"},
		{"Failing builds after maintenance", none},
		{"Problems after maintenance", none},
		{"Disruption during maintenance", none},
		{"Customers cannot sign in after maintenance", none},
		{"Maintenance failure", none},
		{"Outage due to scheduled maintenance overrun", none},
		{"Scheduled maintenance caused an outage", none},
		{"Scheduled maintenance overran: Jira unavailable", none},
		{"Scheduled maintenance: errors following the work", none},
	} {
		if st := read(c.title, c.text); st.Notices == "" {
			t.Errorf("%q, %q: not an incident: %s", c.title, c.text, st.State)
		}
	}
}

// Words of an emergency or of the service's name put maintenance on the whole
// only when they say no more than that.
func TestMaintenanceOfAPartIsNotOfTheWhole(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	for _, c := range []struct {
		title, text string
		whole       bool
	}{
		{"Emergency maintenance", "In progress - we are working on it", true},
		{"Jira emergency maintenance", "In progress - we are working on it", true},
		{"Emergency maintenance for Jira Product Discovery", "In progress - we are working on it", false},
		{"Emergency database maintenance", "In progress - we are working on it", false},
		{"Scheduled maintenance", "In progress - Jira will be unavailable.", true},
		{"Scheduled maintenance", "In progress - If Jira is unavailable, wait.", false},
		{"Scheduled maintenance", "In progress - Jira is unavailable in the Sydney office.", false},
		{"Scheduled maintenance", "In progress - Jira is down in Europe.", false},
	} {
		body := `<rss><channel><item><title>` + c.title + `</title><description>` + c.text +
			`</description><pubDate>Tue, 29 Dec 2026 11:00:00 +0000</pubDate></item></channel></rss>`
		st := readAs(t, &catalog.Monitor{Format: "rss", Whole: true, Calls: []string{"Jira"}}, body, now)

		if got := st.State == probe.OfficialMaintenance; got != c.whole {
			t.Errorf("%q, %q: %s, of the whole: want %v", c.title, c.text, st.State, c.whole)
		}
	}
}
