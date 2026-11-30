package reviews

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/webcloster-dev/ai-reviewer/internal/adapters/crypto"
	"github.com/webcloster-dev/ai-reviewer/internal/adapters/sqlite"
	"github.com/webcloster-dev/ai-reviewer/internal/app/accounts"
	"github.com/webcloster-dev/ai-reviewer/internal/app/providers"
	appRepos "github.com/webcloster-dev/ai-reviewer/internal/app/repos"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/notification"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/provider"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/repo"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/review"
	"github.com/webcloster-dev/ai-reviewer/internal/jobs"
	"github.com/webcloster-dev/ai-reviewer/internal/review/engine"
	"github.com/webcloster-dev/ai-reviewer/internal/review/skills"
)

// gitlabStub serves canned MR changes.
func gitlabStub(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/changes") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"iid":           7,
			"title":         "Add login",
			"source_branch": "feat",
			"changes": []map[string]any{
				{"old_path": "a.go", "new_path": "a.go", "diff": "@@ -1 +1 @@\n-old\n+new"},
			},
		})
	}))
}

// aiStub serves a canned OpenAI-compatible completion carrying a JSON review.
func aiStub(t *testing.T, reviewJSON string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "m",
			"choices": []map[string]any{{"message": map[string]any{"content": reviewJSON}}},
			"usage":   map[string]any{"prompt_tokens": 50, "completion_tokens": 20},
		})
	}))
}

// aiStubWithReasoning serves a canned OpenAI-compatible completion that also
// carries a reasoning field, so a test can observe whether the service persists
// it depending on the reasoning budget.
func aiStubWithReasoning(t *testing.T, reviewJSON, reasoning string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "m",
			"choices": []map[string]any{{"message": map[string]any{"content": reviewJSON, "reasoning": reasoning}}},
			"usage":   map[string]any{"prompt_tokens": 50, "completion_tokens": 20},
		})
	}))
}

// runReviewWithBudget drives one multi-pass review to completion with the given
// reasoning budget against a provider that always returns "because X" reasoning,
// and returns the persisted review.
func runReviewWithBudget(t *testing.T, budget int) review.Review {
	t.Helper()
	ctx := context.Background()

	gl := gitlabStub(t)
	t.Cleanup(gl.Close)
	aiSrv := aiStubWithReasoning(t, `{"findings":[]}`, "because X")
	t.Cleanup(aiSrv.Close)

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)
	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	repoSvc := appRepos.NewService(sqlite.NewRepoStore(db), sqlite.NewAccountRepo(db), sqlite.NewProviderRepo(db))
	reviewStore := sqlite.NewReviewStore(db)

	acc, _ := accountSvc.Add(ctx, "acc", gl.URL, "token")
	prov, _ := providerSvc.Add(ctx, providers.AddInput{Name: "p", Kind: provider.KindOpenAICompat, BaseURL: aiSrv.URL, Model: "m", APIKey: "k"})
	rp, _ := repoSvc.Add(ctx, appRepos.AddInput{Name: "web", URL: "https://gitlab.test/group/project", AccountID: acc.ID, ProviderID: prov.ID})

	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.NewMultiPass(set), budget)
	runner := jobs.NewRunner(sqlite.NewJobStore(db), svc.Handle, jobs.WithLogger(log.New(io.Discard, "", 0)))
	svc.AttachRunner(runner)

	rv, err := svc.Create(ctx, rp.ID, 7, review.ModeFast, "", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	runner.Drain(ctx)

	got, err := reviewStore.Get(ctx, rv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != review.StatusDone {
		t.Fatalf("status = %s (err=%q), want done", got.Status, got.Error)
	}
	return got
}

// TestReasoningBudgetGatesCapture asserts AIR_REASONING_BUDGET=0 fully disables
// reasoning persistence even when the provider returns reasoning fields, while a
// positive budget captures and persists reasoning per 4R phase.
func TestReasoningBudgetGatesCapture(t *testing.T) {
	t.Run("disabled with budget 0", func(t *testing.T) {
		got := runReviewWithBudget(t, 0)
		if len(got.Reasonings) != 0 {
			t.Fatalf("reasonings = %d, want 0 when the budget disables capture", len(got.Reasonings))
		}
	})

	t.Run("captured per phase with budget > 0", func(t *testing.T) {
		got := runReviewWithBudget(t, 2048)
		// One reasoning row per 4R lens.
		if len(got.Reasonings) != 4 {
			t.Fatalf("reasonings = %d, want 4 (one per 4R phase)", len(got.Reasonings))
		}
		for _, r := range got.Reasonings {
			if r.Content != "because X" {
				t.Fatalf("reasoning content = %q, want %q", r.Content, "because X")
			}
		}
	})
}

// TestTriggerFromWebhook asserts the webhook trigger creates a review the first
// time and then skips (created=false, no new review) while one is already active
// for the same MR, guarding against a review storm on repeated deliveries.
func TestTriggerFromWebhook(t *testing.T) {
	ctx := context.Background()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)
	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	repoSvc := appRepos.NewService(sqlite.NewRepoStore(db), sqlite.NewAccountRepo(db), sqlite.NewProviderRepo(db))
	reviewStore := sqlite.NewReviewStore(db)

	acc, _ := accountSvc.Add(ctx, "acc", "https://gitlab.test", "token")
	prov, _ := providerSvc.Add(ctx, providers.AddInput{Name: "p", Kind: provider.KindOpenAICompat, BaseURL: "https://ai.test", Model: "m", APIKey: "k"})
	rp, _ := repoSvc.Add(ctx, appRepos.AddInput{Name: "web", URL: "https://gitlab.test/group/project", AccountID: acc.ID, ProviderID: prov.ID})

	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.New(set), 0)
	// Never drained: the created review stays pending, so the second trigger sees
	// it as active. A no-op runner is enough to satisfy Create's Enqueue.
	runner := jobs.NewRunner(sqlite.NewJobStore(db), svc.Handle, jobs.WithLogger(log.New(io.Discard, "", 0)))
	svc.AttachRunner(runner)

	// First trigger creates a review.
	rv, created, err := svc.TriggerFromWebhook(ctx, rp.ID, 7)
	if err != nil {
		t.Fatalf("TriggerFromWebhook: %v", err)
	}
	if !created || rv.ID == "" {
		t.Fatalf("first trigger = (created=%v, id=%q), want a created review", created, rv.ID)
	}
	if rv.Status != review.StatusPending {
		t.Fatalf("created review status = %s, want pending", rv.Status)
	}

	// Second trigger while the first is still pending is skipped, no new review.
	_, created2, err := svc.TriggerFromWebhook(ctx, rp.ID, 7)
	if err != nil {
		t.Fatalf("TriggerFromWebhook (2nd): %v", err)
	}
	if created2 {
		t.Fatal("second trigger created a duplicate review; want it skipped")
	}
	list, _ := reviewStore.ListByRepo(ctx, rp.ID)
	if len(list) != 1 {
		t.Fatalf("reviews for repo = %d, want 1 (no duplicate)", len(list))
	}

	// A different MR still gets its own review.
	_, created3, err := svc.TriggerFromWebhook(ctx, rp.ID, 8)
	if err != nil {
		t.Fatalf("TriggerFromWebhook (MR 8): %v", err)
	}
	if !created3 {
		t.Fatal("trigger for a different MR should create a review")
	}
}

