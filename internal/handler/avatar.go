package handler

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	avatarresolver "github.com/cristianadrielbraun/gofer/internal/avatar"
	mail "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

const (
	avatarBackfillBatchSize     = 100
	avatarBackfillWorkers       = 32
	avatarBackfillStartInterval = 75 * time.Millisecond
	avatarBackfillRetryAttempts = 1
	avatarBackfillRetryDelay    = 250 * time.Millisecond
	avatarBackfillWatchInterval = 10 * time.Second
	avatarSlowCheckLogAfter     = 10 * time.Second
	avatarWarmupQueueSize       = 200
	avatarWarmupWorkers         = 2
	avatarWarmupRequestLimit    = 50
	avatarWarmupProviderDelay   = 250 * time.Millisecond
	avatarWarmupAttemptWindow   = 7 * 24 * time.Hour
	avatarWarmupAttemptLimit    = 12
	avatarLogPruneBatchSize     = 10000
	avatarLogPruneBatches       = 50
	avatarMissingTTL            = 24 * time.Hour
	avatarFoundTTL              = 7 * 24 * time.Hour
	// A sender that keeps having no picture is looked up less and less often:
	// each failed lookup doubles the wait, up to this.
	avatarMaxRetryWait = 30 * 24 * time.Hour
	// A sender on screen gets an early retry after an error only while its
	// wait is shorter than this, so for its first few failed lookups.
	avatarForcedRetryMaxWait = 24 * time.Hour
	avatarErrorRetryAfter    = 6 * time.Hour
	providerAvatarMaxBytes   = 5 * 1024 * 1024
)

type avatarWarmupRequest struct {
	Emails []string `json:"emails"`
}

type avatarWarmupJob struct {
	candidate storage.SenderAvatarCandidate
	validate  func(context.Context) error
}

type avatarBackfillResult struct {
	found    bool
	outcomes []avatarProviderOutcome
	err      error
}

type avatarProviderOutcome struct {
	provider string
	status   string
}

type avatarActiveCheck struct {
	email    string
	domain   string
	provider string
	started  time.Time
	updated  time.Time
}

func (h *Handler) StartAvatarBackfill(ctx context.Context) {
	h.startAvatarWarmupWorkers(ctx)
	h.avatarSchedulerOnce.Do(func() {
		h.avatarWarmupMu.Lock()
		if h.avatarClosed || h.avatarWorkerContext.Err() != nil {
			h.avatarWarmupMu.Unlock()
			return
		}
		ctx = h.avatarWorkerContext
		h.avatarWorkers.Add(1)
		h.avatarWarmupMu.Unlock()
		go func() {
			defer h.avatarWorkers.Done()
			h.pruneAvatarAttemptLogs(ctx)
			h.startAvatarBackfill(ctx, false, "")

			ticker := time.NewTicker(15 * time.Minute)
			defer ticker.Stop()

			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					h.pruneAvatarAttemptLogs(ctx)
					h.startAvatarBackfill(ctx, false, "")
				}
			}
		}()
	})
}

// pruneAvatarAttemptLogs removes lookup log rows past their retention, a
// bounded amount per run so a large backlog goes over a few runs.
func (h *Handler) pruneAvatarAttemptLogs(ctx context.Context) {
	before := time.Now().Add(-storage.AvatarAttemptLogRetention)
	total := 0
	for range avatarLogPruneBatches {
		n, err := h.db.PruneAvatarAttemptLogs(ctx, before, avatarLogPruneBatchSize)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("avatar: prune lookup log: %v", err)
			}
			break
		}
		total += n
		if n < avatarLogPruneBatchSize {
			break
		}
	}
	if total > 0 {
		log.Printf("avatar: removed %d old lookup log rows", total)
	}
}

func (h *Handler) startAvatarWarmupWorkers(parent context.Context) {
	h.avatarWorkersOnce.Do(func() {
		if parent == nil {
			parent = context.Background()
		}
		h.avatarWarmupMu.Lock()
		defer h.avatarWarmupMu.Unlock()
		if h.avatarClosed {
			return
		}
		h.avatarWorkerContext, h.avatarWorkerCancel = context.WithCancel(parent)
		ctx := h.avatarWorkerContext
		h.avatarWorkers.Add(avatarWarmupWorkers)
		for i := 0; i < avatarWarmupWorkers; i++ {
			go func() {
				defer h.avatarWorkers.Done()
				throttle := time.NewTicker(avatarWarmupProviderDelay)
				defer throttle.Stop()
				for {
					var job avatarWarmupJob
					select {
					case <-ctx.Done():
						return
					case job = <-h.avatarWarmupQueue:
					}
					func() {
						candidate := job.candidate
						defer h.clearAvatarWarmupQueued(candidate.EmailHash)
						ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
						defer cancel()
						log.Printf("avatar: warmup started email=%s", candidate.Email)
						_, found, outcomes, err := h.fetchAndPersistAvatarGuarded(ctx, candidate.EmailHash, candidate.Email, throttle, nil, job.validate)
						if err != nil && !errors.Is(err, context.Canceled) {
							log.Printf("avatar: warmup failed email=%s outcomes=%s err=%v", candidate.Email, avatarOutcomeSummary(outcomes), err)
							return
						}
						log.Printf("avatar: warmup completed email=%s found=%v outcomes=%s", candidate.Email, found, avatarOutcomeSummary(outcomes))
					}()
				}
			}()
		}
	})
}

// WaitAvatarWorkers cancels and joins shared warmup, discovery and backfill.
// It closes admission before waiting so concurrent requests cannot add work.
func (h *Handler) WaitAvatarWorkers() {
	h.avatarWarmupMu.Lock()
	h.avatarClosed = true
	if h.avatarWorkerCancel != nil {
		h.avatarWorkerCancel()
	}
	h.avatarWarmupMu.Unlock()
	h.avatarWorkers.Wait()
	h.avatarWarmupMu.Lock()
	clear(h.avatarWarmupQueued)
	clear(h.avatarWarmupForced)
	// Admission is closed and workers have joined. Drop queued authority
	// snapshots as well as their deduplication keys.
	for len(h.avatarWarmupQueue) > 0 {
		<-h.avatarWarmupQueue
	}
	h.avatarWarmupMu.Unlock()
}

func (h *Handler) clearAvatarWarmupQueued(hash string) {
	h.avatarWarmupMu.Lock()
	delete(h.avatarWarmupQueued, strings.ToLower(strings.TrimSpace(hash)))
	h.avatarWarmupMu.Unlock()
}

// startAvatarBackfill starts an avatar check unless one is running: a full
// one when force is set, otherwise of the senders due. startedBy names the
// administrator who asked, "" when Gofer started it on its schedule; those
// runs leave the Jobs page when they finish without a problem.
func (h *Handler) startAvatarBackfill(ctx context.Context, force bool, startedBy string) bool {
	h.startAvatarWarmupWorkers(ctx)
	h.avatarWarmupMu.Lock()
	defer h.avatarWarmupMu.Unlock()
	if h.avatarClosed || h.avatarWorkerContext.Err() != nil || ctx.Err() != nil {
		return false
	}
	startedAt := time.Now()
	mode := "scheduled"
	if force {
		mode = "manual"
	}

	h.avatarBackfillMu.Lock()
	if h.avatarBackfillState.InProgress {
		h.avatarBackfillMu.Unlock()
		log.Printf("avatar: backfill %s request skipped because a run is already in progress", mode)
		return false
	}
	runCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(h.avatarWorkerContext, cancel)
	h.avatarBackfillRunID++
	runID := h.avatarBackfillRunID
	h.avatarBackfillState = models.AvatarBackfillState{InProgress: true, Mode: mode, StartedAt: startedAt, ProviderStats: emptyAvatarProviderStats()}
	h.avatarBackfillCancel = cancel
	h.avatarBackfillJobID = h.jobs.start(models.AdminJobAvatarCheck, "", "", startedBy, func() { h.cancelAvatarBackfill() }, !force)
	h.avatarBackfillMu.Unlock()

	h.avatarWorkers.Add(1)
	go func() {
		defer h.avatarWorkers.Done()
		defer stop()
		defer cancel()
		h.runAvatarBackfill(runCtx, runID, force, startedAt, mode)
	}()
	return true
}

