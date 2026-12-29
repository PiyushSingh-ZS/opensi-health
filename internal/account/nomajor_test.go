package account

import (
	"context"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// An alert for major outages only, about a service nothing can show one of,
// is never sent: that is said beside the choice, in the list, and to an app.
func TestAMajorOnlyAlertThatCanNeverFireIsSaid(t *testing.T) {
	r := newListRig(t, 3, Pro)
	r.refs[0].NoMajor = true
	r.watch(3)
	r.alerts.rules[0].MinSeverity = uint8(status.Major)

	list := r.view("/app/alerts")
	for _, want := range []string{"These status pages can’t show a major outage: Service 001.", "(never sent: choose partial outage or worse)"} {
		if !strings.Contains(list, want) {
			t.Errorf("the list does not say %q", want)
		}
	}

	note := "Its status page can’t show a major outage. Choose partial outage or worse."

	edit := func(n int) string {
		page := r.view("/app/alerts?edit=" + ids(n)[0])
		at := strings.Index(page, `id="edit-sev"`)
		if at < 0 {
			t.Fatal("no edit panel")
		}

		return page[at:min(at+600, len(page))]
	}

	if !strings.Contains(edit(int(r.alerts.rules[0].ID)), note) {
		t.Error("the choice does not say it")
	}

	if strings.Contains(edit(int(r.alerts.rules[1].ID)), note) {
		t.Error("it is said of another service")
	}

	now, err := r.h.MyAlerts(context.Background(), r.s)
	if err != nil {
		t.Fatal(err)
	}

	for _, a := range now.Alerts {
		if want := a.Service.ID == r.refs[0].ID; a.Never != want {
			t.Errorf("%s: never %v", a.Service.Name, a.Never)
		}
	}

	r.alerts.rules = []store.AlertRule{r.alerts.rules[0]}
	if now, _ = r.h.MyAlerts(context.Background(), r.s); now.Reaches {
		t.Error("an alert that is never sent is said to reach the user")
	}
}

// Where the status page shows a major outage only when every part is out, an
// alert for major outages only is sent then, and that is said.
func TestAMajorOnlyAlertOfAPageThatNeedsEveryPartOutIsSaid(t *testing.T) {
	r := newListRig(t, 2, Pro)
	r.refs[0].AllOut = true
	r.watch(2)
	r.alerts.rules[0].MinSeverity = uint8(status.Major)

	list := r.view("/app/alerts")
	for _, want := range []string{"These status pages show a major outage only when every part is out: Service 001.", "(only when every part is out)"} {
		if !strings.Contains(list, want) {
			t.Errorf("the list does not say %q", want)
		}
	}

	if page := r.view("/app/alerts?edit=" + ids(int(r.alerts.rules[0].ID))[0]); !strings.Contains(page, `<p class="help">Its status page shows a major outage only when every part is out.</p>`) {
		t.Error("the choice does not say it")
	}

	now, err := r.h.MyAlerts(context.Background(), r.s)
	if err != nil {
		t.Fatal(err)
	}

	for _, a := range now.Alerts {
		if want := a.Service.ID == r.refs[0].ID; a.Rare != want || a.Never {
			t.Errorf("%s: rare %v, never %v", a.Service.Name, a.Rare, a.Never)
		}
	}
}