// TestTriggerFromWebhookRequireConfirmation asserts that when the repo requires
// manual confirmation, a webhook trigger creates a HELD (awaiting_approval)
// review and does NOT enqueue any job; Approve then promotes it to pending and
// enqueues it so it runs; and Approve on a non-held review is ErrNotApprovable.
func TestTriggerFromWebhookRequireConfirmation(t *testing.T) {
	ctx := context.Background()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)
	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	repoSvc := appRepos.NewService(sqlite.NewRepoStore(db), sqlite.NewAccountRepo(db), sqlite.NewProviderRepo(db))
	reviewStore := sqlite.NewReviewStore(db)
	jobStore := sqlite.NewJobStore(db)

	acc, _ := accountSvc.Add(ctx, "acc", "https://gitlab.test", "token")
	prov, _ := providerSvc.Add(ctx, providers.AddInput{Name: "p", Kind: provider.KindOpenAICompat, BaseURL: "https://ai.test", Model: "m", APIKey: "k"})
	rp, _ := repoSvc.Add(ctx, appRepos.AddInput{Name: "web", URL: "https://gitlab.test/group/project", AccountID: acc.ID, ProviderID: prov.ID})
	// Turn the confirmation gate on.
	if _, err := repoSvc.SetWebhook(ctx, rp.ID, true, true); err != nil {
		t.Fatalf("SetWebhook: %v", err)
	}

	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.New(set), 0)
	runner := jobs.NewRunner(jobStore, svc.Handle, jobs.WithLogger(log.New(io.Discard, "", 0)))
	svc.AttachRunner(runner)

	rv, created, err := svc.TriggerFromWebhook(ctx, rp.ID, 7)
	if err != nil {
		t.Fatalf("TriggerFromWebhook: %v", err)
	}
	if !created || rv.ID == "" {
		t.Fatalf("trigger = (created=%v, id=%q), want a created review", created, rv.ID)
	}
	if rv.Status != review.StatusAwaitingApproval {
		t.Fatalf("held review status = %s, want awaiting_approval", rv.Status)
	}
	// No job must have been enqueued for a held review.
	if _, ok, err := jobStore.Claim(ctx); err != nil || ok {
		t.Fatalf("a held review must not enqueue a job (claimed=%v, err=%v)", ok, err)
	}

	// Approving promotes it to pending and enqueues it.
	approved, err := svc.Approve(ctx, rv.ID)
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if approved.Status != review.StatusPending {
		t.Fatalf("approved status = %s, want pending", approved.Status)
	}
	got, err := reviewStore.Get(ctx, rv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != review.StatusPending {
		t.Fatalf("persisted status = %s, want pending after approve", got.Status)
	}
	if _, ok, err := jobStore.Claim(ctx); err != nil || !ok {
		t.Fatalf("Approve must enqueue a job (claimed=%v, err=%v)", ok, err)
	}

	// Approving a review that is not awaiting approval is ErrNotApprovable.
	if _, err := svc.Approve(ctx, rv.ID); !errors.Is(err, ErrNotApprovable) {
		t.Fatalf("Approve on non-held review = %v, want ErrNotApprovable", err)
	}
}

