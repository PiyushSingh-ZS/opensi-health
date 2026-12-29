package account

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Pro given for free through an app that an operator connected. It is the
// question of the waitlist's page and the answer to it (freepro_many.go), so
// the limits, who is left out, the emails and the log are the same. What the
// app adds is that nobody presses a button on our page: so it asks first, is
// told what would happen with a code, and the code gives just that, once and
// for ten minutes.
//
// An app is shown an address in part. Which one it is stands on the waitlist
// page, and the row's number names it exactly.

// ProScope is what an operator allows an app on top of AllScopes, by a tick of
// its own on the page that asks. No other connection has it, those from before
// it included, and an account that an agent opened never gets it.
const ProScope = "free_pro"

const (
	proWaitlistPath = "/admin/waitlist?feature=" + FeaturePlanPro

	// proAskLife is how long a code gives what it was shown with.
	proAskLife = 10 * time.Minute
	// proPage is how many people of the waitlist one answer lists.
	proPage = 100
	// ProMost is how many people one call can name. More is everybody.
	ProMost = 200
)

// ErrNoOperator is a call for these tools from anybody but an operator's own
// connection. To the caller there is no such tool.
var ErrNoOperator = errors.New("not an operator's connection")

// ProApp says whether this session is an operator's own connection, and
// whether they allowed it to give Pro. It is asked on every call: who is taken
// off the operators can do nothing more here from then on.
func (h *Handlers) ProApp(s *Session) (operator, allowed bool) {
	if !h.IsAdmin(s) || s.grant == 0 || s.key || s.Unclaimed || h.FreePros == nil {
		return false, false
	}

	return true, s.May(ProScope)
}

func (h *Handlers) proApp(s *Session) error {
	if _, ok := h.ProApp(s); !ok {
		return ErrNoOperator
	}

	return nil
}

// ProAppEnded reports whether a token was one of an operator who allowed this
// and only ran out: the app has to renew it before it asks what there is.
func (h *Handlers) ProAppEnded(ctx context.Context, token string) bool {
	if !h.AppsOn() || token == "" {
		return false
	}

	email, scope, ok, err := h.d.Store.AppTokenEnded(ctx, HashToken(token), h.d.Now())
	if err != nil {
		h.d.Logger.Errorf("account: a token that ran out: %v", err)
	}

	return ok && slices.Contains(strings.Fields(scope), ProScope) && h.IsAdmin(&Session{Email: email})
}

// partOf is what an app is shown of an address: enough to know somebody again,
// and too little to write to them or to say anything to the app. The name of a
// mail service that many people use is shown whole. Any other domain is cut like
// the rest: whoever joins can write what they like there.
func partOf(email string) string {
	at := strings.LastIndexByte(email, '@')
	if at < 1 {
		return "…"
	}

	name, domain := email[:at], email[at+1:]
	if _, many := inboxes[domain]; !many {
		dot := strings.LastIndexByte(domain, '.')
		last := domain[dot+1:]

		if len(last) > 3 {
			last = partOfWord(last)
		}

		domain = partOfWord(domain[:max(dot, 0)]) + "." + last
	}

	return partOfWord(name) + "@" + domain
}

// partOfWord keeps the ends of a word.
func partOfWord(w string) string {
	switch {
	case len(w) > 6:
		return w[:2] + "…" + w[len(w)-2:]
	case len(w) > 2:
		return w[:2] + "…"
	case w == "":
		return "…"
	}

	return w[:1] + "…"
}

// ProWaiting is one person on the waitlist for Pro.
type ProWaiting struct {
	ID     uint64
	Email  string // in part
	Joined time.Time
	// Why is why they can't be given it, or "".
	Why string
}

// ProWaitlist is who waits for Pro, those who joined first at the top.
type ProWaitlist struct {
	People []ProWaiting
	// Total are all of them, Can those who could be given it.
	Total, Can int
	// Page of Pages is what People holds.
	Page, Pages int
	// Open of Places are free.
	Open, Places int
	URL          string
}

// ProWaits lists who waits for Pro.
func (h *Handlers) ProWaits(ctx context.Context, s *Session, page int) (ProWaitlist, error) {
	var out ProWaitlist

	if err := h.proApp(s); err != nil {
		return out, err
	}

	list, err := h.FreePros.repo.FreeProHopes(ctx, FeaturePlanPro, nil, payingStatuses)
	if err != nil {
		return out, err
	}

	if out.Places, err = h.FreePros.places(ctx); err != nil {
		return out, err
	}

	open, err := h.FreePros.repo.FreeProOpen(ctx)
	if err != nil {
		return out, err
	}

	out.Open, out.Total, out.URL = max(out.Places-len(open), 0), len(list), h.base()+proWaitlistPath
	out.Pages = max((len(list)+proPage-1)/proPage, 1)
	out.Page = min(max(page, 1), out.Pages)

	for i, p := range list {
		why := leftOut(p)
		if why == "" {
			out.Can++
		}

		if i/proPage == out.Page-1 {
			out.People = append(out.People, ProWaiting{ID: p.ID, Email: partOf(p.Email), Joined: p.Joined, Why: why})
		}
	}

	return out, nil
}

