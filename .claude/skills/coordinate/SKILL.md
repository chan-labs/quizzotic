---
name: coordinate
description: Coordinate one Quizzotic milestone (a tracker section, e.g. M2) or a Fast follow round end to end, or run a cross-session retro. Use when the user runs /coordinate <milestone>, asks to work through a milestone or epic, or runs /coordinate retro. Supplies Quizzotic's specifics to the general coordinate-project skill.
argument-hint: <milestone, e.g. M2, FF, or retro> [--max-parallel N] [--auto-merge] [--dry-run] [--tracker NAME]
---

# Coordinate Quizzotic

Arguments: `$ARGUMENTS`. The milestone is `M0`…`M11`, `FF` for the `Fast follow` section, or `retro`. The flags are explained in `coordinate-project`.

**Load the `coordinate-project` skill and follow it, with the specifics below.** It loads `delivery-tracker` for the work plan. Both are general skills kept outside this repository, in the maintainer's personal skills. If either isn't available, stop and say so; don't improvise the process from this file. Where this file or `AGENTS.md` differs from them, this repository wins.

## Tracker

- Todoist by default. `--tracker`, or another tracker named in the gitignored `CLAUDE.local.md`, replaces it. That file also holds the project and section IDs and the pending file's path.
- Sections: one per milestone, named `M2 · …`; `Fast follow` for `FF.<n>` tasks; `Intake` for the maintainer's requests; `For Human; Don't block work` for `BLOCKER:` tasks.
- Each milestone ends with an exit task, "(Mx exit)". Post the final report there; for a `Fast follow` round, on the first task it dispatched.
- `ready` Intake tasks become the next `FF.<n>`: complete the Intake task with a comment naming the new ID, unless it is `needs-human`, and copy `approved` across. Only a `Fast follow` round dispatches them.
- An accepted `discuss` item becomes either a plan in its task or a draft PR against `docs/spec.md`, written by its own design session. A fresh reviewer checks that PR for consistency; only the maintainer merges it.

## Preflight

- `docs/spec.md` exists. If not, stop.
- Run `mise run doctor`, stop if it exits non-zero, and put its output in every brief. "docker MISSING" means relying on CI's `test (postgres)` job; a missing `workflow` scope means workflow changes can't be pushed.
- Call `gh` as `mise exec -- gh` everywhere, including in the general skill's commands.

## Implementers and reviewers

- Use the `task-implementer` and `task-reviewer` agents in `.claude/agents/`. They apply the "Agent checklist" in `AGENTS.md`. A session started outside this repository doesn't register them: use a general-purpose agent told to read and follow that agent's file, and, for the reviewer, to edit nothing.
- Branches: `m<milestone>.<n>-<slug>` or `ff.<n>-<slug>`. A design session's spec PR is exempt.
- **Real-server wiring:** tell every implementer that a user-visible feature must be installed in `internal/server/` and proved by a test through `server.Run`. Tell every reviewer to FAIL one tested only with hand-built dependencies.
- **Full check:** `mise run test ::: lint`, plus `mise run test-postgres` for store or migration changes.
- **Auth work** (login, sessions, token validation, OIDC settings) isn't done until it has run against a real OIDC issuer the maintainer controls. The mock dev issuer doesn't count: mock-only tests have hidden a real login failure. If no agent can reach a real issuer, label that check `needs-human`.

## Pull requests

- Every merge cuts a release and the title is its release note (`AGENTS.md` rule 12). Use `--label no-release` for changes that don't ship, `--label patch` for a plain fix, and no label otherwise. Never apply `major`, and never edit `CHANGELOG.md`.
- `main` requires its checks and binds admins. Merging needs `--auto-merge` or the maintainer's standing approval. Use the merge queue when it is on; without it, `mise exec -- gh pr merge <N> --auto --squash --delete-branch`.

## Lanes

- Worktrees: `../qz-<lane>-<task>`.
- Tasks that change `internal/server/server.go`, `api/openapi.yaml`, `AGENTS.md`, this skill or the CI workflows share one lane.
- Lint can run in several worktrees at once. "parallel golangci-lint is running" means the branch predates that setting: merge `main` into it.

## Approval

The approval gate covers `docs/spec.md`, the schema, user-visible behavior and dependencies. Only the maintainer adds `approved` or removes `needs-human`. Agents never edit `docs/spec.md` outside a design session's draft PR.

## Retro

- For each open task ID, `git log --oneline origin/main | grep -F "<ID> "` finds merged work the tracker missed.
- Check anything reported as wired up in `internal/server/`.
- Run the app with `mise run dev`.
- Rules that hold for Quizzotic go here, in `AGENTS.md` or in the agent files. Rules that hold for any project go in the general skills.