func (h *Handler) runAvatarBackfill(ctx context.Context, runID int64, force bool, startedAt time.Time, mode string) {
	log.Printf("avatar: %s backfill worker started", mode)
	defer h.clearAvatarBackfillCancel(runID)
	if force {
		h.avatar.ClearCache()
	}

	if err := h.ensureAvatarCandidates(ctx); err != nil {
		log.Printf("avatar: candidate scan failed: %v", err)
		state := finishAvatarBackfillCanceled(models.AvatarBackfillState{InProgress: true, Mode: mode, StartedAt: startedAt}, err)
		h.setAvatarBackfillState(state)
		return
	}

	stats, err := h.db.GetSenderAvatarStats(ctx)
	if err != nil {
		log.Printf("avatar: status count failed: %v", err)
		state := finishAvatarBackfillCanceled(models.AvatarBackfillState{InProgress: true, Mode: mode, StartedAt: startedAt}, err)
		h.setAvatarBackfillState(state)
		return
	}

	total := stats.Due
	if force {
		total = stats.Total
	}
	state := models.AvatarBackfillState{InProgress: true, Mode: mode, Total: total, StartedAt: startedAt, ProviderStats: emptyAvatarProviderStats()}
	h.setAvatarBackfillState(state)

	handleResult := func(found bool, outcomes []avatarProviderOutcome, err error) {
		state.Processed++
		if state.Total < state.Processed {
			state.Total = state.Processed
		}
		state.ProviderStats = addAvatarProviderOutcomes(state.ProviderStats, outcomes)
		if err != nil {
			state.Errors++
			state.LastError = err.Error()
		} else if found {
			state.Found++
		} else {
			state.Missing++
		}
		h.setAvatarBackfillState(state)
	}

	if force {
		if err := h.runAvatarBackfillFull(ctx, handleResult); err != nil {
			state = finishAvatarBackfillCanceled(state, err)
			h.setAvatarBackfillState(state)
			return
		}
		state.InProgress = false
		state.FinishedAt = time.Now()
		h.setAvatarBackfillState(state)
		log.Printf("avatar: %s backfill worker finished processed=%d found=%d missing=%d errors=%d", mode, state.Processed, state.Found, state.Missing, state.Errors)
		return
	}

	for {
		if err := ctx.Err(); err != nil {
			state = finishAvatarBackfillCanceled(state, err)
			h.setAvatarBackfillState(state)
			return
		}

		candidates, err := h.db.GetDueSenderAvatarCandidates(ctx, avatarBackfillBatchSize)
		if err != nil {
			state = finishAvatarBackfillCanceled(state, err)
			h.setAvatarBackfillState(state)
			log.Printf("avatar: candidate load failed: %v", err)
			return
		}
		if len(candidates) == 0 {
			break
		}
		if state.Total < state.Processed+len(candidates) {
			state.Total = state.Processed + len(candidates)
			h.setAvatarBackfillState(state)
		}

		batchErr := h.runAvatarBackfillBatch(ctx, candidates, handleResult)
		if batchErr != nil {
			state = finishAvatarBackfillCanceled(state, batchErr)
			h.setAvatarBackfillState(state)
			return
		}
	}

	state.InProgress = false
	state.FinishedAt = time.Now()
	h.setAvatarBackfillState(state)
	log.Printf("avatar: %s backfill worker finished processed=%d found=%d missing=%d errors=%d", mode, state.Processed, state.Found, state.Missing, state.Errors)
}

func finishAvatarBackfillCanceled(state models.AvatarBackfillState, err error) models.AvatarBackfillState {
	state.InProgress = false
	state.CancelRequested = false
	state.FinishedAt = time.Now()
	if errors.Is(err, context.Canceled) {
		state.Canceled = true
		state.LastError = ""
		return state
	}
	state.Failed = true
	state.LastError = err.Error()
	return state
}

func (h *Handler) runAvatarBackfillBatch(ctx context.Context, candidates []storage.SenderAvatarCandidate, handle func(found bool, outcomes []avatarProviderOutcome, err error)) error {
	if len(candidates) == 0 {
		return nil
	}
	workerCount := avatarBackfillWorkers
	if workerCount > len(candidates) {
		workerCount = len(candidates)
	}
	if workerCount < 1 {
		workerCount = 1
	}
	return h.runAvatarBackfillWorkers(ctx, workerCount, func(ctx context.Context, jobs chan<- storage.SenderAvatarCandidate) error {
		for _, candidate := range candidates {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case jobs <- candidate:
			}
		}
		return ctx.Err()
	}, handle)
}

func (h *Handler) runAvatarBackfillFull(ctx context.Context, handle func(found bool, outcomes []avatarProviderOutcome, err error)) error {
	return h.runAvatarBackfillWorkers(ctx, avatarBackfillWorkers, func(ctx context.Context, jobs chan<- storage.SenderAvatarCandidate) error {
		offset := 0
		for {
			candidates, err := h.db.GetAllSenderAvatarCandidates(ctx, avatarBackfillBatchSize, offset)
			if err != nil {
				return err
			}
			if len(candidates) == 0 {
				return ctx.Err()
			}
			offset += len(candidates)
			for _, candidate := range candidates {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case jobs <- candidate:
				}
			}
		}
	}, handle)
}

func (h *Handler) runAvatarBackfillWorkers(ctx context.Context, workerCount int, produce func(context.Context, chan<- storage.SenderAvatarCandidate) error, handle func(found bool, outcomes []avatarProviderOutcome, err error)) error {
	if workerCount < 1 {
		workerCount = 1
	}

	jobs := make(chan storage.SenderAvatarCandidate)
	results := make(chan avatarBackfillResult)
	producerErr := make(chan error, 1)
	throttle := time.NewTicker(avatarBackfillStartInterval)
	defer throttle.Stop()
	active := map[string]avatarActiveCheck{}
	var activeMu sync.Mutex
	watchDone := make(chan struct{})
	defer close(watchDone)

	setActiveProvider := func(candidate storage.SenderAvatarCandidate, provider string) {
		activeMu.Lock()
		check := active[candidate.EmailHash]
		if check.started.IsZero() {
			check.started = time.Now()
		}
		check.email = candidate.Email
		check.domain = avatarresolver.EmailDomain(candidate.Email)
		check.provider = provider
		check.updated = time.Now()
		active[candidate.EmailHash] = check
		activeMu.Unlock()
	}
	clearActive := func(candidate storage.SenderAvatarCandidate, found bool, outcomes []avatarProviderOutcome, err error) {
		activeMu.Lock()
		check, ok := active[candidate.EmailHash]
		delete(active, candidate.EmailHash)
		activeMu.Unlock()
		if !ok {
			return
		}
		elapsed := time.Since(check.started)
		if elapsed >= avatarSlowCheckLogAfter {
			log.Printf("avatar: slow check completed email=%s domain=%s provider=%s elapsed=%s found=%v outcomes=%s err=%v", check.email, check.domain, check.provider, elapsed.Round(time.Millisecond), found, avatarOutcomeSummary(outcomes), err)
		}
	}

	go func() {
		watch := time.NewTicker(avatarBackfillWatchInterval)
		defer watch.Stop()
		for {
			select {
			case <-watchDone:
				return
			case <-ctx.Done():
				return
			case <-watch.C:
				h.logSlowAvatarChecks(active, &activeMu)
			}
		}
	}()

	var wg sync.WaitGroup
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for candidate := range jobs {
				setActiveProvider(candidate, "queued")
				_, found, outcomes, err := h.fetchAndPersistAvatar(ctx, candidate.EmailHash, candidate.Email, throttle, func(provider string) {
					setActiveProvider(candidate, provider)
				})
				clearActive(candidate, found, outcomes, err)
				results <- avatarBackfillResult{found: found, outcomes: outcomes, err: err}
			}
		}()
	}

	go func() {
		defer close(jobs)
		producerErr <- produce(ctx, jobs)
	}()

	go func() {
		wg.Wait()
		close(results)
	}()

	for result := range results {
		if ctx.Err() != nil || errors.Is(result.err, context.Canceled) {
			continue
		}
		handle(result.found, result.outcomes, result.err)
	}
	if err := <-producerErr; err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return ctx.Err()
}

func (h *Handler) logSlowAvatarChecks(active map[string]avatarActiveCheck, activeMu *sync.Mutex) {
	now := time.Now()
	slow := []avatarActiveCheck{}
	activeMu.Lock()
	for _, check := range active {
		if now.Sub(check.started) >= avatarSlowCheckLogAfter {
			slow = append(slow, check)
		}
	}
	activeMu.Unlock()
	if len(slow) == 0 {
		return
	}
	limit := len(slow)
	if limit > 5 {
		limit = 5
	}
	parts := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		check := slow[i]
		parts = append(parts, fmt.Sprintf("%s provider=%s domain=%s elapsed=%s", check.email, check.provider, check.domain, now.Sub(check.started).Round(time.Millisecond)))
	}
	log.Printf("avatar: backfill waiting on %d slow active checks: %s", len(slow), strings.Join(parts, "; "))
}

func avatarOutcomeSummary(outcomes []avatarProviderOutcome) string {
	if len(outcomes) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(outcomes))
	for _, outcome := range outcomes {
		parts = append(parts, outcome.provider+":"+outcome.status)
	}
	return strings.Join(parts, ",")
}

func waitForAvatarProviderSlot(ctx context.Context, throttle *time.Ticker) error {
	if throttle == nil || avatarBackfillStartInterval <= 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-throttle.C:
		return nil
	}
}

type avatarProviderSpec struct {
	name           string
	resolve        func(context.Context, *Handler, string, string) (avatarresolver.Image, bool, error)
	skip           func(string) (bool, string)
	throttled      bool
	missingMessage func(string, string) string
	errorMessage   func(string, string, error) string
}