// TestTriggerFromWebhookAutoRuns asserts that without the confirmation gate a
// webhook trigger creates a pending review and enqueues it as before.
func TestTriggerFromWebhookAutoRuns(t *testing.T) {
	ctx := context.Background()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)
	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	repoSvc := appRepos.NewService(sqlite.NewRepoStore(db), sqlite.NewAccountRepo(db), sqlite.NewProviderRepo(db))
	reviewStore := sqlite.NewReviewStore(db)
	jobStore := sqlite.NewJobStore(db)

	acc, _ := accountSvc.Add(ctx, "acc", "https://gitlab.test", "token")
	prov, _ := providerSvc.Add(ctx, providers.AddInput{Name: "p", Kind: provider.KindOpenAICompat, BaseURL: "https://ai.test", Model: "m", APIKey: "k"})
	rp, _ := repoSvc.Add(ctx, appRepos.AddInput{Name: "web", URL: "https://gitlab.test/group/project", AccountID: acc.ID, ProviderID: prov.ID})

	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.New(set), 0)
	runner := jobs.NewRunner(jobStore, svc.Handle, jobs.WithLogger(log.New(io.Discard, "", 0)))
	svc.AttachRunner(runner)

	rv, created, err := svc.TriggerFromWebhook(ctx, rp.ID, 7)
	if err != nil {
		t.Fatalf("TriggerFromWebhook: %v", err)
	}
	if !created || rv.Status != review.StatusPending {
		t.Fatalf("trigger = (created=%v, status=%s), want (true, pending)", created, rv.Status)
	}
	if _, ok, err := jobStore.Claim(ctx); err != nil || !ok {
		t.Fatalf("auto-run trigger must enqueue a job (claimed=%v, err=%v)", ok, err)
	}
}

// TestTriggerFromWebhookUnknownRepo asserts the trigger surfaces the not-found
// error for an unknown repo (Create validates the repo exists).
func TestTriggerFromWebhookUnknownRepo(t *testing.T) {
	ctx := context.Background()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)
	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	reviewStore := sqlite.NewReviewStore(db)
	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.New(set), 0)
	runner := jobs.NewRunner(sqlite.NewJobStore(db), svc.Handle, jobs.WithLogger(log.New(io.Discard, "", 0)))
	svc.AttachRunner(runner)

	if _, _, err := svc.TriggerFromWebhook(ctx, "nope", 7); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("TriggerFromWebhook unknown repo = %v, want repo.ErrNotFound", err)
	}
}

