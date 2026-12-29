package web

import (
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
)

func TestHumanPrivatePage(t *testing.T) {
	w, _ := site(t)
	w.PostHogKey, w.AhrefsKey, w.GoogleTagID = "phc_example", "abcdefghijklmnopqrstuv", "G-ABCDEF1234"
	render := func(s *account.Session) string {
		return do(t, func(ctx *gofr.Context) (any, error) {
			opening := map[string]string{"Flags": "any sat", "Clock": "3:15 pm", "URL": "https://www.superhealth.co.in/appointment/koramangala/slot/example"}
			day := map[string]any{"Label": "Sat 2 Jan", "Times": []any{opening}}
			doctor := map[string]any{"ID": "one", "Name": "Demo", "Specialty": "Skin", "Days": []any{day}}
			return w.Page(ctx, "app_human", map[string]any{
				"Google": true, "Mail": true, "Session": s, "Selling": true, "Remaining": 1,
				"Targets": []map[string]string{{"Value": "one", "Label": "Demo"}}, "Doctors": []any{doctor},
			})
		}, in{url: "/human"}).body
	}
	guest := render(nil)
	if !strings.Contains(guest, "/auth/google?next=/human") || strings.Contains(guest, `name="csrf"`) {
		t.Fatal("guest login")
	}
	signed := render(&account.Session{Email: "example@example.org", CSRF: "test-csrf"})
	for _, part := range []string{"test-csrf", "₹99", "Save email alert", "1 free alert left", "Sat 2 Jan", "3:15 pm", "/slot/example"} {
		if !strings.Contains(signed, part) {
			t.Errorf("missing %s", part)
		}
	}
	for _, part := range []string{"phc_example", "ahrefs.com", "googletagmanager.com"} {
		if strings.Contains(signed+guest, part) {
			t.Errorf("unexpected analytics %s", part)
		}
	}
}