func avatarProviderSpecs() []avatarProviderSpec {
	return []avatarProviderSpec{
		{
			name:      "gravatar",
			throttled: true,
			resolve: func(ctx context.Context, h *Handler, hash, _ string) (avatarresolver.Image, bool, error) {
				return h.avatar.ResolveGravatar(ctx, hash)
			},
			missingMessage: func(hash, _ string) string { return gravatarMissingAttemptMessage(hash) },
			errorMessage:   func(hash, _ string, err error) string { return gravatarErrorAttemptMessage(hash, err) },
		},
		{
			name:      "libravatar",
			throttled: true,
			resolve: func(ctx context.Context, h *Handler, hash, _ string) (avatarresolver.Image, bool, error) {
				return h.avatar.ResolveLibravatar(ctx, hash)
			},
			missingMessage: func(hash, _ string) string { return libravatarMissingAttemptMessage(hash) },
			errorMessage:   func(hash, _ string, err error) string { return libravatarErrorAttemptMessage(hash, err) },
		},
		{
			name: "bimi",
			skip: func(email string) (bool, string) {
				domain := avatarresolver.EmailDomain(email)
				if domain == "" || avatarresolver.IsPublicMailboxDomain(domain) {
					return true, bimiSkippedAttemptMessage(domain)
				}
				return false, ""
			},
			resolve: func(ctx context.Context, h *Handler, _, email string) (avatarresolver.Image, bool, error) {
				return h.avatar.ResolveBIMI(ctx, email)
			},
			missingMessage: func(_, email string) string { return bimiMissingAttemptMessage(avatarresolver.EmailDomain(email)) },
			errorMessage: func(_, email string, err error) string {
				return bimiErrorAttemptMessage(avatarresolver.EmailDomain(email), err)
			},
		},
		{
			name: "domain_icon",
			skip: func(email string) (bool, string) {
				domain := avatarresolver.EmailDomain(email)
				if domain == "" || avatarresolver.IsPublicMailboxDomain(domain) {
					return true, domainIconSkippedAttemptMessage(domain)
				}
				return false, ""
			},
			resolve: func(ctx context.Context, h *Handler, _, email string) (avatarresolver.Image, bool, error) {
				return h.avatar.ResolveDomainIcon(ctx, email)
			},
			missingMessage: func(_, email string) string {
				return domainIconMissingAttemptMessage(avatarresolver.EmailDomain(email))
			},
			errorMessage: func(_, email string, err error) string {
				return domainIconErrorAttemptMessage(avatarresolver.EmailDomain(email), err)
			},
		},
	}
}

func avatarProviderNames() []string {
	providers := avatarProviderSpecs()
	names := make([]string, 0, len(providers))
	for _, provider := range providers {
		names = append(names, provider.name)
	}
	return names
}

type avatarProviderPlan struct {
	providers []string
	skipped   map[string]string
	// domainFirst marks role addresses, whose own picture is skipped in
	// favor of their domain's.
	domainFirst bool
}

// avatarProviderPlanForEmail picks the providers to try for a sender, in
// order, leaving out those enabled turns off. A nil enabled allows all.
func avatarProviderPlanForEmail(email string, enabled func(string) bool) avatarProviderPlan {
	plan := preferredAvatarProviderPlan(email)
	if enabled == nil {
		return plan
	}
	// With both domain providers off, the sender's own picture is still
	// worth looking for.
	if plan.domainFirst && !slices.ContainsFunc(plan.providers, enabled) {
		plan = avatarProviderPlan{providers: avatarProviderNames()}
	}
	providers := make([]string, 0, len(plan.providers))
	for _, provider := range plan.providers {
		if enabled(provider) {
			providers = append(providers, provider)
			continue
		}
		if plan.skipped == nil {
			plan.skipped = map[string]string{}
		}
		plan.skipped[provider] = avatarProviderOffAttemptMessage(provider)
	}
	plan.providers = providers
	return plan
}

func preferredAvatarProviderPlan(email string) avatarProviderPlan {
	domain := avatarresolver.EmailDomain(email)
	if domain == "" {
		return avatarProviderPlan{providers: []string{"gravatar", "libravatar", "bimi", "domain_icon"}}
	}
	if avatarresolver.IsPublicMailboxDomain(domain) {
		return avatarProviderPlan{
			providers: []string{"gravatar", "libravatar"},
			skipped: map[string]string{
				"bimi":        bimiSkippedAttemptMessage(domain),
				"domain_icon": domainIconSkippedAttemptMessage(domain),
			},
		}
	}
	if isRoleLikeSender(email) {
		return avatarProviderPlan{
			providers:   []string{"bimi", "domain_icon"},
			domainFirst: true,
			skipped: map[string]string{
				"gravatar":   gravatarSkippedAttemptMessage(email, "role-like sender; domain avatar preferred"),
				"libravatar": libravatarSkippedAttemptMessage(email, "role-like sender; domain avatar preferred"),
			},
		}
	}
	return avatarProviderPlan{providers: []string{"gravatar", "libravatar", "bimi", "domain_icon"}}
}

func isRoleLikeSender(email string) bool {
	local := emailLocalPart(email)
	if local == "" {
		return false
	}
	if plus := strings.Index(local, "+"); plus >= 0 {
		local = local[:plus]
	}
	compact := strings.NewReplacer(".", "", "-", "", "_", "").Replace(local)
	if compact == "noreply" || compact == "donotreply" {
		return true
	}
	roleNames := map[string]struct{}{
		"abuse": {}, "admin": {}, "billing": {}, "careers": {}, "contact": {}, "customerservice": {}, "events": {},
		"hello": {}, "help": {}, "info": {}, "jobs": {}, "legal": {}, "marketing": {}, "media": {}, "news": {},
		"newsletter": {}, "notifications": {}, "office": {}, "orders": {}, "press": {}, "privacy": {}, "recruiting": {},
		"report": {}, "reporting": {}, "reports": {}, "sales": {}, "security": {}, "service": {}, "support": {}, "team": {}, "webmaster": {},
	}
	if _, ok := roleNames[local]; ok {
		return true
	}
	for _, token := range strings.FieldsFunc(local, func(r rune) bool { return r == '.' || r == '-' || r == '_' }) {
		if _, ok := roleNames[token]; ok {
			return true
		}
	}
	return false
}

func emailLocalPart(email string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	at := strings.LastIndex(email, "@")
	if at <= 0 {
		return ""
	}
	return strings.TrimSpace(email[:at])
}

func avatarProviderSpecByName() map[string]avatarProviderSpec {
	providers := avatarProviderSpecs()
	byName := make(map[string]avatarProviderSpec, len(providers))
	for _, provider := range providers {
		byName[provider.name] = provider
	}
	return byName
}

func (h *Handler) fetchAndPersistAvatar(ctx context.Context, hash, email string, throttle *time.Ticker, observeProvider func(string)) (avatarresolver.Image, bool, []avatarProviderOutcome, error) {
	return h.fetchAndPersistAvatarGuarded(ctx, hash, email, throttle, observeProvider, nil)
}