func TestReviewEndToEnd(t *testing.T) {
	ctx := context.Background()

	gl := gitlabStub(t)
	defer gl.Close()
	reviewJSON := `{"summary":"one blocker","findings":[{"dimension":"risk","severity":"high","file":"a.go","line":3,"issue":"hardcoded secret","why":"leak","fix":"use env","blocking":true}]}`
	aiSrv := aiStub(t, reviewJSON)
	defer aiSrv.Close()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)

	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	repoSvc := appRepos.NewService(sqlite.NewRepoStore(db), sqlite.NewAccountRepo(db), sqlite.NewProviderRepo(db))
	reviewStore := sqlite.NewReviewStore(db)

	acc, err := accountSvc.Add(ctx, "acc", gl.URL, "token")
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	prov, err := providerSvc.Add(ctx, providers.AddInput{
		Name: "p", Kind: provider.KindOpenAICompat, BaseURL: aiSrv.URL, Model: "m", APIKey: "k",
	})
	if err != nil {
		t.Fatalf("add provider: %v", err)
	}
	rp, err := repoSvc.Add(ctx, appRepos.AddInput{
		Name: "web", URL: "https://gitlab.test/group/project", AccountID: acc.ID, ProviderID: prov.ID,
	})
	if err != nil {
		t.Fatalf("add repo: %v", err)
	}

	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.New(set), 0)
	runner := jobs.NewRunner(sqlite.NewJobStore(db), svc.Handle, jobs.WithLogger(log.New(io.Discard, "", 0)))
	svc.AttachRunner(runner)

	rv, err := svc.Create(ctx, rp.ID, 7, review.ModeFast, "", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Drain claims the enqueued job and runs the handler synchronously.
	runner.Drain(ctx)

	got, err := reviewStore.Get(ctx, rv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != review.StatusDone {
		t.Fatalf("status = %s (err=%q), want done", got.Status, got.Error)
	}
	if got.Recommendation != review.RequestChanges {
		t.Fatalf("recommendation = %s, want request_changes", got.Recommendation)
	}
	if len(got.Findings) != 1 || got.Findings[0].File != "a.go" || !got.Findings[0].Blocking {
		t.Fatalf("findings not persisted correctly: %+v", got.Findings)
	}
	if got.InputTokens != 50 || got.OutputTokens != 20 {
		t.Fatalf("tokens = %d/%d, want 50/20", got.InputTokens, got.OutputTokens)
	}
}

// TestCancelPendingBeforeRun cancels a pending review, then runs the handler
// directly: the fast path must mark it cancelled and return nil (no retry),
// without ever reaching the engine.
func TestCancelPendingBeforeRun(t *testing.T) {
	ctx := context.Background()

	gl := gitlabStub(t)
	defer gl.Close()
	aiSrv := aiStub(t, `{"findings":[]}`)
	defer aiSrv.Close()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)
	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	repoSvc := appRepos.NewService(sqlite.NewRepoStore(db), sqlite.NewAccountRepo(db), sqlite.NewProviderRepo(db))
	reviewStore := sqlite.NewReviewStore(db)

	acc, _ := accountSvc.Add(ctx, "acc", gl.URL, "token")
	prov, _ := providerSvc.Add(ctx, providers.AddInput{Name: "p", Kind: provider.KindOpenAICompat, BaseURL: aiSrv.URL, Model: "m", APIKey: "k"})
	rp, _ := repoSvc.Add(ctx, appRepos.AddInput{Name: "web", URL: "https://gitlab.test/group/project", AccountID: acc.ID, ProviderID: prov.ID})

	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.NewMultiPass(set), 0)
	runner := jobs.NewRunner(sqlite.NewJobStore(db), svc.Handle, jobs.WithLogger(log.New(io.Discard, "", 0)))
	svc.AttachRunner(runner)

	rv, err := svc.Create(ctx, rp.ID, 7, review.ModeFast, "", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := svc.Cancel(ctx, rv.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if err := svc.Handle(ctx, rv.ID); err != nil {
		t.Fatalf("Handle after cancel = %v, want nil (no retry)", err)
	}

	got, err := reviewStore.Get(ctx, rv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != review.StatusCancelled {
		t.Fatalf("status = %s, want cancelled", got.Status)
	}
	if got.Phase != "" {
		t.Fatalf("phase = %q, want empty", got.Phase)
	}
}

// TestCancelTerminalRejected asserts Cancel refuses a review already in a
// terminal state.
func TestCancelTerminalRejected(t *testing.T) {
	ctx := context.Background()

	gl := gitlabStub(t)
	defer gl.Close()
	aiSrv := aiStub(t, `{"findings":[]}`)
	defer aiSrv.Close()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)
	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	repoSvc := appRepos.NewService(sqlite.NewRepoStore(db), sqlite.NewAccountRepo(db), sqlite.NewProviderRepo(db))
	reviewStore := sqlite.NewReviewStore(db)

	acc, _ := accountSvc.Add(ctx, "acc", gl.URL, "token")
	prov, _ := providerSvc.Add(ctx, providers.AddInput{Name: "p", Kind: provider.KindOpenAICompat, BaseURL: aiSrv.URL, Model: "m", APIKey: "k"})
	rp, _ := repoSvc.Add(ctx, appRepos.AddInput{Name: "web", URL: "https://gitlab.test/group/project", AccountID: acc.ID, ProviderID: prov.ID})

	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.NewMultiPass(set), 0)
	runner := jobs.NewRunner(sqlite.NewJobStore(db), svc.Handle, jobs.WithLogger(log.New(io.Discard, "", 0)))
	svc.AttachRunner(runner)

	rv, err := svc.Create(ctx, rp.ID, 7, review.ModeFast, "", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Force a terminal state directly on the store.
	if err := reviewStore.SetStatus(ctx, rv.ID, review.StatusDone, ""); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}

	if err := svc.Cancel(ctx, rv.ID); !errors.Is(err, ErrNotCancelable) {
		t.Fatalf("Cancel on terminal = %v, want ErrNotCancelable", err)
	}
}

