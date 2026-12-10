// Package smstest gives a sender and a receiver to the tests of the kit and of
// an app (ADR 0050 section 15.2). Each payload of a test is synthetic, and each
// number is from the range that is reserved for fiction, for example +15555550100.
//
//	sender := smstest.NewSender()
//	svc, _ := sms.New(pool, sender, sms.WithVendorStorage(sms.KeepAtVendor))
//	sender.SetNext("", &sms.SendError{Outcome: sms.Rejected, Code: "bad_number"})
//	_, err := svc.Send(ctx, tenantID, msg)
//	got := sender.Requests()
package smstest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

// Name is the name of the test sender.
const Name = "test"

// result is one programmed result of Send.
type result struct {
	providerID string
	err        error
}

// Sender is an sms.Sender that records each request and returns a result that the test set.
// With no programmed result, Send accepts the text with the provider ID "msg_<n>".
// It is safe for concurrent use.
type Sender struct {
	mu        sync.Mutex
	requests  []sms.Outbound
	redacted  []string
	next      []result
	redactErr error
	onSend    func(sms.Outbound)
}

// NewSender returns a sender that accepts each text.
func NewSender() *Sender { return &Sender{} }

// Name returns "test".
func (s *Sender) Name() string { return Name }

// Send records the request and returns the next programmed result.
func (s *Sender) Send(_ context.Context, m sms.Outbound) (string, error) {
	s.mu.Lock()
	s.requests = append(s.requests, m)
	n := len(s.requests)
	hook := s.onSend
	var r result
	if len(s.next) > 0 {
		r, s.next = s.next[0], s.next[1:]
	} else {
		r = result{providerID: fmt.Sprintf("msg_%d", n)}
	}
	s.mu.Unlock()
	if hook != nil {
		hook(m)
	}
	return r.providerID, r.err
}

// Redact records the provider ID. It returns the error of FailRedact when one is set.
func (s *Sender) Redact(_ context.Context, providerID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.redactErr != nil {
		return s.redactErr
	}
	s.redacted = append(s.redacted, providerID)
	return nil
}

// SetNext adds one result to the queue of results. The next call of Send that
// finds no earlier result in the queue returns providerID and err.
func (s *Sender) SetNext(providerID string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next = append(s.next, result{providerID: providerID, err: err})
}

// FailRedact makes each later call of Redact return err. A nil err ends the failure.
func (s *Sender) FailRedact(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.redactErr = err
}

// OnSend sets a function that Send calls after it records a request and before it returns.
// A test uses it to hold a send open.
func (s *Sender) OnSend(fn func(sms.Outbound)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onSend = fn
}

// Requests returns each request that Send got, in order.
func (s *Sender) Requests() []sms.Outbound {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sms.Outbound(nil), s.requests...)
}

// Redacted returns the provider ID of each successful call of Redact, in order.
func (s *Sender) Redacted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.redacted...)
}

// EventType is the event type of a text of a person in the payload of Receiver.
const EventType = "message"

// Receiver is an sms.Receiver over webhookstest.Source. The payload is JSON:
// {"type": "message", "id": <message ID>, "from": ..., "to": ..., "body": ..., "keyword": ...}.
// The event key is the message ID.
type Receiver struct {
	src webhooks.Source
}

// NewReceiver returns a receiver whose source has the name and the secret.
func NewReceiver(source, secret string) *Receiver {
	return &Receiver{src: webhookstest.Source(source, secret)}
}

// Source returns the test source.
func (r *Receiver) Source() webhooks.Source { return r.src }

// EventType returns "message".
func (r *Receiver) EventType() string { return EventType }

// payload is the JSON form of one text.
type payload struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	From    string `json:"from"`
	To      string `json:"to"`
	Body    string `json:"body"`
	Keyword string `json:"keyword,omitempty"`
}

// ParseInbound reads a payload of Payload.
func (r *Receiver) ParseInbound(data []byte) (sms.Inbound, error) {
	var p payload
	if err := webhooks.DecodeJSON(data, &p); err != nil {
		return sms.Inbound{}, err
	}
	if p.ID == "" {
		return sms.Inbound{}, errors.New("smstest: the payload has no id.\nTry: build the payload with smstest.Payload")
	}
	return sms.Inbound{ID: p.ID, From: p.From, To: p.To, Body: p.Body, Keyword: sms.Keyword(p.Keyword)}, nil
}

// Payload returns the body of a request for one text of a person. Post it with
// webhookstest.Post and the name and the secret of the receiver.
func Payload(in sms.Inbound) []byte {
	data, err := json.Marshal(payload{Type: EventType, ID: in.ID, From: in.From, To: in.To, Body: in.Body, Keyword: string(in.Keyword)})
	if err != nil {
		panic(err)
	}
	return data
}
