package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	mailautodiscover "github.com/cristianadrielbraun/gofer/internal/mail/autodiscover"
	mailtransport "github.com/cristianadrielbraun/gofer/internal/mail/transport"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The mail servers people sign in with are on the Sign-in setup page. Each
// one's dialogs have addresses of their own, where their forms are sent too.

func (h *Handler) registerAdminMailServerRoutes(adminRoute adminRouteFunc) {
	adminRoute("GET "+views.AdminMailServerAddPath, authz.SecurityChange, h.handleAdminMailServerDialog(views.AdminMailServerAdd))
	adminRoute("POST "+views.AdminMailServerAddPath, authz.SecurityChange, h.handleSaveAdminMailServer(views.AdminMailServerAdd))
	adminRoute("POST "+views.AdminMailServerFieldsPath, authz.SecurityChange, h.handleAdminMailServerFields)
	for _, action := range []views.AdminMailServerAction{views.AdminMailServerEdit, views.AdminMailServerRemove} {
		path := views.AdminMailServersPath + "/{domain}/" + string(action)
		adminRoute("GET "+path, authz.SecurityChange, h.handleAdminMailServerDialog(action))
		if action == views.AdminMailServerRemove {
			adminRoute("POST "+path, authz.SecurityChange, h.handleRemoveAdminMailServer)
		} else {
			adminRoute("POST "+path, authz.SecurityChange, h.handleSaveAdminMailServer(action))
		}
	}
}

// adminMailServerRows are the approved mail servers as their card shows them.
func adminMailServerRows(ctx context.Context, servers []auth.ApprovedMailLoginServer) *views.AdminMailServersData {
	data := &views.AdminMailServersData{}
	for _, server := range servers {
		row := views.AdminMailServerRow{Domain: server.Domain, People: server.People, Waiting: server.Waiting, Username: server.Username("alex@" + server.Domain),
			NewPeople: server.NewPeople, NewPeopleGroup: server.NewPeopleGroup}
		if server.Provider == providers.ProviderJMAP {
			row.Servers = []views.AdminUserMailboxServer{{Service: "JMAP", Address: server.JMAPSessionURL}}
			row.Unencrypted = strings.HasPrefix(server.JMAPSessionURL, "http://")
		} else {
			row.Servers = []views.AdminUserMailboxServer{
				{Service: "IMAP", Address: adminUserMailServer(ctx, server.IMAPHost, server.IMAPPort, server.IMAPTLSMode)},
				{Service: "SMTP", Address: adminUserMailServer(ctx, server.SMTPHost, server.SMTPPort, server.SMTPTLSMode)},
			}
			row.Unencrypted = server.IMAPTLSMode == mailtransport.TLSModePlaintext || server.SMTPTLSMode == mailtransport.TLSModePlaintext
		}
		data.Servers = append(data.Servers, row)
	}
	return data
}

// handleAdminMailServerDialog answers a dialog's address: htmx gets the
// dialog alone, any other request the Sign-in setup page with it open.
func (h *Handler) handleAdminMailServerDialog(action views.AdminMailServerAction) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		dialog, ok := h.adminMailServerDialog(w, r, action, nil)
		if !ok {
			return
		}
		if r.Header.Get("HX-Request") != "true" {
			h.renderAdminSignIn(w, r, adminSignInExtras{mailServer: dialog})
			return
		}
		verification, _, ok := h.adminStepUpVerification(w, r, dialog.Path(), false)
		if !ok {
			return
		}
		if r.Header.Get(views.AdminVerificationOnPageHeader) != "" {
			verification = views.AdminSecurityVerificationData{}
		}
		h.writeAdminFragment(w, r, views.AdminMailServerDialog(*dialog, verification))
	}
}