// ProGift is what an app asks to give.
type ProGift struct {
	// Everybody on the waitlist, or People: numbers of ProWaiting, or whole
	// addresses that the operator named.
	Everybody bool
	People    []string
	// LastDay is a date such as 2027-03-31, or "" for the usual three months.
	LastDay string
	// Words go into the email. Quiet sends none.
	Words string
	Quiet bool
}

// ProAsked is what would happen, and the code that makes it happen.
type ProAsked struct {
	// Code is empty where nobody would get it.
	Code  string
	Until time.Time
	// People get it.
	People  []ProWaiting
	Skipped []ProWaiting
	// Wait are left without a place, and Open of Places are free now.
	Wait, Open, Places int
	Day                string
	// Subject and Text are the email to the first of them, NoMail why there
	// is none.
	Subject, Text, NoMail string
	Now, Later, ADay      int
	After                 string
	URL                   string
}

// ProGiven is what a code did.
type ProGiven struct {
	People []ProWaiting
	Day    string
	Mailed bool
	URL    string
}

// proAsks are the questions that wait for their answer. They live in this
// process alone: after a restart the app has to ask again.
type proAsks struct {
	mu   sync.Mutex
	asks map[string]*proAsk
}

type proAsk struct {
	grant uint64
	until time.Time
	in    giveMany
	names []string // whole addresses that the operator named

	// giving is held while the answer is carried out, so that the same code
	// sent twice at once finds what the first one did.
	giving sync.Mutex
	given  *ProGiven
}

// put keeps a question. A connection has one at a time.
func (p *proAsks) put(code string, a *proAsk, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.asks == nil {
		p.asks = map[string]*proAsk{}
	}

	for k, x := range p.asks {
		if now.After(x.until) || x.grant == a.grant {
			delete(p.asks, k)
		}
	}

	p.asks[code] = a
}

func (p *proAsks) get(code string, grant uint64, now time.Time) *proAsk {
	p.mu.Lock()
	defer p.mu.Unlock()

	a := p.asks[code]
	if a == nil || a.grant != grant || now.After(a.until) {
		return nil
	}

	return a
}

var (
	errProMany   = httpx.BadRequest("Nothing was given: name at most " + strconv.Itoa(ProMost) + " people in one call, or ask for everybody.")
	errProNobody = httpx.BadRequest("Say who gets it: everybody, or people by their number in pro_waitlist.")
	errProBoth   = httpx.BadRequest("Give either everybody or people, not both.")
	errProCode   = httpx.Error{Code: http.StatusConflict, Message: "Nothing was given now: that code can't be used any more, or was never given to this connection. If it was sent before, it may have given Pro then: ask again without confirm, and the answer says who has it. Show the user that answer, and use its new code only if they say yes."}
	errProDone   = httpx.Error{Code: http.StatusConflict, Message: "That was given already, a moment ago. Nothing more was given now. Call pro_waitlist to see who has it."}
)

// AskPro says what giving it would do. It changes nothing.
func (h *Handlers) AskPro(ctx context.Context, s *Session, g ProGift) (ProAsked, error) {
	if err := h.proApp(s); err != nil {
		return ProAsked{}, err
	}

	in := giveMany{List: FeaturePlanPro, All: g.Everybody, Last: strings.TrimSpace(g.LastDay), Note: "On the waitlist", Words: g.Words, Send: !g.Quiet, Token: httpx.Token(16)}
	if in.Last == "" {
		in.Last = h.d.Now().UTC().AddDate(0, freeProMonths, 0).Format(time.DateOnly)
	}

	switch {
	case g.Everybody && len(g.People) != 0:
		return ProAsked{}, errProBoth
	case !g.Everybody && len(g.People) == 0:
		return ProAsked{}, errProNobody
	case len(g.People) > ProMost:
		return ProAsked{}, errProMany
	}

	var named []string

	if !g.Everybody {
		var err error
		if in.IDs, named, err = h.proPeople(ctx, g.People); err != nil {
			return ProAsked{}, err
		}
	}

	return h.askPro(ctx, s, in, named)
}