func (h *Handler) fetchAndPersistAvatarGuarded(ctx context.Context, hash, email string, throttle *time.Ticker, observeProvider func(string), guard func(context.Context) error) (avatarresolver.Image, bool, []avatarProviderOutcome, error) {
	validate := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if guard != nil {
			return guard(ctx)
		}
		return nil
	}
	if err := validate(); err != nil {
		return avatarresolver.Image{}, false, nil, err
	}
	providerStatuses := map[string]string{
		"gravatar":    "unchecked",
		"libravatar":  "unchecked",
		"bimi":        "unchecked",
		"domain_icon": "unchecked",
	}
	outcomes := []avatarProviderOutcome{}
	lastProviderErr := error(nil)
	lastErrorProvider := ""
	plan := avatarProviderPlanForEmail(email, h.avatarProviderEnabled)
	for provider, message := range plan.skipped {
		providerStatuses[provider] = "skipped"
		outcomes = append(outcomes, avatarProviderOutcome{provider: provider, status: "skipped"})
		_ = h.db.RecordSenderAvatarAttempt(ctx, hash, email, provider, "skipped", message)
	}
	providersByName := avatarProviderSpecByName()

	for _, providerName := range plan.providers {
		if err := validate(); err != nil {
			return avatarresolver.Image{}, false, outcomes, err
		}
		provider, ok := providersByName[providerName]
		if !ok {
			continue
		}
		if observeProvider != nil {
			observeProvider(provider.name)
		}
		if provider.skip != nil {
			skipped, message := provider.skip(email)
			if skipped {
				providerStatuses[provider.name] = "skipped"
				outcomes = append(outcomes, avatarProviderOutcome{provider: provider.name, status: "skipped"})
				_ = h.db.RecordSenderAvatarAttempt(ctx, hash, email, provider.name, "skipped", message)
				continue
			}
		}

		if provider.throttled {
			if err := waitForAvatarProviderSlot(ctx, throttle); err != nil {
				return avatarresolver.Image{}, false, outcomes, err
			}
		}
		if err := validate(); err != nil {
			return avatarresolver.Image{}, false, outcomes, err
		}

		if provider.name == "domain_icon" {
			image, message, reused, err := h.reuseStoredDomainIconAvatarGuarded(ctx, hash, email, avatarStatus(providerStatuses, "gravatar"), avatarStatus(providerStatuses, "bimi"), validate)
			if guardErr := validate(); guardErr != nil {
				return avatarresolver.Image{}, false, outcomes, guardErr
			}
			if err != nil {
				providerStatuses[provider.name] = "error"
				outcomes = append(outcomes, avatarProviderOutcome{provider: provider.name, status: "error"})
				_ = h.db.RecordSenderAvatarAttempt(ctx, hash, email, provider.name, "error", provider.errorMessage(hash, email, err))
				lastProviderErr = err
				lastErrorProvider = provider.name
			}
			if reused {
				providerStatuses[provider.name] = "found"
				outcomes = append(outcomes, avatarProviderOutcome{provider: provider.name, status: "found"})
				_ = h.db.RecordSenderAvatarAttempt(ctx, hash, email, provider.name, "found", message)
				return image, true, outcomes, nil
			}
		}

		image, found, err := resolveAvatarWithRetry(ctx, func(ctx context.Context) (avatarresolver.Image, bool, error) {
			if err := validate(); err != nil {
				return avatarresolver.Image{}, false, err
			}
			return provider.resolve(ctx, h, hash, email)
		})
		if guardErr := validate(); guardErr != nil {
			return avatarresolver.Image{}, false, outcomes, guardErr
		}
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return avatarresolver.Image{}, false, outcomes, err
			}
			// A domain that doesn't exist has no picture to find; it isn't a
			// failure worth retrying soon.
			if avatarDomainMissing(err) {
				providerStatuses[provider.name] = "missing"
				outcomes = append(outcomes, avatarProviderOutcome{provider: provider.name, status: "missing"})
				_ = h.db.RecordSenderAvatarAttempt(ctx, hash, email, provider.name, "missing", provider.errorMessage(hash, email, err))
				continue
			}
			providerStatuses[provider.name] = "error"
			outcomes = append(outcomes, avatarProviderOutcome{provider: provider.name, status: "error"})
			_ = h.db.RecordSenderAvatarAttempt(ctx, hash, email, provider.name, "error", provider.errorMessage(hash, email, err))
			lastProviderErr = err
			lastErrorProvider = provider.name
			continue
		}
		if found {
			providerStatuses[provider.name] = "found"
			outcomes = append(outcomes, avatarProviderOutcome{provider: provider.name, status: "found"})
			_ = h.db.RecordSenderAvatarAttempt(ctx, hash, email, provider.name, "found", avatarFoundAttemptMessage(image))
			image, found, err = h.persistFoundAvatar(ctx, hash, email, image, avatarStatus(providerStatuses, "gravatar"), avatarStatus(providerStatuses, "bimi"))
			return image, found, outcomes, err
		}

		providerStatuses[provider.name] = "missing"
		outcomes = append(outcomes, avatarProviderOutcome{provider: provider.name, status: "missing"})
		_ = h.db.RecordSenderAvatarAttempt(ctx, hash, email, provider.name, "missing", provider.missingMessage(hash, email))
	}

	if err := validate(); err != nil {
		return avatarresolver.Image{}, false, outcomes, err
	}
	lastWait, err := h.db.SenderAvatarLastRetryWait(ctx, hash)
	if err != nil {
		return avatarresolver.Image{}, false, outcomes, err
	}
	if lastProviderErr != nil {
		if err := h.db.SaveSenderAvatarError(ctx, hash, email, lastErrorProvider, lastProviderErr.Error(), time.Now().Add(avatarRetryWait(avatarErrorRetryAfter, lastWait)), avatarStatus(providerStatuses, "gravatar"), avatarStatus(providerStatuses, "bimi")); err != nil {
			return avatarresolver.Image{}, false, outcomes, err
		}
		return avatarresolver.Image{}, false, outcomes, lastProviderErr
	}
	if err := h.db.SaveSenderAvatarMissing(ctx, hash, email, "none", time.Now().Add(avatarRetryWait(avatarMissingTTL, lastWait)), avatarStatus(providerStatuses, "gravatar"), avatarStatus(providerStatuses, "bimi")); err != nil {
		return avatarresolver.Image{}, false, outcomes, err
	}
	return avatarresolver.Image{}, false, outcomes, nil
}

// avatarRetryWait is how long to wait before looking a sender up again after
// a lookup found no picture: base the first time, then twice the last wait,
// up to avatarMaxRetryWait. lastWait is 0 when the last lookup found one.
func avatarRetryWait(base, lastWait time.Duration) time.Duration {
	return min(max(base, 2*lastWait), avatarMaxRetryWait)
}

// avatarDomainMissing reports whether a lookup failed because the sender's
// domain doesn't exist.
func avatarDomainMissing(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

func (h *Handler) reuseStoredDomainIconAvatar(ctx context.Context, hash, email, gravatarStatus, bimiStatus string) (avatarresolver.Image, string, bool, error) {
	return h.reuseStoredDomainIconAvatarGuarded(ctx, hash, email, gravatarStatus, bimiStatus, ctx.Err)
}

func (h *Handler) reuseStoredDomainIconAvatarGuarded(ctx context.Context, hash, email, gravatarStatus, bimiStatus string, validate func() error) (avatarresolver.Image, string, bool, error) {
	rec, err := h.db.GetReusableDomainIconAvatar(ctx, hash, email)
	if err != nil || rec == nil {
		return avatarresolver.Image{}, "", false, err
	}
	if len(h.storedAvatarData(rec)) == 0 {
		return avatarresolver.Image{}, "", false, nil
	}
	if err := validate(); err != nil {
		return avatarresolver.Image{}, "", false, err
	}
	// The reused icon gets a lifetime of its own. Taking over the other
	// sender's expiry made it due again within minutes, every time.
	expiresAt := time.Now().Add(avatarFoundTTL)
	image := avatarresolver.Image{
		Data:        rec.ImageData,
		ContentType: rec.ContentType,
		ExpiresAt:   expiresAt,
		Source:      "domain_icon",
		SourceURL:   storage.SenderAvatarURL(rec.EmailHash, rec.ExpiresAt),
	}
	if err := h.db.SaveSenderAvatarFound(ctx, hash, email, "domain_icon", rec.ContentType, rec.StoragePath, rec.ImageData, expiresAt, gravatarStatus, bimiStatus); err != nil {
		return avatarresolver.Image{}, "", false, err
	}
	if h.syncer != nil {
		h.publishAvatarUpdated(ctx, hash, email, expiresAt)
	}
	return image, reusedDomainIconAttemptMessage(email, rec), true, nil
}

func avatarStatus(statuses map[string]string, provider string) string {
	if status := statuses[provider]; status != "" {
		return status
	}
	return "unchecked"
}

func resolveAvatarWithRetry(ctx context.Context, resolve func(context.Context) (avatarresolver.Image, bool, error)) (avatarresolver.Image, bool, error) {
	var lastErr error
	for attempt := 0; attempt <= avatarBackfillRetryAttempts; attempt++ {
		image, found, err := resolve(ctx)
		if err == nil {
			return image, found, nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return avatarresolver.Image{}, false, ctxErr
		}
		lastErr = err
		if attempt == avatarBackfillRetryAttempts {
			break
		}

		timer := time.NewTimer(avatarBackfillRetryDelay * time.Duration(attempt+1))
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return avatarresolver.Image{}, false, ctx.Err()
		case <-timer.C:
		}
	}
	return avatarresolver.Image{}, false, lastErr
}

