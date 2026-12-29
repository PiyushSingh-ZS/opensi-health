package official

import (
	"io/fs"
	"strings"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// shipped is the official monitor of a service of the shipped catalog.
func shipped(t *testing.T, slug string) *catalog.Monitor {
	t.Helper()

	names, _ := fs.Glob(opensi.ConfigFS, "catalog/*.yaml")
	files, kinds := map[string][]byte{}, map[string]bool{catalog.KindOfficial: true, catalog.KindHTTP: true}

	for _, n := range names {
		b, err := fs.ReadFile(opensi.ConfigFS, n)
		if err != nil {
			t.Fatal(err)
		}

		files[n] = b
		for _, m := range kindRE.FindAllSubmatch(b, -1) {
			kinds[string(m[1])] = true
		}
	}

	c, err := catalog.Parse(files, kinds)
	if err != nil {
		t.Fatal(err)
	}

	for _, m := range c.Monitors {
		if m.Mode == catalog.ModeOfficial && c.ServiceByID(m.ServiceID).Slug == slug {
			copied := *m

			return &copied
		}
	}

	t.Fatalf("no official source of %s", slug)

	return nil
}

// A supplier's part that a page lists beside the service's own says nothing of
// the service: not for a service listed before (netlify) nor for a new one
// (voiceflow, bubble).
func TestASuppliersPartIsNotTheService(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	for slug, c := range map[string]struct{ own, theirs string }{
		"netlify":   {"API", "GitHub Webhooks"},
		"voiceflow": {"Voiceflow Creator", "OpenAI"},
		"bubble":    {"Bubble Editor", "SendGrid API v3"},
		"descript":  {"Web App", "Stripe"},
		"windsurf":  {"Cascade", "Netlify API"},
	} {
		page := func(own, theirs string, on ...string) string {
			list := ""
			for i, n := range on {
				if i > 0 {
					list += ","
				}

				list += `{"name":"` + n + `"}`
			}

			head := "none"
			if own != "operational" || theirs != "operational" {
				head = "critical"
			}

			return `{"status":{"indicator":"` + head + `","description":"x"},"components":[{"name":"` + c.own + `","status":"` + own +
				`"},{"name":"A part added later","status":"operational"},{"name":"` + c.theirs + `","status":"` + theirs + `"}],` +
				`"incidents":[{"id":"1","name":"Errors","status":"investigating","impact":"major","components":[` + list + `]}]}`
		}

		st := readAs(t, shipped(t, slug), page("operational", "major_outage", c.theirs), now)
		if st.State != probe.OfficialOperational || st.IncidentTitle != "" || st.Notices != "" || st.OtherTitle != "" {
			t.Errorf("%s: its supplier's outage reads %s %q", slug, st.State, st.IncidentTitle)
		}

		for name, body := range map[string]string{
			"an incident on both": page("partial_outage", "major_outage", c.theirs, c.own),
			"one that names none": page("partial_outage", "operational"),
		} {
			if st := readAs(t, shipped(t, slug), body, now); st.State != probe.OfficialPartial || st.Notices == "" {
				t.Errorf("%s, %s: %s, notices %q", slug, name, st.State, st.Notices)
			}
		}
	}
}

// The same on a Better Stack page, where the page's own state covers the
// supplier's part too.
func TestASuppliersPartOfABetterStackPageIsNotTheService(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	for slug, c := range map[string]struct{ own, theirs string }{
		"relevance-ai": {"Chat", "Pipedream"},
		"vapi":         {"Vapi API", "Deepgram"},
	} {
		// report is an open report on the parts of the ids named.
		page := func(aggregate, own, theirs string, on ...string) string {
			report := ""
			if on != nil {
				affected := ""
				for i, id := range on {
					if id == "" {
						continue
					}

					if i > 0 {
						affected += ","
					}

					affected += `{"status_page_resource_id":"` + id + `","status":"downtime"}`
				}

				report = `,{"id":"r","type":"status_report","attributes":{"title":"Errors","aggregate_state":"downtime","starts_at":"2026-12-29T11:00:00Z"},` +
					`"relationships":{"status_updates":{"data":[{"id":"u"}]}}},{"id":"u","type":"status_update","attributes":{"message":"x","published_at":"2026-12-29T11:00:00Z","affected_resources":[` + affected + `]}}`
			}

			return `{"data":{"attributes":{"aggregate_state":"` + aggregate + `"}},"included":[` +
				`{"id":"1","type":"status_page_resource","attributes":{"public_name":"` + c.own + `","status":"` + own + `"}},` +
				`{"id":"2","type":"status_page_resource","attributes":{"public_name":"` + c.theirs + `","status":"` + theirs + `"}}` + report + `]}`
		}

		m := shipped(t, slug)
		for name, body := range map[string]string{
			"a part":               page("downtime", "operational", "downtime"),
			"a report on it alone": page("downtime", "operational", "downtime", "2"),
		} {
			st := readAs(t, m, body, now)
			if st.State != probe.OfficialOperational || st.IncidentTitle != "" || st.Notices != "" || st.IncidentParts != "" {
				t.Errorf("%s, %s: %s %q %q", slug, name, st.State, st.IncidentTitle, st.IncidentParts)
			}
		}

		reported := func(state, body string) string {
			return strings.Replace(body, `"title":"Errors","aggregate_state":"downtime"`, `"title":"Errors","aggregate_state":"`+state+`"`, 1)
		}

		for name, k := range map[string]struct{ body, want string }{
			"its own part":                         {page("downtime", "degraded", "downtime"), probe.OfficialDegraded},
			"a report on both":                     {page("downtime", "operational", "downtime", "2", "1"), probe.OfficialPartial},
			"a report of downtime that names none": {page("downtime", "operational", "downtime", ""), probe.OfficialPartial},
			"a degraded report on both":            {reported("degraded", page("downtime", "operational", "downtime", "2", "1")), probe.OfficialDegraded},
			"a report on theirs, now up":           {page("downtime", "operational", "operational", "2"), probe.OfficialOperational},
			"maintenance of theirs, now up":        {reported("maintenance", page("maintenance", "operational", "operational", "2")), probe.OfficialOperational},
		} {
			if st := readAs(t, m, k.body, now); st.State != k.want {
				t.Errorf("%s, %s: %s, want %s", slug, name, st.State, k.want)
			}
		}
	}
}

// A headline that reports a problem with no incident and no excluded part
// behind it may be of the service; and Fly.io's link to Stripe is its own.
func TestAHeadlineNothingElseExplains(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	page := func(head, own, theirs, incidents string) string {
		return `{"status":{"indicator":"` + head + `","description":"x"},"components":[{"name":"Machines API","status":"operational"},` +
			`{"name":"Stripe API Connection","status":"` + own + `"},{"name":"Upstash for Redis","status":"` + theirs + `"}],"incidents":[` + incidents + `]}`
	}
	only := `{"id":"1","name":"Errors","status":"investigating","impact":"major","components":[{"name":"Upstash for Redis"}]}`

	for name, c := range map[string]struct{ body, want string }{
		"a minor headline alone":       {page("minor", "operational", "operational", ""), probe.OfficialDegraded},
		"a critical headline alone":    {page("critical", "operational", "operational", ""), probe.OfficialPartial},
		"an excluded part is bad":      {page("critical", "operational", "major_outage", ""), probe.OfficialOperational},
		"an incident on it alone":      {page("critical", "operational", "operational", only), probe.OfficialOperational},
		"the link to Stripe":           {page("minor", "degraded_performance", "operational", ""), probe.OfficialDegraded},
		"the link, and theirs bad too": {page("major", "partial_outage", "major_outage", ""), probe.OfficialPartial},
	} {
		if st := readAs(t, shipped(t, "fly-io"), c.body, now); st.State != c.want {
			t.Errorf("%s: %s, want %s", name, st.State, c.want)
		}
	}
}
