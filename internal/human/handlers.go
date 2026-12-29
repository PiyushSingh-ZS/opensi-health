package human

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/notify"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/web"
)

type view struct {
	snapshot
	stale bool
}

type Handler struct {
	accounts                 *account.Handlers
	payments                 *account.HumanPayments
	db                       *store.Store
	budget                   *notify.Dispatcher
	site                     *web.Web
	log                      account.Logger
	base                     string
	reads, writes, checkouts *httpx.Limiter
	client                   *http.Client
	visited                  atomic.Int64
	view                     atomic.Pointer[view]
}

func Register(app *gofr.App, a *account.Handlers, db *store.Store, budget *notify.Dispatcher, site *web.Web, base string) *Handler {
	h := &Handler{accounts: a, db: db, budget: budget, site: site, log: app.Logger(), base: strings.TrimRight(base, "/"),
		payments: a.Billing.HumanPayments(db, app.Config.Get("DODO_PRODUCT_HUMAN")),
		client:   account.GuardedClient(10 * time.Second), reads: httpx.NewLimiter(60, time.Minute),
		writes: httpx.NewLimiter(30, time.Minute), checkouts: httpx.NewLimiter(1, 15*time.Minute)}
	h.view.Store(&view{})
	app.GET("/human", h.page)
	app.POST("/human", h.change)
	return h
}

type day struct {
	Label string
	Times []slot
}

type listing struct {
	doctor
	Days []day
}

type choice struct{ Value, Label string }

var schedules = []choice{{anytime, "Any time"}, {saturday, "Saturdays"}, {morning, "9 to 9:45 am"}, {preferred, "Saturdays or 9 to 9:45 am"}}

func (v *view) choices() ([]choice, []string) {
	var targets []choice
	var specialties []string
	for _, d := range v.Doctors {
		if !slices.Contains(specialties, d.Specialty) {
			specialties = append(specialties, d.Specialty)
		}
	}
	slices.Sort(specialties)
	for _, s := range specialties {
		targets = append(targets, choice{"specialty/" + s, "All doctors in " + s})
	}
	for _, d := range v.Doctors {
		targets = append(targets, choice{d.ID, d.Name})
	}
	return targets, specialties
}

func label(list []choice, key string) string {
	for _, c := range list {
		if c.Value == key {
			return c.Label
		}
	}
	return ""
}

func (v *view) listings(now time.Time) []listing {
	byDoctor := map[string][]day{}
	var order []string
	for _, s := range v.Slots {
		if !s.Start.After(now) {
			continue
		}
		days := byDoctor[s.Doctor]
		if len(days) == 0 {
			order = append(order, s.Doctor)
		}
		date := s.Start.In(ist).Format("Mon 2 Jan")
		if len(days) == 0 || days[len(days)-1].Label != date {
			days = append(days, day{Label: date})
		}
		days[len(days)-1].Times = append(days[len(days)-1].Times, s)
		byDoctor[s.Doctor] = days
	}
	var out []listing
	for _, d := range v.Doctors {
		out = append(out, listing{d, byDoctor[d.ID]})
	}
	slices.SortStableFunc(out, func(a, b listing) int {
		if len(a.Days) == 0 && len(b.Days) == 0 {
			return 0
		}
		if len(a.Days) == 0 {
			return 1
		}
		if len(b.Days) == 0 {
			return -1
		}
		return slices.Index(order, a.ID) - slices.Index(order, b.ID)
	})
	return out
}

func (h *Handler) selling(s *account.Session) bool {
	return h.site.Selling() && h.accounts.Capabilities().Delivers() && h.payments.Ready() && (!h.accounts.Billing.DodoTesting() || h.accounts.IsAdmin(s))
}

func (h *Handler) page(ctx *gofr.Context) (any, error) {
	if !h.reads.AllowFrom(httpx.From(ctx).IP) {
		return nil, httpx.TooMany("Please wait a minute before refreshing.")
	}
	now := time.Now()
	h.visited.Store(now.Unix())
	s, err := h.accounts.Session(ctx)
	if err != nil && !errors.Is(err, account.ErrNoSession) {
		return nil, err
	}
	v := h.view.Load()
	targets, specialties := v.choices()
	data := map[string]any{"Title": "Find a doctor in Koramangala", "Session": s, "Google": h.accounts.Capabilities().Google,
		"Mail": h.accounts.Capabilities().Delivers(), "Targets": targets, "Schedules": schedules, "Specialties": specialties, "Doctors": v.listings(now),
		"Selling": h.selling(s), "Test": h.accounts.Billing.DodoTesting(), "Stale": v.stale || now.Sub(v.Checked) > 15*time.Minute}
	if !v.Checked.IsZero() {
		data["Checked"] = v.Checked.In(ist).Format("2 Jan at 3:04 pm")
	}
	if s != nil {
		expires, _, limit, used, err := h.plan(ctx, s.UserID, now)
		if err != nil {
			return nil, err
		}
		data["Remaining"] = limit - used
		if expires.After(now) {
			data["Until"] = expires.In(ist).Format("2 Jan 2006 at 3:04 pm")
		}
		watches, err := h.db.HumanWatches(ctx, s.UserID)
		if err != nil {
			return nil, err
		}
		var rows []struct{ Target, Name, When string }
		for _, w := range watches {
			name := label(targets, w.Target)
			if name == "" {
				name = "Doctor or specialty currently unavailable"
			}
			rows = append(rows, struct{ Target, Name, When string }{w.Target, name, label(schedules, w.Schedule)})
		}
		data["Watches"] = rows
	}
	httpx.From(ctx).SetHeader("Referrer-Policy", "no-referrer")
	return h.site.Page(ctx, "app_human", data)
}

func (h *Handler) change(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	s, err := h.accounts.Session(ctx)
	if err != nil || s == nil || !s.CheckCSRF(ex.Form.Get("csrf")) || !ex.SameOrigin(h.base) {
		return nil, httpx.Forbidden("Sign in again to change your alerts.")
	}
	key := strconv.FormatUint(s.UserID, 10)
	if !h.writes.Allow(key) {
		return nil, httpx.TooMany("Please try again in a minute.")
	}
	target, when := ex.Form.Get("target"), ex.Form.Get("schedule")
	switch ex.Form.Get("action") {
	case "buy":
		if !h.selling(s) {
			return nil, httpx.Forbidden("Checkout is closed.")
		}
		expiry, err := h.db.HumanExpiry(ctx, s.UserID, h.accounts.Billing.DodoTesting())
		if err != nil {
			return nil, err
		}
		if expiry.After(time.Now()) {
			return nil, httpx.BadRequest("Your pass is still active.")
		}
		if !h.checkouts.Allow(key) {
			return nil, httpx.TooMany("A checkout was just opened. Please wait 15 minutes before starting another.")
		}
		to, err := h.payments.Checkout(ctx, s)
		if err != nil {
			return nil, httpx.Unavailable("Checkout is unavailable. Please try again later.")
		}
		return response.Redirect{URL: to}, nil
	case "stop":
		when = ""
	case "watch":
		targets, _ := h.view.Load().choices()
		if !h.accounts.Capabilities().Delivers() || label(targets, target) == "" || label(schedules, when) == "" {
			return nil, httpx.BadRequest("Choose an available doctor and time.")
		}
	default:
		return nil, httpx.BadRequest("Unknown action.")
	}
	if err = h.db.SaveHumanWatch(ctx, s.UserID, target, when); err != nil {
		return nil, err
	}
	return response.Redirect{URL: "/human#alerts"}, nil
}