func avatarFoundAttemptMessage(image avatarresolver.Image) string {
	detail := fmt.Sprintf("GET %s -> 200; content_type=%s; bytes=%d", avatarSourceURL(image), avatarContentType(image.ContentType), len(image.Data))
	if name := avatarSourceFile(image.SourceURL); name != "" {
		detail += "; file=" + name
	}
	if !image.ExpiresAt.IsZero() {
		detail += "; expires_at=" + image.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return detail
}

func gravatarMissingAttemptMessage(hash string) string {
	return fmt.Sprintf("GET %s -> 404; default=404; no Gravatar image", gravatarSourceURL(hash))
}

func gravatarSkippedAttemptMessage(email, reason string) string {
	return fmt.Sprintf("Skipped Gravatar lookup for %s: %s", strings.ToLower(strings.TrimSpace(email)), reason)
}

func gravatarErrorAttemptMessage(hash string, err error) string {
	return fmt.Sprintf("GET %s failed: %v", gravatarSourceURL(hash), err)
}

func libravatarMissingAttemptMessage(hash string) string {
	return fmt.Sprintf("GET %s -> 404; default=404; no Libravatar image", libravatarSourceURL(hash))
}

func libravatarSkippedAttemptMessage(email, reason string) string {
	return fmt.Sprintf("Skipped Libravatar lookup for %s: %s", strings.ToLower(strings.TrimSpace(email)), reason)
}

func libravatarErrorAttemptMessage(hash string, err error) string {
	return fmt.Sprintf("GET %s failed: %v", libravatarSourceURL(hash), err)
}

func bimiSkippedAttemptMessage(domain string) string {
	if domain == "" {
		return "Skipped BIMI lookup: sender email has no registrable domain"
	}
	return fmt.Sprintf("Skipped BIMI lookup for default._bimi.%s: public mailbox domain", domain)
}

func bimiMissingAttemptMessage(domain string) string {
	return fmt.Sprintf("TXT default._bimi.%s -> no usable BIMI logo URL", domain)
}

func bimiErrorAttemptMessage(domain string, err error) string {
	return fmt.Sprintf("BIMI lookup/fetch for default._bimi.%s failed: %v", domain, err)
}

func domainIconSkippedAttemptMessage(domain string) string {
	if domain == "" {
		return "Skipped domain icon lookup: sender email has no registrable domain"
	}
	return fmt.Sprintf("Skipped domain icon lookup for %s: public mailbox domain", domain)
}

func domainIconMissingAttemptMessage(domain string) string {
	return fmt.Sprintf("GET https://%s/favicon.ico -> no usable domain icon", domain)
}

func domainIconErrorAttemptMessage(domain string, err error) string {
	return fmt.Sprintf("Domain icon lookup/fetch for %s failed: %v", domain, err)
}

func reusedDomainIconAttemptMessage(email string, rec *storage.SenderAvatarRecord) string {
	domain := avatarresolver.EmailDomain(email)
	detail := fmt.Sprintf("Reused stored domain icon for %s from %s; content_type=%s", domain, rec.EmailHash, avatarContentType(rec.ContentType))
	if rec.StoragePath != "" {
		detail += "; storage_path=" + rec.StoragePath
	}
	if !rec.ExpiresAt.IsZero() {
		detail += "; expires_at=" + rec.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return detail
}

func avatarSourceURL(image avatarresolver.Image) string {
	if image.SourceURL != "" {
		return image.SourceURL
	}
	if image.Source == "gravatar" {
		return "https://www.gravatar.com/avatar/<hash>?s=96&d=404&r=pg"
	}
	if image.Source == "libravatar" {
		return "https://seccdn.libravatar.org/avatar/<hash>?s=96&d=404"
	}
	if image.Source == "domain_icon" {
		return "https://<domain>/favicon.ico"
	}
	return image.Source
}

func gravatarSourceURL(hash string) string {
	return fmt.Sprintf("https://www.gravatar.com/avatar/%s?s=96&d=404&r=pg", hash)
}

func libravatarSourceURL(hash string) string {
	return fmt.Sprintf("https://seccdn.libravatar.org/avatar/%s?s=96&d=404", hash)
}

func avatarContentType(contentType string) string {
	if contentType == "" {
		return "unknown"
	}
	return contentType
}

func avatarSourceFile(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	name := path.Base(parsed.Path)
	if name == "." || name == "/" {
		return ""
	}
	return name
}

func (h *Handler) persistFoundAvatar(ctx context.Context, hash, email string, image avatarresolver.Image, gravatarStatus, bimiStatus string) (avatarresolver.Image, bool, error) {
	expiresAt := image.ExpiresAt
	if expiresAt.IsZero() {
		expiresAt = time.Now().Add(avatarFoundTTL)
	}
	image.ExpiresAt = expiresAt
	storagePath, err := h.blobStore.StoreAvatar(hash, image.ContentType, image.Data)
	if err != nil {
		return avatarresolver.Image{}, false, err
	}
	if err := h.db.SaveSenderAvatarFound(ctx, hash, email, image.Source, image.ContentType, storagePath, nil, expiresAt, gravatarStatus, bimiStatus); err != nil {
		return avatarresolver.Image{}, false, err
	}
	if h.syncer != nil {
		h.publishAvatarUpdated(ctx, hash, email, expiresAt)
	}
	return image, true, nil
}

func (h *Handler) publishAvatarUpdated(ctx context.Context, hash, email string, expiresAt time.Time) {
	if h.avatarRouting != nil {
		h.publishUserAvatarUpdated(ctx, hash, email, expiresAt)
		return
	}
	userIDs, err := h.db.GetSenderAvatarUserIDs(ctx, email)
	if err != nil {
		log.Printf("avatar update %s: resolve visible users: %v", hash, err)
		return
	}
	if len(userIDs) == 0 {
		return
	}
	h.syncer.Events().Publish(mail.Event{
		Type:       mail.EventAvatarUpdated,
		UserIDs:    userIDs,
		AvatarHash: hash,
		AvatarURL:  storage.SenderAvatarURL(hash, expiresAt),
	})
}

func (h *Handler) handleAvatarStatus(w http.ResponseWriter, r *http.Request) {
	scope, err := h.adminWebmailScope(r.Context(), r.URL.Query().Get("user_id"))
	if errors.Is(err, errAdminWebmailScopeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_webmail_accounts"), http.StatusInternalServerError)
		return
	}
	status, err := h.avatarStatus(r.Context(), scope)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_get_avatar_status"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

func (h *Handler) handleAvatarImage(w http.ResponseWriter, r *http.Request) {
	hash := r.PathValue("hash")
	if !avatarresolver.IsGravatarHash(hash) {
		http.NotFound(w, r)
		return
	}
	var rec *storage.SenderAvatarRecord
	err := h.withUserDB(r.Context(), h.userID(r.Context()), func(db *storage.DB) error {
		var err error
		rec, err = db.GetSenderAvatarByHashForUser(r.Context(), hash, h.userID(r.Context()))
		return err
	})
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_avatar"), http.StatusInternalServerError)
		return
	}
	h.serveAvatarImage(w, r, rec)
}

func (h *Handler) handleAdminAvatarImage(w http.ResponseWriter, r *http.Request) {
	hash := r.PathValue("hash")
	if !avatarresolver.IsGravatarHash(hash) {
		http.NotFound(w, r)
		return
	}
	rec, err := h.db.GetSenderAvatarByHash(r.Context(), hash)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_avatar"), http.StatusInternalServerError)
		return
	}
	h.serveAvatarImage(w, r, rec)
}

// storedAvatarData returns the picture of a saved avatar, nothing if its file
// is empty or can't be read.
func (h *Handler) storedAvatarData(rec *storage.SenderAvatarRecord) []byte {
	if rec.StoragePath != "" && h.blobStore != nil {
		if data, err := h.blobStore.ReadAvatar(rec.StoragePath); err == nil {
			return data
		}
	}
	return rec.ImageData
}

func (h *Handler) serveAvatarImage(w http.ResponseWriter, r *http.Request, rec *storage.SenderAvatarRecord) {
	if rec == nil || rec.Status != "found" || (rec.ExpiresAtValid && time.Now().After(rec.ExpiresAt)) {
		http.NotFound(w, r)
		return
	}

	data := h.storedAvatarData(rec)
	if len(data) == 0 {
		http.NotFound(w, r)
		return
	}

	rawType := rec.ContentType
	if rawType == "" {
		rawType = "image/jpeg"
	}
	// Avatars stored before types were checked may carry whatever the
	// sender's server sent, so the type is checked again here.
	contentType, ok := avatarresolver.ImageContentType(rawType)
	if !ok {
		http.NotFound(w, r)
		return
	}
	etag := fmt.Sprintf(`"%s-%d-%d"`, rec.EmailHash, rec.ExpiresAt.Unix(), len(data))
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", avatarContentSecurityPolicy)
	w.Header().Set("Cache-Control", "private, max-age=604800, immutable")
	w.Header().Set("ETag", etag)
	if rec.ExpiresAtValid {
		w.Header().Set("Expires", rec.ExpiresAt.UTC().Format(http.TimeFormat))
	}
	_, _ = w.Write(data)
}

// handleProviderAvatarImage serves the photo of one of the person's contacts
// that is saved as a web address.
func (h *Handler) handleProviderAvatarImage(w http.ResponseWriter, r *http.Request) {
	if h.userStorage != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		stop := context.AfterFunc(h.userStorageContext, cancel)
		defer stop()
		r = r.WithContext(ctx)
	}
	photoURL := strings.TrimSpace(r.URL.Query().Get("url"))
	h.serveContactPhoto(w, r, photoURL, func() (bool, error) {
		return h.providerAvatarVisible(r.Context(), photoURL)
	})
}

