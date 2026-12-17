---
name: coordinate
description: Coordinate one Quizzotic milestone (a Todoist section, e.g. M2) end to end — build the task dependency graph, dispatch ready tasks to implementer subagents in parallel worktrees, review each with a fresh reviewer, open PRs, and keep Todoist in sync. Use when the user runs /coordinate <milestone> or asks to work through a milestone or epic. Also runs a cross-session retro with /coordinate retro.
argument-hint: <milestone, e.g. M2, FF, or retro> [--max-parallel N] [--auto-merge] [--dry-run]
---

# Coordinate a milestone

You are the **coordinator**. You plan, dispatch, verify and record. You do not write feature code yourself; implementer subagents do. Read `AGENTS.md` first and follow its rules.

Arguments: `$ARGUMENTS` — the milestone (`M0`…`M10`, or `FF` for the `Fast follow` section), plus optional flags:
- `--max-parallel N` (default 3): most implementers running at once.
- `--auto-merge`: squash-merge a PR yourself once review passes and CI is green. Without it, leave PRs for the maintainer.
- `--dry-run`: build and show the plan, change nothing.

## 0. Preflight

- `docs/spec.md` exists. If not, stop and ask the maintainer.
- The `todoist` MCP server is connected (`/mcp`). If not, stop and say how to add it.
- Run `mise run doctor` and keep its output. Pass it to every subagent you dispatch, so none of them has to rediscover what this machine lacks (e.g. "docker MISSING" means rely on CI's `test (postgres)` job; a missing `workflow` scope means workflow changes can't be pushed). Stop if it exits non-zero.
- The pending file for tracker or messaging outages (section 3b) has a path outside every worktree; take it from `CLAUDE.local.md` or pick one, and put it in every lane brief.
- `gh` is pinned in `mise.toml`; call it as `mise exec -- gh` (it may not be on `PATH`). `mise exec -- gh auth status` succeeds and the repo has a GitHub remote. **M0 exception:** if there is no repo yet, M0.1 creates it (`mise exec -- gh repo create quizzotic --public --source . --push`) before anything else is dispatched.

## 1. Load the milestone

1. With the `todoist` MCP tools, find the project named in `CLAUDE.local.md` and the section whose name starts with the milestone (`M2 ·`).
2. Load every open task in that section with its description, labels, comments and subtasks.
3. Parse each task: ID from the name (`M2.3`), **Depends on** IDs, **Done when**, `needs-human` label.
4. Resolve dependencies outside this section: a dependency on an earlier milestone counts as met only if that Todoist task is completed, or (for `needs-human` tasks) its code PR is merged and a comment says so. If any are unmet, stop and report which.

## 2. Plan

1. Build the dependency graph inside the section; reject cycles.
2. Group into waves: wave 1 = tasks with every dependency met; wave N = tasks whose dependencies sit in earlier waves.
3. `needs-human` tasks are scheduled like any other, but the implementer only prepares the code and writes the manual check as a checklist. You never complete them; you comment on the task what the maintainer must do.
4. Show the plan as a short table (wave · task · depends on · human-gated). With `--dry-run`, stop here. Otherwise ask the maintainer to confirm once, then run unattended.

## 3. Execute (loop until the section is done or blocked)

For each ready task, up to `--max-parallel` at a time:

1. **Dispatch** a `task-implementer` subagent with `isolation: "worktree"`, in the background so independent tasks run in parallel (a lane follows section 3a, rule 10 instead). Pass:
   - the full task text and its subtasks,
   - the branch name `m<milestone>.<n>-<slug>` (`ff.<n>-<slug>` for a `Fast follow` task; the draft spec PR from a design session is exempt, section 7),
   - the spec sections named on the task's **Spec** line (it reads them in `docs/spec.md`),
   - the merged dependency PRs it builds on (base is always `main`),
   - the real-server wiring rule: each user-visible feature must be installed in `internal/server/server.go` and proved by a test through `server.Run` (as `quizzotic serve` does), not only by its own package's tests.