// adminMailServerDialog is the dialog that adds a mail server, or changes or
// removes the one of the request's domain, with form as it was sent, if it
// was. ok is false when the domain has none and the request was answered.
func (h *Handler) adminMailServerDialog(w http.ResponseWriter, r *http.Request, action views.AdminMailServerAction, form *views.AdminMailServerForm) (dialog *views.AdminMailServerDialogData, ok bool) {
	ctx := r.Context()
	dialog = &views.AdminMailServerDialogData{Action: action, Domain: r.PathValue("domain"),
		PolicyHref: views.AdminPolicyPath(policy.DefaultID, views.AdminPolicyTabAccounts)}
	dialog.CSRFToken = auth.CSRFToken(ctx, http.MethodPost, dialog.Path())
	actor, ok := h.adminActor(w, r)
	if !ok {
		return nil, false
	}
	if action != views.AdminMailServerRemove {
		groups, err := h.adminService().ListGroups(ctx, actor)
		if err != nil {
			h.adminMailServersUnreadable(w, r, err)
			return nil, false
		}
		for _, group := range groups {
			dialog.Groups = append(dialog.Groups, views.AdminGroupRef{ID: group.ID, Name: group.Name})
		}
	}
	if action == views.AdminMailServerAdd {
		dialog.Form = views.AdminMailServerForm{Provider: providers.ProviderIMAP, UsernameFormat: auth.MailUsernameAddress,
			IMAPPort: "993", IMAPTLSMode: mailtransport.TLSModeImplicit, SMTPPort: "465", SMTPTLSMode: mailtransport.TLSModeImplicit}
	} else {
		servers, err := h.adminService().MailLoginServers(ctx, actor)
		if err != nil {
			h.adminMailServersUnreadable(w, r, err)
			return nil, false
		}
		found := false
		for _, server := range servers {
			if server.Domain == dialog.Domain {
				found, dialog.People, dialog.Waiting, dialog.Form = true, server.People, server.Waiting, adminMailServerForm(server.MailLoginServer)
			}
		}
		if !found {
			h.setAdminFlashError(w, i18n.T(ctx, "admin.mail_servers.gone"))
			redirectAdmin(w, r, views.AdminSignInPath)
			return nil, false
		}
	}
	if form != nil {
		dialog.Form = *form
	}
	dialog.Form.Edit = action == views.AdminMailServerEdit
	dialog.Form.FieldsCSRFToken = auth.CSRFToken(ctx, http.MethodPost, views.AdminMailServerFieldsPath)
	return dialog, true
}

func (h *Handler) adminMailServersUnreadable(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("load the mail servers people sign in with: %v", err)
	http.Error(w, i18n.T(r.Context(), "admin.mail_servers.failed"), http.StatusInternalServerError)
}

// adminMailServerForm are server's fields. The kind it isn't has the usual
// ports and encryption, for when it's chosen instead.
func adminMailServerForm(server auth.MailLoginServer) views.AdminMailServerForm {
	form := views.AdminMailServerForm{Domain: server.Domain, Provider: server.Provider, UsernameFormat: server.UsernameFormat, JMAPSessionURL: server.JMAPSessionURL,
		IMAPHost: server.IMAPHost, IMAPPort: "993", IMAPTLSMode: mailtransport.TLSModeImplicit,
		SMTPHost: server.SMTPHost, SMTPPort: "465", SMTPTLSMode: mailtransport.TLSModeImplicit,
		NewPeople: server.NewPeople, NewPeopleGroup: server.NewPeopleGroupID}
	if server.Provider == providers.ProviderIMAP {
		form.IMAPPort, form.IMAPTLSMode = strconv.Itoa(server.IMAPPort), server.IMAPTLSMode
		form.SMTPPort, form.SMTPTLSMode = strconv.Itoa(server.SMTPPort), server.SMTPTLSMode
	}
	return form
}

