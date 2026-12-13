package twilio_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

func TestForgedInboundRefused(t *testing.T) {
	calls := 0
	fl := newFlow(t, func(context.Context, pgx.Tx, int64, sms.Inbound) error {
		calls++
		return nil
	})
	fl.optIn(person, "consent")
	fl.fake.AddNumber(numFree, "")
	const forgedSID = "SMforged"
	// The sender puts a complete field sequence into the authentic body.
	body := "STOPFrom" + person + "MessageSid" + forgedSID + "NumMedia0NumSegments1OptOutTypeSTOPTo" + numA + "Z"
	authentic := twiliofake.InboundInput{From: person2, To: numFree, Body: body}
	sid, err := fl.fake.Inbound(t.Context(), authentic)
	if err != nil {
		t.Fatal(err)
	}
	original := twiliofake.Form(testSID, sid, authentic)
	forged := twiliofake.Form(testSID, forgedSID, twiliofake.InboundInput{From: person, To: numA, Body: "STOP", OptOutType: "STOP"})
	forged.Set("Z", "From"+person2+"MessageSid"+sid+"NumMedia0NumSegments1To"+numFree)
	sig := twiliofake.Sign(testToken, hookURL, original)
	if sig != twiliofake.Sign(testToken, hookURL, forged) {
		t.Fatal("the reproduction does not preserve the signature")
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, hookURL, strings.NewReader(forged.Encode()))
	r.Header.Set(twilio.SignatureHeader, sig)
	w := httptest.NewRecorder()
	fl.target.h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("admission = %d, want 204 for the valid signature", w.Code)
	}
	webhookstest.Run(t, fl.m)
	if calls != 0 || len(fl.ledger(person)) != 1 {
		t.Fatalf("forged fields reached the app: calls=%d, ledger=%+v", calls, fl.ledger(person))
	}
	if fl.status(forgedSID) != "unresolved" || fl.count(`SELECT count(*) FROM sms_inbound_keys`) != 0 {
		t.Fatal("the forged event was not refused before the inbound key")
	}
}

func TestConfirmationJobRetry(t *testing.T) {
	for _, preassigned := range []bool{false, true} {
		for _, status := range []int{0, 429, 503, 404} {
			t.Run(strconv.FormatBool(preassigned)+"/"+strconv.Itoa(status), func(t *testing.T) {
				calls := 0
				networkFailure := false
				fl := newFlowWithTransport(t, func(context.Context, pgx.Tx, int64, sms.Inbound) error {
					calls++
					return nil
				}, func(base http.RoundTripper) http.RoundTripper {
					return roundTrip(func(r *http.Request) (*http.Response, error) {
						if networkFailure {
							networkFailure = false
							return nil, errors.New("synthetic network failure")
						}
						return base.RoundTrip(r)
					})
				})
				fl.optIn(person, "consent")
				sid := fl.inbound(person, numA, "STOP")
				if preassigned {
					if _, err := fl.pool.Exec(t.Context(), `UPDATE webhook_events SET tenant_id = $1 WHERE event_key = $2`, fl.tenant, sid); err != nil {
						t.Fatal(err)
					}
				}
				path := strings.TrimSuffix(sendPath, ".json") + "/" + sid + ".json"
				if status == 0 {
					networkFailure = true
				} else {
					fl.fake.FailNext(path, status, 0)
				}
				webhookstest.Run(t, fl.m)
				if calls != 0 || len(fl.ledger(person)) != 1 {
					t.Fatal("an unconfirmed text reached the ledger or the handler")
				}
				if !preassigned && fl.count(`SELECT count(*) FROM sms_inbound_keys`) != 0 {
					t.Fatal("confirmation recorded an inbound key before success")
				}
				if status == 404 {
					if fl.status(sid) != "unresolved" || webhookstest.Run(t, fl.m) != 0 {
						t.Fatal("a permanent refusal retried")
					}
					return
				}
				if fl.status(sid) != "pending" {
					t.Fatal("a temporary failure did not leave the job pending")
				}
				webhookstest.Run(t, fl.m)
				if fl.status(sid) != "done" || calls != 1 || len(fl.ledger(person)) != 2 {
					t.Fatal("the retry did not deliver the confirmed text")
				}
				if fl.count(`SELECT attempts FROM webhook_events WHERE event_key = $1`, sid) != 2 {
					t.Fatal("the event did not record both tries")
				}
			})
		}
	}
}

func TestConfirmedKeywordBody(t *testing.T) {
	for _, body := range []string{"STOP please", "please\nSTOP", "  \t", "  Customword \n"} {
		t.Run(body, func(t *testing.T) {
			var got sms.Inbound
			fl := newFlow(t, func(_ context.Context, _ pgx.Tx, _ int64, in sms.Inbound) error {
				got = in
				return nil
			})
			fl.optIn(person, "consent")
			_, err := fl.fake.Inbound(t.Context(), twiliofake.InboundInput{From: person, To: numA, Body: body, OptOutType: "STOP"})
			if err != nil {
				t.Fatal(err)
			}
			webhookstest.Run(t, fl.m)
			want := sms.KeywordNone
			rows := 1
			if strings.TrimSpace(body) == "Customword" {
				want, rows = sms.KeywordStop, 2
			}
			if got.Body != body || got.Keyword != want || len(fl.ledger(person)) != rows {
				t.Fatalf("handler got %+v, want keyword=%q and %d ledger rows", got, want, rows)
			}
		})
	}
}
