package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpContactsMost bounds one search_contacts call.
const mcpContactsMost = 50

type mcpSearchContactsIn struct {
	Query string `json:"query" jsonschema:"words from a name, address, phone number or company"`
	Limit int    `json:"limit,omitempty" jsonschema:"at most this many, 20 when empty, 50 at most"`
}

type mcpContactIn struct {
	ContactID string `json:"contact_id"`
}

type mcpLabeled struct {
	Value string `json:"value"`
	Label string `json:"label,omitempty" jsonschema:"such as work, home or mobile"`
}

type mcpContact struct {
	ID           string       `json:"id"`
	Name         string       `json:"name,omitempty"`
	Emails       []mcpLabeled `json:"emails,omitempty" jsonschema:"the main address first"`
	Phones       []mcpLabeled `json:"phones,omitempty" jsonschema:"the main number first"`
	Organization string       `json:"organization,omitempty"`
	Title        string       `json:"title,omitempty"`
	Notes        string       `json:"notes,omitempty"`
	StoredIn     string       `json:"stored_in,omitempty" jsonschema:"where it lives: local, account:<id> or book:<id>"`
}

type mcpContactsOut struct {
	Contacts []mcpContact `json:"contacts"`
}

// mcpSaveContactIn names only what changes on an existing contact; a new
// one needs a name or an email.
type mcpSaveContactIn struct {
	ContactID    string        `json:"contact_id,omitempty" jsonschema:"the contact to change; a new contact when empty"`
	Name         *string       `json:"name,omitempty"`
	Emails       *[]mcpLabeled `json:"emails,omitempty" jsonschema:"every address, the main one first"`
	Phones       *[]mcpLabeled `json:"phones,omitempty" jsonschema:"every number, the main one first"`
	Organization *string       `json:"organization,omitempty"`
	Title        *string       `json:"title,omitempty"`
	Notes        *string       `json:"notes,omitempty"`
	StoredIn     string        `json:"stored_in,omitempty" jsonschema:"where a new contact lives: local (default), account:<id> or book:<id>"`
}

type mcpDeleteContactIn struct {
	ContactID string `json:"contact_id"`
	Name      string `json:"name" jsonschema:"the contact's name, as search_contacts shows it; for one without a name its main address, else its main number, else its company, else (no name). Nothing changes if it isn't this contact's"`
	Confirm   bool   `json:"confirm,omitempty" jsonschema:"must be true: it goes to the contacts' Trash and is deleted from the accounts that hold it"`
}

func mcpLabeledList(main, mainLabel string, more, moreLabels []string) []mcpLabeled {
	var out []mcpLabeled
	if main != "" {
		out = append(out, mcpLabeled{Value: main, Label: mainLabel})
	}
	for i, value := range more {
		label := ""
		if i < len(moreLabels) {
			label = moreLabels[i]
		}
		out = append(out, mcpLabeled{Value: value, Label: label})
	}
	return out
}

func mcpContactFrom(c models.Contact) mcpContact {
	return mcpContact{ID: c.ID, Name: c.Name, Organization: c.Organization, Title: c.Title, Notes: c.Notes, StoredIn: c.StoredIn,
		Emails: mcpLabeledList(c.Email, c.EmailLabel, c.AdditionalEmails, c.AdditionalEmailLabels),
		Phones: mcpLabeledList(c.Phone, c.PhoneLabel, c.AdditionalPhones, c.AdditionalPhoneLabels)}
}

// mcpSetLabeled writes values into the contact form's main field and its
// list of additional ones.
func mcpSetLabeled(form url.Values, field, list string, values []mcpLabeled) {
	for _, name := range []string{field, field + "_label", list, list + "_labels"} {
		form.Del(name)
	}
	for i, v := range values {
		if i == 0 {
			form.Set(field, v.Value)
			form.Set(field+"_label", v.Label)
			continue
		}
		form.Add(list, v.Value)
		form.Add(list+"_labels", v.Label)
	}
}

// mcpContactForm is the contact editor's form as the web app fills it in for
// an existing contact: its Gofer Sync places stay as they are, so a save
// never takes it off an account.
func mcpContactForm(contact models.Contact, profile *models.ContactProfile) url.Values {
	form := url.Values{"name": {contact.Name}, "organization": {contact.Organization}, "title": {contact.Title}, "notes": {contact.Notes}}
	mcpSetLabeled(form, "email", "additional_emails", mcpLabeledList(contact.Email, contact.EmailLabel, contact.AdditionalEmails, contact.AdditionalEmailLabels))
	mcpSetLabeled(form, "phone", "additional_phones", mcpLabeledList(contact.Phone, contact.PhoneLabel, contact.AdditionalPhones, contact.AdditionalPhoneLabels))
	home := ""
	if profile != nil {
		home = profile.Home
		if profile.SyncEnabled {
			form.Set("sync_enabled", "on")
		}
	}
	var places []string
	for _, target := range contact.SaveTargets {
		if target != "local" && target != home {
			places = append(places, target)
		}
	}
	form.Set("save_targets", strings.Join(places, ","))
	return form
}

