package smstest_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/smstest"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

func TestSender(t *testing.T) {
	t.Parallel()
	s := smstest.NewSender()
	ctx := t.Context()
	out := sms.Outbound{To: "+15555550100", From: "+15555550111", Body: "Synthetic"}
	if id, err := s.Send(ctx, out); err != nil || id != "msg_1" {
		t.Fatalf("Send = %q, %v", id, err)
	}
	want := &sms.SendError{Outcome: sms.Rejected, Code: "bad"}
	s.SetNext("", want)
	s.SetNext("custom", nil)
	if _, err := s.Send(ctx, out); !errors.Is(err, want) {
		t.Fatalf("the programmed error = %v", err)
	}
	if id, err := s.Send(ctx, out); err != nil || id != "custom" {
		t.Fatalf("the programmed result = %q, %v", id, err)
	}
	if got := s.Requests(); len(got) != 3 || got[0] != out {
		t.Fatalf("Requests = %+v", got)
	}
	s.FailRedact(errors.New("synthetic"))
	if err := s.Redact(ctx, "msg_1"); err == nil {
		t.Fatal("FailRedact did not fail")
	}
	s.FailRedact(nil)
	if err := s.Redact(ctx, "msg_1"); err != nil {
		t.Fatal(err)
	}
	if got := s.Redacted(); len(got) != 1 || got[0] != "msg_1" {
		t.Fatalf("Redacted = %v", got)
	}
	if s.Name() != smstest.Name {
		t.Fatalf("Name = %q", s.Name())
	}
}

func TestReceiver(t *testing.T) {
	t.Parallel()
	r := smstest.NewReceiver("test_sms", "secret")
	in := sms.Inbound{ID: "SM1", From: "+15555550100", To: "+15555550111", Body: "STOP", Keyword: sms.KeywordStop}
	payload := smstest.Payload(in)
	if err := r.Source().Verify(webhooks.Request{Header: http.Header{webhookstest.Header: {webhookstest.Sign("secret", payload)}}, Body: payload}); err != nil {
		t.Fatal(err)
	}
	meta, err := r.Source().Meta(payload)
	if err != nil || meta.Type != r.EventType() || meta.Key != "SM1" {
		t.Fatalf("Meta = %+v, %v", meta, err)
	}
	got, err := r.ParseInbound(payload)
	if err != nil || got != in {
		t.Fatalf("ParseInbound = %+v, %v", got, err)
	}
	if _, err := r.ParseInbound([]byte(`{"type":"message"}`)); err == nil {
		t.Fatal("a payload with no id passed")
	}
}