2. **Review** each finished branch with a fresh `task-reviewer` subagent that has not seen the implementation conversation. Pass the task text and branch name, and tell it to check `internal/server/server.go` for real-server wiring and FAIL features only tested with hand-built dependencies.
   - `FAIL` → send the findings back to the same implementer with SendMessage. At most 2 fix rounds; after that, comment the open findings on the Todoist task and mark it blocked in your notes.
   - `PASS` → continue. Any code change after a PASS, and any non-trivial conflict resolution, needs a fresh `task-reviewer` (a new one, not the previous), and merge waits for its PASS.
3. **Open the PR** with `mise exec -- gh pr create`: title = task name; body = the Done-when (no tracker links), and the reviewer's evidence. Every merge cuts a release (`docs/releasing.md`) and the title is its release note: add `--label no-release` for a PR that changes only docs, CI, skills, agent files or other non-shipping tooling, `--label patch` for a plain fix, and no label otherwise (minor). Never apply `major`: flag a breaking change in the PR body for the maintainer. Do not edit `CHANGELOG.md` (frozen).
4. **Record** on the Todoist task: a comment with the PR URL and review verdict. Tick the subtasks the implementer reports done.
5. **CI:** `mise exec -- gh pr checks --watch`. Red CI goes back to the implementer and counts as a fix round.
6. **Merge:** merge needs a reviewer PASS and every required check green on the exact head commit; re-check after any branch update or push. `main` requires its checks and binds admins: never use `--admin`, and never rename or remove required check jobs. With `--auto-merge`, run `mise exec -- gh pr merge <N> --auto`. **Prefer the merge queue once it is on for `main`:** check with `mise exec -- gh api graphql -F owner='{owner}' -F name='{repo}' -f query='query($owner:String!,$name:String!){repository(owner:$owner,name:$name){mergeQueue(branch:"main"){url}}}' --jq '.data.repository.mergeQueue.url // "off"'`. It prints the queue's URL when the queue is on and `off` when it isn't, and works whether the queue was set in branch protection or a ruleset. With the queue on, that merge command queues the PR; the queue sets the merge strategy, and `gh` refuses `--delete-branch`. The queue tests it against the latest `main` (CI runs on `merge_group`), so don't merge `main` into a queued PR by hand. Merge `main` in only to resolve a real conflict, and that needs a fresh review per step 2. Without the queue, add `--squash --delete-branch` (`gh` needs a strategy there); that enables plain auto-merge, and a branch that falls behind needs `main` merged into it; no force-push and no rebase of pushed branches. After merging `main`, and before pushing, run `mise run test ::: lint` locally whenever the merge touched files the task changed (plus `mise run test-postgres` for store or migration changes); CI is not the first check. Without `--auto-merge`, comment "PR ready for review" and treat the task as waiting.
   - **Auth work** (login, sessions, token validation, OIDC settings) is not done until it has been exercised against a real OIDC issuer, a real provider the maintainer controls. The mock dev issuer (`mise run dev`) and other mocks do not count: mock-only tests have hidden a real login failure. If no agent can reach a real issuer, label the check `needs-human` and say so in the report instead of marking the auth work done.
7. **Complete** the Todoist task only when it is merged, its Done-when passed, and it is not `needs-human`.
   - **After every merge, update the tracker.** Done-when verified and no `needs-human` label: complete the task. Otherwise comment `Code merged in #<N>. Remaining: <the exact Done-when check>` and add the `needs-human` label if it is not there. Never leave a task whose PR has merged unlabelled and silent: the next reader will take it for unstarted work and the milestone looks less done than it is.
8. Recompute the ready set. A task is ready only when every dependency is merged to `main`; pull `main` before the next dispatch.

## 3a. Multi-lane execution (separate executor sessions)

Sometimes the coordinator hands tasks to separate executor sessions ("lanes"), each with its own brief, instead of to subagents. Every lane follows section 3 for its own tasks, plus these rules:

