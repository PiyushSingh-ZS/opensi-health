package official

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// TestLiveCatalogSources reads every official source in the shipped catalog,
// live, through this prober, and fails for one that does not parse or, on a
// shared page, names a component the page does not have. It makes network
// calls, so it runs only when OPENSI_LIVE_CATALOG is set:
//
//	OPENSI_LIVE_CATALOG=1 go test ./internal/probe/kinds/official -run Live -v
//
// It prints one line for each source, "ok" or "FAILED" and why, and a count at
// the end. A page that reports a problem, however bad, was read: it is ok. A
// product of Google's dashboard is looked up in its list of products by its
// id, since an incident list that no longer holds an id reads as no incident.
// A feed's line gives the date of its newest entry, and the feeds with nothing
// newer than quietFeed are listed to be looked at: that fails nothing. The
// parts of each page marked major_if_all_out are printed, to be read: a part
// that is not of the service keeps it from ever reading as all out. So are the
// parts of each page read whole, or for no list of parts, that names another
// company we know: what is theirs must not be read as the service's. A part the
// catalog leaves out that its page no longer lists is printed, and fails
// nothing.
//
// It is how a new catalog entry is checked before it is added, and what
// .github/workflows/catalog-live.yml runs on a change to the catalog.
func TestLiveCatalogSources(t *testing.T) {
	if os.Getenv("OPENSI_LIVE_CATALOG") == "" {
		t.Skip("set OPENSI_LIVE_CATALOG=1 to read every official source live")
	}

	names, err := fs.Glob(opensi.ConfigFS, "catalog/*.yaml")
	if err != nil || len(names) == 0 {
		t.Fatalf("no embedded catalog: %v %v", names, err)
	}

	files := map[string][]byte{}

	for _, n := range names {
		b, err := fs.ReadFile(opensi.ConfigFS, n)
		if err != nil {
			t.Fatal(err)
		}

		files[n] = b
	}

	// Only this kind is registered in this package's tests; the others are
	// named so that the catalog parses. Only official monitors are probed.
	kinds := map[string]bool{catalog.KindOfficial: true, catalog.KindHTTP: true}
	for _, b := range files {
		for _, m := range kindRE.FindAllSubmatch(b, -1) {
			kinds[string(m[1])] = true
		}
	}

	c, err := catalog.Parse(files, kinds)
	if err != nil {
		t.Fatal(err)
	}

	client := probe.NewClient(nil)
	p := New(probe.Deps{Client: client, Getenv: os.Getenv, Now: time.Now})

	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		lines  = map[string]string{}
		failed []string
		quiet  []string
	)

	sem := make(chan struct{}, 8)
	known := companyNames(c)

	for _, m := range c.Monitors {
		if m.Mode != catalog.ModeOfficial {
			continue
		}

		wg.Add(1)

		go func(m *catalog.Monitor) {
			defer wg.Done()

			sem <- struct{}{}
			defer func() { <-sem }()

			svc := c.ServiceByID(m.ServiceID)
			names := svc.PageNames()

			said, why := readLive(p, client, m, names...)
			if why != "" {
				// Once more: one dropped connection is not a broken source.
				time.Sleep(liveRetry)

				said, why = readLive(p, client, m, names...)
			}

			slug := svc.Slug
			line := fmt.Sprintf("ok      %-22s %s", slug, said)
			old := false

			if why == "" && m.MajorIfAllOut {
				line += fmt.Sprintf("\n        parts of %s: %q", slug, partNames(client, m))
			}

			if why == "" && allParts(m) && !m.MajorIfAllOut {
				parts := slices.DeleteFunc(partNames(client, m), func(n string) bool { return containsFold(m.Excluded, n) })
				if theirs := othersNamed(parts, known, svc); len(theirs) > 0 {
					line += fmt.Sprintf("\n        parts of %s, which name %q: %q", slug, theirs, parts)
				}
			}

			if why == "" && m.Format == "rss" {
				newest := newestEntry(client, m)
				line += " " + newestWords(newest)
				old = quietSince(newest, time.Now())
			}

			if why == "" && len(m.Excluded) > 0 {
				if gone := unlisted(m.Excluded, partNames(client, m)); len(gone) > 0 {
					line += fmt.Sprintf("\n        left out of %s and no longer listed: %q", slug, gone)
				}
			}

			mu.Lock()
			defer mu.Unlock()

			if why != "" {
				line = fmt.Sprintf("FAILED  %-22s %s %s: %s", slug, m.Format, m.Target, why)
				failed = append(failed, slug)
			}

			if old {
				quiet = append(quiet, slug)
			}

			lines[slug+" "+m.Target] = line
		}(m)
	}

	wg.Wait()

	for _, k := range slices.Sorted(maps.Keys(lines)) {
		fmt.Println(lines[k])
	}

	slices.Sort(failed)
	fmt.Printf("%d official sources: %d ok, %d failed\n", len(lines), len(lines)-len(failed), len(failed))

	slices.Sort(quiet)
	fmt.Printf("to look at, %d feeds with no entry in %d days: %s\n", len(quiet), int(quietFeed.Hours()/24), strings.Join(quiet, " "))

	if len(failed) > 0 {
		t.Errorf("failed: %s", strings.Join(failed, " "))
	}
}

