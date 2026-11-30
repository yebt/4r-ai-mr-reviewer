# Feature: duplicate-telegram-target

## Objective
"Duplicate" action on a Telegram notifier target that creates a copy (same bot token, chat, thread, isBot) and opens it for editing, so reusing a bot does not require re-entering everything.

## Why server-side
`botToken` is write-only (never returned by `GET /telegram`), so the client cannot copy it. New endpoint `POST /telegram/{id}/duplicate` copies the stored target server-side: name "<name> (copy)", isDefault false; returns the new target DTO (201), 404 unknown id.

## Tasks
- [x] T1 Server endpoint + service + tests. Route: delegated.
- [x] T2 spa-b: api/store `duplicateTarget`, Duplicate action in TelegramSection that opens the edit form for the new target; specs. Route: delegated.

## Checks
- `cd packages/server && go vet ./... && go test ./...`
- `cd packages/spa-b && npx vitest run --testTimeout=30000 --maxWorkers=2 && npm run type-check`

## Progress
- T1: endpoint already existed (4727b7b); added survives-original-removal test.
- T2: spa-b Duplicate action; vitest 492/492, type-check 0.
