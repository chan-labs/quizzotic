# Quizzotic

Open-source spaced-repetition quiz service. Go (stdlib-first), SQLite/Postgres, any OIDC issuer, Apache-2.0.

## Sources of truth

- **Spec:** `docs/spec.md`.
- **Work plan:** the maintainer's Todoist project. Its location is in the gitignored `CLAUDE.local.md`; never commit tracker IDs or links.
  - One section per milestone: `M0 · Foundations` … `M10 · FSRS parameter fitting`, `M11 · Images`.
  - Task names start with an ID (`M2.3 …`). Each description has **Spec**, **Depends on**, **Build**, **Done when**.
  - Subtasks are steps inside the same PR.
  - Label `needs-human`: the task (or its Done-when check) needs the maintainer — real IdP logins, running an instance, multi-day dogfooding, judging their own data. Agents may prepare the code but must not complete these tasks.

## Rules every session follows

1. **The spec wins.** If a task conflicts with `docs/spec.md`, do not guess: comment on the Todoist task with the conflict and skip it.
2. **One task = one PR.** Branch `m<milestone>.<n>-<short-slug>` (e.g. `m2.3-create-get-list-problems`), or `ff.<n>-<short-slug>` for a `Fast follow` task. A draft PR against `docs/spec.md` from a design session is exempt from the naming. PR title = task name. PR body quotes its Done-when and carries no tracker links or personal details.
3. **Spec-first API.** Change `api/openapi.yaml` before handlers. The contract test must pass.
4. **Layering.** Feature packages (`internal/<feature>`) have `handler.go → service.go → repo.go`. Handlers do HTTP only; services hold rules and transactions; repos are interfaces implemented in `internal/store/<backend>`. Features call each other only through services. `internal/fsrs` and `internal/grading` are pure leaf packages.
5. **Dependencies.** Only those listed in the spec's Architecture section (`modernc.org/sqlite`, `pgx/v5`, `yaml.v3`, MCP `go-sdk`, `goldmark`, OpenTelemetry). Anything else needs the maintainer's approval and an entry in `docs/dependencies.md`.
6. **Data rules.** Attempts are append-only. Every repo method takes the owner user ID. New endpoints are registered with the owner-scoping test helper (M1.9).
7. **Tests.** New repo behavior gets conformance cases in `internal/store/storetest`. Run `mise run test ::: lint` before calling anything done. Any change touching repo/store code, `migrations/` or `internal/store/**` must ship its Postgres implementation and pass `mise run test-postgres` (needs docker; CI runs the same suite) in the same PR, not a follow-up. Every user-visible feature (route, background job, metric, setting, scheduling or grading change) needs a test that goes through the real server: `server.Run` with `server.Options{Listener: ...}` and a real `config.Config`, the path `quizzotic serve` takes from `cmd/quizzotic/main.go`, so everything `internal/server/server.go` wires (`authOptions`, `WithMetrics`, `WithScheduling`, the idempotency sweep, the snapshotter, `Handler`) is exercised. A test that builds the feature's service or handler by hand in its own package does not prove it is installed; if a feature needs a new option or registration in `server.go`, add it there and prove it through the server.
8. **Public repository.** Nothing committed names the maintainer, their domains, or their infrastructure. Use `example.com` hosts. Deployment here means the published container image; environment-specific config stays out of the repo.
9. **Done means Done-when.** A task is complete only when its Done-when check passes and CI is green on the PR.
10. **Plain `git` only.** If git (signing, push, the 1Password agent) is refused or fails, stop and report the exact refusal. No `/usr/bin/git`, proxies, hook changes or disabling signing.
11. **Merging.** Reviewer PASS plus every required check green on the head commit; never bypass branch protection. How the coordinator merges is in `.claude/skills/coordinate/SKILL.md`, "Pull requests".

12. **Releases.** Every PR merged to `main` cuts a release (`docs/releasing.md`); `CHANGELOG.md` is frozen, never edit it. The PR title becomes the release note, so make it say what changed. Label PRs that only change docs, CI workflows, skills, agent files or other non-shipping tooling `no-release`. Leave the others unlabelled (minor) or use `patch` for a fix. Agents never apply `major`; if a change looks breaking, say so in the PR body and leave the label to the maintainer.

## Agent checklist

Project-specific checks for the `task-implementer` and `task-reviewer` agents (`.claude/agents/`). The agents are repo-agnostic and apply this section. The numbered rules above still apply.

### Implementer

