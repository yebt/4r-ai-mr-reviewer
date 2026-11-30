# Feature: release-skip-ci

## Objective
Per-release "Skip CI" toggle in the Release dialog (dev + main flow). When on, the merge commit 4R creates carries `[skip ci]`, so GitLab skips the target-branch pipeline AND the tag pipeline (the tag points at that commit). User chose "branch and tag" (2026-11-30).

## Evidence
- GitLab merge API has no skip_ci; `[skip ci]` in `merge_commit_message`/`squash_commit_message` is the only lever (docs.gitlab.com/api/merge_requests, docs.gitlab.com/ci/pipelines). Tag pipeline is skipped when the tagged commit message has `[skip ci]` (gitlab issues 18798/20527).
- Fast-forward merge method creates no merge commit -> cannot skip; documented in the hint.
- `publish.go:198-226` MergeOptions sends no messages today; release verify (service.go ~1652) and wait_pipeline (~2042) treat `skipped` as failure.

## Contract
`POST /repos/{id}/routines/release` and `/release-main` bodies gain optional `skipCi: boolean` (default false), persisted in releaseParams.

## Tasks
- [x] T1 Server: MergeOptions messages, params, handlers, skipped-as-success when skipCi, tests. Route: delegated.
- [x] T2 spa-b: form state, payload builders, Skip CI switch + hint in ReleaseDialog, specs. Route: delegated.

## Checks
- `cd packages/server && go vet ./... && go test ./...`
- `cd packages/spa-b && npx vitest run --testTimeout=30000 --maxWorkers=2 && npm run type-check`

## Progress
- T1 server: go test ./... 591 pass.
- T2 spa-b: vitest 495/495, type-check 0.
