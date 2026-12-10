package webhooks_test

import (
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// TestDecodeForm follows ADR 0050 sections 2.2, 2.6, and 15.1.
func TestDecodeForm(t *testing.T) {
	t.Parallel()
	good := []struct {
		name, body string
		want       url.Values
	}{
		{"normal body", "From=%2B15550100&Body=hello&Count=2",
			url.Values{"From": {"+15550100"}, "Body": {"hello"}, "Count": {"2"}}},
		{"name two times", "Media=b&Other=1&Media=a",
			url.Values{"Media": {"b", "a"}, "Other": {"1"}}},
		{"plus and percent escape", "Body=two+words%21%20end",
			url.Values{"Body": {"two words! end"}}},
		{"empty value", "Body=&Name",
			url.Values{"Body": {""}, "Name": {""}}},
		{"empty body", "", url.Values{}},
		{"1000 pairs", pairs(1000), nil},
	}
	for _, c := range good {
		t.Run(c.name, func(t *testing.T) {
			got, err := webhooks.DecodeForm([]byte(c.body))
			if err != nil {
				t.Fatalf("DecodeForm: %v", err)
			}
			if got == nil {
				t.Fatal("DecodeForm returned a nil map")
			}
			if c.want != nil && !reflect.DeepEqual(got, c.want) {
				t.Fatalf("DecodeForm = %v, want %v", got, c.want)
			}
		})
	}
	bad := []struct{ name, body string }{
		{"wrong percent escape", "Body=secret-marker%zz"},
		{"short percent escape", "secret-marker=%4"},
		{"semicolon", "a=secret-marker;b=2"},
		{"1001 pairs", pairs(1001)},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) {
			_, err := webhooks.DecodeForm([]byte(c.body))
			if err == nil {
				t.Fatal("DecodeForm passed")
			}
			wantTry(t, err)
			for _, part := range []string{"secret-marker", "%zz", "k999=", "v1000"} {
				if strings.Contains(err.Error(), part) {
					t.Fatalf("error %q holds a part of the body %q", err, part)
				}
			}
		})
	}
}

// pairs returns a body with n pairs.
func pairs(n int) string {
	list := make([]string, n)
	for i := range list {
		list[i] = fmt.Sprintf("k%d=v%d", i, i)
	}
	return strings.Join(list, "&")
}
