package views

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// AdminAuditActivityPath is the Activity page's administration tab.
const AdminAuditActivityPath = "/admin/activity/administration"

// AdminAuditKinds are the administration tab's filters: each keeps the
// actions that start with it and a dot.
var AdminAuditKinds = []string{"user", "group", "service_account", "policy", "invitation", "security", "instance", "audit", "access"}

// AdminAuditActivityData is the administration tab of the Activity page.
type AdminAuditActivityData struct {
	ManagedMode    bool
	StepUpRequired bool
	// Kind is the filter in use, one of AdminAuditKinds or "".
	Kind    string
	Records []audit.Record
	// Before is where this page started (0 for the newest), and Next where
	// the following one does, or 0.
	Before int64
	Next   int64
	// RetentionDays is how long administrative changes are kept, and
	// RetentionOpen reopens its dialog after a refused value.
	RetentionDays      int
	RetentionMinimum   int
	RetentionMaximum   int
	RetentionCSRFToken string
	RetentionOpen      bool
}

// adminAuditExportPath downloads the tab's changes in format.
func adminAuditExportPath(kind, format string) templ.SafeURL {
	values := url.Values{"format": {format}}
	if kind != "" {
		values.Set("kind", kind)
	}
	return templ.URL(AdminAuditActivityPath + "/export?" + values.Encode())
}

func adminAuditActivityPagePath(kind string, before int64) templ.SafeURL {
	values := url.Values{}
	if kind != "" {
		values.Set("kind", kind)
	}
	if before > 0 {
		values.Set("before", strconv.FormatInt(before, 10))
	}
	if len(values) == 0 {
		return templ.URL(AdminAuditActivityPath)
	}
	return templ.URL(AdminAuditActivityPath + "?" + values.Encode())
}

// adminAuditSentence says what a record's change did, in the reader's
// language.
func adminAuditSentence(ctx context.Context, record audit.Record) string {
	target := record.Target.Label
	if target == "" {
		target = record.Target.ID
	}
	key := "admin.audit.action." + record.Action
	args := []any{"target", target}
	switch record.Action {
	case "instance.security_retention_changed":
		change := record.Changes["security_event_retention_days"]
		args = append(args, "from", adminAuditValue(ctx, change.From), "to", adminAuditValue(ctx, change.To))
	case "instance.audit_retention_changed":
		change := record.Changes["admin_event_retention_days"]
		args = append(args, "from", adminAuditValue(ctx, change.From), "to", adminAuditValue(ctx, change.To))
	case "user.session_signed_out":
		agent, _ := record.Metadata["user_agent"].(string)
		args = append(args, "client", ClientLabel(ctx, agent))
	case "user.mail_login_on", "user.mail_login_off", "user.invited_with_mail", "user.joined_with_mail", "invitation.mail_account":
		args = append(args, "address", fmt.Sprint(record.Metadata["address"]), "server", fmt.Sprint(record.Metadata["server"]))
	case "security.mail_login_server_added", "security.mail_login_server_changed", "security.mail_login_server_removed":
		args = append(args, "server", fmt.Sprint(record.Metadata["server"]))
	case "job.stopped":
		// A job for one person names them; one for everyone doesn't.
		job, _ := record.Metadata["job"].(string)
		if record.Target.ID != "" {
			return i18n.T(ctx, key+"_person", "target", target, "job", AdminJobKindName(ctx, job))
		}
		return i18n.T(ctx, key, "job", AdminJobKindName(ctx, job))
	case "user.list_exported":
		count, _ := adminAuditCount(record.Metadata["count"])
		return i18n.N(ctx, key, count, "count", i18n.Number(ctx, count))
	case "service_account.token_created", "service_account.token_revoked":
		args = append(args, "token", fmt.Sprint(record.Metadata["token"]))
	case "service_account.deleted":
		count, _ := adminAuditCount(record.Metadata["tokens"])
		if count == 0 {
			return i18n.T(ctx, key+"_none", "target", target)
		}
		return i18n.N(ctx, key, count, "target", target, "count", i18n.Number(ctx, count))
	case "group.renamed":
		change := record.Changes["name"]
		args = append(args, "from", fmt.Sprint(change.From), "to", fmt.Sprint(change.To))
	case "group.deleted":
		count, _ := adminAuditCount(record.Metadata["members"])
		return i18n.N(ctx, key, count, "target", target, "count", i18n.Number(ctx, count))
	case "group.members_added", "group.members_removed":
		// One person is named; more are counted.
		count, _ := adminAuditCount(record.Metadata["count"])
		if people, ok := record.Metadata["people"].([]any); ok && count == 1 && len(people) == 1 {
			if person, ok := people[0].(map[string]any); ok {
				return i18n.T(ctx, key+"_person", "target", target, "person", fmt.Sprint(person["username"]))
			}
		}
		return i18n.N(ctx, key, count, "target", target, "count", i18n.Number(ctx, count))
	case "policy.sessions_ended":
		count, _ := adminAuditCount(record.Metadata["count"])
		return i18n.N(ctx, key, count, "target", target, "count", i18n.Number(ctx, count))
	case "policy.renamed":
		change := record.Changes["name"]
		args = append(args, "from", fmt.Sprint(change.From), "to", fmt.Sprint(change.To))
	case "policy.settings_changed":
		// One setting is named; more are counted.
		if len(record.Changes) == 1 {
			for settingKey := range record.Changes {
				return i18n.T(ctx, key+"_one", "target", target, "setting", adminPolicySettingLabel(ctx, settingKey))
			}
		}
		return i18n.N(ctx, key, len(record.Changes), "target", target, "count", i18n.Number(ctx, len(record.Changes)))
	case "policy.assigned", "policy.unassigned":
		// One group or person is named; more are counted.
		count, _ := adminAuditCount(record.Metadata["count"])
		if targets, ok := record.Metadata["targets"].([]any); ok && count == 1 && len(targets) == 1 {
			if assigned, ok := targets[0].(map[string]any); ok {
				return i18n.T(ctx, key+"_one", "target", target, "name", fmt.Sprint(assigned["name"]))
			}
		}
		return i18n.N(ctx, key, count, "target", target, "count", i18n.Number(ctx, count))
	case "audit.exported":
		args = append(args, "format", strings.ToUpper(fmt.Sprint(record.Metadata["format"])))
	case "user.mfa_required":
		// The requirement may accept a passkey on its own.
		if record.Changes["mfa_passkey_counts"].To == true {
			key = "admin.audit.action.user.mfa_required_passkey"
		}
	case "instance.mfa_policy_changed":
		change := record.Changes["mfa_policy"]
		args = append(args, "from", adminAuditMFAPolicy(ctx, change.From), "to", adminAuditMFAPolicy(ctx, change.To))
	case "audit.pruned":
		args = append(args, "count", adminAuditValue(ctx, record.Metadata["deleted"]), "date", adminAuditDate(ctx, record.Metadata["older_than"]))
	case "security.exception_added", "security.exception_removed":
		args = append(args, "kind", i18n.T(ctx, "admin.audit.exception."+fmt.Sprint(record.Metadata["kind"])))
	case "security.allowlist_provider_changed":
		key = "admin.audit.action.security.allowlist_provider_blocked"
		if record.Metadata["allowed"] == true {
			key = "admin.audit.action.security.allowlist_provider_allowed"
		}
		args = append(args, "provider", adminAuditProvider(record.Metadata["provider"]))
	case "security.allowlist_exemption_changed":
		key = "admin.audit.action.security.allowlist_unexempted"
		if record.Metadata["exempt"] == true {
			key = "admin.audit.action.security.allowlist_exempted"
		}
	case "security.proxy_everyone_changed":
		key = "admin.audit.action.security.proxy_chosen_people"
		if record.Metadata["everyone"] == true {
			key = "admin.audit.action.security.proxy_everyone"
		}
	case "security.proxy_person_changed":
		key = "admin.audit.action.security.proxy_person_removed"
		if record.Metadata["chosen"] == true {
			key = "admin.audit.action.security.proxy_person_added"
		}
	case "access.denied":
		key = "admin.audit.action.access.denied_forbidden"
		if record.Metadata["reason"] == "verification_required" {
			key = "admin.audit.action.access.denied_verification"
		}
		permission := record.Target.ID
		if i18n.Has("admin.audit.permission." + permission) {
			permission = i18n.T(ctx, "admin.audit.permission."+permission)
		}
		args = append(args, "permission", permission)
	case "security.proxy_policy_changed":
		key = "admin.audit.action.security.proxy_policy_stopped"
		if record.Metadata["people_may_add_proxies"] == true {
			key = "admin.audit.action.security.proxy_policy_allowed"
		}
	}
	if !i18n.Has(key) {
		return record.Action
	}
	return i18n.T(ctx, key, args...)
}

