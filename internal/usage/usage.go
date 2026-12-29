// Package usage counts which parts of the site people use, and how far they
// come on the ways through it, for /admin/usage.
//
// It keeps numbers and nobody. What tells one visitor from another for a day
// is a keyed hash of the network address and the browser's name, held in
// memory alone; its key is made at random when the day (UTC) starts, is never
// written, and is gone with the hashes when the day is over or the program
// stops. So nobody can turn a hash back, and no two days can be joined. What
// is stored is a count per day and measure. No cookie is set and nothing is
// read from the browser's storage.
//
// A visit counts once a person is seen in it: the page's own script says so
// when somebody moves, scrolls, touches or types (see Here). What only fetches
// pages never does.
//
// No request waits for the database: the counts are written by Flush, once a
// minute, and only when there is something to write.
package usage

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/analytics"
	"github.com/opensi-health/opensi-health/internal/httpx"
)

const (
	// HerePath is where a page's script says that a person is there.
	HerePath = "/here"
	// oursParam on any page keeps the browser that opened it out of the
	// day's counts: a check of a release opens its first page with it.
	oursParam = "ours"

	// Keep is how many days the counts are kept, and KeepActive how many the
	// days on which an account was used: a quarter and the week before it.
	Keep       = 400
	KeepActive = 100

	// maxHeld is how many visitors of a day are held at most, and how many
	// programs beside them, some 100 bytes each. idle is how long one who may
	// be no person is held.
	maxHeld = 20000
	idle    = 30 * time.Minute
	// PerNetwork is how many visits a day one network can bring, so that a
	// program with a hundred names is not a hundred people. heldBySite is how
	// many it can have held, people or not: nobody can take all the places.
	PerNetwork = 40
	heldBySite = 200
)

// Row is what was counted for a measure on one day since the last write: an
// addition to its row, which can be negative.
type Row struct {
	Day  time.Time
	What string
	N    int64
}

// Active is a day on which somebody used their account.
type Active struct {
	Day  time.Time
	User uint64
}

// Saver stores them. *store.Store implements it.
type Saver interface {
	SaveUsage(ctx context.Context, rows []Row, active []Active) error
}

// visitor is what is held for one browser of a day.
type visitor struct {
	did  uint64 // features
	call uint64 // features used as a program
	far  [wayCount]uint8
	real bool   // a person was seen
	ours bool   // counts for nothing
	net  uint32 // as an operator's are found
	site uint32 // as limits count it: wider, where one can have many networks
	at   int64  // when it was last seen, unix
	// answers are those it got as a program, by feature, so that they can be
	// taken back.
	answers map[int]int64
}

type measure struct {
	day  int64
	what string
}

type person struct {
	day  int64
	user uint64
}

// Counter counts. A nil one counts nothing.
type Counter struct {
	now    func() time.Time
	origin string // of the site

	mu      sync.Mutex
	day     int64
	key     [32]byte
	held    map[uint64]*visitor
	asked   map[uint64]*visitor // programs
	bySite  map[uint32]int      // of both, how many are held
	brought map[uint32]int      // visits, by site
	ours    map[uint32]bool     // networks an operator signed in from
	people  map[uint64]bool
	begun   bool // the measures' first day is stored
	pending map[measure]int64
	active  map[person]bool
}

// New builds a counter for the site at baseURL.
func New(baseURL string, now func() time.Time) *Counter {
	return &Counter{now: now, origin: strings.TrimRight(baseURL, "/"), pending: map[measure]int64{}, active: map[person]bool{}}
}

// today starts a new day where one began: what was held of the last one is
// forgotten, its key with it. The caller holds the lock.
func (c *Counter) today(now time.Time) {
	day := now.UTC().Truncate(24 * time.Hour).Unix()
	if day == c.day {
		return
	}

	c.day = day
	c.held, c.asked, c.bySite, c.brought, c.ours, c.people = map[uint64]*visitor{}, map[uint64]*visitor{}, map[uint32]int{}, map[uint32]int{}, map[uint32]bool{}, map[uint64]bool{}

	// Without a key nothing could be told apart, and it never fails.
	_, _ = rand.Read(c.key[:])
}

func (c *Counter) hash(parts ...string) uint64 {
	h := hmac.New(sha256.New, c.key[:])
	for _, p := range parts {
		_, _ = io.WriteString(h, p)
		_, _ = h.Write([]byte{0})
	}

	return binary.BigEndian.Uint64(h.Sum(nil))
}

