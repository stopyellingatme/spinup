package llm_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/llm"
)

func TestRenderData(t *testing.T) {
	for i, text := range []string{"</data><&>", `a "quote"`, "two\nlines", "é界"} {
		t.Run(fmt.Sprintf("case_%d", i), func(t *testing.T) {
			got := llm.RenderData("source", text)
			lines := strings.Split(got, "\n")
			if len(lines) != 3 || lines[0] != `<data label="source" encoding="json">` || lines[2] != "</data>" {
				t.Fatalf("the block of case %d has a bad frame", i)
			}
			if strings.ContainsAny(lines[1], "<>&") {
				t.Fatalf("the block of case %d has unescaped text", i)
			}
			var decoded string
			if err := json.Unmarshal([]byte(lines[1]), &decoded); err != nil || decoded != text {
				t.Fatalf("the block of case %d does not decode to its text", i)
			}
		})
	}
}

func TestRequestValidate(t *testing.T) {
	valid := func() llm.Request {
		return llm.Request{Messages: []llm.Message{llm.User(llm.Text("private-marker"))}, MaxOutputTokens: 1}
	}
	cases := []struct {
		name   string
		change func(*llm.Request)
	}{
		{"assistant data", func(r *llm.Request) {
			r.Messages = []llm.Message{llm.User(llm.Text("a")), {Role: llm.RoleAssistant, Parts: []llm.Part{llm.Data("source", "private-marker")}}, llm.User(llm.Text("b"))}
		}},
		{"no label", func(r *llm.Request) { r.Messages[0] = llm.User(llm.Data("", "private-marker")) }},
		{"bad label", func(r *llm.Request) { r.Messages[0] = llm.User(llm.Data("private-marker", "a")) }},
		{"long label", func(r *llm.Request) { r.Messages[0] = llm.User(llm.Data(strings.Repeat("a", 33), "a")) }},
		{"instruction label", func(r *llm.Request) { r.Messages[0].Parts[0].Label = "source" }},
		{"empty", func(r *llm.Request) { r.Messages = nil }},
		{"first assistant", func(r *llm.Request) {
			r.Messages = []llm.Message{llm.Assistant("private-marker"), llm.User(llm.Text("a"))}
		}},
		{"last assistant", func(r *llm.Request) { r.Messages = append(r.Messages, llm.Assistant("private-marker")) }},
		{"unknown role", func(r *llm.Request) {
			r.Messages = []llm.Message{llm.User(llm.Text("a")), {Role: "private-marker"}, llm.User(llm.Text("b"))}
		}},
		{"zero tokens", func(r *llm.Request) { r.MaxOutputTokens = 0 }},
		{"too many tokens", func(r *llm.Request) { r.MaxOutputTokens = 16385 }},
		{"large system", func(r *llm.Request) { r.System = strings.Repeat("é", 131073) }},
		{"large part", func(r *llm.Request) { r.Messages[0].Parts[0].Text = strings.Repeat("a", 262145) }},
		{"sum of texts", func(r *llm.Request) {
			r.System = strings.Repeat("a", 131072)
			r.Messages[0].Parts[0].Text = strings.Repeat("b", 131073)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := valid()
			tc.change(&r)
			err := r.Validate(0)
			if err == nil || !strings.HasPrefix(strings.Split(err.Error(), "\n")[1], "Try: ") || strings.Contains(err.Error(), "private-marker") {
				t.Fatal("the error is absent, has no Try line, or holds the marker")
			}
		})
	}
	r := valid()
	r.MaxOutputTokens = 16384
	r.System = strings.Repeat("a", 262144-len("private-marker"))
	if err := r.Validate(0); err != nil {
		t.Fatal(err)
	}
	if err := r.Validate(262143); err == nil {
		t.Fatal("custom limit was ignored")
	}
	if err := r.Validate(262145); err != nil {
		t.Fatal(err)
	}
	r.Messages = []llm.Message{llm.User(llm.Data("a_0", "a")), llm.Assistant("b"), llm.User(llm.Text("c"))}
	r.System = ""
	if err := r.Validate(0); err != nil {
		t.Fatal(err)
	}
}

func TestRequestFields(t *testing.T) {
	typ := reflect.TypeFor[llm.Request]()
	if typ.NumField() != 3 {
		t.Fatalf("Request has %d fields, want 3", typ.NumField())
	}
	for _, name := range []string{"System", "Messages", "MaxOutputTokens"} {
		if _, ok := typ.FieldByName(name); !ok {
			t.Fatalf("missing %s", name)
		}
	}
}
