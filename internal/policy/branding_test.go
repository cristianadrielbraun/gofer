package policy

import (
	"encoding/json"
	"strings"
	"testing"
)

func decodeText(t *testing.T, setting *Setting, text string) (string, error) {
	t.Helper()
	raw, err := json.Marshal(text)
	if err != nil {
		t.Fatal(err)
	}
	value, err := setting.Decode(raw)
	if err != nil {
		return "", err
	}
	return value.(string), nil
}

// The server name is one trimmed line of up to 60 characters.
func TestServerNameIsOneShortLine(t *testing.T) {
	for text, want := range map[string]string{
		"  Example Co. mail  ":             "Example Co. mail",
		"":                                 "",
		strings.Repeat("é", 60):            strings.Repeat("é", 60),
		"Correo de Ejemplo S.A. — oficina": "Correo de Ejemplo S.A. — oficina",
	} {
		if got, err := decodeText(t, ServerName, text); err != nil || got != want {
			t.Errorf("server name %q = %q, %v; want %q", text, got, err, want)
		}
	}
	for _, text := range []string{strings.Repeat("a", 61), "Example\nmail", "Example\tmail", "Example\x00mail"} {
		if _, err := decodeText(t, ServerName, text); err == nil {
			t.Errorf("server name %q was taken", text)
		}
	}
}

// The sign-in message keeps its line breaks, written as \n, and is at most
// 500 characters.
func TestSignInMessageKeepsLineBreaks(t *testing.T) {
	got, err := decodeText(t, SignInMessage, "\r\nMaintenance on Saturday.\r\n\r\nUse your work username.\r\n")
	if err != nil || got != "Maintenance on Saturday.\n\nUse your work username." {
		t.Errorf("message = %q, %v", got, err)
	}
	if _, err := decodeText(t, SignInMessage, strings.Repeat("a", 500)); err != nil {
		t.Errorf("a 500-character message was refused: %v", err)
	}
	for _, text := range []string{strings.Repeat("a", 501), "Lunch\x07 on Friday?"} {
		if _, err := decodeText(t, SignInMessage, text); err == nil {
			t.Errorf("message %q was taken", text)
		}
	}
}

// A support link is an https address or a bare email address; nothing
// else, so it can't run script or go somewhere unencrypted.
func TestSupportLinkTakesHTTPSOrEmail(t *testing.T) {
	for text, want := range map[string]string{
		"":                                 "",
		" https://help.example.com/ ":      "https://help.example.com/",
		"https://example.com/help?topic=1": "https://example.com/help?topic=1",
		"help@example.com":                 "help@example.com",
	} {
		if got, err := decodeText(t, SupportLink, text); err != nil || got != want {
			t.Errorf("link %q = %q, %v; want %q", text, got, err, want)
		}
	}
	for _, text := range []string{
		"http://help.example.com", "javascript:alert(1)", "https://", "https://alex:secret@example.com",
		"Help desk <help@example.com>", "mailto:help@example.com", "help.example.com", "data:text/html,hi",
	} {
		if _, err := decodeText(t, SupportLink, text); err == nil {
			t.Errorf("link %q was taken", text)
		}
	}
	if got := SupportHref("help@example.com"); got != "mailto:help@example.com" {
		t.Errorf("email href = %q", got)
	}
	if got := SupportHref("https://help.example.com"); got != "https://help.example.com" {
		t.Errorf("https href = %q", got)
	}
	if got := SupportHref(""); got != "" {
		t.Errorf("no link href = %q", got)
	}
}

// The three settings are only for the whole server.
func TestBrandingSettingsAreServerWide(t *testing.T) {
	for _, setting := range []*Setting{ServerName, SignInMessage, SupportLink} {
		if !setting.InstanceOnly || setting.Category != CategoryBranding {
			t.Errorf("%s: instance only %v, category %q", setting.Key, setting.InstanceOnly, setting.Category)
		}
	}
}
