package retellfake

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const imported = "+15555550140"

func numberBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode %s: %v", w.Body, err)
	}
	return m
}

// TestNumberRoutes checks F29 to F37.
func TestNumberRoutes(t *testing.T) {
	t.Parallel()
	f := newFake()

	// F33: a read of an unknown number answers 404. F35: so does a delete.
	if w := api(t, f, "GET", "/get-phone-number/"+imported, ""); w.Code != http.StatusNotFound {
		t.Fatalf("read of an unknown number = %d, want 404", w.Code)
	}
	if w := api(t, f, "DELETE", "/delete-phone-number/"+imported, ""); w.Code != http.StatusNotFound {
		t.Fatalf("delete of an unknown number = %d, want 404", w.Code)
	}

	// F30: a required field is missing.
	for _, body := range []string{
		`{"termination_uri":"trunk.example.test"}`,
		`{"phone_number":"` + imported + `"}`,
		`{"phone_number":"","termination_uri":"trunk.example.test"}`,
		`not json`,
	} {
		if w := api(t, f, "POST", "/import-phone-number", body); w.Code != http.StatusBadRequest {
			t.Errorf("import %s = %d, want 400", body, w.Code)
		}
	}

	// F29: an import answers 201 with the type custom.
	w := api(t, f, "POST", "/import-phone-number", `{"phone_number":"`+imported+`","termination_uri":"trunk.example.test",
"sip_trunk_auth_username":"user-test","sip_trunk_auth_password":"secret-test"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("import = %d %s, want 201", w.Code, w.Body)
	}
	if m := numberBody(t, w); m["phone_number"] != imported || m["phone_number_type"] != "custom" {
		t.Fatalf("import answered %v", m)
	}
	if term, user, pw, ok := f.Imported(imported); !ok || term != "trunk.example.test" || user != "user-test" || !pw {
		t.Fatalf("Imported = %q, %q, %v, %v", term, user, pw, ok)
	}
	// The fake keeps no password: no answer holds it.
	if w := api(t, f, "GET", "/get-phone-number/"+imported, ""); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "secret-test") {
		t.Fatalf("read = %d %s", w.Code, w.Body)
	}

	// F31: a second import answers 400.
	if w := api(t, f, "POST", "/import-phone-number", `{"phone_number":"`+imported+`","termination_uri":"trunk.example.test"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("a second import = %d, want 400", w.Code)
	}

	// F32: a read answers 200 with the number and its type.
	w = api(t, f, "GET", "/get-phone-number/"+imported, "")
	if m := numberBody(t, w); w.Code != http.StatusOK || m["phone_number"] != imported || m["phone_number_type"] != "custom" {
		t.Fatalf("read = %d %v", w.Code, m)
	}

	// F36: the update call binds an imported number.
	id := agent(t, f, "https://hooks.example.test/x")
	if w := api(t, f, "PATCH", "/update-phone-number/"+imported, `{"inbound_agents":[{"agent_id":"`+id+`","weight":1}]}`); w.Code != http.StatusOK {
		t.Fatalf("update of an imported number = %d %s", w.Code, w.Body)
	}
	if got, ok := f.Number(imported); !ok || got != id {
		t.Fatalf("Number = %q, %v, want %s", got, ok, id)
	}

	// F37: a number of AddNumber and of the control route has the type retell-twilio, and Imported does not report it.
	f.AddNumber(number)
	if w := do(t, f, "POST", "/_fake/numbers", "", `{"number":"+15555550141"}`); w.Code != http.StatusCreated {
		t.Fatalf("POST /_fake/numbers = %d", w.Code)
	}
	for _, n := range []string{number, "+15555550141"} {
		w := api(t, f, "GET", "/get-phone-number/"+n, "")
		if m := numberBody(t, w); w.Code != http.StatusOK || m["phone_number_type"] != "retell-twilio" {
			t.Fatalf("read of %s = %d %v, want the type retell-twilio", n, w.Code, m)
		}
		if _, _, _, ok := f.Imported(n); ok {
			t.Fatalf("Imported reports %s", n)
		}
	}
	// An import of a number of AddNumber answers 400 (F31).
	if w := api(t, f, "POST", "/import-phone-number", `{"phone_number":"`+number+`","termination_uri":"trunk.example.test"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("an import of a number of AddNumber = %d, want 400", w.Code)
	}

	// F34: a delete answers 204, and the fake then does not have the number.
	if w := api(t, f, "DELETE", "/delete-phone-number/"+imported, ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204", w.Code)
	}
	if _, ok := f.Number(imported); ok {
		t.Fatal("Number reports a deleted number")
	}
	if _, _, _, ok := f.Imported(imported); ok {
		t.Fatal("Imported reports a deleted number")
	}
	if w := api(t, f, "GET", "/get-phone-number/"+imported, ""); w.Code != http.StatusNotFound {
		t.Fatalf("read after the delete = %d, want 404", w.Code)
	}

	// F1, F2: each number route needs the key.
	for _, r := range [][2]string{{"GET", "/get-phone-number/" + number}, {"DELETE", "/delete-phone-number/" + number}, {"POST", "/import-phone-number"}} {
		if w := do(t, f, r[0], r[1], "Bearer wrong", `{}`); w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with a wrong key = %d, want 401", r[0], r[1], w.Code)
		}
	}
	if _, ok := f.Number(number); ok {
		t.Fatal("a refused call changed the number")
	}
	if w := api(t, f, "GET", "/get-phone-number/"+number, ""); w.Code != http.StatusOK {
		t.Fatalf("the number of AddNumber is gone: %d", w.Code)
	}
}
