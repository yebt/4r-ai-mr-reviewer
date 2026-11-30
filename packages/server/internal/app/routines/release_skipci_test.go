package routines

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/webcloster-dev/ai-reviewer/internal/domain/routine"
)

// driveDevReleaseToGate creates a dev-flow release from in and runs it to the
// confirmation gate, failing the test if it does not pause there.
func driveDevReleaseToGate(t *testing.T, ctx context.Context, svc *Service, in ReleaseInput) routine.Run {
	t.Helper()
	run, err := svc.CreateRelease(ctx, in)
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}
	if err := svc.execute(ctx, run); err != nil {
		t.Fatalf("execute (to gate): %v", err)
	}
	got, _ := svc.Get(ctx, run.ID)
	if got.Status != routine.RunAwaitingConfirmation {
		t.Fatalf("status = %q, want awaiting_confirmation (lastError %q)", got.Status, got.LastError)
	}
	return got
}

// confirmMergeAndRun confirms a gated run with "merge" and executes it to done.
func confirmMergeAndRun(t *testing.T, ctx context.Context, svc *Service, gate routine.Run) routine.Run {
	t.Helper()
	confirmed, err := svc.Confirm(ctx, gate.ID, "merge")
	if err != nil {
		t.Fatalf("Confirm(merge): %v", err)
	}
	if err := svc.execute(ctx, confirmed); err != nil {
		t.Fatalf("execute (after confirm): %v", err)
	}
	done, _ := svc.Get(ctx, gate.ID)
	if done.Status != routine.RunDone {
		t.Fatalf("status = %q, want done (lastError %q)", done.Status, done.LastError)
	}
	return done
}

func TestReleaseSkipCiPersistedInParams(t *testing.T) {
	st := devReleaseState()
	srv := newFakeReleaseGitLab(t, st)
	ctx, svc, repoID := setupRoutinesTest(t, srv.URL)

	run, err := svc.CreateRelease(ctx, ReleaseInput{RepoID: repoID, MRIID: 7, SkipCi: true})
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}
	var p releaseParams
	if err := json.Unmarshal(run.Params, &p); err != nil {
		t.Fatalf("decode params: %v", err)
	}
	if !p.SkipCi {
		t.Errorf("params.skipCi = false, want true")
	}

	// A run persisted before the field existed decodes as skipCi=false.
	var old releaseParams
	if err := json.Unmarshal([]byte(`{"flow":"development","targetBranch":"development","bump":"minor"}`), &old); err != nil {
		t.Fatalf("decode legacy params: %v", err)
	}
	if old.SkipCi {
		t.Errorf("legacy params decoded skipCi = true, want false")
	}
}

func TestReleaseSkipCiMergeCarriesSkipCiMessages(t *testing.T) {
	st := devReleaseState()
	st.mergedAfterGets = 4
	st.mergeCommitSHA = "mergesha123"
	srv := newFakeReleaseGitLab(t, st)
	ctx, svc, repoID := setupRoutinesTest(t, srv.URL)
	svc.mergePollInterval = time.Millisecond

	gate := driveDevReleaseToGate(t, ctx, svc, ReleaseInput{RepoID: repoID, MRIID: 7, SkipCi: true})
	confirmMergeAndRun(t, ctx, svc, gate)

	wantMerge := "Merge branch 'feature' into 'development'\n\nfeat: shiny new thing\n\n[skip ci]\n\nSee merge request g/p!7"
	if got := st.lastMergeForm.Get("merge_commit_message"); got != wantMerge {
		t.Errorf("merge_commit_message = %q, want %q", got, wantMerge)
	}
	wantSquash := "feat: shiny new thing\n\n[skip ci]"
	if got := st.lastMergeForm.Get("squash_commit_message"); got != wantSquash {
		t.Errorf("squash_commit_message = %q, want %q", got, wantSquash)
	}
	// The SHA pin is unaffected.
	if st.lastMergeSHA != "devheadsha" {
		t.Errorf("merge sha = %q, want devheadsha", st.lastMergeSHA)
	}
}

func TestReleaseVerifySkippedPipelineBlocksWithoutSkipCi(t *testing.T) {
	st := devReleaseState()
	st.pipelines = []map[string]any{{"id": 10, "status": "skipped"}}
	srv := newFakeReleaseGitLab(t, st)
	ctx, svc, repoID := setupRoutinesTest(t, srv.URL)

	run, _ := svc.CreateRelease(ctx, ReleaseInput{RepoID: repoID, MRIID: 7})
	if err := svc.execute(ctx, run); err != nil {
		t.Fatalf("execute: %v", err)
	}
	got, _ := svc.Get(ctx, run.ID)
	if got.Status != routine.RunBlocked {
		t.Fatalf("status = %q, want blocked", got.Status)
	}
	if !strings.Contains(got.LastError, "pipeline failed") {
		t.Errorf("lastError = %q, want it to mention a failed pipeline", got.LastError)
	}
}