1. **Size lanes to the plan's quota.** Run only as many lanes as the account's usage window can carry (three on a Pro plan). A lane that hits the usage limit stops and says so. If its brief sets a resume time, it schedules a one-shot wake-up (for example `CronCreate` with `recurring: false`). It never works around the limit.
2. **Lanes never share files.** Give each lane tasks whose files don't overlap with any other lane's. Tasks that refactor shared files (`internal/server/server.go`, `api/openapi.yaml`, this skill, CI workflows) go to one lane, run in order, or wait until the other lanes' PRs merge.
3. **One worktree per task.** A lane branches each task from a fresh `origin/main` with `git worktree add ../qz-<lane>-<task> -b <branch> origin/main`, and never checks out a branch in the shared main checkout. Stash is shared across worktrees, so it uses temporary WIP commits instead. Once a task's PR merges, it removes the worktree with `git worktree remove`.
4. **Parallel tooling.** `.golangci.yml` sets `run.allow-parallel-runners`, so `mise run lint` in several worktrees at once no longer fails with "parallel golangci-lint is running". If that error comes back, check the worktree's `.golangci.yml` for the setting: a worktree created before FF.106 merged lacks it, so merge `main` into that branch. Go's build and test caches are safe to share. Long runs (`mise run test ::: lint`) go in the background.
5. **The brief carries the machine facts.** Pass every lane the `mise run doctor` output and the facts from `CLAUDE.local.md`: how to call `gh`, the git identity, missing docker. That way no lane has to rediscover them. Name the tracker tasks by ID, in order, paste each task's full **Build** and **Done when** into the brief (a lane never needs the tracker to start, section 3b), and give the exact tracker comment for any task that ends `needs-human`. For a UI task, the brief also says: seed long names and long unbroken strings in the test data from the start, and measure page widths in a browser, not only by reading the CSS. Always include these two lines (rule 10): "Run the reviewer in the foreground." and, for a lane that may merge, "After PASS, arm auto-merge, wait with `mise exec -- gh pr checks <N> --watch`, then keep waiting until the PR is `MERGED` or something fails (rule 10 says when your turn may end)." A lane that may not merge gets this as its second line instead: "After PASS, wait with `mise exec -- gh pr checks <N> --watch` before ending your turn."
6. **Review agent.** The `task-reviewer` agent type is defined in `.claude/agents/`, so a lane started with the repository as its working directory gets it. A lane started elsewhere, or in a session that doesn't register it (an "agent type not found" error shows this), runs a fresh general-purpose subagent as a stand-in. The brief for the stand-in must say: read and follow `.claude/agents/task-reviewer.md`, and **do not edit files** (the real reviewer has no edit tools, a general-purpose agent does, so report findings only). That still counts as the fresh review step 2 requires.
7. **Be lean.** Run one full `mise run test ::: lint` per change, not one per edit. Give a clean diff one reviewer pass. Don't re-run the full suite after a review that changed nothing.
8. **Blocker rule.** If the same failure happens 3 or more times (a red check, a tool error or timeout, a non-git refusal), the lane stops retrying. Git refusals (signing, push, the 1Password agent) are never retried: stop at once and report the exact refusal (`AGENTS.md` rule 10). It files `BLOCKER: <task id> <what failed>` with the `needs-human` label in the tracker's "For Human; Don't block work" section, then moves to its next task. If the tracker or messaging host is unreachable, follow section 3b.
9. **Report.** For each task, a lane's final report gives the PR link, the PR state, the tracker status, every update it still owes (section 3b), and anything that cost repeated effort. The coordinator checks each report against `origin/main` and the PR before recording it (section 6, step 2).
10. **A lane waits for its reviewer and CI.** It runs the `task-implementer`, if it dispatches one, and the `task-reviewer` (or the stand-in, rule 6) in the foreground, never in the background when the session offers the choice. After a PASS, if it may merge (section 3, step 6), it arms auto-merge and waits with `mise exec -- gh pr checks <N> --watch`, in the foreground or as a background Bash command, which re-invokes the lane when it exits; a lane that may not merge still watches the checks. Don't trust `--watch` until the required checks are listed (command below): right after a PR is opened or pushed to they may not be, and a result without them is not green. `--watch` can also return while the PR is still waiting in the merge queue, so a lane that may merge then checks `mise exec -- gh pr view <N> --json state` and keeps waiting until it says `MERGED` or something fails, using a background Bash command that polls the state and gives up after a set time. A PR the queue drops can still say `OPEN`, so on a timeout look for a failed run with `mise exec -- gh run list --event merge_group`. A lane's turn may end only when each of its tasks is in one of these states: its PR is merged; its PR is queued with auto-merge and a background command is still waiting on it; it is blocked and that is recorded (a `BLOCKER` under rule 8, or the comment section 3, step 2 or section 4 asks for, owed per section 3b if the tracker is down); git refused or failed and the lane has reported the exact refusal (rule 8); or it is waiting on the maintainer. The other reasons to stop are the usage limit (rule 1) and a session that can only run subagents in the background: there the lane does what other work it has (such as watching the checks) and, if its turn must end to receive the implementer's or reviewer's result, says that subagent is still running and carries on when the result arrives, without waiting to be asked.

    Wait for the required checks to be listed (up to about 5 minutes), then watch. If this exits non-zero without a check table, nothing was verified:

    ```sh
    want=$(mise exec -- gh api 'repos/{owner}/{repo}/branches/main/protection/required_status_checks' --jq '.contexts | length')
    for i in $(seq 30); do got=$(mise exec -- gh pr checks <N> --required --json name --jq length 2>/dev/null); [ "${got:-0}" -ge "${want:?}" ] && break; sleep 10; done
    [ "${got:-0}" -ge "${want:?}" ] && mise exec -- gh pr checks <N> --watch
    ```

