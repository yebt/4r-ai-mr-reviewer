package repos

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/webcloster-dev/ai-reviewer/internal/adapters/sqlite"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/account"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/provider"
	"github.com/webcloster-dev/ai-reviewer/internal/domain/repo"
	"github.com/webcloster-dev/ai-reviewer/internal/id"
)

type fixture struct {
	svc          *Service
	accountRepo  *sqlite.AccountRepo
	providerRepo *sqlite.ProviderRepo
	accountID    string
	providerID   string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	ar := sqlite.NewAccountRepo(db)
	pr := sqlite.NewProviderRepo(db)
	rs := sqlite.NewRepoStore(db)

	ctx := context.Background()
	acc := account.Account{ID: id.New(), Name: "acc", BaseURL: "https://gitlab.com", TokenRef: "ref", CreatedAt: time.Now().UTC()}
	if err := ar.Create(ctx, acc); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	prov := provider.Provider{ID: id.New(), Name: "p", Kind: provider.KindOpenAICompat, APIKeyRef: "ref", CreatedAt: time.Now().UTC()}
	if err := pr.Create(ctx, prov); err != nil {
		t.Fatalf("seed provider: %v", err)
	}

	return fixture{
		svc:          NewService(rs, ar, pr),
		accountRepo:  ar,
		providerRepo: pr,
		accountID:    acc.ID,
		providerID:   prov.ID,
	}
}

func TestAddValidRepo(t *testing.T) {
	f := newFixture(t)
	r, err := f.svc.Add(context.Background(), AddInput{
		Name: "web", URL: "https://gitlab.com/g/web", AccountID: f.accountID,
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if r.ID == "" || r.ProviderID != "" {
		t.Fatalf("unexpected repo: %+v", r)
	}
}

func TestAddRejectsUnknownAccount(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Add(context.Background(), AddInput{Name: "web", URL: "u", AccountID: "nope"})
	if !errors.Is(err, account.ErrNotFound) {
		t.Fatalf("got %v, want account.ErrNotFound", err)
	}
}

func TestAddRejectsUnknownProvider(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Add(context.Background(), AddInput{
		Name: "web", URL: "u", AccountID: f.accountID, ProviderID: "nope",
	})
	if !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("got %v, want provider.ErrNotFound", err)
	}
}

func TestAddMissingFields(t *testing.T) {
	f := newFixture(t)
	if _, err := f.svc.Add(context.Background(), AddInput{Name: "", URL: "u", AccountID: f.accountID}); err == nil {
		t.Fatal("expected validation error")
	}
}

func TestAssignProviderAndClear(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	r, _ := f.svc.Add(ctx, AddInput{Name: "web", URL: "u", AccountID: f.accountID})

	assigned, err := f.svc.Assign(ctx, r.ID, AssignInput{ProviderID: f.providerID, Model: "gpt-4"})
	if err != nil {
		t.Fatalf("Assign: %v", err)
	}
	if assigned.ProviderID != f.providerID || assigned.Model != "gpt-4" {
		t.Fatalf("assign not applied: %+v", assigned)
	}

	cleared, err := f.svc.Assign(ctx, r.ID, AssignInput{})
	if err != nil {
		t.Fatalf("Assign clear: %v", err)
	}
	if cleared.ProviderID != "" {
		t.Fatalf("expected cleared provider, got %q", cleared.ProviderID)
	}
}

func TestAssignReassignsAccountAndSetsProfile(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	r, _ := f.svc.Add(ctx, AddInput{Name: "web", URL: "u", AccountID: f.accountID})

	// A second account to reassign to.
	acc2 := account.Account{ID: id.New(), Name: "acc2", BaseURL: "https://gitlab.com", TokenRef: "ref2", CreatedAt: time.Now().UTC()}
	if err := f.accountRepo.Create(ctx, acc2); err != nil {
		t.Fatalf("seed acc2: %v", err)
	}

	got, err := f.svc.Assign(ctx, r.ID, AssignInput{AccountID: acc2.ID, ProfileID: "prof-1"})
	if err != nil {
		t.Fatalf("Assign: %v", err)
	}
	if got.AccountID != acc2.ID {
		t.Fatalf("account not reassigned: %q", got.AccountID)
	}
	if got.DefaultProfileID != "prof-1" {
		t.Fatalf("default profile not set: %q", got.DefaultProfileID)
	}

	// Empty accountID keeps the current account; empty profileID clears the profile.
	kept, err := f.svc.Assign(ctx, r.ID, AssignInput{})
	if err != nil {
		t.Fatalf("Assign keep: %v", err)
	}
	if kept.AccountID != acc2.ID {
		t.Fatalf("empty accountID should keep account, got %q", kept.AccountID)
	}
	if kept.DefaultProfileID != "" {
		t.Fatalf("empty profileID should clear profile, got %q", kept.DefaultProfileID)
	}

	// Reassigning to an unknown account is rejected.
	if _, err := f.svc.Assign(ctx, r.ID, AssignInput{AccountID: "nope"}); err == nil {
		t.Fatal("expected error reassigning to unknown account")
	}
}

func TestRotateWebhookSecret(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	r, _ := f.svc.Add(ctx, AddInput{Name: "web", URL: "u", AccountID: f.accountID})

	enabled, err := f.svc.SetWebhook(ctx, r.ID, true, false)
	if err != nil {
		t.Fatalf("SetWebhook: %v", err)
	}
	if enabled.WebhookSecret == "" {
		t.Fatal("enabling should generate a secret")
	}

	rotated, err := f.svc.RotateWebhookSecret(ctx, r.ID)
	if err != nil {
		t.Fatalf("RotateWebhookSecret: %v", err)
	}
	if rotated.WebhookSecret == "" || rotated.WebhookSecret == enabled.WebhookSecret {
		t.Fatalf("rotate must produce a new non-empty secret, got %q (was %q)", rotated.WebhookSecret, enabled.WebhookSecret)
	}
	if !rotated.WebhookEnabled {
		t.Error("rotate must not change the enabled flag")
	}

	// Unknown repo surfaces ErrNotFound.
	if _, err := f.svc.RotateWebhookSecret(ctx, "nope"); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("RotateWebhookSecret(unknown) = %v, want ErrNotFound", err)
	}
}

