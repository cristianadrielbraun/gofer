package handler

import "testing"

// A tool's request fills its route's wildcards, escaped, and refuses to
// run with one left empty or unknown rather than reach another route.
func TestMCPRequestTarget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		in     mcpRequest
		want   string
		failed bool
	}{
		{"no wildcard", mcpRequest{Path: "/api/accounts"}, "/api/accounts", false},
		{"filled", mcpRequest{Path: "/api/accounts/{id}/identities/{identity}", PathValues: map[string]string{"id": "a1", "identity": "i1"}}, "/api/accounts/a1/identities/i1", false},
		{"escaped", mcpRequest{Path: "/api/folders/{id}/rename", PathValues: map[string]string{"id": "a/../b {c}"}}, "/api/folders/a%2F..%2Fb%20%7Bc%7D/rename", false},
		{"query kept", mcpRequest{Path: "/api/calendar/events/{id}?scope=one&at=2026", PathValues: map[string]string{"id": "e1"}}, "/api/calendar/events/e1?scope=one&at=2026", false},
		{"missing value", mcpRequest{Path: "/api/accounts/{id}/edit"}, "", true},
		{"empty value", mcpRequest{Path: "/api/accounts/{id}/edit", PathValues: map[string]string{"id": " "}}, "", true},
		{"unknown name", mcpRequest{Path: "/api/accounts/{id}/edit", PathValues: map[string]string{"id": "a1", "other": "x"}}, "", true},
		{"one of two missing", mcpRequest{Path: "/api/accounts/{id}/identities/{identity}", PathValues: map[string]string{"id": "a1"}}, "", true},
	} {
		got, err := tc.in.target()
		if (err != nil) != tc.failed || got != tc.want {
			t.Errorf("%s: target() = %q, %v", tc.name, got, err)
		}
	}
}
