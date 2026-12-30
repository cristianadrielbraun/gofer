package handler

import (
	"context"
	"log"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// regionalPrefs are the settings that shape every page's text: its
// language, how dates and times are written, and the day weeks start on.
type regionalPrefs struct{ language, dateFormat, timeFormat, weekStart string }

var regionalSettingKeys = []string{i18n.SettingKey, i18n.DateFormatSettingKey, i18n.TimeFormatSettingKey, i18n.WeekStartSettingKey}

func regionalPrefsFrom(settings map[string]string) regionalPrefs {
	return regionalPrefs{settings[i18n.SettingKey], settings[i18n.DateFormatSettingKey], settings[i18n.TimeFormatSettingKey], settings[i18n.WeekStartSettingKey]}
}

// meetingSettingKeys are the settings that say which links are meetings on
// someone's own server, needed wherever events show.
var meetingSettingKeys = []string{calendar.MeetingServersSetting}

// savedRegional caches each signed-in user's regional and meeting settings
// as saved, with the list of preferences they chose, so a request doesn't
// read the settings to pick its language and date format. Saving them
// drops the entry.
var savedRegional sync.Map // user ID -> map[string]string

// LocaleMiddleware puts the request's language and date settings in its
// context. The language is the user's saved choice, else the language
// cookie, else the browser's languages. It goes inside the authentication
// middleware, which supplies the user. For a signed-in user it also adds
// whether their policies let them translate messages, worked out only if
// the page asks, so pages show Translate only to people who may use it.
func (h *Handler) LocaleMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			next.ServeHTTP(w, r)
			return
		}
		locale := i18n.FromRequest(r)
		var prefs regionalPrefs
		var preferences func() storage.PreferencePolicy
		if user := auth.GetCurrentUser(r.Context()); user != nil && strings.TrimSpace(user.ID) != "" {
			// What the policies set for the person's preferences, read once:
			// the page's language and formats follow it, and so do their
			// settings when the page reads them.
			userID, request := user.ID, r.Context()
			preferences = sync.OnceValue(func() storage.PreferencePolicy { return h.preferencePolicy(request, userID) })
			h.savePickedLanguage(w, r, user.ID, preferences())
			prefs = h.regionalPrefs(r.Context(), user.ID, preferences())
			if saved, ok := i18n.FromSetting(prefs.language); ok {
				locale = saved
			}
			// Work done later for this user, such as a push, writes in the
			// language this page used.
			i18n.RememberUser(user.ID, locale, prefs.dateFormat, prefs.timeFormat)
		}
		ctx := i18n.WithDatePrefs(i18n.WithLocale(r.Context(), locale), prefs.dateFormat, prefs.timeFormat)
		ctx = i18n.WithWeekStart(ctx, prefs.weekStart)
		if user := auth.GetCurrentUser(ctx); user != nil && strings.TrimSpace(user.ID) != "" {
			userID, request := user.ID, ctx
			ctx = views.ContextWithTranslationAllowed(ctx, func() bool {
				allowed, err := policy.TranslationProvidersForUser(request, h.mailAllowlistDB(), userID)
				if err != nil {
					log.Printf("work out whether someone may translate: %v", err)
					return false
				}
				return len(allowed) > 0
			})
			ctx = h.contextWithMeetings(ctx, userID)
			ctx = views.ContextWithCalendarSubscriptionsAllowed(ctx, func() bool {
				allowed, err := policy.CalendarSubscriptionsForUser(request, h.mailAllowlistDB(), userID)
				if err != nil {
					log.Printf("work out whether someone may subscribe to calendars: %v", err)
					return false
				}
				return allowed
			})
			ctx = storage.ContextWithPreferencePolicy(ctx, preferences)
			ctx = views.ContextWithLockedPreferences(ctx, func() map[string]string { return preferences().Locked })
			ctx = views.ContextWithWebPushAllowed(ctx, func() bool {
				allowed, err := policy.WebPushForUser(request, h.mailAllowlistDB(), userID)
				if err != nil {
					log.Printf("work out whether someone may get Web Push notifications: %v", err)
					return false
				}
				return allowed
			})
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// preferencePolicy is what the policies set for userID's preferences. One
// that can't be worked out sets nothing, so the person's own settings
// apply.
func (h *Handler) preferencePolicy(ctx context.Context, userID string) storage.PreferencePolicy {
	set, err := policy.PreferencesForUser(ctx, h.mailAllowlistDB(), userID)
	if err != nil {
		log.Printf("work out someone's preference defaults: %v", err)
	}
	return set
}

// savePickedLanguage saves the language picked on a page shown before sign-in
// as the signed-in user's language, replacing any they had saved, since it is
// their latest choice, unless their policies lock the language. The pick is
// used once: its mark is cleared either way.
func (h *Handler) savePickedLanguage(w http.ResponseWriter, r *http.Request, userID string, set storage.PreferencePolicy) {
	if _, err := r.Cookie(i18n.PickCookieName); err != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{Name: i18n.PickCookieName, Value: "", Path: "/", MaxAge: -1, SameSite: http.SameSiteLaxMode})
	if _, locked := set.Locked[i18n.SettingKey]; locked {
		return
	}
	cookie, err := r.Cookie(i18n.CookieName)
	if err != nil {
		return
	}
	locale, ok := i18n.Parse(cookie.Value)
	if !ok {
		return
	}
	updates := map[string]string{i18n.SettingKey: string(locale)}
	if err := h.withSettingsDB(r.Context(), userID, func(db *storage.DB) error {
		return db.MergeUISettings(r.Context(), userID, updates)
	}); err != nil {
		return
	}
	rememberSavedRegional(userID, updates)
}