// TestSetWebhookRequireConfirmation asserts the confirmation gate round-trips
// through SetWebhook and that rotating the secret preserves it.
func TestSetWebhookRequireConfirmation(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	r, _ := f.svc.Add(ctx, AddInput{Name: "web", URL: "u", AccountID: f.accountID})

	enabled, err := f.svc.SetWebhook(ctx, r.ID, true, true)
	if err != nil {
		t.Fatalf("SetWebhook: %v", err)
	}
	if !enabled.WebhookRequireConfirmation {
		t.Fatal("SetWebhook did not set the require-confirmation flag")
	}
	got, err := f.svc.Get(ctx, r.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !got.WebhookRequireConfirmation {
		t.Fatal("require-confirmation flag did not persist")
	}

	// Rotating the secret must not clear the confirmation gate.
	rotated, err := f.svc.RotateWebhookSecret(ctx, r.ID)
	if err != nil {
		t.Fatalf("RotateWebhookSecret: %v", err)
	}
	if !rotated.WebhookRequireConfirmation {
		t.Fatal("rotate cleared the require-confirmation flag; want it preserved")
	}

	// Clearing it works too.
	cleared, err := f.svc.SetWebhook(ctx, r.ID, true, false)
	if err != nil {
		t.Fatalf("SetWebhook clear: %v", err)
	}
	if cleared.WebhookRequireConfirmation {
		t.Fatal("SetWebhook did not clear the require-confirmation flag")
	}
}

func TestDeletingAccountCascadesRepos(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	r, _ := f.svc.Add(ctx, AddInput{Name: "web", URL: "u", AccountID: f.accountID})

	if err := f.accountRepo.Delete(ctx, f.accountID); err != nil {
		t.Fatalf("delete account: %v", err)
	}
	if _, err := f.svc.Get(ctx, r.ID); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("repo should cascade-delete with its account, got %v", err)
	}
}

func TestDeletingProviderClearsAssignment(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	r, _ := f.svc.Add(ctx, AddInput{Name: "web", URL: "u", AccountID: f.accountID, ProviderID: f.providerID})

	if err := f.providerRepo.Delete(ctx, f.providerID); err != nil {
		t.Fatalf("delete provider: %v", err)
	}
	got, err := f.svc.Get(ctx, r.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ProviderID != "" {
		t.Fatalf("provider assignment should be cleared to \"\", got %q", got.ProviderID)
	}
}

// TestSetAllowMainRelease asserts the service toggles the per-repo flag, returns
// the updated repo, and surfaces ErrNotFound for an unknown repo.
func TestSetAllowMainRelease(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	r, _ := f.svc.Add(ctx, AddInput{Name: "web", URL: "u", AccountID: f.accountID})
	if r.AllowMainRelease {
		t.Fatal("new repo allowMainRelease = true, want false")
	}

	on, err := f.svc.SetAllowMainRelease(ctx, r.ID, true)
	if err != nil {
		t.Fatalf("SetAllowMainRelease(true): %v", err)
	}
	if !on.AllowMainRelease || on.Name != "web" {
		t.Fatalf("returned repo = %+v, want allowMainRelease=true and other fields intact", on)
	}
	got, err := f.svc.List(ctx)
	if err != nil || len(got) != 1 || !got[0].AllowMainRelease {
		t.Fatalf("persisted repos = %+v (err %v), want allowMainRelease=true", got, err)
	}

	off, err := f.svc.SetAllowMainRelease(ctx, r.ID, false)
	if err != nil || off.AllowMainRelease {
		t.Fatalf("SetAllowMainRelease(false) = %+v, %v; want flag off", off, err)
	}

	if _, err := f.svc.SetAllowMainRelease(ctx, "nope", true); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("SetAllowMainRelease(unknown) = %v, want ErrNotFound", err)
	}
}
