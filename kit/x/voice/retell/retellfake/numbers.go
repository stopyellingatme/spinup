package retellfake

import (
	"net/http"
	"strings"
)

// The values of phone_number_type that the fake uses (F29, F37).
const (
	// typeSold is the type of a number of AddNumber: the vendor sold it.
	typeSold = "retell-twilio"
	// typeImported is the type of an imported number.
	typeImported = "custom"
)

// phoneNumber is one phone number of the fake.
type phoneNumber struct {
	// agent is the agent of the first entry of inbound_agents, or empty.
	agent string
	typ   string
	// termination, username, and hasPassword are the values of an import.
	// The fake does not keep the password.
	termination string
	username    string
	hasPassword bool
}

func numberJSON(number string, n *phoneNumber) map[string]any {
	out := map[string]any{"phone_number": number, "phone_number_type": n.typ}
	if n.agent != "" {
		out["inbound_agents"] = []map[string]any{{"agent_id": n.agent, "weight": 1}}
	}
	return out
}

// F29, F30, F31.
func (f *Fake) importNumber(w http.ResponseWriter, _ *http.Request, body []byte) {
	var in struct {
		PhoneNumber string `json:"phone_number"`
		Termination string `json:"termination_uri"`
		Username    string `json:"sip_trunk_auth_username"`
		Password    string `json:"sip_trunk_auth_password"`
	}
	if err := decode(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, "the body is not valid JSON")
		return
	}
	if !strings.HasPrefix(in.PhoneNumber, "+") || len(in.PhoneNumber) < 2 || in.Termination == "" {
		writeError(w, http.StatusBadRequest, "phone_number and termination_uri are required")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.numbers[in.PhoneNumber]; ok {
		writeError(w, http.StatusBadRequest, "the phone number exists")
		return
	}
	n := &phoneNumber{typ: typeImported, termination: in.Termination, username: in.Username, hasPassword: in.Password != ""}
	f.numbers[in.PhoneNumber] = n
	writeJSON(w, http.StatusCreated, numberJSON(in.PhoneNumber, n))
}

// F32, F33.
func (f *Fake) getNumber(w http.ResponseWriter, r *http.Request, _ []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	number := r.PathValue("number")
	n := f.numbers[number]
	if n == nil {
		writeError(w, http.StatusNotFound, "the phone number does not exist")
		return
	}
	writeJSON(w, http.StatusOK, numberJSON(number, n))
}

// F34, F35.
func (f *Fake) deleteNumber(w http.ResponseWriter, r *http.Request, _ []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	number := r.PathValue("number")
	if f.numbers[number] == nil {
		writeError(w, http.StatusNotFound, "the phone number does not exist")
		return
	}
	delete(f.numbers, number)
	w.WriteHeader(http.StatusNoContent)
}
