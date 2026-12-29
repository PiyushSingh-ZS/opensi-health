package human

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/store"
)

const (
	anytime   = "any"
	saturday  = "sat"
	morning   = "nine"
	preferred = "sat-nine"
)

func matches(schedule string, t time.Time) bool {
	t = t.In(ist)
	sat := t.Weekday() == time.Saturday
	nine := t.Hour() == 9 && t.Minute() <= 45
	return schedule == anytime || schedule == saturday && sat || schedule == morning && nine || schedule == preferred && (sat || nine)
}

func (s slot) key(user uint64) [32]byte {
	return sha256.Sum256(fmt.Appendf(nil, "%d/%s/%s", user, s.Doctor, s.Start.In(ist).Format(time.DateTime)))
}

func allowance(now, expires time.Time) (string, int) {
	if now.Before(expires) {
		return now.In(ist).Format(time.DateOnly), 10
	}
	return "free", 1
}

func (h *Handler) plan(ctx context.Context, user uint64, now time.Time) (expires time.Time, bucket string, limit, used int, err error) {
	expires, err = h.db.HumanExpiry(ctx, user, h.accounts.Billing.DodoTesting())
	if err != nil {
		return
	}
	bucket, limit = allowance(now, expires)
	used, err = h.db.HumanUsage(ctx, user, bucket)
	return
}

// Tick is the only upstream entry point. A page visit only signals demand.
// The database lease also limits calls across restarts and replicas.
func (h *Handler) Tick(job *gofr.Context) {
	ctx, cancel := context.WithTimeout(job, 105*time.Second)
	defer cancel()
	if err := h.tick(ctx); err != nil {
		job.Logger.Errorf("human: appointment update failed (%T)", err)
	}
}

func (h *Handler) tick(ctx context.Context) error {
	now := time.Now()
	raw, failures, err := h.db.HumanFeed(ctx)
	if err != nil {
		return err
	}
	var old snapshot
	if len(raw) > 0 {
		if err = json.Unmarshal(raw, &old); err != nil {
			return err
		}
	}
	h.view.Store(&view{old, failures > 0})
	var watches []store.HumanWatch
	if h.accounts.Capabilities().Delivers() {
		watches, err = h.db.HumanAudience(ctx, h.accounts.Billing.DodoTesting(), now, now.In(ist).Format(time.DateOnly))
		if err != nil {
			return err
		}
	}
	if len(watches) == 0 && (now.Unix()-h.visited.Load() > 600 || now.Sub(old.Checked) < 10*time.Minute) {
		return nil
	}
	ok, err := h.db.ClaimHumanScan(ctx)
	if err != nil || !ok {
		return err
	}

	src := source{client: h.client}
	limited, stop := context.WithTimeout(ctx, 52*time.Second)
	fresh, err := src.scan(limited, now, old)
	stop()
	if err != nil {
		h.view.Store(&view{old, true})
		delay := backoff(failures, src.pause)
		if save := h.db.FinishHumanScan(ctx, nil, delay); save != nil {
			return save
		}
		return err
	}
	raw, err = json.Marshal(fresh)
	if err != nil {
		return err
	}
	if err = h.db.FinishHumanScan(ctx, raw, max(3*time.Second, 59*time.Second-time.Since(now))); err != nil {
		return err
	}
	h.view.Store(&view{fresh, false})
	return h.dispatch(ctx, fresh, watches)
}

func (h *Handler) dispatch(ctx context.Context, fresh snapshot, watches []store.HumanWatch) error {
	docs := map[string]doctor{}
	for _, d := range fresh.Doctors {
		docs[d.ID] = d
	}
	for len(watches) > 0 {
		n := 1
		for n < len(watches) && watches[n].UserID == watches[0].UserID {
			n++
		}
		if err := h.deliver(ctx, watches[:n], docs, fresh.Slots); err != nil {
			return err
		}
		watches = watches[n:]
	}
	return nil
}

func ruleFor(rules []store.HumanWatch, d doctor, at time.Time) (store.HumanWatch, bool) {
	for _, w := range rules {
		if (w.Target == d.ID || w.Target == "specialty/"+d.Specialty) && matches(w.Schedule, at) {
			return w, true
		}
	}
	return store.HumanWatch{}, false
}

func (h *Handler) deliver(ctx context.Context, rules []store.HumanWatch, docs map[string]doctor, slots []slot) error {
	user := rules[0].UserID
	expires, bucket, limit, used, err := h.plan(ctx, user, time.Now())
	if err != nil || used >= limit {
		return err
	}
	for _, s := range slots {
		now := time.Now()
		current, _ := allowance(now, expires)
		if used >= limit || bucket != current {
			break
		}
		d := docs[s.Doctor]
		rule, match := ruleFor(rules, d, s.Start)
		if !match || !s.Start.After(now) {
			continue
		}
		key := s.key(user)
		claimed, err := h.db.ClaimHumanMail(ctx, rule, key, bucket, used+1)
		if err != nil {
			return err
		}
		if !claimed {
			continue
		}
		giveBack, ok := h.budget.TakeAppointment(ctx, limit > 1)
		if ok {
			message := account.Message{To: rule.Email, Subject: "An appointment is available in Koramangala", Key: fmt.Sprintf("human-%x", key),
				Text: fmt.Sprintf("%s has an opening on %s IST.\n\nCheck and book on Superhealth\n%s\n\nAvailability can change. Manage or stop your alerts\n%s/human#alerts", d.Name, s.Start.In(ist).Format("Mon 2 Jan 2006 at 3:04 pm"), s.URL(), h.base)}
			if err = h.accounts.Mailer.Send(ctx, message); err == nil {
				used++
				continue
			}
			giveBack()
		}
		// Release even if cancellation interrupted the mail provider.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		release := h.db.ReleaseHumanMail(cleanup, user, key)
		cancel()
		if release != nil {
			return release
		}
		if err != nil {
			h.log.Errorf("human: could not send an appointment email")
		}
		break
	}
	return nil
}
