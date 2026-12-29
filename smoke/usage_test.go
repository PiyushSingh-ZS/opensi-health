package smoke

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// What somebody does on the site shows on Admin's Usage page within a minute
// or so, as numbers, and what the operators do doesn't.
func TestAdminUsage(t *testing.T) {
	need(t)

	admin := open(t, stays(6*time.Minute))
	admin.signIn("usage-" + adminEmail) // an address has three sign-in emails in 15 minutes

	const page = "/admin/usage"

	figure := func(name string) string {
		return admin.str(`(function () {
			var e = [...document.querySelectorAll('.stat')].find(function (s) { return s.querySelector('.k').textContent === ` + q(name) + `; });
			return e ? e.querySelector('.v').textContent : 'none';
		})()`)
	}
	step := func(way, name string) string {
		return admin.str(`(function () {
			var w = [...document.querySelectorAll('#ways > .pane')].find(function (s) { return s.querySelector('h2').textContent === ` + q(way) + `; });
			var li = w && [...w.querySelectorAll('li')].find(function (l) { return l.querySelector('.nm').textContent.indexOf(` + q(name) + `) === 0; });
			return li ? li.querySelector('.n b').textContent : 'none';
		})()`)
	}

	admin.see(page, admin.goTo(page), 200, "Usage")

	// Somebody looks at a service, asks for alerts, signs in and saves one.
	p := open(t, person())
	p.goTo("/")
	p.mouseTo("the home page", 300, 300)
	p.mouseTo("the home page", 320, 320)
	p.goTo("/status/openai")
	p.mouseTo("the page of a service", 300, 300)
	p.goTo("/alerts")
	p.mouseTo("the page of alerts", 300, 300)
	p.signIn(unique("somebody") + "@people.dev")
	p.goTo("/app/alerts")

	if r := p.post("/app/alerts", map[string][]string{"csrf": {p.csrf()}, "service": {"openai"}, "channel": {"email"}}); r.Status != 200 {
		t.Logf("the alert was not saved (HTTP %d, %s): its step is not looked at", r.Status, r.URL)
	}

	// Another part of this run can have its own people here: at least one.
	deadline := time.Now().Add(150 * time.Second)
	for {
		admin.goTo(page)

		if v := step("Get alerts", "Signed in"); v != "0" && v != "none" {
			break
		}

		if time.Now().After(deadline) {
			fatalf(t, "%s: after 150 s no visit came as far as signing in", page)
		}

		time.Sleep(5 * time.Second)
	}

	for name, was := range map[string]string{"Visits by people": figure("Visits by people"), "New accounts": figure("New accounts"),
		"Came to the site": step("Get alerts", "Came to the site"), "Looked at a service": step("Get alerts", "Looked at a service"), "Opened alerts": step("Get alerts", "Opened alerts")} {
		if was == "0" || was == "none" {
			failf(t, "%s: %s is %q after somebody did it", page, name, was)
		}
	}

	if body := admin.body(); strings.Contains(body, "@people.dev") {
		failf(t, "%s names the person", page)
	}

	visits := figure("Visits by people")

	for _, days := range []string{"30", "90"} {
		if st := admin.clickThrough(days+" days", `.sg a[href="/admin/usage?days=`+days+`"]`); st != 200 || figure("Visits by people") != visits {
			failf(t, "%s?days=%s: HTTP %d, %s visits, want %s", page, days, st, figure("Visits by people"), visits)
		}
	}

	admin.click("How this is counted", "#how > summary")
	admin.page("admin: usage")

	for _, w := range []int64{320, 390, 768, 1440} {
		resize(admin, w)

		if o := admin.overflow(); o > 0 {
			failf(t, "%s at %dpx: %v px wider than the screen", page, w, o)
		}

		admin.shot(fmt.Sprintf("admin: usage at %dpx", w))
	}

	admin.clean(page)

	// Nobody else finds it.
	if st := p.goTo(page); st != 404 {
		failf(t, "%s as a customer: HTTP %d, want 404", page, st)
	}
}
