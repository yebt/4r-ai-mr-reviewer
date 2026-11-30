// Package httpapi exposes the backend over a JSON HTTP API. It is the contract
// every client (TUI, SPA, Telegram bot) consumes.
package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/webcloster-dev/ai-reviewer/internal/adapters/openrouter"
	"github.com/webcloster-dev/ai-reviewer/internal/app/accounts"
	"github.com/webcloster-dev/ai-reviewer/internal/app/bot"
	apphumanize "github.com/webcloster-dev/ai-reviewer/internal/app/humanize"
	"github.com/webcloster-dev/ai-reviewer/internal/app/mergerequests"
	"github.com/webcloster-dev/ai-reviewer/internal/app/notifications"
	"github.com/webcloster-dev/ai-reviewer/internal/app/profiles"
	"github.com/webcloster-dev/ai-reviewer/internal/app/providers"
	"github.com/webcloster-dev/ai-reviewer/internal/app/repos"
	"github.com/webcloster-dev/ai-reviewer/internal/app/reviews"
	"github.com/webcloster-dev/ai-reviewer/internal/app/routines"
	apptelegram "github.com/webcloster-dev/ai-reviewer/internal/app/telegram"
	appvault "github.com/webcloster-dev/ai-reviewer/internal/app/vault"
	"github.com/webcloster-dev/ai-reviewer/internal/auth"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/account"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/job"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/notification"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/profile"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/provider"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/repo"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/review"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/routine"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/secret"
	tgdomain "github.com/webcloster-dev/ai-reviewer/internal/domain/telegram"
	"github.com/webcloster-dev/ai-reviewer/internal/review/skills"
)

// Server holds the application services the handlers call.
type Server struct {
	accounts      *accounts.Service
	providers     *providers.Service
	profiles      *profiles.Service
	repos         *repos.Service
	reviews       *reviews.Service
	routines      *routines.Service
	mergeRequests *mergerequests.Service
	humanize      *apphumanize.Service
	telegram      *apptelegram.Service
	notifications *notifications.Service
	skills        skills.Set
	// openrouter serves the OpenRouter model catalog for the provider form's
	// model browser. Always non-nil after NewServer (a cached client with a TTL);
	// tests may replace it with a stub.
	openrouter openRouterLister

	// bot dispatches interactive Telegram webhook updates; nil disables dispatch.
	bot *bot.Service
	// telegramWebhookSecret gates the webhook. Empty keeps the receiver dormant.
	telegramWebhookSecret string
	// auth gates the API with password + signed-cookie sessions. A disabled
	// Manager (empty password) lets every route through. Always non-nil after
	// NewServer: a nil argument is replaced with a disabled manager.
	auth *auth.Manager
	// trustProxy controls whether client-supplied X-Forwarded-* headers are
	// trusted (the cookie Secure decision and login-rate-limit IP).
	trustProxy bool
	// loginLimiter throttles POST /auth/login per client IP.
	loginLimiter *rateLimiter
	// vault manages the master key at runtime (status + change password / re-key).
	// nil disables the /vault endpoints (e.g. in tests that do not wire it).
	vault *appvault.Service
}

// NewServer wires a Server. A nil authMgr is treated as auth-disabled (replaced
// with a disabled Manager) so handlers never have to nil-check s.auth. A nil vlt
// disables the /vault endpoints.
func NewServer(a *accounts.Service, p *providers.Service, pr *profiles.Service, r *repos.Service, rv *reviews.Service, rt *routines.Service, mr *mergerequests.Service, hz *apphumanize.Service, tg *apptelegram.Service, nt *notifications.Service, sk skills.Set, bt *bot.Service, telegramWebhookSecret string, authMgr *auth.Manager, trustProxy bool, vlt *appvault.Service) *Server {
	if authMgr == nil {
		authMgr = auth.NewManager("", defaultSessionLifetime)
	}
	return &Server{accounts: a, providers: p, profiles: pr, repos: r, reviews: rv, routines: rt, mergeRequests: mr, humanize: hz, telegram: tg, notifications: nt, skills: sk, openrouter: openrouter.NewCachedClient(openRouterCacheTTL), bot: bt, telegramWebhookSecret: telegramWebhookSecret, auth: authMgr, trustProxy: trustProxy, loginLimiter: newRateLimiter(maxLoginAttempts, loginWindow), vault: vlt}
}

