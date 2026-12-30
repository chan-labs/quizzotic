# Contributing to Quizzotic

Thanks for helping. Please read the [Code of Conduct](CODE_OF_CONDUCT.md). The design lives in [`docs/spec.md`](docs/spec.md); when a change conflicts with the spec, the spec wins, so open an issue to discuss changing it first.

## Ground rules

1. **Spec-first API.** Change `api/openapi.yaml` before writing handlers. Every operation needs a stable `operationId` and `x-quizzotic-scopes`. The contract test (every route matches the spec and vice versa) must pass.
2. **Layering.** Feature packages (`internal/<feature>`) go `handler.go` -> `service.go` -> `repo.go`. Handlers do HTTP only; services hold rules and transactions; repos are interfaces implemented in `internal/store/<backend>`. Features call each other only through services. `internal/fsrs` and `internal/grading` are pure leaf packages with no I/O.
3. **Dependencies.** Only those in [`docs/dependencies.md`](docs/dependencies.md). Anything else needs maintainer approval and an entry there.
4. **Data rules.** Attempts are append-only. Every repo method takes the owner user ID. Register new endpoints with the owner-scoping test helper.
5. **Tests.** New repo behavior gets conformance cases in `internal/store/storetest`. Run `mise run test ::: lint` before opening a PR; if you touch repo/store code, `migrations/` or `internal/store/**`, also run `mise run test-postgres`.
6. **SPDX headers.** New Go files start with `// SPDX-License-Identifier: Apache-2.0`.
7. **One change, one PR**, with a clear description. Every PR merged to `main` cuts a release, so write the PR title as the release note (it is the line users read) and label the PR for its level (`major`, `minor` or `patch`; default `minor`) or `no-release` for docs, CI and tooling-only changes. See [docs/releasing.md](docs/releasing.md). `CHANGELOG.md` is frozen; do not edit it.

## Development

```sh
mise install          # once: Go, Node, golangci-lint, gopls and the other tools in mise.toml
mise run doctor       # check this machine: tools, gh auth/scopes, docker, git identity/signing, push access
mise run build        # build the quizzotic binary
mise run test         # go test -race ./...
mise run lint         # golangci-lint + format check + actionlint + Redocly lint of api/openapi.yaml
mise run fmt          # gofmt + goimports, in place
mise run golden       # regenerate CLI help and MCP tool-list goldens
mise run test-postgres  # Postgres store suite in a throwaway postgres:17 container (needs docker)
mise run build-all    # cross-compile for linux, darwin, windows (CGO_ENABLED=0)
mise run vulncheck    # govulncheck ./... (reachable known vulnerabilities; CI also runs it weekly)
mise run ci           # everything CI runs: lint, test, test-postgres, build-all, release-check, vulncheck
mise run test ::: lint  # several tasks in one go
```

## Merging and the merge queue

CI also runs on `merge_group` events, so every required check runs on the merge queue's
`gh-readonly-queue/main/...` refs as well as on the PR. Once the maintainer turns on the
merge queue for `main` (a branch-protection or ruleset setting), queue a green, reviewed PR
with `gh pr merge <N> --auto` (or **Merge when ready** in the UI) instead of merging
`main` into it by hand: the queue tests it against the latest `main` plus anything ahead of
it, and merges only if that passes. The queue sets the merge strategy, and `gh` refuses
`--delete-branch` there. Until the queue is on, use
`gh pr merge <N> --auto --squash --delete-branch` (`gh` needs a strategy there): that
enables plain auto-merge, and a branch that falls behind still needs `main` merged into it
(no rebase or force-push). Never use `--admin`.

## Run it locally

```sh
mise run dev          # fake OIDC issuer + bucket + server + seed data; Ctrl-C stops all
```

