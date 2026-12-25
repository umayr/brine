package webhooks

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type anyPush struct{ testDispatcher }

func (*anyPush) Matches(context.Context, Trigger, Push) (bool, error) { return true, nil }

// Each kind of trigger, without an end date and with one.
func TestTriggerEndDate(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"signed", "push", "schedule"} {
		for _, ends := range []bool{false, true} {
			s := testService(t, 10)
			now := time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)
			s.now = func() time.Time { return now }
			tr := Trigger{Name: kind, StackID: "demo", TargetID: "local", Action: "deploy", Enabled: true}
			switch kind {
			case "push":
				tr.Action = ActionGitPush
			case "schedule":
				tr.Schedule = &DailySchedule{At: "10:05", Zone: "UTC"}
			}
			if ends {
				tr.ExpiresAt = now.Add(-time.Second)
				if _, _, e := s.SaveTrigger(ctx, tr); !errors.Is(e, ErrInvalid) {
					t.Fatal(kind, "saved with a past end date", e)
				}
				tr.ExpiresAt = now.Add(time.Hour)
			}
			tr, key, e := s.SaveTrigger(ctx, tr)
			if e != nil || tr.NoEndDate == ends || tr.ExpiresAt.IsZero() == ends {
				t.Fatal(kind, tr, e)
			}
			now = time.Date(2090, 1, 1, 10, 5, 0, 0, time.UTC)
			d := &anyPush{}
			accepted := false
			switch kind {
			case "signed":
				_, e = acceptRequest(s, tr, key, `{"id":"later"}`, d)
				accepted = e == nil
				if ends && !errors.Is(e, ErrUnauthorized) {
					t.Fatal(kind, e)
				}
			case "push":
				const body = `{"ref":"refs/heads/main","repository":{}}`
				r := httptest.NewRequest(http.MethodPost, "/hooks/"+tr.ID, strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("X-GitHub-Event", "push")
				r.Header.Set("X-GitHub-Delivery", "later")
				r.Header.Set("X-Hub-Signature-256", "sha256="+PushSignature([]byte(key), []byte(body)))
				w := httptest.NewRecorder()
				s.Ingress(d).ServeHTTP(w, r)
				accepted = w.Code == http.StatusAccepted
				if ends && w.Code != http.StatusUnauthorized {
					t.Fatal(kind, w.Code)
				}
			case "schedule":
				if e := s.with(nil).queueSchedules(ctx, now); e != nil {
					t.Fatal(e)
				}
				rows, e := s.Requests(ctx, tr.ID)
				if e != nil {
					t.Fatal(e)
				}
				accepted = len(rows) == 1
			}
			if accepted == ends {
				t.Fatalf("%s with end date %v: accepted %v", kind, ends, accepted)
			}
		}
	}
}

// A missing date alone is not "no end date".
func TestMissingEndDateIsExpired(t *testing.T) {
	if !(Trigger{}).Expired(time.Now()) {
		t.Fatal("a trigger with neither date nor NoEndDate runs")
	}
}