// adminMailServerFormFrom are the fields as they were sent. Fields of the
// kind that isn't shown aren't sent, and get their usual values.
func adminMailServerFormFrom(r *http.Request) views.AdminMailServerForm {
	value := func(name, usual string) string {
		if sent := strings.TrimSpace(r.PostFormValue(name)); sent != "" {
			return sent
		}
		return usual
	}
	form := views.AdminMailServerForm{
		Domain: value("domain", ""), Provider: value("provider", providers.ProviderIMAP), UsernameFormat: value("username_format", auth.MailUsernameAddress),
		IMAPHost: value("imap_host", ""), IMAPPort: value("imap_port", ""), IMAPTLSMode: value("imap_tls_mode", mailtransport.TLSModeImplicit),
		SMTPHost: value("smtp_host", ""), SMTPPort: value("smtp_port", ""), SMTPTLSMode: value("smtp_tls_mode", mailtransport.TLSModeImplicit),
		JMAPSessionURL: value("jmap_session_url", ""),
		NewPeople:      value("new_people", "") != "", NewPeopleGroup: value("new_people_group", ""),
	}
	if _, sent := r.PostForm["imap_port"]; !sent {
		form.IMAPPort, form.SMTPPort = "993", "465"
	}
	return form
}

// adminMailServerFromForm is the server the fields describe. A port that
// isn't a number is 0, which no server takes.
func adminMailServerFromForm(form views.AdminMailServerForm) auth.MailLoginServer {
	port := func(value string) int {
		number, err := strconv.Atoi(value)
		if err != nil {
			return 0
		}
		return number
	}
	return auth.MailLoginServer{Domain: form.Domain, Provider: form.Provider, UsernameFormat: form.UsernameFormat, JMAPSessionURL: form.JMAPSessionURL,
		IMAPHost: form.IMAPHost, IMAPPort: port(form.IMAPPort), IMAPTLSMode: form.IMAPTLSMode,
		SMTPHost: form.SMTPHost, SMTPPort: port(form.SMTPPort), SMTPTLSMode: form.SMTPTLSMode,
		NewPeople: form.NewPeople, NewPeopleGroupID: form.NewPeopleGroup}
}

// handleAdminMailServerFields draws a dialog's fields again for the kind of
// server and the encryption chosen, or with the settings found for the
// domain. It saves nothing.
func (h *Handler) handleAdminMailServerFields(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	form := adminMailServerFormFrom(r)
	form.Edit = r.PostFormValue("edit") == "1"
	form.FieldsCSRFToken = auth.CSRFToken(ctx, http.MethodPost, views.AdminMailServerFieldsPath)
	if r.PostFormValue("find") == "1" {
		h.findAdminMailServer(ctx, &form)
	}
	h.writeAdminFragment(w, r, views.AdminMailServerFields(form))
}