const liveRetry = 5 * time.Second

// readLive reads one source and says what it says, or why it could not be
// read. why is empty for a page that was read, whatever state it reports.
func readLive(p probe.Prober, client *probe.Client, m *catalog.Monitor, names ...string) (said, why string) {
	ctx, cancel := context.WithTimeout(context.Background(), probe.ProbeTimeout)
	defer cancel()

	r := p.Probe(ctx, m)

	switch {
	case r.Class == probe.OK && r.Official != nil:
	case r.HTTP == 0:
		return "", fmt.Sprintf("no answer (%s)", r.Class)
	case r.HTTP >= 300 && r.HTTP < 400:
		return "", fmt.Sprintf("HTTP %d: a redirect to another host, which is not followed", r.HTTP)
	case r.HTTP >= 200 && r.HTTP < 300:
		why = fmt.Sprintf("HTTP %d, but the answer is not readable as %s (%s)", r.HTTP, m.Format, r.Class)
		if missing := missingComponents(ctx, client, m, names...); len(missing) > 0 {
			why += fmt.Sprintf("; no component %q", missing)
		}

		return "", why
	default:
		return "", fmt.Sprintf("HTTP %d (%s)", r.HTTP, r.Class)
	}

	if missing := missingComponents(ctx, client, m, names...); len(missing) > 0 {
		return "", fmt.Sprintf("the page has no component %q", missing)
	}

	return fmt.Sprintf("%-11s %-14s %q %q", m.Format, r.Official.State, r.Official.Description, r.Official.IncidentTitle), ""
}

type answers struct {
	status int
	body   string
}

func (a answers) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: a.status, Body: io.NopCloser(strings.NewReader(a.body)), Header: http.Header{}, Request: r}, nil
}

// The live test fails for a source that cannot be read, never for what a page
// that was read reports.
func TestALivePageThatReportsAnOutageIsRead(t *testing.T) {
	m := &catalog.Monitor{ID: 1, Format: "statuspage", Target: "https://status.example.com/api/v2/summary.json"}

	read := func(status int, body string) (string, string) {
		client := probe.NewClient(answers{status, body})

		return readLive(New(probe.Deps{Client: client, Getenv: os.Getenv, Now: time.Now}), client, m)
	}

	said, why := read(200, `{"status":{"indicator":"critical","description":"Major Service Outage"},"components":[{"name":"API","status":"major_outage"}]}`)
	if why != "" || !strings.Contains(said, probe.OfficialMajor) {
		t.Errorf("an outage: %q, failed for %q", said, why)
	}

	for status, body := range map[int]string{200: "<html>gone</html>", 404: "", 503: ""} {
		if _, why := read(status, body); why == "" {
			t.Errorf("HTTP %d %q passes", status, body)
		}
	}
}

