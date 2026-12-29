package web

import (
	"slices"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/wording"
)

// aboutBig reports whether a page of the site is about a big service outside
// its subject, or lists those.
func aboutBig(w *Web, path string) bool {
	path, _, _ = strings.Cut(path, "?")
	if path == "/tools/"+string(catalog.CatOther) {
		return true
	}

	for _, d := range w.Config.Get().Catalog.Services {
		if d.Category == catalog.CatOther && (strings.HasPrefix(path, "/is-"+d.Slug+"-down") || slices.Contains(strings.Split(path, "/"), d.Slug)) {
			return true
		}
	}

	s := w.Engine.Snapshot().Public()

	for _, inc := range s.Incidents {
		if strings.HasPrefix(path, incidentPath(inc)) {
			return bigDef(s.Catalog().ServiceByID(inc.ServiceID))
		}
	}

	return false
}

func TestPlainlyTakesTheTermOut(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		"Gmail: operational. Live Super Intelligence (AI) status from its official status page.": "Gmail: operational. Live status from its official status page.",
		"Slack incident: “Slow”. It is over. Super Intelligence (AI) status by OpenSI Health.":   "Slack incident: “Slow”. It is over. Status by OpenSI Health.",
		"Super Intelligence services":                                  "Services",
		`{"description":"Super Intelligence (AI) incident, recorded"}`: `{"description":"Incident, recorded"}`,
		"OpenSI stands for Open Super Intelligence.":                   "OpenSI stands for Open Super Intelligence.",
		"Is Zoom down? A live Super Intelligence (AI) answer":          "Is Zoom down? A live answer",
		"npm status": "npm status",
	} {
		if got := plainly(in); got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
	}
}

// Every page about one of them, and every picture and badge, is free of the
// term, and still names the site.
func TestNoPageOfABigServiceCallsItSuperIntelligence(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()
	n := 0

	for _, v := range s.Services {
		if !big(v) {
			continue
		}

		slug := v.Def.Slug

		paths := []string{"/status/" + slug, "/is-" + slug + "-down"}
		if slices.Contains(w.SitemapPaths(s), "/outages/"+slug) {
			paths = append(paths, "/outages/"+slug)
		}

		for _, path := range paths {
			body := page(t, w, path)
			n++

			// The footer says what OpenSI stands for, on every page.
			text := strings.ReplaceAll(visible(body), "Open Super Intelligence", "")
			for name, said := range map[string]string{
				"title": meta(body, `<title>([^<]*)</title>`), "description": meta(body, `<meta name="description" content="([^"]*)">`), "text": text,
			} {
				if said == "" || wording.Count(said) > 0 || (name != "text" && wordAI.MatchString(said)) {
					t.Errorf("%s: the %s calls it Super Intelligence, or is empty: %.200q", path, name, said)
				}
			}

			if title := meta(body, `<title>([^<]*)</title>`); !strings.HasSuffix(title, shortTail) {
				t.Errorf("%s: title %q", path, title)
			}
		}

		if res := do(t, w.badge, in{path: map[string]string{"slug": slug + ".svg"}}); wording.Count(res.body) > 0 {
			t.Errorf("the badge of %s calls it Super Intelligence", slug)
		}
	}

	if n < 60 {
		t.Fatalf("%d pages: the test proves little", n)
	}
}

// The home page counts AI services and leads to the others in one line, which
// says so when one of them has a problem.
func TestTheHomePageLeadsToTheBigServices(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	list := section(do(t, w.home, in{}).body, `id="watched"`)
	mustHave(t, "the list", list, `<a href="/tools/other">Other big services</a>, such as Gmail and Slack</p>`)

	for _, v := range s.Services {
		if big(v) && strings.Contains(list, `data-service="`+v.Def.Slug+`"`) {
			t.Errorf("%s is on the home page's list", v.Def.Slug)
		}
	}

	slack := svc("slack", "Slack", "", catalog.CatOther, status.Partial)
	zoom := svc("zoom", "Zoom", "", catalog.CatOther, status.Operational)
	one := &engine.Snapshot{Services: []*engine.Service{svc("openai", "OpenAI", "", catalog.CatLLM, status.Operational), slack, zoom}}

	if l := moreOf(one); l == nil || l.Bad != "Slack has a problem now" {
		t.Errorf("with Slack down the line is %+v", l)
	}

	zoom.Status = status.Degraded
	if l := moreOf(one); l.Bad != "Slack and Zoom have a problem now" {
		t.Errorf("with two down the line says %q", l.Bad)
	}

	if l := moreOf(one.AI()); l != nil {
		t.Errorf("without them there is a line: %+v", l)
	}

	if ai := one.AI(); len(ai.Services) != 1 || ai.Totals.Bad() != 0 || ai.Totals.Monitored != 1 {
		t.Errorf("the AI services are %d, with %+v", len(ai.Services), ai.Totals)
	}
}

// The site's share image is about the services its headline speaks of: one of
// the big ones beside them is not counted or shown, however it is.
func TestTheSitesShareImageLeavesTheBigServicesOut(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := *w.Engine.Snapshot().Public()
	before := w.shareOfSite(&s, now)

	s.Services = slices.Clone(s.Services)
	for i, v := range s.Services {
		if v.Def.Slug == "slack" {
			down := *v
			down.Status = status.Major
			s.Services[i] = &down
		}
	}

	got := w.shareOfSite(&s, now)
	if got.State != before.State || got.Status != before.Status || !slices.Equal(got.Logos, before.Logos) {
		t.Errorf("with Slack down the image says %+v, was %+v", got, before)
	}
}

// What is down among AI services comes before what is down beside them.
func TestTheBigServicesComeLast(t *testing.T) {
	t.Parallel()

	mk := func(slug string, c catalog.Category, st status.Status) tile {
		v := svc(slug, slug, "", c, st)

		return tile{V: v, Name: slug, Status: st}
	}

	got := subjectFirst(troubleFirst([]tile{
		mk("a", catalog.CatApp, status.Operational), mk("slack", catalog.CatOther, status.Major), mk("b", catalog.CatApp, status.Degraded), mk("zoom", catalog.CatOther, status.Operational),
	}))

	var order []string
	for _, tl := range got {
		order = append(order, tl.V.Def.Slug)
	}

	if want := []string{"b", "slack", "a", "zoom"}; !slices.Equal(order, want) {
		t.Errorf("the order is %v, want %v", order, want)
	}

	if last := catalog.Categories[len(catalog.Categories)-1]; last != catalog.CatOther {
		t.Errorf("the last group is %s", last)
	}
}

// A big service has no page of API error codes, and the answer there says so:
// not that its status could not be read.
func TestABigServiceHasNoErrorsPageAndSaysSo(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for _, slug := range []string{"slack", "gmail", "google-mail"} {
		got := do(t, w.errorsPage, in{path: map[string]string{"slug": slug}})
		if got.code != 404 || !strings.Contains(got.body, "no page of API error codes") || strings.Contains(got.body, "could not read") {
			t.Errorf("/errors/%s: %d %.200s", slug, got.code, section(got.body, "<main"))
		}
	}
}