- **Read first:** `docs/spec.md`, the sections named on the task's **Spec** line.
- **Spec-first:** add or change the operation in `api/openapi.yaml` (with `x-quizzotic-scopes`, and `x-quizzotic-mcp` / `-cli-columns` / `-mcp-hint` where the spec says) before writing handlers.
- **Layering:** `handler.go` (HTTP only) → `service.go` (rules, transactions) → `repo.go` (interface). Backend code lives in `internal/store/<backend>`. Leaf packages (`fsrs`, `grading`) do no I/O.
- **Dependencies:** stdlib-first; only the dependencies listed in rule 5.
- **Data rules:** every repo method takes the owner user ID; register new endpoints with the owner-scoping test helper; add conformance cases for new repo behavior; attempts are never updated except the one-time rating fill.
- **Real-server wiring:** every user-visible feature needs a test through the real server, `server.Run` with `server.Options{Listener: ...}` and a real `config.Config` (what `quizzotic serve` calls from `cmd/quizzotic/main.go`; it assembles `Handler` and its `HandlerOption`s in `internal/server/server.go`). Install the feature there (option, registration, route, job) and prove it end to end. Hand-built services or handlers in the feature's own package are not proof.
- **Files:** add an SPDX header (`// SPDX-License-Identifier: Apache-2.0`) to new Go files.
- **Git:** plain `git` only (rule 10).
- **After merging `main` into your branch:** run `mise run test ::: lint` (and `mise run test-postgres` for store changes) before pushing when the merge touched your files.
- **Before returning:** run `mise run test ::: lint` (and the contract test). If the change touches repo/store code, `migrations/` or `internal/store/**`, you must also ship the Postgres implementation in the same PR and show `mise run test-postgres` (needs docker) passing.

### Reviewer

- **Read first:** `docs/spec.md`, the sections named on the task's **Spec** line.
- **Diff against `main`:** `git diff main...<branch>`.
- **Run yourself:** `mise run test ::: lint` and the contract test. If the diff touches repo/store code, `migrations/` or `internal/store/**`, also run `mise run test-postgres`; **FAIL** the review if it fails or cannot be run.
- **Spec-first:** `api/openapi.yaml` covers every new route, with correct scopes and MCP/CLI extensions.
- **Layering:** handlers have no business rules or SQL; services have no `net/http` or SQL; features don't reach into another feature's repo; leaf packages do no I/O.
- **Dependencies:** `go.mod` adds nothing outside the allowed list (rule 5).
- **Data rules:** owner scoping on every repo method and endpoint (owner-scoping helper registered); attempts stay append-only; agents can never reach `attempts:write`, `sessions:write` or `admin`.
- **Real-server wiring:** open `internal/server/server.go` (and `cmd/quizzotic/main.go`) and confirm each user-visible feature in the diff is actually installed or registered there (`Handler`/`HandlerOption`, `authOptions`, `WithMetrics`, `WithScheduling`, background jobs started in `Run`), and that a test reaches it through `server.Run` (with `server.Options{Listener: ...}` and a real `config.Config`), the same construction path as `quizzotic serve`. **FAIL** if a feature is only tested via its own package with hand-built dependencies, or is not wired in `server.go`.
- **Tests:** conformance cases for new repo behavior; failure paths covered, not just the happy path.
- **Security basics:** no secrets in code or logs, input validated, Markdown rendered with raw HTML off.

## Parallel work

New features register themselves in `internal/server/wire_<feature>.go` (an `init` calling `addFeature`) instead of editing `server.Handler`, and new migrations are named `YYYYMMDDHHMMSS_name.sql` in both dialect directories, never the next integer. Details: CONTRIBUTING.md, "Avoiding merge conflicts between features".

## Commands

- Tasks live in `mise.toml` (`mise install` once; it pins Go, Node, golangci-lint, gopls and gh: use `mise exec -- gh`). `mise run doctor` reports what this machine lacks (docker, gh auth, signing) and what that disables. `mise run build` · `mise run test` (`go test -race ./...`) · `mise run lint` (golangci-lint, which includes `go vet` and staticcheck, + gofmt/goimports check + actionlint of `.github/workflows` + Redocly lint of `api/openapi.yaml`; `mise run fmt` fixes formatting) · chain with `mise run test ::: lint`. `mise run test-postgres` (throwaway postgres:17 via docker) · `mise run build-all` · `mise run vulncheck` (govulncheck; CI also runs it weekly) · `mise run ci` (all of CI).
- `mise run dev` runs the server and web UI locally at `http://localhost:8089/` with a fake OIDC issuer (navikt/mock-oauth2-server in Docker, or the stdlib `tools/devissuer` when Docker is missing) and seed data; also `dev-issuer`, `dev-server`, `dev-reset`. Agents can start it with `preview_start` (`.claude/launch.json`). See CONTRIBUTING.md.
- `quizzotic serve --config quizzotic.yaml`
- Coordinate a milestone: `/coordinate M2` (see `.claude/skills/coordinate/SKILL.md`)
