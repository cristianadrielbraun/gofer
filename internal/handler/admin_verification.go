package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

func adminSecurityVerificationViewData(
	ctx context.Context,
	access *auth.SecuritySettingsAccess,
	returnTo string,
	open bool,
) views.AdminSecurityVerificationData {
	if access == nil || access.StepUpFresh {
		return views.AdminSecurityVerificationData{}
	}
	returnTo = adminSecurityVerificationReturnTo(returnTo)
	if returnTo == "" {
		returnTo = "/admin/users"
	}
	data := views.AdminSecurityVerificationData{
		Required:   true,
		Open:       open,
		HasTOTP:    access.HasTOTP,
		HasPasskey: access.HasPasskey,
		ReturnTo:   returnTo,
	}
	if data.HasTOTP {
		data.TOTPPath = securityStepUpPath
		data.TOTPCSRFToken = auth.CSRFToken(ctx, http.MethodPost, securityStepUpPath)
	}
	if data.HasPasskey {
		data.PasskeyStartPath = securityPasskeyStepUpStartPath
		data.PasskeyFinishPath = securityPasskeyStepUpFinishPath
		data.PasskeyStartCSRFToken = auth.CSRFToken(ctx, http.MethodPost, securityPasskeyStepUpStartPath)
		data.PasskeyFinishCSRFToken = auth.CSRFToken(ctx, http.MethodPost, securityPasskeyStepUpFinishPath)
	}
	return data
}

// securityVerificationReturnTo is where verifying on the Security page may
// lead back to: an administration page, as adminSecurityVerificationReturnTo
// allows, AI access or the accounts in Settings, or the page where an AI app
// asks to be allowed, with the app's request. Anything else is "".
func securityVerificationReturnTo(value string) string {
	if address := adminSecurityVerificationReturnTo(value); address != "" {
		return address
	}
	parsed, err := url.ParseRequestURI(strings.TrimSpace(value))
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.Fragment != "" {
		return ""
	}
	switch parsed.Path {
	case mcpSettingsPath, accountSettingsPath:
		if parsed.RawQuery == "" {
			return parsed.Path
		}
	case httpguard.OAuthAuthorizePath:
		// The page only shows the request again; it allows nothing by
		// itself.
		if query := parsed.Query().Encode(); query != "" {
			return parsed.Path + "?" + query
		}
	}
	return ""
}

func adminSecurityVerificationReturnTo(value string) string {
	parsed, err := url.ParseRequestURI(strings.TrimSpace(value))
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.Fragment != "" {
		return ""
	}
	// A change to many people names them in its form, which the address
	// can't bring back: verification leads to the list.
	if strings.HasPrefix(parsed.Path, auth.AdminUsersBulkPath) {
		return adminUsersPath
	}
	// An action's address opens its dialog, so verification can lead back
	// to the action it interrupted.
	if adminUserActionAddress(parsed.Path) {
		if parsed.RawQuery != "" {
			return ""
		}
		return parsed.Path
	}
	if page, ok := adminUserPageAddress(parsed); ok {
		return page
	}
	if adminGroupAddress(parsed.Path) && parsed.RawQuery == "" {
		return parsed.Path
	}
	if (parsed.Path == views.AdminAdministratorsPath || adminPolicyAddress(parsed.Path) || adminServiceAccountAddress(parsed.Path)) && parsed.RawQuery == "" {
		return parsed.Path
	}
	switch parsed.Path {
	case "/admin/users":
		// A list, such as the one an export came from, rebuilt from its
		// parameters; anything else it would drop refuses the address.
		values := parsed.Query()
		query := adminUsersQueryFrom(values)
		path := query.Path(max(query.Page, 1))
		rebuilt, _ := url.Parse(path)
		for key, given := range values {
			switch {
			case len(given) != 1:
				return ""
			case key == "page" || (key == "sort" && given[0] == string(auth.AdministratorUserSortUsername)):
			case key != "q" && key != "status" && key != "attention" && key != "sort" && key != "group",
				rebuilt.Query().Get(key) != given[0]:
				return ""
			}
		}
		return path
	case "/admin/security":
		if parsed.RawQuery != "" {
			return ""
		}
		return parsed.Path
	case views.AdminAuditActivityPath:
		values := parsed.Query()
		kind, before := adminAuditActivityQuery(values)
		for key := range values {
			if key != "kind" && key != "before" {
				return ""
			}
		}
		if values.Get("kind") != kind || (values.Has("before") && values.Get("before") != strconv.FormatInt(before, 10)) || len(values["kind"]) > 1 || len(values["before"]) > 1 {
			return ""
		}
		return adminAuditActivityReturnTo(kind, before)
	case adminSecurityActivityPath:
		values := parsed.Query()
		if len(values) == 0 {
			return parsed.Path
		}
		if len(values) > 2 {
			return ""
		}
		for key := range values {
			if key != "page" && key != "filter" {
				return ""
			}
		}
		page := int64(1)
		if pages, ok := values["page"]; ok {
			if len(pages) != 1 {
				return ""
			}
			page, err = strconv.ParseInt(pages[0], 10, 64)
			if err != nil || page < 1 {
				return ""
			}
		}
		filter := auth.AdministratorSecurityEventFilterAll
		if filters, ok := values["filter"]; ok {
			if len(filters) != 1 || filters[0] == "" {
				return ""
			}
			filter = auth.AdministratorSecurityEventFilter(filters[0])
			if !filter.Valid() || filter == auth.AdministratorSecurityEventFilterAll {
				return ""
			}
		}
		if _, hasPage := values["page"]; !hasPage {
			if _, hasFilter := values["filter"]; !hasFilter {
				return ""
			}
		}
		return adminSecurityActivityReturnTo(page, filter)
	default:
		return ""
	}
}

func adminSecurityActivityReturnTo(page int64, filter auth.AdministratorSecurityEventFilter) string {
	values := url.Values{}
	if filter != auth.AdministratorSecurityEventFilterAll {
		values.Set("filter", string(filter))
	}
	if page > 1 {
		values.Set("page", strconv.FormatInt(page, 10))
	}
	if len(values) == 0 {
		return adminSecurityActivityPath
	}
	return adminSecurityActivityPath + "?" + values.Encode()
}

func securityVerificationJSONRequested(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json")
}

func writeSecurityVerificationJSON(w http.ResponseWriter, status int, payload map[string]string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeSecurityVerificationJSONError(w http.ResponseWriter, status int, message string) {
	writeSecurityVerificationJSON(w, status, map[string]string{"error": message})
}