// serveContactPhoto downloads a contact's photo and passes it on, so the
// server it is on sees Gofer instead of the reader. allowed says whether the
// reader may see that photo. It is asked again after the download, as the
// contact can change meanwhile.
func (h *Handler) serveContactPhoto(w http.ResponseWriter, r *http.Request, photoURL string, allowed func() (bool, error)) {
	parsed, err := url.Parse(photoURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.unsupported_provider_avatar"), http.StatusBadRequest)
		return
	}
	visible, err := allowed()
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_authorize_provider_avatar"), http.StatusInternalServerError)
		return
	}
	if !visible {
		http.NotFound(w, r)
		return
	}
	// Opening a contact's picture asks for the large version of the saved
	// photo; the saved address is what was checked above.
	if r.URL.Query().Get("size") == "large" {
		if large, ok := views.GoogleAvatarLargeURL(photoURL); ok {
			if parsed, err = url.Parse(large); err != nil {
				http.Error(w, i18n.T(r.Context(), "server.error.invalid_provider_avatar"), http.StatusBadRequest)
				return
			}
		}
	}
	parsed.RawQuery = encodeQueryLikeBrowser(parsed.RawQuery)

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, parsed.String(), nil)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_provider_avatar"), http.StatusBadRequest)
		return
	}
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/jpeg,image/gif,*/*;q=0.8")
	client := h.providerAvatarHTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second, Transport: netguard.ProxySourceTransport(netguard.NewHTTPTransport(privateTargetAllowed(h.db)), h.sharedDefaultProxy)}
	}
	// Lets the browser remember for a while that a photo can't be shown,
	// instead of asking again each time the contact is on screen. Not every
	// browser does.
	unavailable := func(key string, status int) {
		w.Header().Set("Cache-Control", "private, max-age=600")
		http.Error(w, i18n.T(r.Context(), key), status)
	}
	resp, err := client.Do(req)
	if err != nil {
		unavailable("server.error.failed_to_fetch_provider_avatar", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		unavailable("server.error.provider_avatar_unavailable", http.StatusBadGateway)
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, providerAvatarMaxBytes+1))
	if err != nil {
		unavailable("server.error.failed_to_read_provider_avatar", http.StatusBadGateway)
		return
	}
	if len(data) > providerAvatarMaxBytes {
		unavailable("server.error.provider_avatar_is_too_large", http.StatusRequestEntityTooLarge)
		return
	}
	if len(data) == 0 {
		http.NotFound(w, r)
		return
	}
	// Some servers name a photo's type wrong or not at all. Browsers show it
	// anyway, so then its content decides.
	contentType, ok := avatarresolver.ImageContentType(resp.Header.Get("Content-Type"))
	if !ok {
		contentType, ok = avatarresolver.ImageContentType(relayedContentType(data))
	}
	if !ok {
		unavailable("server.error.provider_avatar_is_not_a_supported_image", http.StatusUnsupportedMediaType)
		return
	}
	if visible, err := allowed(); err != nil || !visible {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", avatarContentSecurityPolicy)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	_, _ = w.Write(data)
}

func (h *Handler) handleAvatarWarmup(w http.ResponseWriter, r *http.Request) {
	cache := h
	if h.avatarWarmupOwner != nil {
		cache = h.avatarWarmupOwner
	}
	var req avatarWarmupRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_warmup_request"), http.StatusBadRequest)
		return
	}
	queued := 0
	skipped := 0
	invalid := 0
	duplicate := 0
	notDue := 0
	notQueued := 0
	forced := 0
	capped := 0
	seen := map[string]struct{}{}
	for _, email := range req.Emails {
		if queued+skipped >= avatarWarmupRequestLimit {
			break
		}
		email = strings.ToLower(strings.TrimSpace(email))
		hash := avatarresolver.GravatarHash(email)
		if hash == "" {
			skipped++
			invalid++
			continue
		}
		if _, ok := seen[hash]; ok {
			skipped++
			duplicate++
			continue
		}
		seen[hash] = struct{}{}
		visible, err := h.senderAvatarVisible(r.Context(), email)
		if err != nil {
			http.Error(w, i18n.T(r.Context(), "server.error.failed_to_authorize_avatar_warmup_candidates"), http.StatusInternalServerError)
			return
		}
		if !visible {
			skipped++
			notDue++
			continue
		}
		if h.userStorage != nil {
			if err := h.userStorage.RecordUserAvatarInterests(r.Context(), h.userID(r.Context()), []string{email}); err != nil {
				userAccountError(w, r, err)
				return
			}
		}
		candidate, ok, forceRetry, attemptCapped, err := cache.avatarWarmupCandidate(r.Context(), email, hash)
		if err != nil {
			http.Error(w, i18n.T(r.Context(), "server.error.failed_to_inspect_avatar_warmup_candidates"), http.StatusInternalServerError)
			return
		}
		if attemptCapped {
			skipped++
			capped++
			continue
		}
		if !ok {
			skipped++
			notDue++
			continue
		}
		if !cache.enqueueAvatarWarmup(candidate) {
			skipped++
			notQueued++
			continue
		}
		if forceRetry {
			forced++
		}
		queued++
	}
	log.Printf("avatar: warmup request emails=%d queued=%d skipped=%d invalid=%d duplicate=%d not_due=%d not_queued=%d forced=%d capped=%d", len(req.Emails), queued, skipped, invalid, duplicate, notDue, notQueued, forced, capped)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]int{"queued": queued, "skipped": skipped, "forced": forced, "capped": capped})
}

func (h *Handler) avatarWarmupCandidate(ctx context.Context, email, hash string) (storage.SenderAvatarCandidate, bool, bool, bool, error) {
	if err := h.db.UpsertSenderAvatarCandidate(ctx, email); err != nil {
		return storage.SenderAvatarCandidate{}, false, false, false, err
	}
	attempts, err := h.db.CountFailedSenderAvatarLookupsSince(ctx, hash, time.Now().Add(-avatarWarmupAttemptWindow))
	if err != nil {
		return storage.SenderAvatarCandidate{}, false, false, false, err
	}
	if attempts >= avatarWarmupAttemptLimit {
		return storage.SenderAvatarCandidate{}, false, false, true, nil
	}
	rec, err := h.db.GetSenderAvatarByHash(ctx, hash)
	if err != nil {
		return storage.SenderAvatarCandidate{}, false, false, false, err
	}
	if rec != nil && !senderAvatarRecordDue(*rec) {
		if rec.Status == "error" {
			// A sender on screen may be retried early after an error, unless
			// its lookups keep failing.
			lastWait, err := h.db.SenderAvatarLastRetryWait(ctx, hash)
			if err != nil {
				return storage.SenderAvatarCandidate{}, false, false, false, err
			}
			if lastWait < avatarForcedRetryMaxWait && h.allowAvatarWarmupForced(hash) {
				return storage.SenderAvatarCandidate{EmailHash: hash, Email: email}, true, true, false, nil
			}
		}
		return storage.SenderAvatarCandidate{}, false, false, false, nil
	}
	return storage.SenderAvatarCandidate{EmailHash: hash, Email: email}, true, false, false, nil
}

func (h *Handler) allowAvatarWarmupForced(hash string) bool {
	hash = strings.ToLower(strings.TrimSpace(hash))
	now := time.Now()
	h.avatarWarmupMu.Lock()
	defer h.avatarWarmupMu.Unlock()
	until, ok := h.avatarWarmupForced[hash]
	if ok && now.Before(until) {
		return false
	}
	if len(h.avatarWarmupForced) >= 1024 {
		var oldest string
		for key, expiry := range h.avatarWarmupForced {
			if oldest == "" || expiry.Before(h.avatarWarmupForced[oldest]) {
				oldest = key
			}
		}
		delete(h.avatarWarmupForced, oldest)
	}
	h.avatarWarmupForced[hash] = now.Add(avatarErrorRetryAfter)
	return true
}

func senderAvatarRecordDue(rec storage.SenderAvatarRecord) bool {
	now := time.Now()
	switch rec.Status {
	case "pending":
		return true
	case "found", "missing":
		return !rec.ExpiresAtValid || !now.Before(rec.ExpiresAt)
	case "error":
		return !rec.NextRetryAtValid || !now.Before(rec.NextRetryAt)
	default:
		return true
	}
}

func (h *Handler) enqueueAvatarWarmup(candidate storage.SenderAvatarCandidate) bool {
	return h.enqueueAvatarWarmupJob(avatarWarmupJob{candidate: candidate})
}

func (h *Handler) enqueueAvatarWarmupJob(job avatarWarmupJob) bool {
	candidate := job.candidate
	h.startAvatarWarmupWorkers(nil)
	h.avatarWarmupMu.Lock()
	if h.avatarClosed || h.avatarWorkerContext.Err() != nil {
		h.avatarWarmupMu.Unlock()
		return false
	}
	if _, ok := h.avatarWarmupQueued[candidate.EmailHash]; ok {
		h.avatarWarmupMu.Unlock()
		return false
	}
	h.avatarWarmupQueued[candidate.EmailHash] = struct{}{}

	select {
	case h.avatarWarmupQueue <- job:
		h.avatarWarmupMu.Unlock()
		log.Printf("avatar: warmup queued email=%s", candidate.Email)
		return true
	default:
		delete(h.avatarWarmupQueued, candidate.EmailHash)
		h.avatarWarmupMu.Unlock()
		return false
	}
}

// Avatars come from senders' servers. Opened on their own they must never run
// as a page of Gofer, so they are sandboxed and may load nothing.
const avatarContentSecurityPolicy = "default-src 'none'; script-src 'none'; object-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; sandbox"

func (h *Handler) handleAvatarAttempts(w http.ResponseWriter, r *http.Request) {
	scope, err := h.adminWebmailScope(r.Context(), r.URL.Query().Get("user_id"))
	if errors.Is(err, errAdminWebmailScopeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_webmail_accounts"), http.StatusInternalServerError)
		return
	}
	read, err := h.beginAdminAvatarRead(r.Context(), scope)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_read_avatar_visibility"), http.StatusInternalServerError)
		return
	}
	defer read.close()
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}
	offset := 0
	if raw := r.URL.Query().Get("offset"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			offset = n
		}
	}
	errorsOnly := r.URL.Query().Get("kind") == "errors"
	logs, total, err := h.db.GetSenderAvatarAttemptLogs(read.ctx, storage.SenderAvatarAttemptLogFilter{
		UserID:        scope.SelectedUserID,
		VisibleEmails: read.emails,
		ErrorsOnly:    errorsOnly,
		Query:         r.URL.Query().Get("q"),
		Provider:      r.URL.Query().Get("provider"),
		Status:        r.URL.Query().Get("status"),
		Limit:         limit,
		Offset:        offset,
	})
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_get_avatar_attempt_logs"), http.StatusInternalServerError)
		return
	}
	items := make([]models.AvatarAttemptLog, 0, len(logs))
	for _, entry := range logs {
		items = append(items, models.AvatarAttemptLog{
			Email:     entry.Email,
			Provider:  entry.Provider,
			Status:    entry.Status,
			Message:   entry.Message,
			CreatedAt: entry.CreatedAt,
		})
	}
	if err := read.validate(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.avatar_access_expired"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"items":       items,
		"total_count": total,
		"next_offset": offset + len(items),
		"has_more":    offset+len(items) < total,
	})
}

func (h *Handler) handleAvatarSenders(w http.ResponseWriter, r *http.Request) {
	scope, err := h.adminWebmailScope(r.Context(), r.URL.Query().Get("user_id"))
	if errors.Is(err, errAdminWebmailScopeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_webmail_accounts"), http.StatusInternalServerError)
		return
	}
	read, err := h.beginAdminAvatarRead(r.Context(), scope)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_read_avatar_visibility"), http.StatusInternalServerError)
		return
	}
	defer read.close()
	limit := 80
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	offset := 0
	if raw := r.URL.Query().Get("offset"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			offset = n
		}
	}
	rows, total, err := h.db.GetSenderAvatarRows(read.ctx, storage.SenderAvatarRowFilter{
		UserID:        scope.SelectedUserID,
		VisibleEmails: read.emails,
		Query:         r.URL.Query().Get("q"),
		Status:        r.URL.Query().Get("status"),
		Source:        r.URL.Query().Get("source"),
		Provider:      r.URL.Query().Get("provider"),
		ErrorsOnly:    r.URL.Query().Get("errors") == "true",
		Limit:         limit,
		Offset:        offset,
	})
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_get_avatar_senders"), http.StatusInternalServerError)
		return
	}
	providers, err := h.db.GetAvatarProviderNames(read.ctx)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_get_avatar_providers"), http.StatusInternalServerError)
		return
	}
	providers = orderedAvatarProviderNames(providers)
	emails := make([]string, 0, len(rows))
	for _, row := range rows {
		emails = append(emails, row.Email)
	}
	providerContactAvatars, err := h.adminProviderContactAvatars(read.ctx, scope, emails)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_get_provider_contact_avatars"), http.StatusInternalServerError)
		return
	}
	items := make([]models.AvatarSenderRow, 0, len(rows))
	for _, row := range rows {
		providerContactAvatarURL := providerContactAvatars[strings.ToLower(strings.TrimSpace(row.Email))]
		item := models.AvatarSenderRow{
			Email:     row.Email,
			EmailHash: row.EmailHash,
			InUse: models.AvatarInUse{
				Status: row.Status,
				Source: row.Source,
				Error:  row.Error,
			},
			Status:    row.Status,
			Source:    row.Source,
			Error:     row.Error,
			UpdatedAt: row.UpdatedAt,
		}
		if providerContactAvatarURL != "" {
			item.InUse.Status = "found"
			item.InUse.Source = "provider_contact"
			item.InUse.AvatarURL = h.adminContactPhotoURL(r, providerContactAvatarURL)
			item.AvatarURL = item.InUse.AvatarURL
		} else if row.Status == "found" && (row.StoragePath != "" || len(row.ImageData) > 0) {
			item.AvatarURL = adminSenderAvatarURL(diagnosticsAPIBase(r), row.EmailHash, row.ExpiresAt)
			item.InUse.AvatarURL = item.AvatarURL
		}
		if row.FetchedAtValid {
			item.FetchedAt = row.FetchedAt
			item.InUse.FetchedAt = row.FetchedAt
		}
		if row.ExpiresAtValid {
			item.ExpiresAt = row.ExpiresAt
			item.InUse.ExpiresAt = row.ExpiresAt
		}
		if row.NextRetryAtValid {
			item.NextRetryAt = row.NextRetryAt
			item.InUse.NextRetryAt = row.NextRetryAt
		}
		for _, provider := range row.Providers {
			state := models.AvatarProviderState{Provider: provider.Provider, Status: provider.Status, Message: provider.Message}
			if provider.Checked {
				state.CheckedAt = provider.CheckedAt
			}
			item.Providers = append(item.Providers, state)
		}
		items = append(items, item)
	}
	if err := read.validate(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.avatar_access_expired"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"items":       items,
		"providers":   providers,
		"total_count": total,
		"next_offset": offset + len(items),
		"has_more":    offset+len(items) < total,
	})
}

// adminSenderAvatarURL is where a sender's avatar is read from, under the
// diagnostics data the list came from (base).
func adminSenderAvatarURL(base, hash string, expiresAt time.Time) string {
	path := base + "/avatars/" + strings.ToLower(strings.TrimSpace(hash))
	if expiresAt.IsZero() {
		return path
	}
	return path + "?v=" + strconv.FormatInt(expiresAt.Unix(), 10)
}

// adminContactPhotoLink is what the signature of a link to a contact's photo
// names in place of a kind of message file.
const adminContactPhotoLink = "contact-photo"

// adminContactPhotoURL is where the diagnostics show a contact's photo from. A
// web address is downloaded by Gofer, as in the person's own pages. The link
// is signed for whoever reads the list, so it can't be used to have Gofer
// download any other address.
func (h *Handler) adminContactPhotoURL(r *http.Request, photoURL string) string {
	if views.ContactAvatarRenderURL(photoURL) == photoURL {
		return photoURL
	}
	user := auth.GetCurrentUser(r.Context())
	if user == nil || len(h.messageFileKey) == 0 {
		return ""
	}
	expires := messageFileLinkExpiry()
	return diagnosticsAPIBase(r) + "/avatars/contact-photo?" + url.Values{
		"url": {photoURL},
		"e":   {strconv.FormatInt(expires, 10)},
		"s":   {h.messageFileSignature(adminContactPhotoLink, user.ID, "", 0, photoURL, expires)},
	}.Encode()
}

// handleAdminContactPhoto serves a photo that adminContactPhotoURL signed for
// the same reader.
func (h *Handler) handleAdminContactPhoto(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	photoURL := query.Get("url")
	expires, err := strconv.ParseInt(query.Get("e"), 10, 64)
	user := auth.GetCurrentUser(r.Context())
	if err != nil || user == nil || len(h.messageFileKey) == 0 || time.Now().Unix() > expires ||
		!hmac.Equal([]byte(query.Get("s")), []byte(h.messageFileSignature(adminContactPhotoLink, user.ID, "", 0, photoURL, expires))) {
		http.NotFound(w, r)
		return
	}
	h.serveContactPhoto(w, r, photoURL, func() (bool, error) { return true, nil })
}

func (h *Handler) handleRecheckAvatarSender(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var validate func(context.Context) error
	deny := func(err error) {
		status := http.StatusServiceUnavailable
		if errors.Is(err, storage.ErrUserDiagnosticsAccess) {
			status = http.StatusForbidden
		}
		http.Error(w, i18n.T(r.Context(), "server.error.avatar_recheck_unavailable"), status)
	}
	if h.ownedMailbox != nil {
		var cancel context.CancelFunc
		ctx, cancel = h.ownedAdminDiagnosticContext(ctx)
		defer cancel()
		user := auth.GetCurrentUser(ctx)
		if user == nil {
			http.Error(w, i18n.T(r.Context(), "server.error.administrator_access_required"), http.StatusForbidden)
			return
		}
		actor := storage.DiagnosticsActor{ID: user.ID, AuthVersion: user.AuthVersion}
		routing := h.ownedMailbox.userStorage
		validate = func(ctx context.Context) error { return routing.ValidateDiagnosticsAdministrator(ctx, actor) }
		if err := validate(ctx); err != nil {
			deny(err)
			return
		}
	}
	hash := r.PathValue("hash")
	rec, err := h.db.GetSenderAvatarByHash(ctx, hash)
	if err != nil || rec == nil || rec.Email == "" {
		http.NotFound(w, r)
		return
	}
	if validate != nil {
		if err := validate(ctx); err != nil {
			deny(err)
			return
		}
	}
	if !h.enqueueAvatarWarmupJob(avatarWarmupJob{candidate: storage.SenderAvatarCandidate{EmailHash: rec.EmailHash, Email: rec.Email}, validate: validate}) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]bool{"started": false})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"started": true})
}

func (h *Handler) handleForceAvatarBackfill(w http.ResponseWriter, r *http.Request) {
	started := h.startAvatarBackfill(context.WithoutCancel(r.Context()), true, currentUsername(r.Context()))
	if r.Header.Get("Accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		if !started {
			w.WriteHeader(http.StatusConflict)
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"started": started})
		return
	}
	target := "/admin"
	if ownerDiagnosticsRequest(r) {
		target = views.OwnerAvatarDiagnosticsPath
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (h *Handler) handleCancelAvatarBackfill(w http.ResponseWriter, r *http.Request) {
	canceled := h.cancelAvatarBackfill()
	if r.Header.Get("Accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		if !canceled {
			w.WriteHeader(http.StatusConflict)
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"canceled": canceled})
		return
	}
	target := views.AdminAvatarsPath
	if ownerDiagnosticsRequest(r) {
		target = views.OwnerAvatarDiagnosticsPath
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (h *Handler) avatarStatus(ctx context.Context, scope models.AdminWebmailScope) (models.AvatarStatus, error) {
	read, err := h.beginAdminAvatarRead(ctx, scope)
	if err != nil {
		return models.AvatarStatus{}, err
	}
	defer read.close()
	ctx = read.ctx
	var stats storage.SenderAvatarStats
	if read.emails != nil {
		stats, err = h.db.GetSenderAvatarStatsForEmails(ctx, read.emails)
	} else if scope.SelectedUserID == "" {
		stats, err = h.db.GetSenderAvatarStats(ctx)
	} else {
		stats, err = h.db.GetSenderAvatarStatsForUser(ctx, scope.SelectedUserID)
	}
	if err != nil {
		return models.AvatarStatus{}, err
	}
	recent, _, err := h.db.GetSenderAvatarAttemptLogs(ctx, storage.SenderAvatarAttemptLogFilter{UserID: scope.SelectedUserID, VisibleEmails: read.emails, Limit: 50})
	if err != nil {
		return models.AvatarStatus{}, err
	}
	recentErrors, _, err := h.db.GetSenderAvatarAttemptLogs(ctx, storage.SenderAvatarAttemptLogFilter{UserID: scope.SelectedUserID, VisibleEmails: read.emails, ErrorsOnly: true, Limit: 50})
	if err != nil {
		return models.AvatarStatus{}, err
	}
	recentAttempts := make([]models.AvatarAttemptLog, 0, len(recent))
	for _, entry := range recent {
		recentAttempts = append(recentAttempts, models.AvatarAttemptLog{
			Email:     entry.Email,
			Provider:  entry.Provider,
			Status:    entry.Status,
			Message:   entry.Message,
			CreatedAt: entry.CreatedAt,
		})
	}
	recentErrorAttempts := make([]models.AvatarAttemptLog, 0, len(recentErrors))
	for _, entry := range recentErrors {
		recentErrorAttempts = append(recentErrorAttempts, models.AvatarAttemptLog{
			Email:     entry.Email,
			Provider:  entry.Provider,
			Status:    entry.Status,
			Message:   entry.Message,
			CreatedAt: entry.CreatedAt,
		})
	}
	if err := read.validate(); err != nil {
		return models.AvatarStatus{}, err
	}
	return models.AvatarStatus{
		Scope:    scope,
		Backfill: h.getAvatarBackfillState(),
		Cache: models.AvatarCacheStats{
			Total:           stats.Total,
			Pending:         stats.Pending,
			Found:           stats.Found,
			Missing:         stats.Missing,
			Error:           stats.Error,
			Due:             stats.Due,
			GravatarChecked: stats.GravatarChecked,
			GravatarFound:   stats.GravatarFound,
			GravatarMissing: stats.GravatarMissing,
			GravatarError:   stats.GravatarError,
			BIMIChecked:     stats.BIMIChecked,
			BIMIFound:       stats.BIMIFound,
			BIMIMissing:     stats.BIMIMissing,
			BIMIError:       stats.BIMIError,
			BIMISkipped:     stats.BIMISkipped,
			OtherFound:      stats.OtherFound,
			ProviderStats:   avatarProviderStats(stats.ProviderStats),
		},
		RecentAttempts: recentAttempts,
		RecentErrors:   recentErrorAttempts,
	}, nil
}

func avatarProviderStats(stats []storage.SenderAvatarProviderStats) []models.AvatarProviderStats {
	byProvider := make(map[string]models.AvatarProviderStats, len(stats))
	for _, stat := range stats {
		byProvider[stat.Provider] = models.AvatarProviderStats{
			Provider: stat.Provider,
			InUse:    stat.InUse,
			Checked:  stat.Checked,
			Found:    stat.Found,
			Missing:  stat.Missing,
			Skipped:  stat.Skipped,
			Error:    stat.Error,
		}
	}

	ordered := make([]models.AvatarProviderStats, 0, len(byProvider)+len(avatarProviderNames()))
	seen := map[string]struct{}{}
	for _, provider := range avatarProviderNames() {
		stat := byProvider[provider]
		stat.Provider = provider
		ordered = append(ordered, stat)
		seen[provider] = struct{}{}
	}
	for _, stat := range stats {
		if _, ok := seen[stat.Provider]; ok {
			continue
		}
		ordered = append(ordered, byProvider[stat.Provider])
		seen[stat.Provider] = struct{}{}
	}
	return ordered
}

func emptyAvatarProviderStats() []models.AvatarProviderStats {
	stats := make([]models.AvatarProviderStats, 0, len(avatarProviderNames()))
	for _, provider := range avatarProviderNames() {
		stats = append(stats, models.AvatarProviderStats{Provider: provider})
	}
	return stats
}

func addAvatarProviderOutcomes(stats []models.AvatarProviderStats, outcomes []avatarProviderOutcome) []models.AvatarProviderStats {
	byProvider := make(map[string]int, len(stats)+len(outcomes))
	ordered := make([]models.AvatarProviderStats, 0, len(stats)+len(outcomes))
	for _, stat := range stats {
		stat.Provider = strings.ToLower(strings.TrimSpace(stat.Provider))
		if stat.Provider == "" {
			stat.Provider = "unknown"
		}
		ordered = append(ordered, stat)
		byProvider[stat.Provider] = len(ordered) - 1
	}
	for _, outcome := range outcomes {
		provider := strings.ToLower(strings.TrimSpace(outcome.provider))
		if provider == "" {
			provider = "unknown"
		}
		index, ok := byProvider[provider]
		if !ok {
			ordered = append(ordered, models.AvatarProviderStats{Provider: provider})
			index = len(ordered) - 1
			byProvider[provider] = index
		}
		switch strings.ToLower(strings.TrimSpace(outcome.status)) {
		case "found":
			ordered[index].Checked++
			ordered[index].Found++
		case "missing":
			ordered[index].Checked++
			ordered[index].Missing++
		case "error":
			ordered[index].Checked++
			ordered[index].Error++
		case "skipped":
			ordered[index].Skipped++
		}
	}
	return ordered
}

func orderedAvatarProviderNames(extra []string) []string {
	ordered := []string{}
	seen := map[string]struct{}{}
	for _, provider := range avatarProviderNames() {
		ordered = append(ordered, provider)
		seen[provider] = struct{}{}
	}
	for _, provider := range extra {
		provider = strings.ToLower(strings.TrimSpace(provider))
		if provider == "" {
			continue
		}
		if _, ok := seen[provider]; ok {
			continue
		}
		ordered = append(ordered, provider)
		seen[provider] = struct{}{}
	}
	return ordered
}

func (h *Handler) setAvatarBackfillState(state models.AvatarBackfillState) {
	h.avatarBackfillMu.Lock()
	h.avatarBackfillState = state
	jobID := h.avatarBackfillJobID
	h.avatarBackfillMu.Unlock()
	h.publishAvatarBackfillState(state)
	switch {
	case state.InProgress:
		h.jobs.progress(jobID, state.Processed, state.Total)
	case state.Canceled:
		h.jobs.finish(jobID, models.AdminJobStopped, "")
	case state.Failed:
		h.jobs.finish(jobID, models.AdminJobFailed, state.LastError)
	default:
		h.jobs.finish(jobID, models.AdminJobDone, "")
	}
}

func (h *Handler) publishAvatarBackfillState(state models.AvatarBackfillState) {
	if h.syncer != nil {
		status := "idle"
		if state.InProgress {
			status = state.Mode
			if state.CancelRequested {
				status = "canceling"
			}
		}
		h.syncer.Events().Publish(mail.Event{
			Type:      mail.EventAvatarBackfill,
			AdminOnly: true,
			Status:    status,
			Current:   state.Processed,
			Total:     state.Total,
			Error:     state.LastError,
			Payload:   map[string]any{"backfill": state},
		})
	}
}

func (h *Handler) cancelAvatarBackfill() bool {
	h.avatarBackfillMu.Lock()
	if !h.avatarBackfillState.InProgress || h.avatarBackfillCancel == nil {
		h.avatarBackfillMu.Unlock()
		return false
	}
	h.avatarBackfillState.CancelRequested = true
	h.avatarBackfillCancel()
	state := h.avatarBackfillState
	jobID := h.avatarBackfillJobID
	h.avatarBackfillMu.Unlock()
	h.publishAvatarBackfillState(state)
	h.jobs.stopping(jobID)
	return true
}

func (h *Handler) clearAvatarBackfillCancel(runID int64) {
	h.avatarBackfillMu.Lock()
	if h.avatarBackfillRunID == runID {
		h.avatarBackfillCancel = nil
	}
	h.avatarBackfillMu.Unlock()
}

func (h *Handler) getAvatarBackfillState() models.AvatarBackfillState {
	h.avatarBackfillMu.RLock()
	defer h.avatarBackfillMu.RUnlock()
	state := h.avatarBackfillState
	if len(state.ProviderStats) == 0 {
		state.ProviderStats = emptyAvatarProviderStats()
	}
	return state
}