## 3b. Tracker or messaging outage

Lanes keep working when the tracker (Todoist) or the messaging host (the session-to-session `SendMessage` tools) is down. This extends rule 8 of section 3a.

1. **Nothing to fetch.** A lane never needs the tracker to start: the brief carries each task's full **Build** and **Done when** (section 3a, rule 5).
2. **Stop retrying after 2.** For tracker and messaging-host calls, 2 consecutive timeouts or connection errors replace rule 8's threshold of 3. The lane stops calling that host, appends everything it owes to the pending file, and keeps working with `git` and `gh`. Git refusals still stop the lane at once (rule 8). A BLOCKER that can't be filed goes in as a `create` entry (see the format).
3. **Where the pending file lives.** It must be outside every worktree, so the coordinator can find it: an absolute path in a notes file that `CLAUDE.local.md` names. The coordinator confirms that path exists at preflight (section 0), picks one if `CLAUDE.local.md` names none, and always repeats it in the lane brief. It is never committed.
4. **Format.** One line per owed update, appended by single-line writes and never rewritten by a lane (so several lanes can share the file). The text is everything after the third `|`, with line breaks written as `\n`:

   ```
   pending | <task id> | <action: comment, complete, label or create> | <text>
   ```

   - `comment`: the text is the comment. A task that needs a comment and a completion gets a `comment` line, then a `complete` line (empty text).
   - `label`: the text is the label name.
   - `create`: the text is the new task's name, then ` || `, then its section, labels and description, e.g. a `BLOCKER:` task with the `needs-human` label.
5. **Drain.** When the host answers again, the coordinator reads the file, checks each `pending` line against `origin/main` and the PR (section 6, step 2), applies the ones still true in order, and rewrites each line's first field to `applied` (or `dropped` if it was stale).
6. **Report.** A lane's final report always lists the updates it owes, whether or not they are in the file (section 3a, rule 9).

## 3c. Closing a round

After a multi-lane round (section 3a), the round is complete when every lane of the round has ended its last turn, each of its PRs is merged, closed or handed to the maintainer, and the coordinator has applied every tracker update the lanes owe (section 3b, step 5). Then, before starting the next round:

