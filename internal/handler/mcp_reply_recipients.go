package handler

import (
	"errors"
	"fmt"
	"maps"
	"net/mail"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// mcpRecipientFieldsKey names, in a tool's _meta, the arguments whose values
// are the addresses a call sends to. A client that limits who may be written
// to, such as an assistant running a task on its own, reads them to check a
// call before it is made.
const mcpRecipientFieldsKey = "recipient_fields"

// mcpRecipientFields is the _meta of a tool that sends to the addresses in
// fields.
func mcpRecipientFields(fields ...string) mcp.Meta {
	return mcp.Meta{mcpRecipientFieldsKey: fields}
}

// mcpReplyRecipients works out who a reply to original goes to: its sender,
// or with replyAll also everyone else in its To and Cc except the user's own
// addresses (own, lower-cased). A message the user sent is answered to its
// To, own addresses included.
func mcpReplyRecipients(original *models.Email, own map[string]bool, replyAll bool) (to, cc []string) {
	to = []string{mcpFormatAddress(original.From)}
	if replyAll {
		for _, c := range original.To {
			if !own[strings.ToLower(c.Email)] && !strings.EqualFold(c.Email, original.From.Email) {
				to = append(to, mcpFormatAddress(c))
			}
		}
		for _, c := range original.CC {
			if !own[strings.ToLower(c.Email)] {
				cc = append(cc, mcpFormatAddress(c))
			}
		}
	}
	if own[strings.ToLower(original.From.Email)] && len(original.To) > 0 {
		to = nil
		for _, c := range original.To {
			to = append(to, mcpFormatAddress(c))
		}
	}
	return to, cc
}

// mcpCheckReplyRecipients refuses a reply unless declared, the addresses the
// caller says it goes to, names every address it goes to, and nothing else but
// those and the user's own addresses. to and cc are the reply's To and Cc as
// Gofer works them out, and callerCC the caller's own cc, which the caller
// names in cc already. They are read as the compose form reads its to and cc,
// so what is checked is what is sent.
func mcpCheckReplyRecipients(declared, to, cc, callerCC []string, own map[string]bool) error {
	inCC := map[string]bool{}
	for _, entry := range callerCC {
		addresses, err := message.ParseAddressList(entry)
		if err != nil {
			return fmt.Errorf("cc: %q is not an address", entry)
		}
		for _, a := range addresses {
			inCC[mcpBareAddress(a.Address)] = true
		}
	}
	var final []string
	sent := map[string]bool{}
	for _, list := range [][]string{to, append(slices.Clone(cc), callerCC...)} {
		addresses, err := message.ParseAddressList(strings.Join(list, ", "))
		if err != nil {
			return fmt.Errorf("could not read the addresses this reply goes to: %w", err)
		}
		for _, a := range addresses {
			if address := mcpBareAddress(a.Address); !sent[address] {
				sent[address] = true
				final = append(final, address)
			}
		}
	}
	if len(final) == 0 {
		return errors.New("this message has no address to reply to")
	}
	var required []string
	for _, address := range final {
		if !inCC[address] {
			required = append(required, address)
		}
	}
	allowed := maps.Clone(own)
	if allowed == nil {
		allowed = map[string]bool{}
	}
	maps.Copy(allowed, sent)
	return mcpMatchRecipients(declared, required, allowed, "this reply goes to")
}

// mcpMatchRecipients refuses declared, the addresses a caller says a call
// writes to, unless it names every address in required and nothing outside
// required and allowed. required and allowed hold bare, lower-cased
// addresses; what says what the addresses are, for the refusal. An entry of
// declared is one address: one of required or allowed, in any case, or else a
// single address as net/mail reads one, compared without its name and case.
func mcpMatchRecipients(declared, required []string, allowed map[string]bool, what string) error {
	want := map[string]bool{}
	written := make([]string, len(required))
	for i, address := range required {
		want[address] = true
		written[i] = address
		if quoted, err := message.EnvelopeAddress(address); err == nil {
			written[i] = quoted
		}
	}
	mismatch := fmt.Errorf("recipients must be exactly the addresses %s: %s", what, strings.Join(written, ", "))
	given := map[string]bool{}
	for _, entry := range declared {
		address := mcpBareAddress(entry)
		if !want[address] && !allowed[address] {
			a, err := mail.ParseAddress(strings.TrimSpace(entry))
			if err != nil {
				return fmt.Errorf("recipients: %q is not one address. %w", entry, mismatch)
			}
			address = mcpBareAddress(a.Address)
		}
		if !want[address] && !allowed[address] {
			return mismatch
		}
		given[address] = true
	}
	for _, address := range required {
		if !given[address] {
			return mismatch
		}
	}
	return nil
}

func mcpBareAddress(address string) string {
	return strings.ToLower(strings.TrimSpace(address))
}