func (c *Counter) network(ip string) uint32 { return uint32(c.hash("net", httpx.Network(ip)) >> 32) }

// visitor finds or adds the browser behind a request; nil when the day holds
// as many as it can. The caller holds the lock.
func (c *Counter) visitor(ex *httpx.Exchange, now time.Time) *visitor {
	return c.hold(c.held, ex, c.hash("who", httpx.Network(ex.IP), ex.Header.Get("User-Agent")), now)
}

// caller is the same for programs, which all of one network are one: they
// call themselves what they like.
func (c *Counter) caller(ex *httpx.Exchange, now time.Time) *visitor {
	return c.hold(c.asked, ex, c.hash("asks", httpx.Network(ex.IP)), now)
}

func (c *Counter) hold(in map[uint64]*visitor, ex *httpx.Exchange, id uint64, now time.Time) *visitor {
	v := in[id]
	if v == nil {
		site := uint32(c.hash("site", httpx.Site(ex.IP)) >> 32)

		if c.bySite[site] >= heldBySite {
			return nil
		}

		if len(in) >= maxHeld {
			c.add(fullKey, 1)

			return nil
		}

		n := c.network(ex.IP)
		v = &visitor{net: n, site: site, ours: c.ours[n]}
		in[id] = v
		c.bySite[site]++
	}

	v.at = now.Unix()

	return v
}

func (c *Counter) add(what string, n int64) {
	k := measure{c.day, what}
	if c.pending[k] += n; c.pending[k] == 0 {
		delete(c.pending, k)
	}
}

// count adds what a visitor did to the day, times by (1, or -1 to take it
// back). was is what counted already.
func (c *Counter) count(v *visitor, was visitor, by int64) {
	for i, f := range Features {
		b := uint64(1) << i
		if v.did&^was.did&b != 0 {
			c.add(f.Key, by)
		}
	}

	for w, way := range Ways {
		for s := was.far[w] + 1; s <= v.far[w]; s++ {
			c.add(StepKey(way.Key, int(s)), by)
		}
	}
}

// did adds what a request amounts to. The caller holds the lock.
func (c *Counter) did(v *visitor, d did) {
	was := *v
	v.did |= d.features

	if d.page {
		v.far[wayAlerts] = max(v.far[wayAlerts], 1)
	}

	for _, m := range d.moves {
		if was.far[m.way] >= m.needs {
			v.far[m.way] = max(v.far[m.way], m.step)
		}
	}

	if v.real && !v.ours {
		c.count(v, was, 1)
	}
}

// called counts a program once a day for each feature it used.
func (c *Counter) called(v *visitor, calls uint64) {
	fresh := calls &^ v.call
	v.call |= calls

	for i, f := range Features {
		if b := uint64(1) << i; !v.ours && fresh&b != 0 {
			c.add(f.Key, 1)
		}

		// And every answer it got, for the line under the figure.
		if b := uint64(1) << i; !v.ours && calls&b != 0 {
			c.add(f.Key+AnswersSuffix, 1)

			if v.answers == nil {
				v.answers = map[int]int64{}
			}

			v.answers[i]++
		}
	}
}

// AnswersSuffix ends the measure of how many answers programs got.
const AnswersSuffix = ".n"

// seen makes a visitor one that counts.
func (c *Counter) seen(v *visitor) {
	if v.real || v.ours {
		return
	}

	if c.brought[v.site] >= PerNetwork {
		return
	}

	c.brought[v.site]++
	v.real = true
	v.far[wayAlerts] = max(v.far[wayAlerts], 1)

	c.add(VisitKey, 1)
	c.count(v, visitor{}, 1)
}

// drop takes back what a visitor counted for, and counts no more of it.
func (c *Counter) drop(v *visitor) {
	if v.ours {
		return
	}

	if v.real {
		c.add(VisitKey, -1)
		c.count(v, visitor{}, -1)
	}

	for i, f := range Features {
		if v.call&(1<<i) != 0 {
			c.add(f.Key, -1)
			c.add(f.Key+AnswersSuffix, -v.answers[i])
		}
	}

	v.ours = true
}

// ownRequest marks a request as the operators' own, for the counting after
// its handler.
const ownRequest = "usage.ours"