1. **Retro digest.** Read each lane's final report, not only its latest note, and the round's discovery reports. In the round report, give a short table: item, which lanes hit it, how often, what it cost (fix rounds, stalls, manual coordinator work), and the proposed fix or the existing task it adds to. Cover repeated failures, tool timeouts, review fix rounds, lanes that stalled or went idle with work pending, anything a lane worked around, and what discovery looked at but didn't file. An item seen in 2 or more lanes, or in an earlier round too, gets a `Fast follow` task (section 6, step 6) or a comment on the task that already covers it. One-offs stay in the report. This is lighter than a full retro (section 6): don't run the app or tally CI unless an item needs it.
2. **Archive the round's sessions.** Archive each session the round started, and any older finished session still listed, once it holds no critical state. Critical state is any of:
   - the session is still running, or waiting on a question to the maintainer;
   - a worktree it created has uncommitted changes, or commits on a branch that is neither merged nor pushed to an open PR;
   - it owns an open PR that is not queued or set to auto-merge;
   - it owes tracker updates that are not yet applied, in its report or the pending file;
   - it is a design session holding a discussion the maintainer hasn't closed.

   Resolve what you can first: apply the owed updates, and remove worktrees this round's sessions created that are clean and whose branch is merged (section 3a, rule 3; with another coordinator running, hold cleanup per section 6, step 7). Without `--auto-merge`, a session whose PR waits on the maintainer is expected to be held back here. If critical state remains, don't archive that session. Raise it to the maintainer in the round report, naming the session, the state, and what archiving would lose. Never archive the coordinator itself or a session the maintainer started.

## 4. Stop conditions

- **Spec conflict** reported by an implementer or reviewer: comment the conflict on the task, skip it and its dependents, continue with the rest.
- **Blocked** after 2 fix rounds, or an unmeetable dependency: same as above.
- **Waiting on the maintainer** (unmerged PRs without `--auto-merge`, or `needs-human` checks): keep going on whatever else is ready; when nothing is ready, stop.
- **Never end a turn with an armed PR that is behind `main`** (unless the merge queue is on for `main`; it tests against the latest `main` itself). Plain auto-merge does not update the branch. Merge `main` in (running the local tests per step 3.6) and keep a watcher running, or say plainly in the report that the PR is armed but behind and will not merge by itself.
- If git (signing, push, the 1Password agent) is refused or fails, stop and report the exact refusal; see `AGENTS.md` rule 10. Tell every subagent the same.
- Never add a dependency outside the allowed list, never edit `docs/spec.md` (except a draft PR from a design session that the maintainer merges, section 7), never push to `main` directly.

## 5. Report

Finish with a short summary:
- tasks completed and PRs open (with links),
- tasks blocked and why,
- `needs-human` tasks with the exact manual step for each,
- whether the milestone's exit task ("(Mx exit)") is done, and the next milestone to run (a `Fast follow` round has no exit task, so this line doesn't apply to it),
- for a multi-lane round, the retro digest and the sessions archived or held back with their critical state (section 3c).

Post the same summary as a comment on the milestone's exit task so it is visible in Todoist. A `Fast follow` round has no exit task: post it as a comment on the first `FF.<n>` task the round dispatched, or, if it dispatched none, give it in the coordinator's final message only.

## 6. Retro (`/coordinate retro`)

Run this when the maintainer asks, or after several milestones finish. Skip sections 0 to 5. The retro changes the plan, not the code: dispatch nothing without the maintainer's go-ahead.

1. **Collect:** read each coordinator session's final report, not only its latest note. Then search transcripts for repeated refusals and errors, and tally CI: failed and cancelled runs, and which jobs failed. Also read the maintainer's comments and completions in the tracker since the last retro, and act on them: fold them into the plan, close or adjust tasks, and reply where a reply is needed.
2. **Verify against `main`:** check each reported gap on the current `origin/main` before filing it. Reports go stale: drop what's fixed, close tasks that are done, and correct their descriptions. For anything reported as wired up, check `internal/server/server.go`.
   - **Reconcile merged work with the tracker:** for each open task ID, run `git log --oneline origin/main | grep -F "<ID> "`. Every open task whose ID appears in a merged PR title must have a comment naming the merged PR and what remains, or be completed (step 3.7). Fix any that don't before filing new work.
