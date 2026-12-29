package mcp

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// Both parts of the whole list stay short enough to be read, however many
// services have a problem up to 30, and at any number none is left out and
// the answer says what was shortened.
func TestBothPartsOfTheListFitWithProblems(t *testing.T) {
	holder, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()})
	if err != nil {
		t.Fatal(err)
	}

	var official []*catalog.Monitor

	for _, m := range holder.Get().Catalog.Monitors {
		if m.Mode == catalog.ModeOfficial {
			official = append(official, m)
		}
	}

	for _, down := range []int{0, 3, 10, 30, 60, len(official)} {
		t.Run(strconv.Itoa(down), func(t *testing.T) {
			eng := engine.New(engine.Options{
				Config: holder, Region: "bom", Getenv: func(string) string { return "" },
				Simulated: func(*catalog.Monitor) bool { return false }, Heartbeat: func() time.Time { return now },
			})

			for i := range 6 {
				at := now.Add(time.Duration(i-6) * time.Minute)

				for j, m := range official {
					state := &probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}
					if j < down {
						title := "Elevated error rates and delayed requests for a number of customers in several regions"
						state = &probe.OfficialState{State: probe.OfficialPartial, Description: title, IncidentTitle: title, IncidentStarted: now.Add(-time.Hour), Listed: true}
					}

					eng.Ingest(probe.Result{MonitorID: m.ID, At: at, Region: "bom", Class: probe.OK, Total: time.Second, HTTP: 200, Official: state})
				}

				eng.Step(at.Add(50 * time.Second))
			}

			eng.Build(now)

			f := &fixture{Server: New(Deps{Engine: eng, Now: func() time.Time { return now }, BaseURL: "https://opensi.health", Version: "test"})}
			c := f.call(t, "list_services", nil)

			var list struct {
				Answer   string `json:"answer"`
				Watched  int    `json:"watched"`
				Problems int    `json:"with_problems"`
				Services []struct {
					Slug   string `json:"slug"`
					Status string `json:"status"`
					Answer string `json:"answer"`
					Title  string `json:"incident_title"`
				} `json:"services"`
			}

			if err := json.Unmarshal(c.Structured, &list); err != nil {
				t.Fatal(err)
			}

			text := c.text()
			t.Logf("%d with a problem: text %d, data %d", list.Problems, len(text), len(c.Structured))

			if list.Watched < 150 || len(list.Services) != list.Watched || list.Problems < min(down, list.Watched)*9/10 {
				t.Fatalf("%d watched, %d rows, %d problems", list.Watched, len(list.Services), list.Problems)
			}

			if down <= 30 && (len(text) > listRoom || len(c.Structured) > listRoom) {
				t.Errorf("text %d and data %d bytes; at most %d", len(text), len(c.Structured), listRoom)
			}

			// Which rows report nothing is said only while no other row looks
			// like them.
			last := strings.Contains(list.Answer, "rows are given with only slug")
			if down <= 30 && last || down == len(official) && !last {
				t.Errorf("every row shortened: %v", last)
			}

			if said := strings.Contains(list.Answer, "with the status operational has an official status page"); said == last {
				t.Errorf("says which rows report nothing: %v: %s", said, list.Answer)
			}

			if last && !strings.Contains(list.Answer, "https://opensi.health/status/ followed by the slug") {
				t.Errorf("no full address of the pages: %s", list.Answer)
			}

			// The two kinds are counted apart, as on the home page.
			ai, other := eng.Snapshot().Public().AI(), 0
			for _, v := range eng.Snapshot().Public().Services {
				if v.Def.Category == catalog.CatOther {
					other++
				}
			}

			if both := strings.Contains(list.Answer, " other big services") || strings.Contains(list.Answer, "none of the other"); !both || down == 0 &&
				!strings.Contains(list.Answer, "0 of the "+strconv.Itoa(list.Watched-other)+" Super Intelligence services") {
				t.Errorf("the two groups (%d and %d): %s", len(ai.Services), other, list.Answer)
			}

			short := false

			for _, r := range list.Services {
				if !strings.Contains(text, "("+r.Slug+"): ") {
					t.Errorf("%s is not in the text", r.Slug)
				}

				if r.Status != "operational" && r.Answer == "" {
					short = true

					if r.Title == "" {
						t.Errorf("%s is short and has no title", r.Slug)
					}
				}
			}

			says := strings.Contains(list.Answer, "short enough") && strings.Contains(list.Answer, "problems_only or category")
			if short != says || says != strings.Contains(text, "short enough") || down >= 30 && !short || down == 0 && short {
				t.Errorf("rows shortened: %v; the answer says so: %v: %s", short, says, list.Answer)
			}
		})
	}
}