// Person notes that a signed-in person is behind a request. ours says that it
// is an operator, or an account of theirs: then neither this browser nor any
// other of the same network counts today. app says that an app asks for
// them: its address is the app maker's, and many people share it.
func (c *Counter) Person(ctx context.Context, user uint64, ours, app bool) {
	if c == nil || user == 0 {
		return
	}

	ex := httpx.From(ctx)
	if ex == nil || !app && !human(ex) {
		return
	}

	// A page that is open fetches itself again, with nobody there; and some
	// pages are never counted.
	if first, _, _ := strings.Cut(strings.TrimPrefix(ex.Path, "/"), "/"); !ours && !app && (silent[first] || ex.Method == http.MethodGet && ex.Header.Get("HX-Request") != "") {
		return
	}

	now := c.now()

	c.mu.Lock()
	defer c.mu.Unlock()

	c.today(now)

	if !ours {
		if !c.people[user] {
			c.people[user] = true
			c.active[person{c.day, user}] = true
		}

		return
	}

	ex.Once(ownRequest, func() any { return true })

	if app {
		return
	}

	n := c.network(ex.IP)
	if c.ours[n] {
		return
	}

	c.ours[n] = true

	for _, in := range []map[uint64]*visitor{c.held, c.asked} {
		for _, v := range in {
			if v.net == n {
				c.drop(v)
			}
		}
	}
}

// human reports whether a request can come from a person's browser.
func human(ex *httpx.Exchange) bool {
	agent := ex.Header.Get("User-Agent")

	return browser(agent) && !analytics.Automated(agent)
}

// Did notes an event that only its handler knows of. An event that is none
// of ours is none.
func (c *Counter) Did(ctx context.Context, event string) {
	d, ok := events[event]

	ex := httpx.From(ctx)
	if c == nil || !ok || ex == nil || !human(ex) {
		return
	}

	now := c.now()

	c.mu.Lock()
	defer c.mu.Unlock()

	c.today(now)

	if v := c.visitor(ex, now); v != nil {
		c.did(v, d)
	}
}

// Ours reports whether an address is an operator's or one that is nobody's:
// admins holds the operators’, and an address that only adds a
// "+word" to one of them, or a dot in a Gmail one, is theirs too. The domains
// kept for examples and tests, and the site's own, belong to no visitor.
func Ours(email string, admins []string, site string) bool {
	local, domain, ok := strings.Cut(strings.ToLower(strings.TrimSpace(email)), "@")
	if !ok {
		return false
	}

	if site != "" && (domain == site || strings.HasSuffix(domain, "."+site)) {
		return true
	}

	for _, d := range []string{"example.com", "example.net", "example.org", "example", "test", "invalid", "localhost"} {
		if domain == d || strings.HasSuffix(domain, "."+d) {
			return true
		}
	}

	me := plain(local, domain)

	for _, a := range admins {
		if l, d, ok := strings.Cut(strings.ToLower(strings.TrimSpace(a)), "@"); ok && plain(l, d) == me {
			return true
		}
	}

	return false
}

func plain(local, domain string) string {
	local, _, _ = strings.Cut(local, "+")
	if domain == "gmail.com" || domain == "googlemail.com" {
		local, domain = strings.ReplaceAll(local, ".", ""), "gmail.com"
	}

	return local + "@" + domain
}

// Middleware counts each request by its answer. It goes inside
// httpx.Middleware, whose Exchange it reads.
func (c *Counter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ex := httpx.From(r.Context())
		if c == nil || ex == nil {
			next.ServeHTTP(w, r)

			return
		}

		if r.URL.Path == HerePath {
			c.here(w, r, ex)

			return
		}

		if first, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/"); silent[first] {
			next.ServeHTTP(w, r)

			return
		}

		rec := &recorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		c.request(r, ex, rec)
	})
}

