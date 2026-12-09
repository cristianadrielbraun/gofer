package policy

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// The longest server name and sign-in message, in characters.
const (
	MaxServerNameLength    = 60
	MaxSignInMessageLength = 500
	maxSupportLinkLength   = 500
)

// ServerName is the server's name, such as "Example Co. mail", shown under
// the Gofer logo on the sign-in page and in the console. "" shows none.
var ServerName = Text(Spec{
	Key: "branding.server_name", Category: CategoryBranding, Kind: KindCapability, InstanceOnly: true,
	Label: "admin.policy.setting.server_name", Help: "admin.policy.setting.server_name.help",
}, func(name string) (string, error) {
	return cleanBrandingText(name, MaxServerNameLength, false)
})

// SignInMessage is a note shown above the sign-in form, as plain text with
// its line breaks. "" shows none.
var SignInMessage = Text(Spec{
	Key: "branding.sign_in_message", Category: CategoryBranding, Kind: KindCapability, InstanceOnly: true,
	Label: "admin.policy.setting.sign_in_message", Help: "admin.policy.setting.sign_in_message.help",
}, func(message string) (string, error) {
	return cleanBrandingText(message, MaxSignInMessageLength, true)
})

// SupportLink is where people get help: an https address, or an email
// address. "" offers none.
var SupportLink = Text(Spec{
	Key: "branding.support_link", Category: CategoryBranding, Kind: KindCapability, InstanceOnly: true,
	Label: "admin.policy.setting.support_link", Help: "admin.policy.setting.support_link.help",
}, CleanSupportLink)

// cleanBrandingText trims text and refuses one longer than max characters
// or with control characters. A multi-line text keeps its line breaks, as
// \n, with blank lines at its ends taken off.
func cleanBrandingText(text string, max int, multiLine bool) (string, error) {
	if multiLine {
		text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	}
	text = strings.TrimSpace(text)
	if !utf8.ValidString(text) {
		return "", errors.New("not valid text")
	}
	if utf8.RuneCountInString(text) > max {
		return "", errors.New("too long")
	}
	for _, r := range text {
		if r == '\n' && multiLine {
			continue
		}
		if unicode.IsControl(r) {
			return "", errors.New("has control characters")
		}
	}
	return text, nil
}

// CleanSupportLink checks a support link: an https address with a host and
// no user name in it, or a bare email address. "" is no link.
func CleanSupportLink(link string) (string, error) {
	link = strings.TrimSpace(link)
	if link == "" {
		return "", nil
	}
	if len(link) > maxSupportLinkLength {
		return "", errors.New("too long")
	}
	if !strings.Contains(link, "://") && strings.Contains(link, "@") {
		address, err := mail.ParseAddress(link)
		if err != nil || address.Name != "" || address.Address != link {
			return "", errors.New("not an email address")
		}
		return link, nil
	}
	parsed, err := url.Parse(link)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Opaque != "" {
		return "", errors.New("not an https address")
	}
	return parsed.String(), nil
}

// SupportHref is where a support link leads: the address itself, or a
// mailto: link for an email address. "" for no link.
func SupportHref(link string) string {
	if link == "" || strings.HasPrefix(link, "https://") {
		return link
	}
	return "mailto:" + link
}

// Branding is what the Default policy says about the server for people to
// see: its name, the sign-in message and the support link, each "" when
// unset.
type Branding struct {
	ServerName    string
	SignInMessage string
	SupportLink   string
}

// BrandingForInstance reads the server's name, sign-in message and support
// link from the policies in db, the central database, through its cache.
func BrandingForInstance(ctx context.Context, db *storage.DB) (Branding, error) {
	effective, err := mailCache(db).ForInstance(ctx)
	if err != nil {
		return Branding{}, fmt.Errorf("read the sign-in page settings: %w", err)
	}
	text := func(setting *Setting) string {
		value, _ := effective.Get(setting).Value.(string)
		return value
	}
	return Branding{ServerName: text(ServerName), SignInMessage: text(SignInMessage), SupportLink: text(SupportLink)}, nil
}
