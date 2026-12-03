package views

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// A named policy's "Not set" is a radio with an empty value. It has to
// say so: a radio without a value is sent as "on", which kept the setting
// set when Not set was saved.
func TestNotSetRadioSendsAnEmptyValue(t *testing.T) {
	var out bytes.Buffer
	if err := adminPolicyChoice("admin-policy-value-unset", "", "Not set", "", true).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `id="admin-policy-value-unset" name="value" value=""`) {
		t.Fatalf("the Not set radio = %q", out.String())
	}
}