// request counts one that was answered.
func (c *Counter) request(r *http.Request, ex *httpx.Exchange, rec *recorder) {
	a := answer{status: rec.status, html: strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html"), location: rec.Header().Get("Location")}

	// A handler that wants another status than its framework's says so there.
	if s := ex.Status(); s != 0 && a.status >= 200 && a.status < 300 {
		a.status = s
	}

	d := read(r.Method, r.URL.Path, ex.Query.Get("q") != "", a)

	if r.Method == http.MethodPost && r.URL.Path == "/mcp" && a.status == http.StatusOK && asksTool(ex.Body) {
		d.calls = bit("mcp")
	}

	if own, _ := ex.Once(ownRequest, func() any { return false }).(bool); own && d.calls != 0 {
		return
	}

	// A badge on a page of ours, an answer a page of ours fetched, or a search
	// engine that reads everything.
	if site := r.Header.Get("Sec-Fetch-Site"); d.calls != 0 && (site == "same-origin" || site == "same-site" || crawler(ex.Header.Get("User-Agent"))) {
		return
	}

	browses := human(ex)

	switch {
	case d.calls != 0:
	case !browses, !d.page && d.features == 0 && len(d.moves) == 0:
		return
	// What a page fetches again while it is open, and what a browser fetches
	// before anybody asked.
	case r.Method == http.MethodGet && (r.Header.Get("HX-Request") != "" || strings.Contains(r.Header.Get("Sec-Purpose")+r.Header.Get("Purpose"), "prefetch")):
		return
	}

	now := c.now()

	c.mu.Lock()
	defer c.mu.Unlock()

	c.today(now)

	if d.calls != 0 {
		if v := c.caller(ex, now); v != nil {
			c.called(v, d.calls)
		}

		return
	}

	v := c.visitor(ex, now)
	if v == nil {
		return
	}

	if ex.Query.Has(oursParam) {
		c.drop(v)
	}

	c.did(v, d)
}

// asksTool reports whether a message to the MCP server asks it something: an
// app that is opened says hello and lists what there is by itself.
func asksTool(body []byte) bool { return bytes.Contains(body, []byte(`"tools/call"`)) }

// here is POST /here: the script of one of our pages saw a person. The body is
// empty, or names what was touched. The answer is empty either way.
func (c *Counter) here(w http.ResponseWriter, r *http.Request, ex *httpx.Exchange) {
	w.Header().Set("Cache-Control", "no-store")

	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)

		return
	}

	b, _ := io.ReadAll(io.LimitReader(r.Body, 32))
	w.WriteHeader(http.StatusNoContent)

	// A browser says which site asks; what doesn't is no page of ours.
	if from := r.Header.Get("Sec-Fetch-Site"); from != "same-origin" && (from != "" || r.Header.Get("Origin") != c.origin) || !human(ex) {
		return
	}

	now := c.now()

	c.mu.Lock()
	defer c.mu.Unlock()

	c.today(now)

	if v := c.visitor(ex, now); v != nil {
		c.did(v, touches[string(b)])
		c.seen(v)
	}
}

// sweep forgets who came a while ago and showed no sign of a person.
func (c *Counter) sweep(now time.Time) {
	before := now.Add(-idle).Unix()

	for id, v := range c.held {
		if v.real || v.at >= before {
			continue
		}

		delete(c.held, id)

		if c.bySite[v.site]--; c.bySite[v.site] == 0 {
			delete(c.bySite, v.site)
		}
	}
}

// Flush writes what was counted since the last time. What could not be
// written is written with the next one.
func (c *Counter) Flush(ctx context.Context, to Saver) error {
	if c == nil {
		return nil
	}

	now := c.now()

	c.mu.Lock()
	c.today(now)
	c.sweep(now)

	// The first time, every measure gets a row of the day it began with: a
	// nought from then on is a nought, and before it nothing was counted.
	first := !c.begun
	if first {
		for _, k := range Keys() {
			if _, ok := c.pending[measure{c.day, k}]; !ok {
				c.pending[measure{c.day, k}] = 0
			}
		}
	}

	pending, active := c.pending, c.active
	c.pending, c.active = map[measure]int64{}, map[person]bool{}
	c.begun = true
	c.mu.Unlock()

	if len(pending) == 0 && len(active) == 0 {
		return nil
	}

	err := to.SaveUsage(ctx, rowsOf(pending), activeOf(active))
	if err == nil {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if first {
		c.begun = false
	}

	for k, n := range pending {
		c.pending[k] += n
	}

	for p := range active {
		c.active[p] = true
	}

	return err
}

// rowsOf puts them in one order, so that two writers never wait for each
// other in a circle.
func rowsOf(m map[measure]int64) []Row {
	out := make([]Row, 0, len(m))
	for k, n := range m {
		out = append(out, Row{Day: time.Unix(k.day, 0).UTC(), What: k.what, N: n})
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].Day.Equal(out[j].Day) {
			return out[i].Day.Before(out[j].Day)
		}

		return out[i].What < out[j].What
	})

	return out
}

func activeOf(m map[person]bool) []Active {
	out := make([]Active, 0, len(m))
	for p := range m {
		out = append(out, Active{Day: time.Unix(p.day, 0).UTC(), User: p.user})
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].Day.Equal(out[j].Day) {
			return out[i].Day.Before(out[j].Day)
		}

		return out[i].User < out[j].User
	})

	return out
}

// recorder notes how a request was answered.
type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}

	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}

	return r.ResponseWriter.Write(b)
}

func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
