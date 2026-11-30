# Feature: allow-main-release

## Objective
Per-repo setting that lets the Flow "Release" action (dev-flow release routine) merge MRs that target `main`, not only `development`.

## Problem / why
Today `CreateRelease` rejects any MR whose target is not `development` (`packages/server/internal/app/routines/service.go:578`) and the SPA hides "Release" for those MRs (`MergeRequestListSection.vue:161`). Repos that open feature MRs straight to `main` cannot release them from 4R.

## Scope / decisions
- New repo bool `allowMainRelease` (column `allow_main_release`, migration 0025, default off). Off keeps today's behavior.
- Narrow endpoint `PATCH /repos/{id}/flow` body `{allowMainRelease}` (mirrors `PATCH /repos/{id}/webhook`).
- Release into `main`: tag WITHOUT `-dev` suffix and computed from main bases (a `-dev` tag on main would be wrong). Merge/steps otherwise identical to the dev release.
- SPA: "Flow settings" item in the repo row menu opens a dialog with a Switch saving immediately (WebhookDialog pattern). Release button shows for `main` targets when the flag is on.

## Tasks
- [x] T1 Server: migration, store, repo service setter, HTTP PATCH + DTO, CreateRelease gate + main tagging, tests. Route: delegated (2+ non-trivial files).
- [x] T2 spa-b: types/api/store, FlowSettingsDialog + menu item, Release gate, tests. Route: delegated.

## Checks
- `cd packages/server && go test ./...`
- `cd packages/spa-b && npx vitest run --testTimeout=30000 --maxWorkers=2 && npm run type-check`

## Progress
- Branch `feat/allow-main-release` created from main (d8b6e54).
- T1 server: 47edabb (go test ./... 578 pass).
- T2 spa-b: vitest + type-check green.