// useSavedRegionalForBackground lets work done outside a request find a
// user's saved language and date settings.
func (h *Handler) useSavedRegionalForBackground() {
	i18n.SetUserPrefsLoader(func(ctx context.Context, userID string) (string, string, string, bool) {
		if h.db == nil {
			return "", "", "", false
		}
		prefs := h.regionalPrefs(ctx, userID, h.preferencePolicy(ctx, userID))
		return prefs.language, prefs.dateFormat, prefs.timeFormat, true
	})
}

// regionalPrefs are userID's regional settings with what set, their
// policies, sets for them: a default where they haven't chosen, and a
// locked value always.
func (h *Handler) regionalPrefs(ctx context.Context, userID string, set storage.PreferencePolicy) regionalPrefs {
	stored := h.savedRegionalSettings(ctx, userID)
	settings := maps.Clone(stored)
	storage.ApplyPreferencePolicy(settings, stored, set)
	return regionalPrefsFrom(settings)
}

// contextWithMeetings records userID's meeting servers: the ones they added
// and what their policies say. When the policies can't be read, nothing new
// can be made, but links on their own servers are still recognized.
func (h *Handler) contextWithMeetings(ctx context.Context, userID string) context.Context {
	request := ctx
	return calendar.WithMeetingPreferences(ctx, func() calendar.MeetingPreferences {
		meetings, err := policy.MeetingsForUser(request, h.mailAllowlistDB(), userID)
		if err != nil {
			log.Printf("read someone's meeting servers: %v", err)
		}
		meetings.Own = calendar.ParseMeetingServers(h.savedRegionalSettings(request, userID)[calendar.MeetingServersSetting])
		return meetings
	})
}

// savedRegionalSettings are userID's regional and meeting settings as
// saved, with the list of preferences they chose.
func (h *Handler) savedRegionalSettings(ctx context.Context, userID string) map[string]string {
	if cached, ok := savedRegional.Load(userID); ok {
		return cached.(map[string]string)
	}
	saved := map[string]string{}
	if err := h.withSettingsDB(ctx, userID, func(db *storage.DB) error {
		settings := db.GetUISettings(ctx, userID)
		for _, key := range slices.Concat(regionalSettingKeys, meetingSettingKeys, []string{storage.ChosenPreferencesKey}) {
			if value := settings[key]; value != "" {
				saved[key] = value
			}
		}
		return nil
	}); err != nil {
		// Try again on the next request rather than caching a guess.
		return map[string]string{}
	}
	savedRegional.Store(userID, saved)
	return saved
}

// rememberSavedRegional drops the cached settings after a save that
// changes any regional or meeting one, so the next request reads them
// again.
func rememberSavedRegional(userID string, updates map[string]string) {
	for _, key := range slices.Concat(regionalSettingKeys, meetingSettingKeys) {
		if _, ok := updates[key]; ok {
			savedRegional.Delete(userID)
			return
		}
	}
}

// forgetSavedRegional drops a user's cached choices, for changes such as a
// profile import that write settings without going through the save route.
func forgetSavedRegional(userID string) {
	savedRegional.Delete(userID)
}

// serveLocaleScript serves a language's browser catalog. Pages link it with
// its content version, so it can be cached until it changes.
func serveLocaleScript(w http.ResponseWriter, r *http.Request) {
	name, ok := strings.CutSuffix(r.PathValue("file"), ".js")
	locale, known := i18n.Parse(name)
	if !ok || !known {
		http.NotFound(w, r)
		return
	}
	body, version := i18n.Script(locale)
	switch {
	case os.Getenv("GO_ENV") != "production":
		w.Header().Set("Cache-Control", "no-store")
	case r.URL.Query().Get("v") == version:
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	default:
		w.Header().Set("Cache-Control", "public, no-cache")
	}
	w.Header().Set("ETag", `"`+version+`"`)
	if match := r.Header.Get("If-None-Match"); match == `"`+version+`"` {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	_, _ = w.Write(body)
}

// withSettingsDB runs fn on the database that holds userID's own settings:
// their own store when settings are kept per user, else the handler's.
func (h *Handler) withSettingsDB(ctx context.Context, userID string, fn func(*storage.DB) error) error {
	if h.userStorage == nil && h.settingsRouting != nil {
		return h.settingsRouting.WithUser(ctx, userID, fn)
	}
	return h.withUserDB(ctx, userID, fn)
}
