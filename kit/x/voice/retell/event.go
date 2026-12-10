package retell

import (
	"fmt"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// callBody is the call object of an event and of a tool request (ADR 0046 section 3.12).
type callBody struct {
	CallID         string `json:"call_id"`
	AgentID        string `json:"agent_id"`
	Direction      string `json:"direction"`
	FromNumber     string `json:"from_number"`
	ToNumber       string `json:"to_number"`
	StartTimestamp int64  `json:"start_timestamp"`
	EndTimestamp   int64  `json:"end_timestamp"`
	DurationMS     int64  `json:"duration_ms"`
	Transcript     string `json:"transcript"`
	CallAnalysis   struct {
		CallSummary string `json:"call_summary"`
	} `json:"call_analysis"`
}

// neutral maps the call object with the field map of ADR 0046 section 3.12.
func (c callBody) neutral() voice.Call {
	return voice.Call{
		ID:         c.CallID,
		AgentID:    c.AgentID,
		Inbound:    c.Direction == "inbound",
		From:       c.FromNumber,
		To:         c.ToNumber,
		StartedAt:  millis(c.StartTimestamp),
		EndedAt:    millis(c.EndTimestamp),
		Duration:   time.Duration(c.DurationMS) * time.Millisecond,
		Transcript: c.Transcript,
		Summary:    c.CallAnalysis.CallSummary,
	}
}

type eventBody struct {
	Event string   `json:"event"`
	Call  callBody `json:"call"`
}

// ParseEvent reads a verified payload into the neutral form (ADR 0046 section
// 3.12). It accepts an unknown field. An unknown event name gives voice.Other.
// A missing field stays at its zero value.
func (p *Provider) ParseEvent(payload []byte) (voice.Event, error) {
	var in eventBody
	if err := webhooks.DecodeJSON(payload, &in); err != nil {
		return voice.Event{}, fmt.Errorf("retell: read the call event: %w", err)
	}
	ev := voice.Event{Call: in.Call.neutral()}
	switch in.Event {
	case "call_started":
		ev.Type = voice.CallStarted
	case "call_ended":
		ev.Type = voice.CallEnded
	case "call_analyzed":
		ev.Type = voice.CallSummarized
	default:
		ev.Type = voice.Other
	}
	return ev, nil
}

func millis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}
