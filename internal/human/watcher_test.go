package human

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/notify"
	"github.com/opensi-health/opensi-health/internal/store"
)

func TestScheduleAndReopening(t *testing.T) {
	at := time.Date(2027, 1, 2, 16, 0, 0, 0, ist)
	a := slot{Doctor: "one", Start: at, ID: "old"}
	b := slot{Doctor: "one", Start: at.UTC(), ID: "new"}
	if a.key(1) != b.key(1) || a.key(1) == b.key(2) {
		t.Fatal("wrong identity on reopening")
	}
	b.Doctor = "two"
	if a.key(1) == b.key(1) {
		t.Fatal("new doctor should count")
	}
	sunday := at.AddDate(0, 0, 1)
	if !matches(preferred, at) || matches(preferred, sunday) || !matches(preferred, sunday.Add(-6*time.Hour-15*time.Minute)) || matches(preferred, sunday.Add(-6*time.Hour)) {
		t.Fatal("schedule")
	}
	if bucket, n := allowance(at, at); bucket != "free" || n != 1 {
		t.Fatal("expiry boundary")
	}
	if bucket, n := allowance(at.Add(8*time.Hour).UTC(), sunday); bucket != "2027-01-03" || n != 10 {
		t.Fatal("midnight IST")
	}
}

type inbox struct {
	sent []account.Message
	fail bool
}

func (i *inbox) Send(_ context.Context, m account.Message) error {
	if i.fail {
		return errors.New("offline")
	}
	i.sent = append(i.sent, m)
	return nil
}

type quiet struct{}

func (quiet) Infof(string, ...any)  {}
func (quiet) Errorf(string, ...any) {}

func TestMailQuotaAcrossWatches(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mail := &inbox{}
	h := Handler{db: store.New(db), log: quiet{}, accounts: &account.Handlers{Billing: &account.Billing{}, Mailer: mail}, budget: notify.NewDispatcher(nil, nil, mail, notify.Options{EmailCap: -1})}
	rules := []store.HumanWatch{{UserID: 7, Target: "a", Email: "a@example.org", Schedule: anytime}, {UserID: 7, Target: "specialty/Skin", Email: "a@example.org", Schedule: anytime}}
	docs := map[string]doctor{"a": {"a", "One", "Skin"}, "b": {"b", "Two", "Skin"}}
	at := time.Now().Add(time.Hour)
	slots := []slot{{"a", "first", at}, {"b", "second", at.Add(time.Minute)}}
	expect := func(expiry any, n int) {
		mock.ExpectQuery("SELECT MAX").WithArgs(7, false).WillReturnRows(sqlmock.NewRows([]string{"expires"}).AddRow(expiry))
		mock.ExpectQuery("SELECT COUNT").WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(n))
	}
	send := func() {
		if err := h.deliver(t.Context(), rules, docs, slots); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(n int64) {
		mock.ExpectExec("INSERT IGNORE INTO human_deliveries").WillReturnResult(sqlmock.NewResult(0, n))
	}
	expect(nil, 0)
	claim(1)
	mail.fail = true
	mock.ExpectExec("DELETE FROM human_deliveries").WillReturnResult(sqlmock.NewResult(0, 1))
	send()
	mail.fail = false
	expect(nil, 0)
	claim(1)
	send()
	expect(nil, 1)
	send()
	expect(at, 9)
	claim(0)
	claim(1)
	send()
	expect(at, 10)
	send()
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if len(mail.sent) != 2 || !strings.Contains(mail.sent[0].Text, "/slot/first") || !strings.Contains(mail.sent[1].Text, "/slot/second") || mail.sent[0].To != "a@example.org" {
		t.Fatal(mail.sent)
	}
}