// TestArchiveRunningRejected asserts a non-terminal review cannot be archived
// (ErrNotArchivable), while a terminal one archives fine. The review row is
// inserted directly so the status is fully deterministic (no runner race).
func TestArchiveRunningRejected(t *testing.T) {
	ctx := context.Background()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)
	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	repoSvc := appRepos.NewService(sqlite.NewRepoStore(db), sqlite.NewAccountRepo(db), sqlite.NewProviderRepo(db))
	reviewStore := sqlite.NewReviewStore(db)
	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.NewMultiPass(set), 0)

	acc, _ := accountSvc.Add(ctx, "acc", "https://gitlab.test", "token")
	prov, _ := providerSvc.Add(ctx, providers.AddInput{Name: "p", Kind: provider.KindOpenAICompat, BaseURL: "https://ai.test", Model: "m", APIKey: "k"})
	rp, _ := repoSvc.Add(ctx, appRepos.AddInput{Name: "web", URL: "https://gitlab.test/group/project", AccountID: acc.ID, ProviderID: prov.ID})

	// Both non-terminal states must be rejected: pending (job not started yet)
	// and running (job in flight). Each uses its own review row.
	for i, status := range []review.Status{review.StatusPending, review.StatusRunning} {
		rv := review.Review{
			ID:          fmt.Sprintf("rev-nonterminal-%d", i),
			RepoID:      rp.ID,
			MRIID:       9 + i,
			ContextMode: review.ModeFast,
			Status:      status,
		}
		if err := reviewStore.Create(ctx, rv); err != nil {
			t.Fatalf("Create(%s): %v", status, err)
		}
		if err := svc.Archive(ctx, rv.ID); !errors.Is(err, ErrNotArchivable) {
			t.Fatalf("Archive on %s = %v, want ErrNotArchivable", status, err)
		}
	}

	// A terminal review archives without complaint.
	done := review.Review{
		ID:          "rev-terminal",
		RepoID:      rp.ID,
		MRIID:       42,
		ContextMode: review.ModeFast,
		Status:      review.StatusDone,
	}
	if err := reviewStore.Create(ctx, done); err != nil {
		t.Fatalf("Create(done): %v", err)
	}
	if err := svc.Archive(ctx, done.ID); err != nil {
		t.Fatalf("Archive on terminal = %v, want nil", err)
	}
	got, err := reviewStore.Get(ctx, done.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !got.Archived {
		t.Fatalf("Archived = false, want true after archiving a terminal review")
	}
}

// modelCapturingAIStub serves a canned review and records the model field of
// the last /chat/completions request, so a test can assert which model the
// resolution precedence selected.
func modelCapturingAIStub(t *testing.T, reviewJSON string, got *string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		*got = body.Model
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   body.Model,
			"choices": []map[string]any{{"message": map[string]any{"content": reviewJSON}}},
			"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1},
		})
	}))
}

// TestReviewModelOverride asserts a per-review model override takes precedence
// over the repo's and provider's model when resolving the run.
func TestReviewModelOverride(t *testing.T) {
	ctx := context.Background()

	gl := gitlabStub(t)
	defer gl.Close()
	var usedModel string
	aiSrv := modelCapturingAIStub(t, `{"summary":"clean","findings":[]}`, &usedModel)
	defer aiSrv.Close()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)
	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	repoSvc := appRepos.NewService(sqlite.NewRepoStore(db), sqlite.NewAccountRepo(db), sqlite.NewProviderRepo(db))
	reviewStore := sqlite.NewReviewStore(db)

	acc, _ := accountSvc.Add(ctx, "acc", gl.URL, "token")
	prov, _ := providerSvc.Add(ctx, providers.AddInput{Name: "p", Kind: provider.KindOpenAICompat, BaseURL: aiSrv.URL, Model: "provider-model", APIKey: "k"})
	rp, _ := repoSvc.Add(ctx, appRepos.AddInput{Name: "web", URL: "https://gitlab.test/group/project", AccountID: acc.ID, ProviderID: prov.ID})

	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.New(set), 0)
	runner := jobs.NewRunner(sqlite.NewJobStore(db), svc.Handle, jobs.WithLogger(log.New(io.Discard, "", 0)))
	svc.AttachRunner(runner)

	if _, err := svc.Create(ctx, rp.ID, 7, review.ModeFast, "", "override-model"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	runner.Drain(ctx)

	if usedModel != "override-model" {
		t.Fatalf("model = %q, want override-model (per-review override must win)", usedModel)
	}
}