var kindRE = regexp.MustCompile(`kind:\s*([a-z.]+)`)

// missingComponents lists the components a summary-format source narrows to
// that its page does not list, and a product id of Google's dashboard that its
// list of products does not give to the service. A feed has no component list
// to check.
func missingComponents(ctx context.Context, client *probe.Client, m *catalog.Monitor, names ...string) []string {
	if m.Format == "gworkspace" {
		return missingProduct(ctx, client, m, names)
	}

	if m.Format != "statuspage" && m.Format != "incidentio" {
		return nil
	}

	target, one := splitComponent(m.Target)

	want := append([]string(nil), m.Components...)
	if one != "" {
		want = append(want, one)
	}

	if len(want) == 0 {
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return want
	}

	resp, release, err := client.Do(req)
	if err != nil {
		return want
	}
	defer release()
	defer resp.Body.Close()

	var s struct {
		Components []struct {
			Name string `json:"name"`
		} `json:"components"`
	}

	if json.NewDecoder(resp.Body).Decode(&s) != nil {
		return want
	}

	has := map[string]bool{}
	for _, c := range s.Components {
		has[strings.ToLower(strings.TrimSpace(c.Name))] = true
	}

	var missing []string

	for _, w := range want {
		if !has[strings.ToLower(strings.TrimSpace(w))] {
			missing = append(missing, w)
		}
	}

	return missing
}