func TestReleaseVerifySkippedPipelineProceedsWithSkipCi(t *testing.T) {
	st := devReleaseState()
	st.pipelines = []map[string]any{{"id": 10, "status": "skipped"}}
	srv := newFakeReleaseGitLab(t, st)
	ctx, svc, repoID := setupRoutinesTest(t, srv.URL)

	gate := driveDevReleaseToGate(t, ctx, svc, ReleaseInput{RepoID: repoID, MRIID: 7, SkipCi: true})
	if d := stepByName(t, gate, "verify").Detail; !strings.Contains(d, "pipeline skipped") {
		t.Errorf("verify detail = %q, want it to mention the skipped pipeline", d)
	}
}

func TestMainReleaseWaitPipelineSkippedBlocksWithoutSkipCi(t *testing.T) {
	st := mainReleaseState()
	st.pipelines = []map[string]any{{"id": 10, "status": "skipped"}}
	srv := newFakeReleaseGitLab(t, st)
	ctx, svc, repoID := setupRoutinesTest(t, srv.URL)
	svc.mergePollInterval = time.Millisecond

	run, err := svc.CreateMainRelease(ctx, MainReleaseInput{RepoID: repoID})
	if err != nil {
		t.Fatalf("CreateMainRelease: %v", err)
	}
	if err := svc.execute(ctx, run); err != nil {
		t.Fatalf("execute: %v", err)
	}
	got, _ := svc.Get(ctx, run.ID)
	if got.Status != routine.RunBlocked || stepByName(t, got, "wait_pipeline").Status != routine.StepFailed {
		t.Fatalf("status = %q wait_pipeline = %q, want blocked/failed", got.Status, stepByName(t, got, "wait_pipeline").Status)
	}
}

func TestMainReleaseSkipCiProceedsOnSkippedPipelineAndMergesWithSkipCiMessage(t *testing.T) {
	st := mainReleaseState()
	st.pipelines = []map[string]any{{"id": 10, "status": "skipped"}}
	st.mrTitle = "Main Release: 30.11.2026 TAG: 1.7.1"
	st.mergedAfterGets = 3
	st.mergeCommitSHA = "mainmergesha"
	srv := newFakeReleaseGitLab(t, st)
	ctx, svc, repoID := setupRoutinesTest(t, srv.URL)
	svc.mergePollInterval = time.Millisecond

	run, err := svc.CreateMainRelease(ctx, MainReleaseInput{RepoID: repoID, SkipCi: true})
	if err != nil {
		t.Fatalf("CreateMainRelease: %v", err)
	}
	if err := svc.execute(ctx, run); err != nil {
		t.Fatalf("execute (to gate): %v", err)
	}
	gate, _ := svc.Get(ctx, run.ID)
	if gate.Status != routine.RunAwaitingConfirmation {
		t.Fatalf("status = %q, want awaiting_confirmation (lastError %q)", gate.Status, gate.LastError)
	}
	if d := stepByName(t, gate, "wait_pipeline").Detail; !strings.Contains(d, "pipeline skipped") {
		t.Errorf("wait_pipeline detail = %q, want it to mention the skipped pipeline", d)
	}
	// create_mr does NOT alter the MR title for skipCi.
	if strings.Contains(st.lastMRTitle, "skip ci") {
		t.Errorf("MR title = %q, must not carry [skip ci]", st.lastMRTitle)
	}

	confirmMergeAndRun(t, ctx, svc, gate)

	// The fake MR GET reports source "feature" and the fixture's target "main".
	wantMerge := "Merge branch 'feature' into 'main'\n\nMain Release: 30.11.2026 TAG: 1.7.1\n\n[skip ci]\n\nSee merge request g/p!7"
	if got := st.lastMergeForm.Get("merge_commit_message"); got != wantMerge {
		t.Errorf("merge_commit_message = %q, want %q", got, wantMerge)
	}
	if got := st.lastMergeForm.Get("squash_commit_message"); got != "Main Release: 30.11.2026 TAG: 1.7.1\n\n[skip ci]" {
		t.Errorf("squash_commit_message = %q", got)
	}
}

func TestSkipCiMergeMessagesFallbackReference(t *testing.T) {
	merge, squash := skipCiMergeMessages("feat/x", "development", "Add x", "", 42)
	if want := "Merge branch 'feat/x' into 'development'\n\nAdd x\n\n[skip ci]\n\nSee merge request !42"; merge != want {
		t.Errorf("merge = %q, want %q", merge, want)
	}
	if squash != "Add x\n\n[skip ci]" {
		t.Errorf("squash = %q", squash)
	}
}