// TestRetryPreservesModelOverride guards the contract that Retry reloads the
// persisted per-review override rather than resetting it: a future Retry that
// called Create with empty overrides would fail here. It asserts both at the
// struct level and by observing the model the AI stub receives on the retried
// run.
func TestRetryPreservesModelOverride(t *testing.T) {
	ctx := context.Background()

	gl := gitlabStub(t)
	defer gl.Close()
	var usedModel string
	aiSrv := modelCapturingAIStub(t, `{"summary":"clean","findings":[]}`, &usedModel)
	defer aiSrv.Close()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)
	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	repoSvc := appRepos.NewService(sqlite.NewRepoStore(db), sqlite.NewAccountRepo(db), sqlite.NewProviderRepo(db))
	reviewStore := sqlite.NewReviewStore(db)

	acc, _ := accountSvc.Add(ctx, "acc", gl.URL, "token")
	prov, _ := providerSvc.Add(ctx, providers.AddInput{Name: "p", Kind: provider.KindOpenAICompat, BaseURL: aiSrv.URL, Model: "provider-model", APIKey: "k"})
	rp, _ := repoSvc.Add(ctx, appRepos.AddInput{Name: "web", URL: "https://gitlab.test/group/project", AccountID: acc.ID, ProviderID: prov.ID})

	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.New(set), 0)
	runner := jobs.NewRunner(sqlite.NewJobStore(db), svc.Handle, jobs.WithLogger(log.New(io.Discard, "", 0)))
	svc.AttachRunner(runner)

	original, err := svc.Create(ctx, rp.ID, 7, review.ModeFast, prov.ID, "override-model")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	runner.Drain(ctx)

	// Retry must carry the persisted override into the clone.
	clone, err := svc.Retry(ctx, original.ID)
	if err != nil {
		t.Fatalf("Retry: %v", err)
	}
	if clone.ProviderID != prov.ID || clone.Model != "override-model" {
		t.Fatalf("clone override = %q/%q, want %q/override-model", clone.ProviderID, clone.Model, prov.ID)
	}

	// Observe the model the retried run actually sends to the provider.
	usedModel = ""
	runner.Drain(ctx)
	if usedModel != "override-model" {
		t.Fatalf("retried run model = %q, want override-model (persisted override must survive retry)", usedModel)
	}
}

// notifiedEvent pairs the event and text of a captured notification.
type notifiedEvent struct {
	event string
	text  string
}

// fakeNotifier records every Notify call over a buffered channel so tests can
// observe the async, fire-and-forget notification without racing.
type fakeNotifier struct{ calls chan notifiedEvent }

func newFakeNotifier() *fakeNotifier {
	return &fakeNotifier{calls: make(chan notifiedEvent, 8)}
}

func (f *fakeNotifier) Notify(_ context.Context, event, _, text string) error {
	f.calls <- notifiedEvent{event: event, text: text}
	return nil
}

// recvNotification waits up to timeout for one notification. It returns a zero
// notifiedEvent and false if none arrives — notifyFinished spawns a goroutine,
// so callers must wait rather than read synchronously.
func recvNotification(t *testing.T, f *fakeNotifier, timeout time.Duration) (notifiedEvent, bool) {
	t.Helper()
	select {
	case n := <-f.calls:
		return n, true
	case <-time.After(timeout):
		return notifiedEvent{}, false
	}
}

// TestNotifyFinishedDoneAndError covers the two HTML message shapes directly:
// the rich "finished" body (recommendation, score, findings, branch) and the
// short bold "failed" line. It also proves interpolated values are html-escaped
// and that the failure text never carries the raw error, which is sent to an
// external third party (Telegram).
func TestNotifyFinishedDoneAndError(t *testing.T) {
	fake := newFakeNotifier()
	svc := &Service{} // no repo store: the MR link is simply omitted
	svc.AttachNotifier(fake)

	rv := review.Review{
		MRIID:          42,
		Recommendation: review.Approve,
		Score:          88,
		// A branch name with HTML metacharacters must be escaped, not injected raw.
		SourceBranch: "a<b&c",
		TargetBranch: "main",
		Findings: []review.Finding{
			{Dimension: review.Risk, Severity: review.SeverityHigh, Blocking: true},
			{Dimension: review.Readability, Severity: review.SeverityLow},
		},
	}

	svc.notifyFinished(rv, review.StatusDone, "")
	got, ok := recvNotification(t, fake, time.Second)
	if !ok {
		t.Fatal("done: expected a notification, got none")
	}
	if got.event != notification.EventReviewFinished {
		t.Fatalf("done event = %q, want %q", got.event, notification.EventReviewFinished)
	}
	// HTML formatting: a bold title, the finding + blocking counts, and the branch.
	for _, want := range []string{"<b>Review !42 finished</b>", "Findings: <b>2</b>", "(1 blocking)", "<code>", "→"} {
		if !strings.Contains(got.text, want) {
			t.Fatalf("done text = %q, want it to contain %q", got.text, want)
		}
	}
	// Escaping: the "<" and "&" in the branch name are escaped, never raw.
	if !strings.Contains(got.text, "a&lt;b&amp;c") {
		t.Fatalf("done text = %q, want the branch name html-escaped", got.text)
	}
	if strings.Contains(got.text, "a<b&c") {
		t.Fatalf("done text = %q, want no raw metacharacters", got.text)
	}
	// Exactly one message for one finished review.
	if _, extra := recvNotification(t, fake, 100*time.Millisecond); extra {
		t.Fatal("done: expected exactly one notification, got more")
	}

	svc.notifyFinished(rv, review.StatusError, "some secret detail")
	got, ok = recvNotification(t, fake, time.Second)
	if !ok {
		t.Fatal("error: expected a notification, got none")
	}
	if got.event != notification.EventReviewFinished {
		t.Fatalf("error event = %q, want %q", got.event, notification.EventReviewFinished)
	}
	if got.text != "<b>Review !42 failed</b>" {
		t.Fatalf("error text = %q, want %q", got.text, "<b>Review !42 failed</b>")
	}
	if strings.Contains(got.text, "some secret detail") {
		t.Fatalf("error text leaked the raw error: %q", got.text)
	}
}