// proPeople finds the rows of the waitlist that an app named.
func (h *Handlers) proPeople(ctx context.Context, raw []string) (ids []uint64, named []string, err error) {
	list, err := h.FreePros.repo.FreeProHopes(ctx, FeaturePlanPro, nil, payingStatuses)
	if err != nil {
		return nil, nil, err
	}

	for _, r := range raw {
		r = strings.TrimSpace(r)
		email, isEmail := NormalizeEmail(r)

		i := slices.IndexFunc(list, func(p store.FreeProHope) bool {
			return isEmail && p.Email == email || !isEmail && idText(p.ID) == r
		})
		if i < 0 {
			if isEmail {
				return nil, nil, httpx.BadRequest("Nobody was given Pro: " + email + " is not on the waitlist for Pro. To give it to somebody else, use " + h.base() + freeProPath + ".")
			}

			what := "one of those"
			if _, err := strconv.ParseUint(r, 10, 64); err == nil {
				what = "number " + r
			}

			return nil, nil, httpx.BadRequest("Nobody was given Pro: " + what + " is not on the waitlist for Pro. Call pro_waitlist for the numbers there are.")
		}

		if isEmail && !slices.Contains(named, email) {
			named = append(named, email)
		}

		if !slices.Contains(ids, list[i].ID) {
			ids = append(ids, list[i].ID)
		}
	}

	return ids, named, nil
}

func (h *Handlers) askPro(ctx context.Context, s *Session, in giveMany, named []string) (ProAsked, error) {
	from := fullName(s.Name)

	v, err := h.giveManyView(ctx, from, in)
	if err != nil {
		return ProAsked{}, err
	}

	places, err := h.FreePros.places(ctx)
	if err != nil {
		return ProAsked{}, err
	}

	shown := func(id uint64, email, why string) ProWaiting {
		w := ProWaiting{ID: id, Email: partOf(email), Why: why}
		// What the operator typed is no news to the app.
		if slices.Contains(named, email) {
			w.Email = email
		}

		return w
	}

	out := ProAsked{Wait: v.Wait, Open: v.Open, Places: places, Day: v.Day, NoMail: v.NoMail, URL: h.base() + proWaitlistPath}

	for i, p := range v.People {
		out.People = append(out.People, shown(v.Rows[i], p, ""))
	}

	for _, p := range v.Skipped {
		out.Skipped = append(out.Skipped, shown(p.ID, p.Email, p.Why))
	}

	if len(v.People) == 0 {
		return out, nil
	}

	if v.Mail != nil {
		// The email as it is for somebody whose name we don't know: the app is
		// not told it, nor the whole address.
		m := freeProMail(store.FreePro{Email: v.People[0], EndsAt: v.Ends, Words: v.Words}, h.freeProLetter(ctx, from, v.People[0]))
		out.Subject, out.Text = m.Subject, strings.ReplaceAll(m.Text, v.People[0], out.People[0].Email)
		out.Now, out.Later, out.ADay, out.After = v.Now, v.Later, v.ADay, v.After
	}

	in.Seen, in.Last, in.Words = v.shows(from), v.Last, v.Words
	out.Code, out.Until = httpx.Token(12), h.d.Now().Add(proAskLife)

	h.proAsks.put(out.Code, &proAsk{grant: s.grant, until: out.Until, in: in, names: named}, h.d.Now())

	return out, nil
}

// GivePro carries out what a code was shown with. Where that is not what would
// happen any more nothing is given, and the answer is the new question.
func (h *Handlers) GivePro(ctx context.Context, s *Session, code string) (*ProGiven, *ProAsked, error) {
	if err := h.proApp(s); err != nil {
		return nil, nil, err
	}

	a := h.proAsks.get(strings.TrimSpace(code), s.grant, h.d.Now())
	if a == nil {
		return nil, nil, errProCode
	}

	a.giving.Lock()
	defer a.giving.Unlock()

	// The app did not get our answer and sends the code again.
	if a.given != nil {
		return a.given, nil, nil
	}

	// Nor did we, though it was stored.
	if _, there, err := h.Outbox.repo.WrittenAs(ctx, a.in.Token); err != nil {
		return nil, nil, err
	} else if there {
		return nil, nil, errProDone
	}

	from := fullName(s.Name)

	again := func() (*ProGiven, *ProAsked, error) {
		in := a.in
		in.Token = httpx.Token(16)

		asked, err := h.askPro(ctx, s, in, a.names)

		return nil, &asked, err
	}

	v, err := h.giveManyView(ctx, from, a.in)
	if err != nil {
		return nil, nil, err
	}

	if len(v.People) == 0 || v.Seen != v.shows(from) {
		return again()
	}

	given, letter, err := h.giveAll(ctx, s, v, from)
	if errors.Is(err, errNobodyGets) {
		return again()
	}

	if err != nil {
		return nil, nil, err
	}

	out := &ProGiven{Day: v.Day, Mailed: letter != 0, URL: h.base() + freeProPath}

	for _, f := range given {
		w := ProWaiting{Email: partOf(f.Email)}
		if i := slices.Index(v.People, f.Email); i >= 0 {
			w.ID = v.Rows[i]
		}

		out.People = append(out.People, w)
	}

	a.given = out

	return out, nil, nil
}