// missingProduct looks a Google product's id up in the dashboard's
// products.json and compares the name it has there. It says what is wrong, or
// nothing.
func missingProduct(ctx context.Context, client *probe.Client, m *catalog.Monitor, names []string) []string {
	target, id := splitComponent(m.Target)
	wrong := func(why string) []string { return []string{id + ": " + why} }

	body, err := fetchLive(ctx, client, strings.Replace(target, "incidents.json", "products.json", 1))
	if err != nil {
		return wrong("products.json not read: " + err.Error())
	}

	var list struct {
		Products []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"products"`
	}

	if err := json.Unmarshal(body, &list); err != nil || len(list.Products) == 0 {
		return wrong("products.json lists no products")
	}

	for _, p := range list.Products {
		if p.ID != id {
			continue
		}

		if slices.ContainsFunc(names, func(n string) bool { return catalog.SameName(n, p.Title) }) {
			return nil
		}

		return wrong("products.json names it " + strconv.Quote(p.Title))
	}

	return wrong("not in products.json")
}

func fetchLive(ctx context.Context, client *probe.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	resp, release, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer release()
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	return io.ReadAll(io.LimitReader(resp.Body, bodyLimit))
}

// unlisted are the names a catalog entry leaves out that its page does not list.
func unlisted(excluded, parts []string) []string {
	return slices.DeleteFunc(slices.Clone(excluded), func(n string) bool { return containsFold(parts, n) })
}

// A name left out that the page has dropped is printed: it fails nothing.
func TestALivePartLeftOutAndGoneIsOnlyPrinted(t *testing.T) {
	m := &catalog.Monitor{ID: 1, Format: "statuspage", Target: "https://status.example.com/summary.json", Excluded: []string{"Stripe", "Gone"}}
	body := `{"status":{"indicator":"none"},"components":[{"name":"API","status":"operational"},{"name":"stripe","status":"operational"}]}`
	client := probe.NewClient(routes{"/summary.json": body})

	if _, why := readLive(New(probe.Deps{Client: client, Getenv: os.Getenv, Now: time.Now}), client, m); why != "" {
		t.Errorf("failed: %s", why)
	}

	if got := unlisted(m.Excluded, partNames(client, m)); !slices.Equal(got, []string{"Gone"}) {
		t.Errorf("unlisted %q", got)
	}
}

// allParts reports whether a source lists parts and is read for all of them.
func allParts(m *catalog.Monitor) bool {
	_, one := splitComponent(m.Target)

	return (m.Format == "statuspage" || m.Format == "incidentio" || m.Format == "betterstack") && len(m.Components) == 0 && one == ""
}

// suppliers are companies whose parts a status page often lists, beside those
// we have a service for.
var suppliers = []string{"AWS", "Amazon", "Google Cloud", "GCP", "Azure", "Cloudflare", "SendGrid", "Twilio", "Intercom", "imgix",
	"Stripe", "Mailgun", "Postmark", "Zendesk", "Algolia", "Segment", "Auth0", "Okta", "Datadog", "Fastly", "Heroku", "Vercel"}

// companyNames are the companies we know, by the names a part might use.
func companyNames(c *catalog.Catalog) []string {
	names := slices.Clone(suppliers)
	for _, s := range c.Services {
		names = append(names, s.Name, s.ShortName())
	}

	slices.Sort(names)

	return slices.Compact(names)
}

// othersNamed are the companies, other than the service's own, that the names
// of the parts hold as whole words.
func othersNamed(parts, known []string, svc *catalog.Service) []string {
	var out []string

	for _, name := range known {
		if slices.ContainsFunc(svc.PageNames(), func(own string) bool {
			return strings.Contains(strings.ToLower(own), strings.ToLower(name)) || strings.Contains(strings.ToLower(name), strings.ToLower(own))
		}) {
			continue
		}

		re := regexp.MustCompile(`(?i)(^|\W)` + regexp.QuoteMeta(name) + `($|\W)`)
		if slices.ContainsFunc(parts, re.MatchString) {
			out = append(out, name)
		}
	}

	return out
}

// A part that names another company is found, and the service's own is not.
func TestALivePartOfAnotherCompanyIsFound(t *testing.T) {
	svc := &catalog.Service{Name: "Bubble", Product: "Bubble app builder"}
	got := othersNamed([]string{"Bubble Editor", "AWS s3-us-east-2", "SendGrid API v3", "Stripes"}, []string{"AWS", "Bubble", "SendGrid", "Stripe"}, svc)

	if !slices.Equal(got, []string{"AWS", "SendGrid"}) {
		t.Errorf("found %q", got)
	}
}

// partNames are the parts a summary page lists, headings aside.
func partNames(client *probe.Client, m *catalog.Monitor) []string {
	ctx, cancel := context.WithTimeout(context.Background(), probe.ProbeTimeout)
	defer cancel()

	target, _ := splitComponent(m.Target)

	var (
		s     summary
		names []string
	)

	body, err := fetchLive(ctx, client, target)
	if err != nil {
		return names
	}

	if m.Format == "betterstack" {
		var page struct {
			Included []betterItem `json:"included"`
		}

		if json.Unmarshal(body, &page) == nil {
			for _, it := range page.Included {
				if it.Type == "status_page_resource" {
					names = append(names, it.Attributes.Name)
				}
			}
		}

		return names
	}

	if json.Unmarshal(body, &s) != nil {
		return names
	}

	for _, c := range s.Components {
		if !c.Group {
			names = append(names, c.Name)
		}
	}

	return names
}

// The names a live read prints are those of parts, not of their headings.
func TestALivePageNamesItsParts(t *testing.T) {
	m := &catalog.Monitor{ID: 1, Format: "incidentio", Target: "https://status.example.com/summary.json"}
	client := probe.NewClient(routes{"/summary.json": `{"components":[{"name":"Apps","group":true},{"name":"Hub"},{"name":"Docs"}]}`})

	if got := partNames(client, m); !slices.Equal(got, []string{"Hub", "Docs"}) {
		t.Errorf("parts %q", got)
	}
}

// quietFeed is how long a feed may post nothing before someone should look
// whether it is still the page the provider writes on.
const quietFeed = 180 * 24 * time.Hour

// newestEntry is the date of a feed's newest entry, zero when it has none that
// is dated or the feed can't be read again.
func newestEntry(client *probe.Client, m *catalog.Monitor) time.Time {
	ctx, cancel := context.WithTimeout(context.Background(), probe.ProbeTimeout)
	defer cancel()

	target, _ := splitComponent(m.Target)

	var (
		f      feed
		newest time.Time
	)

	body, err := fetchLive(ctx, client, target)
	if err != nil {
		return newest
	}

	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.Strict = false
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }

	if dec.Decode(&f) != nil {
		return newest
	}

	for _, it := range append(f.Items, f.Entries...) {
		if at := it.when(); at.After(newest) {
			newest = at
		}
	}

	return newest
}

func newestWords(at time.Time) string {
	if at.IsZero() {
		return "(no dated entry)"
	}

	return "(newest entry " + at.Format("2006-01-02") + ")"
}

// quietSince reports a feed to look at.
func quietSince(newest, now time.Time) bool { return newest.IsZero() || now.Sub(newest) > quietFeed }

// An id that Google's list of products does not give to the service fails: the
// incident list would read it as fine for ever.
func TestALiveGoogleProductIsLookedUpByItsID(t *testing.T) {
	m := &catalog.Monitor{ID: 1, Format: "gworkspace", Target: "https://status.example.com/dashboard/incidents.json#component=abc"}

	read := func(products string) string {
		client := probe.NewClient(routes{"/dashboard/incidents.json": "[]", "/dashboard/products.json": products})
		_, why := readLive(New(probe.Deps{Client: client, Getenv: os.Getenv, Now: time.Now}), client, m, "Gmail", "gemini-notebook")

		return why
	}

	for _, title := range []string{"Gmail", "Gemini Notebook"} {
		if why := read(`{"products":[{"id":"abc","title":"` + title + `"}]}`); why != "" {
			t.Errorf("%s: %q", title, why)
		}
	}

	for name, products := range map[string]string{
		"gone":            `{"products":[{"id":"xyz","title":"Gmail"}]}`,
		"another product": `{"products":[{"id":"abc","title":"Google Voice"}]}`,
		"no list":         `{}`,
		"not found":       "",
	} {
		if why := read(products); why == "" {
			t.Errorf("%s passes", name)
		}
	}
}

// A feed's newest entry is dated, and an old one is one to look at.
func TestALiveFeedSaysHowOldItsNewestEntryIs(t *testing.T) {
	m := &catalog.Monitor{ID: 1, Format: "rss", Target: "https://status.example.com/history.rss"}
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)

	for body, old := range map[string]bool{
		`<rss><channel><item><title>a</title><pubDate>Mon, 02 Mar 2026 10:00:00 +0000</pubDate></item></channel></rss>`: true,
		`<rss><channel><item><title>a</title><pubDate>Mon, 02 Mar 2026 10:00:00 +0000</pubDate></item>` +
			`<item><title>b</title><pubDate>Tue, 01 Dec 2026 10:00:00 +0000</pubDate></item></channel></rss>`: false,
		`<rss><channel></channel></rss>`: true,
	} {
		at := newestEntry(probe.NewClient(routes{"/history.rss": body}), m)
		if quietSince(at, now) != old {
			t.Errorf("%s: %s, to look at: %v", body, newestWords(at), !old)
		}
	}
}

// routes answers each path with its body, and any other or an empty one with
// a 404.
type routes map[string]string

func (r routes) RoundTrip(q *http.Request) (*http.Response, error) {
	a := answers{http.StatusOK, r[q.URL.Path]}
	if a.body == "" {
		a.status = http.StatusNotFound
	}

	return a.RoundTrip(q)
}
