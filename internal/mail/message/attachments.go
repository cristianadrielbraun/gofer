package message

import (
	"mime"
	"strings"
)

func IsCalendarAttachment(filename, contentType string) bool {
	kind, _, _ := mime.ParseMediaType(contentType)
	switch kind {
	case "text/calendar", "application/ics", "application/icalendar":
		return true
	default:
		return strings.HasSuffix(strings.ToLower(filename), ".ics")
	}
}

// ShownAsAttachment reports whether the mail view lists a file. An image used
// inside the body is part of the body, not an attachment.
func ShownAsAttachment(filename, contentType string, inline bool) bool {
	if !inline {
		return true
	}
	if strings.HasPrefix(strings.ToLower(contentType), "image/") {
		return false
	}
	name := strings.ToLower(filename)
	for _, extension := range []string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg"} {
		if strings.HasSuffix(name, extension) {
			return false
		}
	}
	return true
}

// ShowsAttachments reports whether the mail view lists any file of the message.
func (p *ParsedMessage) ShowsAttachments() bool {
	for _, a := range p.Attachments {
		if ShownAsAttachment(a.Filename, a.ContentType, a.Inline) {
			return true
		}
	}
	return false
}
