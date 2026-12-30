package main

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

func TestNoMajorOnlyWhereNothingCanShowOne(t *testing.T) {
	svc := func(format string, whole bool) *catalog.Service {
		return &catalog.Service{Official: &catalog.OfficialSpec{Format: format, Whole: whole}}
	}

	for name, c := range map[string]struct {
		def  *catalog.Service
		ours bool
		want bool
	}{
		"a platform's feed":             {svc("rss", true), false, true},
		"a platform's Instatus page":    {svc("instatus", true), false, true},
		"Slack":                         {svc("slack", false), false, true},
		"a feed with checks of ours":    {svc("rss", true), true, false},
		"a feed of one service":         {svc("rss", false), false, false},
		"a summary page of a platform":  {svc("statuspage", true), false, false},
		"a service with no status page": {&catalog.Service{}, false, false},
	} {
		if got := noMajor(c.def, c.ours); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestAPageThatShowsMajorOnlyForAllOutIsKnown(t *testing.T) {
	def := &catalog.Service{Official: &catalog.OfficialSpec{Format: "incidentio", Whole: true, MajorIfAllOut: true}}

	if !majorOnlyAllOut(def, false) || majorOnlyAllOut(def, true) || majorOnlyAllOut(&catalog.Service{}, false) || noMajor(def, false) {
		t.Error("the mark is not as the catalog says")
	}
}