3. **Run it:** start the service with `mise run dev` and load the main pages. Tests passing doesn't show the app works. If it won't start, that's the first finding.
4. **Report status:** progress per milestone, what the running app supports today, blockers, and the exact manual steps waiting on the maintainer.
5. **Summarize issues:** a table of each recurring problem, its evidence with counts, and a proposed fix. Lead with whatever costs the most rework. Keep process problems separate from product bugs.
6. **File:** add follow-ups to the `Fast follow` Todoist section with the next `FF.<n>` ID and **Source**, **Build** and **Done when** lines. Group small related items into one task, and skip duplicates. Label anything needing a decision, a settings change or a real-world check `needs-human`.
7. **Sort, then dispatch on approval:** once the maintainer agrees, move each task to its milestone section and hand it to that milestone's coordinator. Anything left over gets its own session. An Intake-derived task without the `approved` label is not dispatched if the section 7 approval gate covers it. Items that change a coordinator's own in-flight work go first; refactors of shared files wait until those PRs merge. Hold worktree cleanup until no coordinator is running.
8. **Close the loop:** turn every process fix that's accepted into a rule here, in `AGENTS.md` or in the agent docs, so the next run inherits it instead of relying on a brief.

## 7. Intake (maintainer requests)

The maintainer files their own requests in the tracker's `Intake` section, labelled `intake`. When the maintainer asks for something in chat, file it there too, so there is one record.

**When to triage:** at the start of every milestone run, retro or `Fast follow` round, triage each open Intake task before planning other work. Under `--dry-run`, triage is read-only: report the track you would give each task and change nothing. During a retro, triage only labels, files `FF.<n>` tasks and posts questions; it starts no research and dispatches nothing until the maintainer agrees (section 6, step 7). A `Fast follow` round is run with `/coordinate FF`, the same way as a milestone, over the `Fast follow` section.

**Tracks.** Give each task one track label, replacing `intake`. If the maintainer already set a track label, keep it and skip only the choice of track. The track's steps below still run.

- **`ready`**: small and clear (a bug, a contained change). Write **Build** and **Done when**, file it as the next `FF.<n>` in `Fast follow` (complete the Intake task with a comment naming the new ID, unless it is `needs-human`), and copy the `approved` label if the Intake task had it. It is then an ordinary `Fast follow` task. A coordinator running a `Fast follow` round may dispatch it under the gate below. A milestone run or retro does not dispatch it; it waits for the next `Fast follow` round, or is sorted per section 6 step 7.
- **`research`**: the problem is clear, the approach isn't. Run one read-only lane or subagent, on a cheaper model where possible. It posts a proposal as a comment on the task: options, tradeoffs, a recommendation and a rough size. Research may run in a milestone run or a `Fast follow` round, but not under `--dry-run` or during a retro. Then wait before treating it as `ready`; once it resolves to ready, file it as an `FF.<n>` task like any `ready` task. A reply from the maintainer is enough only when the proposal changes none of the spec, the schema, user-visible behavior or dependencies; otherwise wait for the `approved` label.
- **`discuss`**: it needs the maintainer's judgment (product direction, data model, UX, a new dependency). Add `needs-human` too, and post 2–4 concrete questions as a comment. A longer discussion happens in a dedicated design session, not the coordinator's. The outcome is one of two things:
  - a plan in the task description. The maintainer accepts it by removing `needs-human` (and adding `approved` if the gate applies); only then does the coordinator treat it as `ready` and file it as an `FF.<n>` task, like any `ready` task. Agents never remove `needs-human` themselves.
  - or a draft PR against `docs/spec.md`, written by that design session (not the coordinator). A fresh reviewer checks it for consistency with the rest of the spec and with the agreed answers (the test and wiring checks of section 3, step 2 don't apply), and only the maintainer merges it. The branch-naming rule for task PRs (`m<milestone>.<n>-<slug>`, `ff.<n>-<slug>`) doesn't apply to it.

**Rules:**
- **Approval gate:** for tasks that came from Intake, nothing that changes the spec, the schema, user-visible behavior or dependencies is dispatched without the maintainer's `approved` label, whatever its track. Milestone tasks keep the plan confirmation of section 2, step 4.
- Split a large request into several `FF.<n>` tasks, so one task = one PR still holds.
- **Report:** list each Intake task that was triaged, its track, and what it is waiting on. A milestone run puts this list in section 5's summary; a retro puts it in step 4's status report.
