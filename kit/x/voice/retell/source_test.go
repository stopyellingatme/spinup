package retell_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell/retellfake"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

var sourceNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func testCall() retellfake.CallInput {
	return retellfake.CallInput{AgentID: "agent_1", From: testCaller, To: testNumber, Transcript: "Agent: Hello.\nUser: Hi.",
		Summary: "The caller said hello.", Duration: 42 * time.Second, Start: sourceNow.Add(-time.Minute)}
}

func signed(header string, body []byte, now time.Time) webhooks.Request {
	h := http.Header{}
	if header != "" {
		h.Set(retell.SignatureHeader, header)
	}
	return webhooks.Request{Header: h, Body: body, Now: now}
}

func TestVerify(t *testing.T) {
	t.Parallel()
	_, p := newPair(t, retell.Env{})
	src := p.Source()
	if src.Name() != "retell" {
		t.Fatalf("Name = %q", src.Name())
	}
	body := retellfake.Payload("call_started", testCall(), "call_1")
	good := retellfake.Sign(testKey, body, sourceNow)
	if err := src.Verify(signed(good, body, sourceNow)); err != nil {
		t.Fatalf("Verify of a good header = %v", err)
	}
	for _, d := range []time.Duration{-5 * time.Minute, 5 * time.Minute} {
		if err := src.Verify(signed(retellfake.Sign(testKey, body, sourceNow.Add(d)), body, sourceNow)); err != nil {
			t.Fatalf("Verify at %v = %v, want nil at the edge of the window", d, err)
		}
	}
	changed := slices.Clone(body)
	changed[len(changed)-2] ^= 1
	flip := func(s string) string {
		last := s[len(s)-1]
		if last == '0' {
			return s[:len(s)-1] + "1"
		}
		return s[:len(s)-1] + "0"
	}
	ts := strings.TrimPrefix(strings.Split(good, ",")[0], "v=")
	digest := strings.TrimPrefix(strings.Split(good, ",")[1], "d=")
	for _, c := range []struct {
		name   string
		header string
		body   []byte
	}{
		{"a changed body", good, changed},
		{"a changed digest", flip(good), body},
		{"a wrong key", retellfake.Sign("another-key", body, sourceNow), body},
		{"a missing header", "", body},
		{"no digest", "v=" + ts, body},
		{"the parts in another order", "d=" + digest + ",v=" + ts, body},
		{"a timestamp that is not a number", "v=abc,d=" + digest, body},
		{"a digest that is not hex", "v=" + ts + ",d=zz" + digest[2:], body},
		{"an empty digest", "v=" + ts + ",d=", body},
		{"text after the digest", good + ",x=1", body},
		{"a timestamp 5m1s before", retellfake.Sign(testKey, body, sourceNow.Add(-5*time.Minute-time.Second)), body},
		{"a timestamp 5m1s after", retellfake.Sign(testKey, body, sourceNow.Add(5*time.Minute+time.Second)), body},
	} {
		if err := src.Verify(signed(c.header, c.body, sourceNow)); !errors.Is(err, webhooks.ErrSignature) {
			t.Errorf("%s: Verify = %v, want ErrSignature", c.name, err)
		}
	}
}

func TestVerifyClock(t *testing.T) {
	t.Parallel()
	_, p := newPair(t, retell.Env{}, retell.WithClock(func() time.Time { return sourceNow }))
	body := retellfake.Payload("call_ended", testCall(), "call_1")
	if err := p.Source().Verify(signed(retellfake.Sign(testKey, body, sourceNow), body, time.Time{})); err != nil {
		t.Fatalf("Verify with no Request.Now = %v, want the clock of the adapter", err)
	}
}

func TestMeta(t *testing.T) {
	t.Parallel()
	_, p := newPair(t, retell.Env{})
	src := p.Source()
	for _, ev := range []string{"call_started", "call_ended", "call_analyzed"} {
		m, err := src.Meta(retellfake.Payload(ev, testCall(), "call_7"))
		if err != nil {
			t.Fatal(err)
		}
		if m.Type != ev || m.Key != ev+":call_7" {
			t.Fatalf("Meta = %+v", m)
		}
	}
	one := []byte(`{"event":"transcript_updated","call":{"call_id":"call_7","transcript":"Agent: Hello."}}`)
	two := []byte(`{"event":"transcript_updated","call":{"call_id":"call_7","transcript":"Agent: Hello.\nUser: Hi."}}`)
	m1, err := src.Meta(one)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(one)
	if m1.Type != "transcript_updated" || m1.Key != "transcript_updated:call_7:"+hex.EncodeToString(sum[:])[:16] {
		t.Fatalf("Meta = %+v", m1)
	}
	again, _ := src.Meta(slices.Clone(one))
	m2, _ := src.Meta(two)
	if again.Key != m1.Key || m2.Key == m1.Key {
		t.Fatalf("keys = %q, %q, %q", m1.Key, again.Key, m2.Key)
	}
	for _, b := range []string{`{"call":{"call_id":"call_7"}}`, `{"event":"call_started","call":{}}`, `{"event":"call_started"}`, `{"event":"","call":{"call_id":"c"}}`, `not json`} {
		if _, err := src.Meta([]byte(b)); err == nil {
			t.Errorf("Meta(%s) = nil, want an error", b)
		}
	}
}

