# CLAUDE.md

Booking confirmation delivery service (code challenge). Go 1.26, stdlib only.

## Layout

`controller → service → repository → storage`, with `domain` shared by all. `device` is the guest phone simulator; `app` wires everything for `cmd/server` and the end-to-end test.

## Feature flow

- **Check commands** (single workspace, repo root):
  - `gofmt -l .` must print nothing
  - `go vet ./...`
  - `go test -race -count=1 ./...`
- **False-green suites:** none known. No test skips on env vars, services or flags (58 defined = 58 executed, 85 incl. subtests, after the reservation conflict check). Re-check the count if a new `t.Skip` appears.
- **Never-run commands:** none. All storage is local files under `data/` and `data-device/` (gitignored); tests use `t.TempDir()` or the in-memory persister.
- **Test conventions:** stdlib `testing` only, black-box `_test` packages next to each package. Time-dependent delivery tests use `testing/synctest` (virtual clock). HTTP tests use `httptest`. Fakes are hand-written in the test file (fake notifier, failing or toggled persister).
- **Build-order traps:** none.
- **Commit convention:** short imperative subject, layer-prefixed where it fits (`service: ...`, `controller: ...`), with a `Co-Authored-By` trailer. No hooks installed.
- **What the gates do NOT catch:** real network timing (only the end-to-end test in `internal/app` uses real HTTP), multi-process access to the same data dir, and how the JSON files behave at large sizes.