// notifyFakeRepoStore is a minimal repo.Repository whose Get returns a single
// configured repo, so notifyFinished can build the MR link from its URL.
type notifyFakeRepoStore struct{ r repo.Repo }

func (f notifyFakeRepoStore) Create(context.Context, repo.Repo) error { return nil }
func (f notifyFakeRepoStore) Get(_ context.Context, id string) (repo.Repo, error) {
	if id == f.r.ID {
		return f.r, nil
	}
	return repo.Repo{}, repo.ErrNotFound
}
func (f notifyFakeRepoStore) List(context.Context) ([]repo.Repo, error) {
	return []repo.Repo{f.r}, nil
}
func (f notifyFakeRepoStore) Update(context.Context, repo.Repo) error { return nil }
func (f notifyFakeRepoStore) Delete(context.Context, string) error    { return nil }
func (f notifyFakeRepoStore) SetWebhook(context.Context, string, bool, string, bool) error {
	return nil
}
func (f notifyFakeRepoStore) SetAllowMainRelease(context.Context, string, bool) error {
	return nil
}

// TestNotifyFinishedIncludesMRLink proves the finished notification carries a
// GitLab merge-request link built from the repo URL, with a trailing slash
// trimmed. The link is best-effort — TestNotifyFinishedDoneAndError covers the
// no-repo-store fallback where it is simply omitted.
func TestNotifyFinishedIncludesMRLink(t *testing.T) {
	fake := newFakeNotifier()
	svc := &Service{repos: notifyFakeRepoStore{r: repo.Repo{ID: "r1", URL: "https://gitlab.test/group/project/"}}}
	svc.AttachNotifier(fake)

	rv := review.Review{MRIID: 9, RepoID: "r1", Recommendation: review.Approve, Score: 90}
	svc.notifyFinished(rv, review.StatusDone, "")
	got, ok := recvNotification(t, fake, time.Second)
	if !ok {
		t.Fatal("expected a notification, got none")
	}
	if !strings.Contains(got.text, `<a href="https://gitlab.test/group/project/-/merge_requests/9">`) {
		t.Fatalf("text = %q, want a merge-request link with the trailing slash trimmed", got.text)
	}
}

// TestNotifyFinishedNilNotifier asserts that with no notifier attached the call
// is a silent no-op — it must not panic and must send nothing.
func TestNotifyFinishedNilNotifier(t *testing.T) {
	svc := &Service{} // notifier is nil
	// Must not panic.
	svc.notifyFinished(review.Review{MRIID: 1}, review.StatusDone, "")
	svc.notifyFinished(review.Review{MRIID: 1}, review.StatusError, "boom")
}