// findAdminMailServer puts the settings a domain publishes for mail programs
// in form, as the account wizard finds them. What it doesn't find stays as it
// was typed.
func (h *Handler) findAdminMailServer(ctx context.Context, form *views.AdminMailServerForm) {
	domain, err := storage.NormalizeMailAllowlistEntry(storage.MailAllowlistDomain, form.Domain)
	if err != nil || strings.HasPrefix(domain, "*.") {
		form.Errors = map[string]string{"domain": i18n.T(ctx, "admin.mail_servers.error.domain")}
		return
	}
	form.Domain = domain
	form.NotFound = i18n.T(ctx, "admin.mail_servers.not_found", "domain", domain)
	rules, err := h.adminMailServerRules(ctx)
	if err == nil {
		// Discovery connects through the default proxy, as accounts do.
		ctx, err = h.proxyChoiceContext(ctx, "", "")
	}
	if err != nil {
		log.Printf("find the mail server of %s: %v", domain, err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	const local = "alex"
	if form.Provider == providers.ProviderJMAP {
		candidates, err := mailautodiscover.JMAPSessionCandidates(ctx, local+"@"+domain, "", nil)
		// The last one is only the usual place, whether or not it's there.
		if err != nil || len(candidates) < 2 {
			return
		}
		form.JMAPSessionURL = candidates[0]
	} else {
		candidates, err := mailautodiscover.Discover(ctx, local+"@"+domain, rules.discovery())
		if err != nil {
			log.Printf("find the mail server of %s: %v", domain, err)
			return
		}
		if !adminMailServerFormFound(form, local, candidates) {
			return
		}
	}
	form.Found, form.NotFound = i18n.T(ctx, "admin.mail_servers.found"), ""
}

// adminMailServerFormFound puts the first of candidates that takes a password
// in form, and says whether there's one. They were found for an address whose
// part before the @ is local.
func adminMailServerFormFound(form *views.AdminMailServerForm, local string, candidates []mailautodiscover.Candidate) bool {
	for _, candidate := range candidates {
		// Gmail and Outlook mailboxes don't take a password.
		if candidate.AuthMethod == "oauth2" || candidate.Provider == providers.ProviderGmail || candidate.Provider == providers.ProviderOutlook ||
			candidate.IMAPHost == "" || candidate.SMTPHost == "" {
			continue
		}
		form.IMAPHost, form.IMAPPort, form.IMAPTLSMode = candidate.IMAPHost, strconv.Itoa(candidate.IMAPPort), candidate.IMAPTLSMode
		form.SMTPHost, form.SMTPPort, form.SMTPTLSMode = candidate.SMTPHost, strconv.Itoa(candidate.SMTPPort), candidate.SMTPTLSMode
		form.UsernameFormat = auth.MailUsernameAddress
		if candidate.Username == local {
			form.UsernameFormat = auth.MailUsernameLocal
		}
		return true
	}
	return false
}

// adminMailServerRules are the mail lists and server exceptions of the
// Default policy, and then of everyone's own policies. A server is of use
// when one of them lets it: a group can have a policy that lets it use a
// server the Default one doesn't.
type adminMailServerRules []adminMailServerRule

type adminMailServerRule struct {
	list       storage.MailAllowlist
	exceptions policy.ServerExceptions
}

func (h *Handler) adminMailServerRules(ctx context.Context) (adminMailServerRules, error) {
	db := h.mailAllowlistDB().Read()
	standard, err := policy.ForInstance(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("work out the Default policy: %w", err)
	}
	everyone, err := policy.Everyone(ctx, db)
	if err != nil {
		return nil, err
	}
	rules := adminMailServerRules{{policy.MailAllowlistOf(standard), policy.ServerExceptionsOf(standard)}}
	for _, effective := range everyone {
		rules = append(rules, adminMailServerRule{policy.MailAllowlistOf(effective), policy.ServerExceptionsOf(effective)})
	}
	return rules, nil
}

// discovery lets the search for a domain's settings go where someone's
// policies let their account.
func (rules adminMailServerRules) discovery() mailautodiscover.Options {
	allowed := func(allows func(adminMailServerRule) bool) bool {
		for _, rule := range rules {
			if allows(rule) {
				return true
			}
		}
		return false
	}
	return mailautodiscover.Options{
		ProbeHeuristics: true,
		AllowServer: func(host string) bool {
			return allowed(func(rule adminMailServerRule) bool { return rule.list.AllowsServer(host) })
		},
		AllowHTTPDiscovery: func(domain string) bool {
			return allowed(func(rule adminMailServerRule) bool { return rule.exceptions.HTTPDiscovery(domain) })
		},
		AllowPlaintextTransport: func(protocol, host string, port int) bool {
			return allowed(func(rule adminMailServerRule) bool { return rule.exceptions.PlaintextTransport(protocol, host, port) })
		},
		AllowPrivateTarget: func(protocol, host string, port int) bool {
			return allowed(func(rule adminMailServerRule) bool { return rule.exceptions.PrivateTarget(protocol, host, port) })
		},
	}
}

// adminMailServerEndpoint is one connection to a mail server.
type adminMailServerEndpoint struct {
	protocol, host       string
	port                 int
	unencrypted, private bool
}

func (endpoint adminMailServerEndpoint) String() string {
	return endpoint.host + ":" + strconv.Itoa(endpoint.port)
}

// adminMailServerRefusal says why nobody's policies let them use server, or
// "" when someone's do. Approving a server for signing in allows nothing
// else. When new people can join on it, it's their policies that count: with
// ones that refuse it, nobody could.
func (h *Handler) adminMailServerRefusal(ctx context.Context, server auth.MailLoginServer) (string, error) {
	rules, err := h.adminMailServerRules(ctx)
	if server.NewPeople {
		var effective *policy.Effective
		if effective, err = policy.ForUser(ctx, h.mailAllowlistDB().Read(), policy.NewPerson(server.NewPeopleGroupID)); err == nil {
			if !slices.Contains(effective.Strings(policy.SignInMethods), policy.SignInMail) {
				return i18n.T(ctx, "admin.mail_servers.refused_new.sign_in"), nil
			}
			rules = adminMailServerRules{{policy.MailAllowlistOf(effective), policy.ServerExceptionsOf(effective)}}
		}
	}
	if err != nil {
		return "", err
	}
	var endpoints []adminMailServerEndpoint
	if server.Provider == providers.ProviderJMAP {
		protocol, host, port, err := davServerEndpoint(server.JMAPSessionURL)
		if err != nil {
			return "", err
		}
		endpoints = append(endpoints, adminMailServerEndpoint{protocol: protocol, host: host, port: port, unencrypted: protocol == "http"})
	} else {
		endpoints = append(endpoints,
			adminMailServerEndpoint{protocol: "imap", host: server.IMAPHost, port: server.IMAPPort, unencrypted: server.IMAPTLSMode == mailtransport.TLSModePlaintext},
			adminMailServerEndpoint{protocol: "smtp", host: server.SMTPHost, port: server.SMTPPort, unencrypted: server.SMTPTLSMode == mailtransport.TLSModePlaintext})
	}
	lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for i := range endpoints {
		// A name this server can't look up may still be known to a proxy,
		// so it isn't refused; signing in checks the address again.
		private, err := netguard.IsPrivateHost(lookup, endpoints[i].host)
		endpoints[i].private = err == nil && private
	}
	refusal := ""
	for _, rule := range rules {
		reason := rule.refuses(ctx, server, endpoints)
		if reason == "" {
			return "", nil
		}
		if refusal == "" {
			refusal = reason
		}
	}
	return refusal, nil
}

// refuses says why rule doesn't let anyone use server, or "" when it does.
func (rule adminMailServerRule) refuses(ctx context.Context, server auth.MailLoginServer, endpoints []adminMailServerEndpoint) string {
	refused := "admin.mail_servers.refused."
	if server.NewPeople {
		refused = "admin.mail_servers.refused_new."
	}
	var listed *storage.MailAllowlistError
	if err := rule.list.CheckMailbox(storage.MailAllowlistMailbox{Provider: server.Provider, Email: "alex@" + server.Domain,
		IMAPHost: server.IMAPHost, SMTPHost: server.SMTPHost, JMAPSessionURL: server.JMAPSessionURL}); errors.As(err, &listed) {
		switch listed.Rule {
		case storage.MailAllowlistDomain:
			return i18n.T(ctx, refused+"domain", "domain", listed.Value)
		case storage.MailAllowlistType:
			return i18n.T(ctx, refused+"type", "type", storage.AccountTypeName(listed.Value))
		}
		return i18n.T(ctx, refused+"server", "server", listed.Value)
	}
	for _, endpoint := range endpoints {
		if endpoint.private && !rule.exceptions.PrivateTarget(endpoint.protocol, endpoint.host, endpoint.port) {
			return i18n.T(ctx, refused+"private", "server", endpoint.String())
		}
		if endpoint.unencrypted && !rule.exceptions.PlaintextTransport(endpoint.protocol, endpoint.host, endpoint.port) {
			return i18n.T(ctx, refused+"unencrypted", "server", endpoint.String())
		}
	}
	return ""
}

// handleSaveAdminMailServer adds a mail server or changes a domain's.
func (h *Handler) handleSaveAdminMailServer(action views.AdminMailServerAction) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := h.adminActor(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		form := adminMailServerFormFrom(r)
		if action == views.AdminMailServerEdit {
			form.Domain = r.PathValue("domain")
		}
		server, err := auth.NormalizeMailLoginServer(adminMailServerFromForm(form))
		refusal := ""
		if err == nil {
			if refusal, err = h.adminMailServerRefusal(ctx, server); err == nil && refusal == "" {
				if action == views.AdminMailServerAdd {
					server, err = h.adminService().AddMailLoginServer(ctx, actor, server)
				} else {
					server, err = h.adminService().ChangeMailLoginServer(ctx, actor, server)
				}
			}
		}
		if err == nil && refusal == "" {
			key := "admin.mail_servers.added"
			if action == views.AdminMailServerEdit {
				key = "admin.mail_servers.changed"
			}
			h.setAdminFlashSuccess(w, i18n.T(ctx, key, "domain", server.Domain))
			redirectAdmin(w, r, views.AdminSignInPath)
			return
		}
		extras := adminSignInExtras{status: http.StatusConflict}
		if refusal == "" && !adminMailServerFormError(ctx, err, &form) {
			if !h.adminMailServerFailed(w, r, err, &extras) {
				return
			}
		}
		dialog, ok := h.adminMailServerDialog(w, r, action, &form)
		if !ok {
			return
		}
		dialog.Refusal, extras.mailServer = refusal, dialog
		h.renderAdminSignIn(w, r, extras)
	}
}

func (h *Handler) handleRemoveAdminMailServer(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	domain := r.PathValue("domain")
	err := h.adminService().RemoveMailLoginServer(r.Context(), actor, domain)
	if err == nil {
		h.setAdminFlashSuccess(w, i18n.T(r.Context(), "admin.mail_servers.removed", "domain", domain))
		redirectAdmin(w, r, views.AdminSignInPath)
		return
	}
	extras := adminSignInExtras{status: http.StatusConflict}
	if !h.adminMailServerFailed(w, r, err, &extras) {
		return
	}
	if extras.mailServer, ok = h.adminMailServerDialog(w, r, views.AdminMailServerRemove, nil); ok {
		h.renderAdminSignIn(w, r, extras)
	}
}

// adminMailServerFormError puts what's wrong with a mail server on its field,
// and says whether it did.
func adminMailServerFormError(ctx context.Context, err error, form *views.AdminMailServerForm) bool {
	var invalid *auth.MailLoginServerInvalidError
	field, key := "", ""
	switch {
	case errors.Is(err, auth.ErrMailLoginServerExists):
		field, key = "domain", "admin.mail_servers.error.exists"
	case !errors.As(err, &invalid):
		return false
	default:
		field = string(invalid.Field)
		switch invalid.Field {
		case auth.MailLoginServerDomain, auth.MailLoginServerJMAP:
			key = "admin.mail_servers.error." + field
		case auth.MailLoginServerIMAP, auth.MailLoginServerSMTP:
			key = "admin.mail_servers.error.server"
		case auth.MailLoginServerGroup:
			key = "admin.mail_servers.error.group"
		default:
			return false
		}
	}
	form.Errors = map[string]string{field: i18n.T(ctx, key)}
	return true
}

// adminMailServerFailed says in extras why a change couldn't be made, or
// answers the request itself and is false.
func (h *Handler) adminMailServerFailed(w http.ResponseWriter, r *http.Request, err error, extras *adminSignInExtras) bool {
	ctx := r.Context()
	switch {
	case admin.CodeOf(err) == admin.CodeForbidden:
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
		return false
	case errors.Is(err, auth.ErrMailLoginServerNotFound):
		h.setAdminFlashError(w, i18n.T(ctx, "admin.mail_servers.gone"))
		redirectAdmin(w, r, views.AdminSignInPath)
		return false
	case admin.CodeOf(err) == admin.CodeVerificationRequired:
		extras.status, extras.pageError, extras.verify = http.StatusForbidden, i18n.T(ctx, "admin.groups.error.verify"), true
	default:
		log.Printf("change the mail servers people sign in with: %v", err)
		extras.status, extras.pageError = http.StatusInternalServerError, i18n.T(ctx, "admin.mail_servers.failed")
	}
	return true
}