// Routes returns the HTTP handler with every endpoint registered.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	mux.HandleFunc("GET /skills", s.getSkills)

	mux.HandleFunc("POST /accounts", s.createAccount)
	mux.HandleFunc("GET /accounts", s.listAccounts)
	mux.HandleFunc("GET /accounts/{id}/projects", s.searchAccountProjects)
	mux.HandleFunc("PATCH /accounts/{id}", s.updateAccount)
	mux.HandleFunc("DELETE /accounts/{id}", s.deleteAccount)

	mux.HandleFunc("GET /openrouter/models", s.listOpenRouterModels)

	mux.HandleFunc("POST /providers", s.createProvider)
	mux.HandleFunc("POST /providers/test", s.testProvider)
	mux.HandleFunc("GET /providers", s.listProviders)
	mux.HandleFunc("PATCH /providers/{id}", s.updateProvider)
	mux.HandleFunc("POST /providers/{id}/default", s.setDefaultProvider)
	mux.HandleFunc("DELETE /providers/{id}", s.deleteProvider)

	mux.HandleFunc("POST /telegram", s.createTelegram)
	mux.HandleFunc("POST /telegram/resolve", s.resolveTelegram)
	mux.HandleFunc("GET /telegram", s.listTelegram)
	mux.HandleFunc("PUT /telegram/{id}", s.updateTelegram)
	mux.HandleFunc("POST /telegram/{id}/duplicate", s.duplicateTelegram)
	mux.HandleFunc("DELETE /telegram/{id}", s.deleteTelegram)
	mux.HandleFunc("POST /telegram/{id}/default", s.setDefaultTelegram)
	mux.HandleFunc("POST /telegram/{id}/bot", s.setBotTelegram)
	mux.HandleFunc("POST /telegram/{id}/test", s.testTelegram)
	mux.HandleFunc("POST /telegram/webhook", s.telegramWebhook)

	// Per-repo GitLab webhook (self-secured by the repo's secret token). The
	// path carries the repo id, so the auth middleware exempts it by prefix.
	mux.HandleFunc("POST /webhooks/gitlab/{id}", s.gitlabWebhook)

	mux.HandleFunc("GET /notifications/events", s.listNotificationEvents)
	mux.HandleFunc("GET /notifications/rules", s.listNotificationRules)
	mux.HandleFunc("POST /notifications/rules", s.createNotificationRule)
	mux.HandleFunc("PATCH /notifications/rules/{id}", s.patchNotificationRule)
	mux.HandleFunc("DELETE /notifications/rules/{id}", s.deleteNotificationRule)

	mux.HandleFunc("POST /profiles", s.createProfile)
	mux.HandleFunc("GET /profiles", s.listProfiles)
	mux.HandleFunc("GET /profiles/{id}", s.getProfile)
	mux.HandleFunc("PATCH /profiles/{id}", s.updateProfile)
	mux.HandleFunc("DELETE /profiles/{id}", s.deleteProfile)
	mux.HandleFunc("POST /profiles/{id}/redistill", s.redistillProfile)

	mux.HandleFunc("POST /repos", s.createRepo)
	mux.HandleFunc("GET /repos", s.listRepos)
	mux.HandleFunc("PATCH /repos/{id}/assign", s.assignRepo)
	mux.HandleFunc("PATCH /repos/{id}/webhook", s.setRepoWebhook)
	mux.HandleFunc("POST /repos/{id}/webhook/rotate", s.rotateRepoWebhookSecret)
	mux.HandleFunc("PATCH /repos/{id}/flow", s.setRepoFlow)
	mux.HandleFunc("DELETE /repos/{id}", s.deleteRepo)
	mux.HandleFunc("GET /repos/{id}/merge-requests", s.listMergeRequests)
	mux.HandleFunc("POST /repos/{id}/merge-requests/generate", s.generateMergeRequest)
	mux.HandleFunc("POST /repos/{id}/merge-requests", s.createMergeRequest)
	mux.HandleFunc("GET /repos/{id}/preflight", s.repoPreflight)
	mux.HandleFunc("GET /repos/{id}/reviews", s.listReviews)
	mux.HandleFunc("POST /repos/{id}/routines/approve-and-tag", s.createApproveAndTagRoutine)
	mux.HandleFunc("POST /repos/{id}/routines/release", s.createReleaseRoutine)
	mux.HandleFunc("POST /repos/{id}/routines/release-main", s.createMainReleaseRoutine)
	mux.HandleFunc("GET /repos/{id}/routines", s.listRoutines)
	mux.HandleFunc("GET /repos/{id}/routines/preview-tag", s.previewRoutineTag)
	mux.HandleFunc("GET /repos/{id}/branches", s.listRepoBranches)
	mux.HandleFunc("GET /routines", s.listRecentRoutines)
	mux.HandleFunc("GET /routines/{id}", s.getRoutine)
	mux.HandleFunc("DELETE /routines/{id}", s.deleteRoutine)
	mux.HandleFunc("POST /routines/{id}/archive", s.archiveRoutine)
	mux.HandleFunc("POST /routines/{id}/unarchive", s.unarchiveRoutine)
	mux.HandleFunc("POST /routines/{id}/resume", s.resumeRoutine)
	mux.HandleFunc("POST /routines/{id}/skip", s.skipRoutine)
	mux.HandleFunc("POST /routines/{id}/confirm", s.confirmRoutine)
	mux.HandleFunc("POST /routines/{id}/cancel", s.cancelRoutine)

	mux.HandleFunc("POST /auth/login", s.authLogin)
	mux.HandleFunc("POST /auth/logout", s.authLogout)
	mux.HandleFunc("GET /auth/status", s.authStatus)

	mux.HandleFunc("GET /vault/status", s.vaultStatus)
	mux.HandleFunc("POST /vault/password", s.changeVaultSecret)

	mux.HandleFunc("POST /reviews", s.createReview)
	mux.HandleFunc("GET /reviews", s.listRecentReviews)
	mux.HandleFunc("GET /reviews/{id}", s.getReview)
	mux.HandleFunc("DELETE /reviews/{id}", s.deleteReview)
	mux.HandleFunc("POST /reviews/{id}/retry", s.retryReview)
	mux.HandleFunc("POST /reviews/{id}/approve", s.approveReview)
	mux.HandleFunc("POST /reviews/{id}/publish", s.publishReview)
	mux.HandleFunc("POST /reviews/{id}/cancel", s.cancelReview)
	mux.HandleFunc("POST /reviews/{id}/archive", s.archiveReview)
	mux.HandleFunc("POST /reviews/{id}/unarchive", s.unarchiveReview)
	mux.HandleFunc("POST /reviews/{id}/humanize", s.humanizeReview)
	mux.HandleFunc("GET /reviews/{id}/humanizations", s.getHumanizations)

	// Wrap every route with the session gate. When auth is disabled the gate is
	// a pass-through; when enabled it enforces a valid cookie except on the
	// exempt paths (auth endpoints, health, the self-secured Telegram webhook).
	return s.requireAuth(mux)
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr maps not-found sentinels to 404 and everything else to fallback.
//
// Client-error statuses (4xx) return the error message, which for this codebase
// is app-authored validation text safe to show. Server errors (5xx) wrap internal
// or upstream detail — DB operation names, provider/GitLab response bodies,
// filesystem paths — so those are logged server-side and the client gets only a
// generic status message.
func writeErr(w http.ResponseWriter, err error, fallback int) {
	status := fallback
	if isNotFound(err) {
		status = http.StatusNotFound
	}
	msg := err.Error()
	if status >= 500 {
		log.Printf("http %d: %v", status, err)
		msg = http.StatusText(status)
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

func isNotFound(err error) bool {
	return errors.Is(err, account.ErrNotFound) ||
		errors.Is(err, provider.ErrNotFound) ||
		errors.Is(err, profile.ErrNotFound) ||
		errors.Is(err, repo.ErrNotFound) ||
		errors.Is(err, review.ErrNotFound) ||
		errors.Is(err, routine.ErrRunNotFound) ||
		errors.Is(err, job.ErrNotFound) ||
		errors.Is(err, secret.ErrNotFound) ||
		errors.Is(err, tgdomain.ErrNotFound) ||
		errors.Is(err, notification.ErrNotFound)
}

// decode reads a JSON body into dst, rejecting empty or malformed input.
func decode(r *http.Request, dst any) error {
	if r.Body == nil {
		return errors.New("empty request body")
	}
	err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(dst)
	if errors.Is(err, io.EOF) {
		return errors.New("empty request body")
	}
	return err
}