// TestHandleDoneFiresNotification drives one review to completion through the
// real runner and asserts exactly one notification fires on the DONE path.
//
// The cancel paths intentionally do NOT call notifyFinished (see Handle): that
// is enforced by code structure and covered by the cancel tests above, not by a
// racy runtime assertion here.
func TestHandleDoneFiresNotification(t *testing.T) {
	ctx := context.Background()

	gl := gitlabStub(t)
	defer gl.Close()
	aiSrv := aiStub(t, `{"summary":"clean","findings":[]}`)
	defer aiSrv.Close()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)
	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	repoSvc := appRepos.NewService(sqlite.NewRepoStore(db), sqlite.NewAccountRepo(db), sqlite.NewProviderRepo(db))
	reviewStore := sqlite.NewReviewStore(db)

	acc, _ := accountSvc.Add(ctx, "acc", gl.URL, "token")
	prov, _ := providerSvc.Add(ctx, providers.AddInput{Name: "p", Kind: provider.KindOpenAICompat, BaseURL: aiSrv.URL, Model: "m", APIKey: "k"})
	rp, _ := repoSvc.Add(ctx, appRepos.AddInput{Name: "web", URL: "https://gitlab.test/group/project", AccountID: acc.ID, ProviderID: prov.ID})

	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.New(set), 0)
	runner := jobs.NewRunner(sqlite.NewJobStore(db), svc.Handle, jobs.WithLogger(log.New(io.Discard, "", 0)))
	svc.AttachRunner(runner)
	fake := newFakeNotifier()
	svc.AttachNotifier(fake)

	rv, err := svc.Create(ctx, rp.ID, 7, review.ModeFast, "", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	runner.Drain(ctx)

	got, err := reviewStore.Get(ctx, rv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != review.StatusDone {
		t.Fatalf("status = %s (err=%q), want done", got.Status, got.Error)
	}

	got2, ok := recvNotification(t, fake, 2*time.Second)
	if !ok {
		t.Fatal("expected a notification on the done path, got none")
	}
	if got2.event != notification.EventReviewFinished {
		t.Fatalf("event = %q, want %q", got2.event, notification.EventReviewFinished)
	}
	if !strings.Contains(got2.text, "finished") {
		t.Fatalf("notification text = %q, want it to mention 'finished'", got2.text)
	}
	if _, extra := recvNotification(t, fake, 150*time.Millisecond); extra {
		t.Fatal("expected exactly one notification for one finished review")
	}
}

func TestRetryClonesReview(t *testing.T) {
	ctx := context.Background()

	gl := gitlabStub(t)
	defer gl.Close()
	aiSrv := aiStub(t, `{"summary":"clean","findings":[]}`)
	defer aiSrv.Close()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)
	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	repoSvc := appRepos.NewService(sqlite.NewRepoStore(db), sqlite.NewAccountRepo(db), sqlite.NewProviderRepo(db))
	reviewStore := sqlite.NewReviewStore(db)

	acc, _ := accountSvc.Add(ctx, "acc", gl.URL, "token")
	prov, _ := providerSvc.Add(ctx, providers.AddInput{Name: "p", Kind: provider.KindOpenAICompat, BaseURL: aiSrv.URL, Model: "m", APIKey: "k"})
	rp, _ := repoSvc.Add(ctx, appRepos.AddInput{Name: "web", URL: "https://gitlab.test/group/project", AccountID: acc.ID, ProviderID: prov.ID})

	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.New(set), 0)
	runner := jobs.NewRunner(sqlite.NewJobStore(db), svc.Handle, jobs.WithLogger(log.New(io.Discard, "", 0)))
	svc.AttachRunner(runner)

	original, _ := svc.Create(ctx, rp.ID, 7, review.ModeFast, "", "")
	clone, err := svc.Retry(ctx, original.ID)
	if err != nil {
		t.Fatalf("Retry: %v", err)
	}
	if clone.ID == original.ID {
		t.Fatal("retry must create a new review, not reuse the id")
	}

	list, _ := reviewStore.ListByRepo(ctx, rp.ID)
	if len(list) != 2 {
		t.Fatalf("expected original + clone = 2 reviews, got %d", len(list))
	}
}

// TestReviewCapturesRawOutputOnParseFailure drives a review whose provider
// returns unparseable (non-JSON) content: the review must end in StatusError
// AND the persisted review must carry the raw model output and the token counts
// so the UI can surface exactly what the model returned and at what cost.
func TestReviewCapturesRawOutputOnParseFailure(t *testing.T) {
	ctx := context.Background()

	gl := gitlabStub(t)
	defer gl.Close()
	const junk = "I could not produce JSON, sorry — here is prose instead."
	aiSrv := aiStub(t, junk)
	defer aiSrv.Close()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	salt, _ := crypto.NewSalt()
	key, _ := crypto.DeriveKey("pw", salt)
	cipher, _ := crypto.NewCipher(key)
	secrets := sqlite.NewSecretStore(db, cipher)
	accountSvc := accounts.NewService(sqlite.NewAccountRepo(db), secrets)
	providerSvc := providers.NewService(sqlite.NewProviderRepo(db), secrets)
	repoSvc := appRepos.NewService(sqlite.NewRepoStore(db), sqlite.NewAccountRepo(db), sqlite.NewProviderRepo(db))
	reviewStore := sqlite.NewReviewStore(db)

	acc, _ := accountSvc.Add(ctx, "acc", gl.URL, "token")
	prov, _ := providerSvc.Add(ctx, providers.AddInput{Name: "p", Kind: provider.KindOpenAICompat, BaseURL: aiSrv.URL, Model: "m", APIKey: "k"})
	rp, _ := repoSvc.Add(ctx, appRepos.AddInput{Name: "web", URL: "https://gitlab.test/group/project", AccountID: acc.ID, ProviderID: prov.ID})

	set, _ := skills.Load("")
	svc := NewService(reviewStore, sqlite.NewRepoStore(db), accountSvc, providerSvc, engine.New(set), 0)
	runner := jobs.NewRunner(sqlite.NewJobStore(db), svc.Handle, jobs.WithLogger(log.New(io.Discard, "", 0)))
	svc.AttachRunner(runner)

	rv, err := svc.Create(ctx, rp.ID, 7, review.ModeFast, "", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	runner.Drain(ctx)

	got, err := reviewStore.Get(ctx, rv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != review.StatusError {
		t.Fatalf("status = %s, want error", got.Status)
	}
	if !strings.Contains(got.RawOutput, junk) {
		t.Fatalf("RawOutput = %q, want it to contain the model's junk output", got.RawOutput)
	}
	// The parse-failure path persists the token counts too (aiStub reports 50/20).
	if got.InputTokens != 50 || got.OutputTokens != 20 {
		t.Fatalf("tokens = %d/%d, want 50/20 persisted on the parse failure", got.InputTokens, got.OutputTokens)
	}
}
