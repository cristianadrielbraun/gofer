package providers

import (
	"bytes"
	"errors"
	"net/mail"
	"net/url"
	"strings"
)

// OutlookSharedAddress accepts a single mailbox address, never a display
// name, path component or the signed-in account itself.
func OutlookSharedAddress(address, personal string) (string, error) {
	address = strings.ToLower(strings.TrimSpace(address))
	parsed, err := mail.ParseAddress(address)
	if err != nil || parsed.Address != address || len(address) > 254 || strings.ContainsAny(address, "/:?#%\\\"") || strings.EqualFold(address, strings.TrimSpace(personal)) {
		return "", errors.New("invalid shared mailbox address")
	}
	return address, nil
}

// GraphID scopes an opaque Graph ID to a mailbox in local storage. Graph's
// base64 IDs cannot contain a colon. Personal IDs keep their original form.
func GraphID(mailbox, id string) string {
	if mailbox == "" || id == "" {
		return id
	}
	return mailbox + ":" + id
}

// GraphObject returns the mailbox address and the original Graph ID.
func GraphObject(id string) (string, string) {
	if mailbox, raw, ok := strings.Cut(id, ":"); ok && strings.Contains(mailbox, "@") {
		return mailbox, raw
	}
	return "", id
}

// GraphRoot is the Graph path of a mailbox. Only personal mail uses /me.
func GraphRoot(mailbox string) string {
	if mailbox == "" {
		return "/me"
	}
	return "/users/" + url.PathEscape(mailbox)
}

// GraphMessagePath addresses the stored copy in its original mailbox.
func GraphMessagePath(id string) string {
	box, raw := GraphObject(id)
	return GraphRoot(box) + "/messages/" + url.PathEscape(raw)
}

// GraphFolderPath addresses the stored folder in its original mailbox.
func GraphFolderPath(id string) string {
	box, raw := GraphObject(id)
	return GraphRoot(box) + "/mailFolders/" + url.PathEscape(raw)
}

// GraphDestination refuses a move between two Graph mailboxes.
func GraphDestination(message, folder string) (string, error) {
	box, _ := GraphObject(message)
	target, id := GraphObject(folder)
	if box != target || id == "" {
		return "", errors.New("invalid Outlook move destination")
	}
	return id, nil
}

// GraphMIMEFrom returns the only From address in a queued MIME message.
// Choosing the endpoint from a different sender would file it elsewhere.
func GraphMIMEFrom(raw []byte) (string, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	if len(msg.Header["From"]) != 1 || msg.Header.Get("Sender") != "" {
		return "", errors.New("ambiguous Graph sender")
	}
	from, err := mail.ParseAddress(msg.Header.Get("From"))
	if err != nil {
		return "", err
	}
	return from.Address, nil
}