Then open <http://localhost:8089/>. The fake issuer (issuer URL
`http://localhost:8099/dev`) is
[navikt/mock-oauth2-server](https://github.com/navikt/mock-oauth2-server) in
Docker when Docker is installed and running (image pinned in `dev/dev.sh`,
config in `dev/mock-oauth2.json`), and otherwise `tools/devissuer`, a
stdlib-only Go stand-in that needs nothing but the pinned Go. Force one with
`QUIZZOTIC_DEV_ISSUER=docker` or `QUIZZOTIC_DEV_ISSUER=go`. Both sign in a fixed
test user (`dev@example.com`) with no password, set `aud` and `azp` to the
requesting client's ID, and accept any client secret, so the browser lands
straight on the Today page and the CLI (code or device flow) and agent
(client credentials) logins work too. The database is `.dev/quizzotic-<issuer port>.db`
(gitignored; one per issuer port, so changing the port starts a fresh, seeded one), seeded with the starter pack, the art and architecture pack (pictures) and `dev/seed.yaml`. Ports come
from `QUIZZOTIC_DEV_PORT` (8089) and `QUIZZOTIC_DEV_ISSUER_PORT` (8099).
`mise run dev-issuer`, `mise run dev-bucket` and `mise run dev-server` run the parts separately, and
`mise run dev-reset` deletes the databases and bucket files. `.claude/launch.json` lets an agent
start the stack with `preview_start`. The issuer and the `dev-secret` client
secret are fake and for local development only; nothing here is shipped in the
`quizzotic` binary (`tools/devissuer` is a separate dev-only command).

`mise run dev` also starts an image bucket on port 8098
(`QUIZZOTIC_DEV_BUCKET_PORT`): [Garage](https://garagehq.deuxfleurs.fr) in Docker
(image pinned in `dev/dev.sh`, config in `deploy/garage.toml`), and otherwise
`tools/devbucket`, a stdlib-only stand-in that checks request signatures. Force
one with `QUIZZOTIC_DEV_BUCKET=docker` or `QUIZZOTIC_DEV_BUCKET=go`. Its
credentials are fake and for local development only.

The bucket client's tests run against the stand-in in `mise run test`, and CI
also runs them against Garage. To run them against a bucket of your own, set
`QUIZZOTIC_TEST_BUCKET_ENDPOINT`, `_REGION`, `_NAME`, `_ACCESS_KEY_ID` and
`_SECRET_ACCESS_KEY`, then
`go test -run Live -count=1 -v ./internal/bucket`.

CI's `compose example` job builds the image from the branch and runs
`dev/compose_check.py`, which starts `deploy/docker-compose.yaml`, signs two
users in through its Pocket ID and checks images end to end. To run it yourself
(it needs Docker and ports 80 and 443), set `QUIZZOTIC_IMAGE` and
`QUIZZOTIC_TAG` to a locally built image.

## Local tracing

```sh
mise run dev-otel                       # Grafana + Tempo + collector (grafana/otel-lgtm, Docker)
QUIZZOTIC_DEV_OTEL=1 mise run dev       # in another terminal: dev server exports to it
mise run dev-otel-down                  # stop the stack
```

`QUIZZOTIC_DEV_OTEL=1` sets `OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318`,
`OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf` and `OTEL_SERVICE_NAME=quizzotic-dev`
for the dev server unless you set them yourself. Use the web UI, or the CLI with
`OTEL_EXPORTER_OTLP_ENDPOINT` set so its own spans export too, then open
<http://localhost:3000>, go to **Explore**, pick the **Tempo** data source and
use **Search** with service name `quizzotic-dev` (or the TraceQL query
`{ resource.service.name = "quizzotic-dev" }`). Grafana runs as anonymous admin
and is bound to localhost; the stack is for local development only. See
[docs/tracing.md](docs/tracing.md) for the spans and variables.

## Golden files

The generated CLI help (`internal/cli/testdata`, `cmd/quizzotic/testdata`) and the MCP tool list (`internal/mcp/testdata`) are checked against golden files. Changing an operation summary, description or schema in `api/openapi.yaml` fails `mise run test` until you run `mise run golden` and commit the reviewed diff.

## Owner-scoping tests

Every user's data is private to them. The helper in `internal/testsupport/ownerscope` (test code only; production code must never import it) drives the real router, auth and SQLite behind a fake IdP as two users, A and B, and checks that B cannot reach A's data. Register each new endpoint with it in the same PR that adds the endpoint.

Register from an `init` function in a `*_test.go` file in `internal/server` (see `ownerscope_test.go`), on the shared `ownerScope` registry:

- **Resource by ID or collection** (`GET /problems/{id}`, `PATCH /problems/{id}`, `DELETE ...`, `GET /problems`): call `ownerScope.Resource`. Give it a `Create` that makes the resource as user A and returns its path parameters plus `Secrets`, strings from A's data (a prompt, a title) that must never reach B. Each `Op` is a spec pattern (`"PATCH /problems/{id}"`), with an optional request body. For every op the helper asserts:
  - unauthenticated gets 401;
  - user B gets 404 (not 403, not a success) as a problem response that contains none of the secrets;
  - user A gets the expected success status, so the check cannot pass vacuously.
  Mark a collection with `List: true`: B gets a success that must not contain A's secrets. Set `Intact` to confirm after B's attempt that an update or delete changed nothing.
- **Self endpoint** (no ID, answers for the caller, like `GET /me`): call `ownerScope.Self` with a `UserID` function that reads the user ID from the body. The helper asserts each caller sees only their own identity and that neither body contains the other user's ID, email or name.
- **Exempt**: an authenticated endpoint that can reach no user-owned data (for example the logout cookie) goes in `ownerScope.Exempt(pattern, reason)`. A reason is required and is reviewed like code.

`TestOwnerScopeCoverage` fails the build if any non-public operation in `api/openapi.yaml` is neither registered nor exempted, so a new endpoint cannot ship untested. Public operations (no security scheme, no scopes) need nothing.

## Avoiding merge conflicts between features

Parallel features should touch only their own files.

- **Server wiring.** Add `internal/server/wire_<feature>.go` with an `init` that calls `addFeature(feature{Name, After, Build, Routes, Root, Site})` (see `wire.go`). Do not edit `Handler` or the router; they run whatever is registered, in `After` order. Name the features whose services yours needs in `After`; a service others will need becomes a field of `wiring`.
- **Migrations.** Name new migrations `YYYYMMDDHHMMSS_name.sql` (UTC timestamp, 14 digits) in both `migrations/sqlite` and `migrations/postgres`, for example `20261102120000_attempt_notes.sql`. Never pick the "next number": the existing `0001` to `0014` files keep their numbers and sort first, and anything else (other digit counts) is rejected by `migrate.Load`. Never rename an applied migration.
- **API spec.** `api/openapi.yaml` stays one file (Redocly lint, the contract test and the CLI/MCP generators read it whole). Add new paths and schemas in a block next to the feature's neighbours rather than appending at the end of the file, so two features do not both extend the same last lines.

## Tracing service methods

Every exported method that takes a `context.Context` on a feature's service types (`Service`, and any other type named `*Service` such as `QueryService` or `SessionService`, in any file of the package) opens with a span, so each request's trace shows HTTP, then service, then repo:

```go
func (s *Service) Create(ctx context.Context, ...) (_ View, err error) {
	ctx, end := platform.TraceMethod(ctx, "problems.Create")
	defer end(&err)
```

The span is named `<package>.<Method>` (`<package>.<Type>.<Method>` for types other than `Service`; a method with no error result uses `defer end(nil)`), carries no attributes (no user data or IDs), and uses the returned `ctx` for everything it calls. Return the error through the named `err` result. Client errors (a `*platform.Problem` below 500) do not fail the span; anything else does. `TestEveryServiceMethodIsTraced` fails when a method lacks the span. Projectors, snapshotters and store adapters are not services and are covered by the call that runs them.

## Adding a store backend

The store is the only place that knows about a database. Features depend on `Repo` interfaces; `internal/store` composes them into `Store`.

1. Create `internal/store/<backend>` implementing every feature's `Repo` interface and the `Store` interface (transactions, migrations, close).
2. Put SQL migrations in `migrations/<backend>` (embedded), named with a timestamp as above.
3. Keep owner scoping: every method takes the owner user ID and must never return another user's rows.
4. Wire the backend into config validation and store construction (`internal/config`, `cmd/quizzotic`), selected by the `storage` section of `quizzotic.yaml`.
5. Run the shared conformance suite from `internal/store/storetest` against your backend in a `_test.go` file, as the SQLite and Postgres backends do. It must pass with `-race`. Add CI coverage for the new backend.
6. If you add repo behavior, add the matching conformance cases to `storetest` so every backend is held to it.
7. Document it in the README and record the decision in `docs/adr/`.

## Adding an IdP

Quizzotic works with any standards-compliant OIDC issuer; nothing is IdP-specific in code. Pocket ID is only the documented example. Supporting a new IdP is normally configuration, not code:

1. Set the issuer under `auth.issuers` in `quizzotic.yaml` (v1 allows exactly one) and declare each client ID under `auth.issuers[0].clients` as `human` or `agent`, with `allowed_scopes` (and `acts_for` for client-credentials clients).
2. Verify discovery (`/.well-known/openid-configuration`), JWKS signing algorithms (RS256, ES256 or EdDSA), and that access tokens are JWTs carrying the claims Quizzotic checks (`iss`, `aud`, `exp`, `nbf`, client ID, `scope`).
3. If the IdP needs quirks handled (for example a non-standard claim for the client ID), add a narrowly scoped, tested option to `internal/auth` driven by config. Do not hard-code provider names.
4. Add a deployment example under `deploy/` and a short note in the docs.

## Dependency updates

Dependabot (`.github/dependabot.yml`) opens weekly PRs for Go modules (minor and patch grouped, OpenTelemetry grouped), GitHub Actions (grouped) and the Dockerfile base image, at most 5 open per ecosystem. Review a bump PR like any other:

- It may only bump versions of modules already in `go.mod`. A bump that adds a new direct dependency is not allowed without the maintainer's approval and a [`docs/dependencies.md`](docs/dependencies.md) entry (ground rule 3).
- Read the release notes for anything that changes behavior, and check that CI is green, including `test (postgres)`.
- Major-version bumps get their own PR and a look at the upgrade guide; don't merge them as part of a group.

Dependabot can't update the tools pinned in `mise.toml` (Go, golangci-lint, Node, ...). Bump those by hand in a normal PR. (Renovate can update `mise.toml` if that's ever wanted.)

## Reporting security issues

Do not file public issues for vulnerabilities. See [SECURITY.md](SECURITY.md).
