package message

import (
	"bytes"
	"io"

	"github.com/emersion/go-message"
)

const (
	pgpMessageBegin = "-----BEGIN PGP MESSAGE-----"
	pgpMessageEnd   = "-----END PGP MESSAGE-----"
)

// PGPMessage returns the encrypted OpenPGP message a mail carries, armored,
// or nil when it carries none. A PGP/MIME message (RFC 3156) has it as the
// second part of its multipart/encrypted body. Any other message may have it
// as a block in a plain text part, as most mail apps send it without PGP/MIME;
// the first such block is returned. Attachments are left out, so an encrypted
// file sent along with a message is not taken for the message itself.
func PGPMessage(raw []byte) []byte {
	entity, err := message.Read(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) {
		return nil
	}
	return pgpMessageFromEntity(entity, 0)
}

// pgpMessageFromEntity leaves out parts more than maxPartDepth deep.
func pgpMessageFromEntity(entity *message.Entity, depth int) []byte {
	disposition, _, _ := entity.Header.ContentDisposition()
	if disposition == "attachment" {
		return nil
	}
	contentType, params, _ := entity.Header.ContentType()
	multipartReader := entity.MultipartReader()
	if multipartReader == nil {
		if contentType != "text/plain" && contentType != "" {
			return nil
		}
		content, err := io.ReadAll(entity.Body)
		if err != nil {
			return nil
		}
		return armoredPGPMessage(content)
	}
	if depth >= maxPartDepth {
		return nil
	}
	if contentType == "multipart/encrypted" && params["protocol"] == "application/pgp-encrypted" {
		// The first part only holds "Version: 1"; the second is the message.
		for index := 0; ; index++ {
			part, err := multipartReader.NextPart()
			if err != nil && (part == nil || !message.IsUnknownCharset(err)) {
				return nil
			}
			if index == 1 {
				content, err := io.ReadAll(part.Body)
				if err != nil {
					return nil
				}
				return armoredPGPMessage(content)
			}
		}
	}
	for {
		part, err := multipartReader.NextPart()
		if err != nil && (part == nil || !message.IsUnknownCharset(err)) {
			return nil
		}
		if found := pgpMessageFromEntity(part, depth+1); found != nil {
			return found
		}
	}
}

// armoredPGPMessage returns the first complete armored PGP message in text,
// from its BEGIN line to its END line, with line breaks as \n. A BEGIN line
// that doesn't start a line, such as one quoted with "> ", is not a message.
func armoredPGPMessage(text []byte) []byte {
	text = bytes.ReplaceAll(text, []byte("\r\n"), []byte("\n"))
	for offset := 0; ; {
		found := bytes.Index(text[offset:], []byte(pgpMessageBegin))
		if found < 0 {
			return nil
		}
		start := offset + found
		offset = start + len(pgpMessageBegin)
		if start > 0 && text[start-1] != '\n' {
			continue
		}
		length := bytes.Index(text[start:], []byte(pgpMessageEnd))
		if length < 0 {
			return nil
		}
		return append([]byte(nil), text[start:start+length+len(pgpMessageEnd)]...)
	}
}
