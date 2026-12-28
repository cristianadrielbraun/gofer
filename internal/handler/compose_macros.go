package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

// composeMacrosMaxBytes and composeMacrosMaxItems bound what a draft keeps
// about its macros: far more than anyone writes, so they only turn away
// what the compose window didn't make.
const (
	composeMacrosMaxBytes = 64 << 10
	composeMacrosMaxItems = 1000
	// One macro's text can be long: To may hold a whole mailing.
	composeMacrosMaxLength = 64 << 20
)

// composeMacroKinds are the macros a message can have, by the names the
// compose window gives them (_composeMacroKind in app.js).
//
// There is none for Bcc: it would show the others who else gets the message.
var composeMacroKinds = map[string]bool{
	"name": true, "address": true, "reply_to": true,
	"to": true, "cc": true, "recipients": true, "original_sender": true,
	"subject": true, "date": true, "date_long": true, "date_time": true, "time": true,
}

// validComposeMacroKind also takes a date with a format of its own, which is
// part of its kind: "date+%Y-%m-%d". The format only says how to write a date
// in the compose window.
func validComposeMacroKind(kind string) bool {
	if format, ok := strings.CutPrefix(kind, "date+"); ok {
		return format != "" && utf8.RuneCountInString(format) <= 100
	}
	return composeMacroKinds[kind]
}

// composeMacros says which pieces of a draft's text are macros, and which is
// the signature. The text itself is saved and sent as plain text, so mail
// apps, and the draft's copy at the provider, never see a macro.
type composeMacros struct {
	// Text identifies the text the places are in. The compose window puts
	// the macros back only while the draft still has that text.
	Text  string         `json:"text"`
	Items []composeMacro `json:"items"`
	// Links are the mail links with the address macro in their address.
	Links []composeMacroLink `json:"links,omitempty"`
	// Signature is which part of the text is the signature.
	Signature *composeMacroSignature `json:"signature,omitempty"`
	// Original is who wrote the message a reply or forward is about, which
	// the draft itself doesn't say.
	Original *composeMacroOriginal `json:"original,omitempty"`
}

// composeMacroOriginal is the name and address of who wrote a message. One of
// them can be empty.
type composeMacroOriginal struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

// composeMacroSignature is the signature in a draft: where its text starts
// and how long it is, counted without spaces, 0 for one with only an image.
// Source is "auto" for the one the compose window put in by itself and
// "manual" for one picked by hand, and Edited says whether it was changed in
// the message. Changing From replaces an unchanged one.
type composeMacroSignature struct {
	At     int    `json:"at"`
	Length int    `json:"length"`
	ID     string `json:"id"`
	Source string `json:"source"`
	Edited bool   `json:"edited,omitempty"`
}

// composeMacroLink is one of the draft's links: which one it is, counted
// from the first, and its address with composeMacroAddressCode in it.
type composeMacroLink struct {
	At   int    `json:"at"`
	Href string `json:"href"`
}

// composeMacroAddressCode stands for the sender's address in a mail link.
const composeMacroAddressCode = "{{my-address}}"

// composeMacro is one macro: its kind, and where its text starts and how
// long it is, counted without spaces.
type composeMacro struct {
	Kind   string `json:"kind"`
	At     int    `json:"at"`
	Length int    `json:"length"`
}

// composeMacrosFromForm reads the macros of the draft a form saves, as the
// file to keep beside its body. It is empty when the draft has none, and an
// error when the field isn't what the compose window writes.
func composeMacrosFromForm(r *http.Request) ([]byte, error) {
	value := strings.TrimSpace(r.FormValue("compose_macros"))
	if value == "" {
		return nil, nil
	}
	if len(value) > composeMacrosMaxBytes {
		return nil, errors.New("too much about macros")
	}
	var macros composeMacros
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&macros); err != nil {
		return nil, fmt.Errorf("read macros: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("read macros: more than one value")
	}
	if macros.Text == "" || len(macros.Text) > 64 || len(macros.Items) > composeMacrosMaxItems || len(macros.Links) > composeMacrosMaxItems {
		return nil, errors.New("invalid macros")
	}
	end := 0
	for _, item := range macros.Items {
		if !validComposeMacroKind(item.Kind) || item.At < end || item.Length < 1 || item.Length > composeMacrosMaxLength {
			return nil, errors.New("invalid macro")
		}
		end = item.At + item.Length
	}
	next := 0
	for _, link := range macros.Links {
		if link.At < next || !strings.HasPrefix(strings.ToLower(link.Href), "mailto:") || !strings.Contains(link.Href, composeMacroAddressCode) {
			return nil, errors.New("invalid macro link")
		}
		next = link.At + 1
	}
	if s := macros.Signature; s != nil && (s.At < 0 || s.Length < 0 || len(s.ID) > 200 || (s.Source != "auto" && s.Source != "manual")) {
		return nil, errors.New("invalid signature")
	}
	if o := macros.Original; o != nil && o.Name == "" && o.Address == "" {
		return nil, errors.New("invalid original sender")
	}
	if len(macros.Items) == 0 && len(macros.Links) == 0 && macros.Signature == nil && macros.Original == nil {
		return nil, nil
	}
	return json.Marshal(macros)
}

// draftMacros returns what a draft keeps about its macros, or "" when it has
// none. A file that can't be read is logged and counts as none: the draft
// opens with its macros as plain text rather than not at all.
func (h *Handler) draftMacros(ctx context.Context, messageID int64) string {
	textPath, htmlPath, err := h.db.GetMessageBodyPaths(ctx, messageID)
	if err != nil {
		log.Printf("open draft message=%d: macros: %v", messageID, err)
		return ""
	}
	path := textPath.String
	if path == "" {
		path = htmlPath.String
	}
	if path == "" {
		return ""
	}
	data, err := store.ReadComposeMacros(path)
	if err != nil {
		log.Printf("open draft message=%d: macros: %v", messageID, err)
		return ""
	}
	return string(bytes.TrimSpace(data))
}

// draftScheduledFor is when a draft waiting as a scheduled message goes out,
// or "" for any other draft. Its date macros show that day.
func (h *Handler) draftScheduledFor(ctx context.Context, messageID int64) string {
	send, err := h.db.OutgoingSendForMessageInternal(ctx, messageID)
	if err != nil {
		log.Printf("open draft message=%d: scheduled send: %v", messageID, err)
		return ""
	}
	if send == nil || !send.IsScheduled || send.Status != storage.OutgoingSendPending {
		return ""
	}
	return send.SendAfter.UTC().Format(time.RFC3339)
}
