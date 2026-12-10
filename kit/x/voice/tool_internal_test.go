package voice

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// jsonCaller is a ToolCaller that encodes a result with encoding/json.
type jsonCaller struct{}

func (jsonCaller) VerifyTool(webhooks.Request) error                 { return nil }
func (jsonCaller) ParseTool([]byte) (ToolCall, error)                { return ToolCall{}, nil }
func (jsonCaller) EncodeToolResult(r map[string]any) ([]byte, error) { return json.Marshal(r) }

// TestRunLateSuccessIsTimeout runs a tool that returns success after it sees
// ctx.Done(). After the deadline, each outcome must be a timeout. The race
// shows only when the success and the end of the context are both ready at
// the select, so 200 goroutines run the tool many times each, with a time
// limit that has passed before the tool starts.
func TestRunLateSuccessIsTimeout(t *testing.T) {
	t.Parallel()
	h := &toolHandler{caller: jsonCaller{}, timeout: time.Nanosecond}
	late := func(ctx context.Context, _ int64, _ ToolCall) (map[string]any, error) {
		<-ctx.Done()
		return map[string]any{"ok": true}, nil
	}
	var wrong atomic.Int64
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() {
			for range 100 {
				out, code, _ := h.run(t.Context(), late, 1, ToolCall{})
				if code != codeTimeout || out != nil {
					wrong.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if n := wrong.Load(); n != 0 {
		t.Fatalf("%d of 20000 runs after the deadline did not give the code %q", n, codeTimeout)
	}
}