func mcpApplyContactChanges(form url.Values, in mcpSaveContactIn) {
	set := func(name string, value *string) {
		if value != nil {
			form.Set(name, strings.TrimSpace(*value))
		}
	}
	set("name", in.Name)
	set("organization", in.Organization)
	set("title", in.Title)
	set("notes", in.Notes)
	if in.Emails != nil {
		mcpSetLabeled(form, "email", "additional_emails", *in.Emails)
	}
	if in.Phones != nil {
		mcpSetLabeled(form, "phone", "additional_phones", *in.Phones)
	}
}

// mcpContact is one of the user's contacts, outside the Trash.
func (h *Handler) mcpContact(ctx context.Context, userID, contactID string) (*models.Contact, *models.ContactProfile, error) {
	var contact *models.Contact
	var profile *models.ContactProfile
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		contact, profile, err = db.GetContactWithProfile(ctx, userID, strings.TrimSpace(contactID))
		return err
	})
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (contact == nil || contact.IsDeleted)) {
		return nil, nil, errors.New("no such contact: find its ID with search_contacts")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("load contact: %w", err)
	}
	return contact, profile, nil
}

func (h *Handler) addMCPContactTools(server *mcp.Server) {
	reads := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)}

	mcp.AddTool(server, &mcp.Tool{Name: "search_contacts", Title: "Search contacts", Annotations: reads,
		Description: "Find contacts by name, address, phone number or company."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSearchContactsIn) (*mcp.CallToolResult, mcpContactsOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeContactsRead)
			if err != nil {
				return nil, mcpContactsOut{}, err
			}
			if strings.TrimSpace(in.Query) == "" {
				return nil, mcpContactsOut{}, errors.New("say what to look for in query")
			}
			h.ensureContactsBackfilled(ctx)
			var contacts []models.Contact
			err = h.withMCPStore(ctx, func(db *storage.DB) error {
				var err error
				contacts, err = db.ListContacts(ctx, userID, models.ContactFilters{Query: in.Query}, mcpLimit(in.Limit, 20, mcpContactsMost), 0)
				return err
			})
			if err != nil {
				return nil, mcpContactsOut{}, fmt.Errorf("search contacts: %w", err)
			}
			out := mcpContactsOut{Contacts: []mcpContact{}}
			for _, c := range contacts {
				out.Contacts = append(out.Contacts, mcpContactFrom(c))
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "read_contact", Title: "Read a contact", Annotations: reads,
		Description: "One contact with every address and number, its company, notes and where it lives."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpContactIn) (*mcp.CallToolResult, mcpContact, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeContactsRead)
			if err != nil {
				return nil, mcpContact{}, err
			}
			contact, _, err := h.mcpContact(ctx, userID, in.ContactID)
			if err != nil {
				return nil, mcpContact{}, err
			}
			return nil, mcpContactFrom(*contact), nil
		})

	// Contacts stay on the user's own accounts: Gofer and their CardDAV servers.
	mcp.AddTool(server, &mcp.Tool{Name: "save_contact", Title: "Add or change a contact", Annotations: &mcp.ToolAnnotations{OpenWorldHint: boolPtr(false), DestructiveHint: boolPtr(false)},
		Description: "Add a contact, or change one: only the fields given change, and it stays on the accounts that hold it."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSaveContactIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeContactsManage)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			path := "/api/contacts"
			form := url.Values{"stored_in": {in.StoredIn}}
			if in.ContactID != "" {
				contact, profile, err := h.mcpContact(ctx, userID, in.ContactID)
				if err != nil {
					return nil, mcpChangeOut{}, err
				}
				form = mcpContactForm(*contact, profile)
				path += "?" + url.Values{"id": {contact.ID}}.Encode()
			}
			mcpApplyContactChanges(form, in)
			if strings.TrimSpace(form.Get("name")+form.Get("email")) == "" {
				return nil, mcpChangeOut{}, errors.New("a contact needs a name or an email")
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: path, Form: form})
			return nil, mcpChangeOut{Result: out}, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "delete_contact", Title: "Delete a contact", Annotations: &mcp.ToolAnnotations{OpenWorldHint: boolPtr(false), DestructiveHint: boolPtr(true)},
		Description: "Move a contact to the contacts' Trash, which deletes it from the accounts that hold it. Give its name with its ID: a wrong one deletes nothing. Needs confirm: true."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpDeleteContactIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeContactsManage)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			contact, _, err := h.mcpContact(ctx, userID, in.ContactID)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := mcpCheckContactName(in.Name, *contact); err != nil {
				return nil, mcpChangeOut{}, err
			}
			if !in.Confirm {
				return nil, mcpChangeOut{}, errors.New("deleting a contact removes it from the accounts that hold it: ask the user, then call again with confirm: true")
			}
			resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/api/contacts/{id}/delete", PathValues: map[string]string{"id": contact.ID}})
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			// The web app is sent back to the contacts list when it worked.
			if resp.Status != 303 {
				return nil, mcpChangeOut{}, resp.Err()
			}
			return nil, mcpChangeOut{Result: map[string]any{"deleted": true, "contact_id": contact.ID}}, nil
		})
}
