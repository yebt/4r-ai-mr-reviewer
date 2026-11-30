-- Per-repo "allow main release" Flow setting. When set, the dev-flow release
-- routine also accepts merge requests that target "main" and tags them as a pure
-- release (no "-dev" suffix). A simple column add (no table rebuild needed);
-- defaults to 0 so existing repos keep releasing only into development.
ALTER TABLE repos ADD COLUMN allow_main_release INTEGER NOT NULL DEFAULT 0;