func TestEventTypes(t *testing.T) {
	t.Parallel()
	_, p := newPair(t, retell.Env{})
	if got := p.EventTypes(); !slices.Equal(got, []string{"call_started", "call_ended", "call_analyzed"}) {
		t.Fatalf("EventTypes = %v", got)
	}
	var _ voice.Provider = p
}

func TestParseEvent(t *testing.T) {
	t.Parallel()
	_, p := newPair(t, retell.Env{})
	full := `{"event":"call_analyzed","unknown_top":{"x":[1,2]},"call":{
"call_id":"call_9","agent_id":"agent_3","call_status":"ended","direction":"inbound",
"from_number":"+15555550123","to_number":"+15555550100",
"start_timestamp":1797000000000,"end_timestamp":1797000042500,"duration_ms":42500,
"transcript":"Agent: Hello.\nUser: Hi.","call_analysis":{"call_summary":"A short call.","other":true},"new_field":"x"}}`
	ev, err := p.ParseEvent([]byte(full))
	if err != nil {
		t.Fatal(err)
	}
	want := voice.Event{Type: voice.CallSummarized, Call: voice.Call{
		ID: "call_9", AgentID: "agent_3", Inbound: true, From: "+15555550123", To: "+15555550100",
		StartedAt: time.UnixMilli(1797000000000).UTC(), EndedAt: time.UnixMilli(1797000042500).UTC(),
		Duration: 42500 * time.Millisecond, Transcript: "Agent: Hello.\nUser: Hi.", Summary: "A short call.",
	}}
	if !ev.Call.StartedAt.Equal(want.Call.StartedAt) || !ev.Call.EndedAt.Equal(want.Call.EndedAt) {
		t.Fatalf("times = %v %v", ev.Call.StartedAt, ev.Call.EndedAt)
	}
	ev.Call.StartedAt, ev.Call.EndedAt = want.Call.StartedAt, want.Call.EndedAt
	if ev != want {
		t.Fatalf("ParseEvent = %+v\nwant %+v", ev, want)
	}
	for name, typ := range map[string]voice.EventType{"call_started": voice.CallStarted, "call_ended": voice.CallEnded,
		"call_analyzed": voice.CallSummarized, "transcript_updated": voice.Other, "": voice.Other} {
		ev, err := p.ParseEvent([]byte(`{"event":"` + name + `","call":{"call_id":"c","direction":"outbound"}}`))
		if err != nil {
			t.Fatal(err)
		}
		if ev.Type != typ {
			t.Errorf("event %q gives %q, want %q", name, ev.Type, typ)
		}
		if ev.Call != (voice.Call{ID: "c"}) {
			t.Errorf("event %q gives the call %+v, want only the ID", name, ev.Call)
		}
	}
	for _, b := range []string{`not json`, `{"event":"call_started"} {}`, `{"event":"a","event":"b"}`} {
		if _, err := p.ParseEvent([]byte(b)); err == nil {
			t.Errorf("ParseEvent(%s) = nil, want an error", b)
		}
	}
	// The payload of the fake reads back to its input.
	in := testCall()
	ev, err = p.ParseEvent(retellfake.Payload("call_ended", in, "call_1"))
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != voice.CallEnded || ev.Call.ID != "call_1" || ev.Call.AgentID != in.AgentID || !ev.Call.Inbound ||
		ev.Call.From != in.From || ev.Call.To != in.To || ev.Call.Transcript != in.Transcript || ev.Call.Summary != "" ||
		ev.Call.Duration != in.Duration || !ev.Call.StartedAt.Equal(in.Start) || !ev.Call.EndedAt.Equal(in.Start.Add(in.Duration)) {
		t.Fatalf("ParseEvent of the fake payload = %+v", ev)
	}
}
