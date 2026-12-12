package retell_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
)

func TestDeleteAgent(t *testing.T) {
	for _, failure := range []string{"", "agent404", "llm404", "agent500", "llm500"} {
		t.Run(failure, func(t *testing.T) {
			f, p := newPair(t, retell.Env{})
			s := spec(voice.StoreContent, 3)
			s.EventsURL = "https://example.com/events"
			ref, err := p.PutAgent(context.Background(), voice.AgentRef{}, s)
			if err != nil {
				t.Fatal(err)
			}
			agent := "/delete-agent/" + ref.ID
			llm := "/delete-retell-llm/" + ref.Parts[retell.PartLLM]
			switch failure {
			case "agent404":
				f.FailNext(agent, http.StatusNotFound)
			case "llm404":
				f.FailNext(llm, http.StatusNotFound)
			case "agent500":
				f.FailNext(agent, http.StatusInternalServerError)
			case "llm500":
				f.FailNext(llm, http.StatusInternalServerError)
			}
			before := len(f.Requests())
			err = p.DeleteAgent(context.Background(), ref)
			if strings.HasSuffix(failure, "500") {
				if err == nil || strings.Contains(err.Error(), testKey) {
					t.Fatalf("error = %v", err)
				}
				wantTry(t, err)
			} else if err != nil {
				t.Fatal(err)
			}
			want := []string{"DELETE " + agent, "DELETE " + llm}
			if failure == "agent500" {
				want = want[:1]
			}
			if got := paths(f)[before:]; !reflect.DeepEqual(got, want) {
				t.Fatalf("calls = %v, want %v", got, want)
			}
			if failure == "" {
				if _, ok := f.Agent(ref.ID); ok {
					t.Fatal("agent remains")
				}
				if err := p.DeleteAgent(context.Background(), ref); err != nil {
					t.Fatalf("delete again: %v", err)
				}
			}
		})
	}
}