// adminPolicySettingLabel names a setting in the reader's language, or by
// its key when it's no longer declared.
func adminPolicySettingLabel(ctx context.Context, key string) string {
	if setting, ok := policy.Lookup(key); ok {
		return i18n.T(ctx, setting.Label)
	}
	return key
}

// adminAuditActor names who made a change: an administrator by the name
// they had then, or Gofer itself.
func adminAuditActor(ctx context.Context, record audit.Record) string {
	if record.Actor.Kind == audit.ActorSystem {
		return i18n.T(ctx, "admin.audit.system")
	}
	if record.Actor.Label != "" {
		return record.Actor.Label
	}
	return record.Actor.ID
}

func adminAuditValue(ctx context.Context, value any) string {
	if number, ok := value.(float64); ok && number == float64(int(number)) {
		return i18n.Number(ctx, int(number))
	}
	return fmt.Sprint(value)
}

func adminAuditMFAPolicy(ctx context.Context, value any) string {
	key := "admin.audit.mfa_policy." + fmt.Sprint(value)
	if i18n.Has(key) {
		return i18n.T(ctx, key)
	}
	return fmt.Sprint(value)
}

func adminAuditProvider(value any) string {
	switch value {
	case "gmail":
		return "Gmail"
	case "outlook":
		return "Outlook"
	}
	return fmt.Sprint(value)
}

func adminAuditDate(ctx context.Context, value any) string {
	text, _ := value.(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return text
	}
	return i18n.Dates(ctx).ShortDateTime(at.Local())
}

func adminAuditTime(ctx context.Context, at time.Time) string {
	return i18n.Dates(ctx).ShortDateTime(at.Local())
}

// adminAuditCount reads a count a record keeps, which comes back from the
// database's JSON as a float.
func adminAuditCount(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case int64:
		return int(number), true
	case float64:
		return int(number), true
	}
	return 0, false
}
