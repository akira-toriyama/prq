# prq design

Final synthesized design. All API facts below were live-verified against github.com GraphQL on 2026-07-03 (gh 2.80.0) across the three designer verification logs, plus judge re-verification of the two tie-breakers noted in Decisions. Items no designer could verify live are in the final section.

> **Reconciled with the shipped code on 2026-07-12.** Where this design first sketched a plan the v1 implementation later refined — the package layout (§5), the go-gh/toolchain pins (D1), the `checks` source (§1.1/§3.1/D15), and the test seams (§5) — the sections below now describe what the code actually does; deliberate departures remain called out under *v1 implementation deviations*. Eight of the nine *Unverified* items were live-checked on 2026-07-12 (marked ✓ in that section).

## Decisions

Where proposals A (api-correctness), B (agent-ux), C (robustness) conflicted:

| # | topic | decision | rationale |
|---|---|---|---|
| D1 | go-gh version | **v2.13.0** (design-time pin was v2.12.2) | at design time v2.13.0's `.mod` required go 1.25.0 while the local toolchain was go1.23.3, so v2.12.2 was pinned; 86a166c (2026-07-11) raised the floor and go-gh moved to v2.13.0 as the design-time §5 anticipated — the used API surface is unchanged. go.mod is the one home for the floor, the toolchain and go-gh's current version |
| D2 | behind-by fetch | in the main query via `pullRequest.baseRef.compare(headRef:"refs/pull/N/head")` (B) | judge re-verified live on fork PR cli/cli#13761: `behindBy:13`, cost 1 — one round trip, fork-proof, no base-name pre-resolve; drops A/C's conditional follow-up and A's `--behind` flag |
| D3 | `state` field | prq-derived verdict enum (B), not raw `mergeStateStatus` passthrough (A) | the synthesized verdict is the product; raw value still available as `merge_state` when it differs |
| D4 | multi-PR output | **NDJSON**, one object per line (B) | per-line `fp` diff with `grep -F`/`cmp`, no reflow, partial consumption; A/C's wrapper object adds bytes for no agent value |
| D5 | terminal-state gate | consult `pr.state` before everything; never retry UNKNOWN on non-OPEN (C) | C live-verified: merged PRs report `mergeable:UNKNOWN` forever; closed PRs report stale `mergeStateStatus:BLOCKED` |
| D6 | UNKNOWN retry | slim GraphQL probes only, no REST trigger; ladder 0.5/1/2/4 s, budget 8 s (C) | A's own test showed the REST trigger did not resolve a stuck PR in 60 s; querying is itself a trigger; drop the extra dependency on REST |
| D7 | fingerprint | 16-hex sha256 of normalized canonical string, **excluding** `headRefOid` (B, backed by A) | a push that yields an identical verdict (still all-pending) should not wake a babysit loop — the action is unchanged; run-id changes are included and do wake it. The commit is in the output as `head`, outside the hash |
| D8 | blocker grammar | `topic: detail [ -> action]` — ` -> ` only when a pasteable command/URL exists (merge of B+C) | B's mandatory `->` forces invented non-actions ("await review"); C's optional action keeps every emitted `->` executable |
| D9 | HAS_HOOKS | state CLEAN, exit 0, non_blocking note (B+C majority) | GitHub semantics: mergeable now, hooks run at merge time; A's exit 2 would spin loops on GHES-style repos forever |
| D10 | threads blocking | blocker only when BPR visible ∧ `requiresConversationResolution` ∧ unresolved>0; otherwise count-only, mentioned inside the residual-BLOCKED blocker (B+C, A's residual mention) | the setting is unreadable for non-admins; never fabricate a blocker, but surface the count where it is the likeliest cause |
| D11 | `--mine` phase 2 | `node(id:)` aliases with `isRequired(pullRequestId:)`, only for PRs needing check detail (C) | C live-verified the node(id) pattern; all-green boards cost 1 request; server-issued IDs avoid any injection concern |
| D12 | hard-failure exits | 3 = auth/permission (incl. masked NOT_FOUND, degraded-green); 4 = transient/execution; 64 = usage (C's split + B's degraded-green rule) | retrying later is meaningful for 4, pointless for 3; C verified NOT_FOUND masks private-vs-missing |
| D13 | `ACTION_REQUIRED` | its own blocker text (`needs manual approval`), not lumped into FAILING (C) | cifail can't fix a workflow-approval gate; wrong handoff wastes an agent turn |
| D14 | `EXPECTED` StatusContext | pending[] (wait), not blocker (A+B majority) | it can still start; the never-reported case is covered by the `MISSING` row (§2.2) and the residual blocker |
| D15 | pagination caps | contexts 4×100=400; threads 5×100=500 | majority values; `totalCount` keeps the truncated thread count honest (the `checkRunCountsByState`/`statusContextCountsByState` aggregates this row once named were not implemented — deviation #5) |
| D16 | cobra | no — stdlib `flag` | unanimous |
| D17 | check-count gauge | keep B's `checks` object (single-PR only) | ~50 B buys visible 3/4→4/4 progress without names; sourced free from aggregates |
| D18 | `ci` field | raw rollup state verbatim, `"NONE"` when rollup null (A) | never invent synonyms for enums agents already know; C's PASSING/FAILING remap adds a translation layer |
| D19 | `STALE` conclusion | blocker `check: '<name>' STALE -> re-run after push` (A) | B's table missed it entirely; C's lump into FAILING sends cifail at a non-failure |

---

## 1. Output JSON contract

### 1.1 Single-PR mode

One JSON object, one line, `\n`-terminated, UTF-8, no ANSI, stdout only. Field order is normative (Go struct order, `json.Encoder` with `SetEscapeHTML(false)`). Two runs against identical facts are byte-identical.

```json
{"pr":"cli/cli#13781","state":"BLOCKED","draft":true,"head":"0123456789abcdef0123456789abcdef01234567","fp":"9f3a1c2b7e4d5a60","blockers":["review: REVIEW_REQUIRED (codeowners)","check: 'lint' FAILING -> cifail --run 987654 -R cli/cli","behind: 3 commits behind trunk -> gh pr update-branch 13781 -R cli/cli"],"pending":["check: 'build' RUNNING"],"non_blocking":["check: 'benchmark' FAILING (optional) -> cifail --run 987700 -R cli/cli"],"annotations":["check: 'lint' says: ruff failed (exit 1)"],"checks":{"req_ok":2,"req_fail":1,"req_run":1,"opt_fail":1},"unresolved_threads":2,"behind_by":3,"ci":"FAILURE","review":"REVIEW_REQUIRED","mergeable":"MERGEABLE","merge_state":"BLOCKED","queue":{"position":3,"state":"AWAITING_CHECKS","eta_s":840},"degraded":["threads"],"final":true,"fp_note":"none of these last two appear together; sample shows shape only"}
```

(`fp_note` is illustrative commentary, not a real field.)

| # | field | type | presence | semantics |
|---|-------|------|----------|-----------|
| 1 | `pr` | string `owner/repo#N` | always | canonical key; URL is derivable — no `url` field |
| 2 | `state` | enum | always | prq verdict: `CLEAN` \| `UNSTABLE` \| `PENDING` \| `BLOCKED` \| `QUEUED` \| `MERGED` \| `CLOSED` \| `UNKNOWN` (§2.1) |
| 3 | `draft` | bool | omit unless true | the PR is open and marked as draft. A field, never a blocker (§2.2): `state` says what stands before the merge once the author runs `gh pr ready` |
| 4 | `head` | 40-hex SHA | always | `headRefOid`: the commit that the checks and `annotations` are about. Not in the fp (D7) |
| 5 | `fp` | 16 lowercase hex | always | fingerprint (§1.4) |
| 6 | `blockers` | []string | **always, even `[]`** | needs action; grammar §1.3; cap 8, then `"+N more"` |
| 7 | `pending` | []string | omit if empty | blocks merge but resolves on its own (required checks running or not reported yet, mergeable computing); cap 8 + `"+N more"` |
| 8 | `non_blocking` | []string | omit if empty | advisory, excluded from fp: optional failing checks (with cifail handoff), `"<k> optional checks pending"` aggregate, hooks note, truncation notices; cap 5 |
| 9 | `annotations` | []string | omit if empty | what the failing checks of `blockers` and `non_blocking` say about themselves: read them first when a check is red. Excluded from fp; grammar and selection §1.3; cap 5, then `"+N more"` |
| 10 | `checks` | object | omit if no checks | ints `req_ok,req_fail,req_run,opt_fail,opt_run`, each omitted when 0; sourced from the walked contexts only (≤400; the count aggregates originally planned were not implemented — deviation #5) |
| 11 | `unresolved_threads` | int | omit when 0 **and** not degraded | client-side count of `isResolved==false` |
| 12 | `behind_by` | int | omit when 0 or unobtainable | from `baseRef.compare` (D2) |
| 13 | `ci` | string | omit when no rollup and state not BLOCKED | raw `statusCheckRollup.state` verbatim; literal `"NONE"` when rollup is null (verified null happens: cli/cli#13781) |
| 14 | `ci_note` | string | omit unless `ci` is `FAILURE` and no check that counts is red | one fixed sentence that says why `ci` is red: GitHub's total still counts runs that a newer run replaced (§2.2). Omitted when the check list has a gap (`degraded` holds `checks`, `checks_truncated` or `required`: GitHub nulls a check whose `isRequired` errors), because a red check may be in the part that prq did not read. Excluded from fp |
| 15 | `review` | enum | omit when null | raw `reviewDecision`: `APPROVED\|CHANGES_REQUESTED\|REVIEW_REQUIRED`; null = no review requirement (verified null happens) |
| 16 | `mergeable` | enum | **omit when `MERGEABLE`** | `CONFLICTING` \| `UNKNOWN` only; absence == MERGEABLE |
| 17 | `merge_state` | enum | omit when equal to `state` | raw `mergeStateStatus`, for transparency when the verdict diverges (e.g. state `CLEAN`, merge_state `HAS_HOOKS`) |
| 18 | `queue` | object | omit unless relevant | `{"position":N,"state":"<MergeQueueEntryState>","eta_s":N}` (`eta_s` omitted when API null); special form `{"required":true}` when ready-to-enqueue (§2.3 BLOCKED row) |
| 19 | `degraded` | []string | omit if empty | unavailable signals: `"threads"`, `"required"`, `"merge_state"`, `"checks_truncated"`, `"threads_truncated"`, `"behind"`, `"ghes"` |
| 20 | `final` | bool | omit unless true | only on MERGED/CLOSED: stop polling regardless of exit code |

Omission contract: **absence of an omit-when-empty field means its zero value, unless the corresponding signal is listed in `degraded`.** `annotations` is the exception: it is also absent when they could not be read (§2.4).

Never emitted: `url`, `title`, timestamps, actor names (bytes + determinism).

### 1.2 Multi-PR mode (`--mine`) — NDJSON

One object per line, sorted by `pr` (repo asc, number asc). Same schema minus `head`, `non_blocking`, `annotations`, `checks`, `queue.eta_s` (act on a specific PR via a single-PR call). Per-PR failures are error lines; they do not fail the invocation:

```
{"pr":"a/x#12","state":"PENDING","fp":"1a2b3c4d5e6f7a8b","blockers":[],"pending":["check: 'build' RUNNING"]}
{"pr":"a/y#7","state":"BLOCKED","fp":"c0ffee0012345678","blockers":["review: CHANGES_REQUESTED"],"unresolved_threads":3}
{"pr":"a/z#3","error":{"code":"not_found_or_forbidden"}}
```

`blockers`/`pending` capped at 3 entries + `"+N more"` per line. No summary line — the exit code carries the rollup. If discovery finds more PRs than `--limit`, the final line is `{"truncated":true,"total":N}`.

### 1.3 blockers[] string grammar

```
entry  := topic ": " detail [ " -> " action ]
topic  := "review" | "check" | "checks" | "conflict" | "behind"
        | "threads" | "queue" | "blocked" | "closed"
action := pasteable command or URL only, ≤ 120 chars
```

Rules: at most one ` -> ` (ASCII, the safe split token); check names in single quotes, emitted verbatim (only free text — agents must not parse inside quotes); `-R owner/repo` and PR number always embedded in pasteable actions. Entries sorted by fixed topic precedence (`closed < review < check/checks < conflict < behind < threads < queue < blocked`) then bytewise by check name — deterministic.

Complete vocabulary (synthesis emits nothing else):

```
closed: PR closed without merge
review: CHANGES_REQUESTED
review: REVIEW_REQUIRED
review: REVIEW_REQUIRED (codeowners)
check: '<name>' FAILING -> cifail --run <runid> -R <o/r>
check: '<name>' FAILING -> <detailsUrl|targetUrl>          (workflowRun null / StatusContext)
check: '<name>' FAILING                                    (no run id, no url)
check: '<name>' TIMED_OUT|CANCELLED|STARTUP_FAILURE -> …   (conclusion spelled out when ≠ FAILURE)
check: '<name>' ACTION_REQUIRED (needs manual approval)
check: '<name>' STALE -> re-run after push
check: '<name>' MISSING (required, never reported)         (required by branch protection or a ruleset, and no check is unfinished; never in --mine)
conflict: merge conflicts with <base>
behind: <N> commits behind <base> -> gh pr update-branch <N> -R <o/r>   (action only if viewerCanUpdateBranch)
behind: out of date with <base>                             (compare failed; degraded note added)
threads: <N> unresolved -> resolve via gh pr-review
queue: entry UNMERGEABLE (will be ejected)
blocked: cause not visible to this token (hidden protection rule, required deployment, or push restriction; <K> unresolved threads)
```

pending[] vocabulary: `check: '<name>' RUNNING`, `check: '<name>' PENDING`, `check: '<name>' EXPECTED`, `check: '<name>' NOT_REPORTED (required, other checks unfinished)` (never in --mine), `checks: <N> required running` (collapse when >3), `queue: position <N> <STATE> (~<X>m)`, `mergeable: still computing (retry budget exhausted)`.

non_blocking[] vocabulary: `check: '<name>' FAILING (optional) -> …`, `<k> optional checks pending`, `hooks: pre-receive hooks run on merge`, `queue: ready to enqueue (merge queue enabled)`, and the generic overflow fold `+<n> more` (one cap over the whole list — since non_blocking mixes check lines with the hooks/queue/pending entries, the fold is not check-specific).

annotations[] vocabulary: `check: '<name>' says: <message>`, and the fold `+<n> more`. The message is the check's own prose, so an agent reads it whole and does not split it on ` -> `. prq folds each run of whitespace into one space and cuts the message at 400 characters.

- **Selection**: an annotation of a failing check with `annotationLevel` `FAILURE` and `path` `.github`, the path GitHub gives an annotation that names no file. `Process completed with exit code <N>.` is left out: the runner puts it on every failed step. An annotation on a file (vale, golangci-lint) is left out too, because there can be many and `cifail` prints them.
- **Order**: required checks, then optional ones, each by check name.
- **The command in a message stays out of the blocker line.** What follows ` -> ` there is for the reader to run. A gate that waits for a review names a command that only the reviewer may run, and the message says who that is.

### 1.4 Fingerprint (`fp`)

`fp = hex(sha256(canonical))[0:16]` where

```
canonical = "v2|" + pr
          + "|" + state
          + "|draft=" + ("1" | "0")
          + "|" + join(sort(norm(blockers)), ";")
          + "|" + join(sort(pendingCheckNames), ";")
          + "|r=" + (review // "-")
          + "|m=" + (mergeable // "MERGEABLE")
          + "|t=" + itoa(unresolvedThreads)
          + "|d=" + join(sort(degraded), ",")
```

Normalization (`norm`, hashing only, not display): `behind: <N> commits…` → `behind`; pending entries reduce to check name only; the `queue` object is excluded entirely (position/ETA churn is noise; queue entry/exit changes `state`, which is hashed; UNMERGEABLE surfaces as a hashed blocker). Blockers otherwise hashed **verbatim, including cifail run ids** — a re-run of a failing check yields a new fp and wakes the loop to inspect the new failure instance.

Invariant under: field order, pagination order (checks sorted before synthesis), base-branch advancement, queue position/ETA drift, optional-check churn, pushes that don't change the verdict (`headRefOid` excluded — D7), `annotations`, timestamps (never fetched). Changes on: blocker-set change, required-check re-run, state transition, the draft mark, review decision, unresolved-thread count, degradation set. `v2|` prefix: a grammar change bumps it and wakes every loop exactly once (`v1|` hashed the draft mark as a blocker). Contract: compare for equality only, never decode.

### 1.5 Byte budget (measured by designers; enforced by caps + tests)

Single clean ≈ 130 B; typical blocked (4 blockers + scalars) ≈ 520 B; hard ceiling ≈ 1.2 KB (caps: blockers ≤8, pending ≤8, non_blocking ≤5, strings ≤120 chars), plus the annotations (≤5, each message ≤400 chars). `--mine` line 130–210 B, plus about 100 B with `ci_note`. Golden test asserts busy-PR fixture ≤ 1024 B and multi-line ≤ 256 B.

---

## 2. Blocker synthesis rules

Pure function `synth.Synthesize(Facts) Verdict`. Evaluation: **terminal gate → per-fact decomposition → mergeStateStatus fallback**.

### 2.1 Terminal gate + state derivation (first match wins)

1. `pr.state==MERGED` → `MERGED`, `blockers:[]`, `final:true`, exit 0. No retry, no decomposition (verified: merged PRs report `mergeable:UNKNOWN` forever — cli/cli#13786).
2. `pr.state==CLOSED` → `CLOSED`, blocker `closed: PR closed without merge`, `final:true`, exit 1. Stale `mergeStateStatus` ignored (verified: cli/cli#13782 reports stale BLOCKED).
3. `mergeQueueEntry.state==UNMERGEABLE` → `BLOCKED` + queue blocker.
4. `mergeQueueEntry != null` otherwise → `QUEUED`, queue pending entry + `queue{}` object; the `behind` blocker is suppressed (the queue rebases).
5. blockers[] non-empty (per §2.2) → `BLOCKED`.
6. pending[] non-empty → `PENDING`.
7. `mergeable==UNKNOWN` after retry budget → `UNKNOWN`.
8. `mergeStateStatus==UNSTABLE` → `UNSTABLE`.
9. else → `CLEAN`.

### 2.2 Decision table (OPEN PRs; rows additive; dedup rules at end)

| input | condition | output |
|---|---|---|
| `isDraft` | true (OPEN) | field `draft:true`, no blocker and no effect on `state`. The mark is the author's own to lift, and a fleet that keeps every PR a draft until its merge needs the verdict to say what else is in the way. `mergeStateStatus` leaves the mark out as well: a draft reads `BLOCKED` while a required check runs and `CLEAN` once all are green (measured 2026-12-15 on akira-toriyama/prmap#19) |
| `reviewDecision` | `CHANGES_REQUESTED` | blocker `review: CHANGES_REQUESTED` |
| | `REVIEW_REQUIRED` | blocker `review: REVIEW_REQUIRED`; suffix ` (codeowners)` iff any `reviewRequests.nodes[].asCodeOwner==true` |
| | `APPROVED` / null | nothing (field carries it) |
| required CheckRun | conclusion `SUCCESS`/`NEUTRAL`/`SKIPPED` | nothing (counted in `checks.req_ok`) |
| | conclusion `FAILURE`/`TIMED_OUT`/`CANCELLED`/`STARTUP_FAILURE` | blocker `check: '<n>' FAILING -> cifail --run <checkSuite.workflowRun.databaseId> -R o/r`; conclusion spelled out when ≠ FAILURE; `workflowRun` null (verified on app checks, e.g. CodeQL) → `-> <detailsUrl>`; no url → bare |
| | conclusion `ACTION_REQUIRED` | blocker `check: '<n>' ACTION_REQUIRED (needs manual approval)` |
| | conclusion `STALE` | blocker `check: '<n>' STALE -> re-run after push` |
| | status ∈ `QUEUED,IN_PROGRESS,WAITING,PENDING,REQUESTED` | pending `check: '<n>' RUNNING` (collapse >3 → `checks: N required running`) |
| required StatusContext | state `FAILURE`/`ERROR` | blocker `check: '<ctx>' FAILING -> <targetUrl>` (no run id exists for commit statuses) |
| | state `PENDING` | pending `check: '<ctx>' PENDING` |
| | state `EXPECTED` | pending `check: '<ctx>' EXPECTED` (D14) |
| optional context failing | any failure state | non_blocking `check: '<n>' FAILING (optional) -> …` (cap 5, then aggregate) |
| optional contexts pending | any | non_blocking `<k> optional checks pending` (one aggregate entry) |
| `statusCheckRollup==null` | | `ci:"NONE"`; no check rows (verified: cli/cli#13781) |
| names that the base branch requires, absent from the rollup's newest runs | `requiredStatusCheckContexts` (BPR visible) or a ruleset (`rules`) lists them; `mergeStateStatus` is `BLOCKED` or null; no check that counts is unfinished | blocker `check: '<n>' MISSING (required, never reported)` — the fork-PR never-started case (observed shape: cli/cli#13787/#13665: BLOCKED, all-green or zero required contexts) |
| | the same, while a check that counts, required or optional, is unfinished | pending `check: '<n>' NOT_REPORTED (required, other checks unfinished)` |
| `mergeable==CONFLICTING` | | blocker `conflict: merge conflicts with <base>` |
| `mergeStateStatus==BEHIND` | compare succeeded | blocker `behind: <N> commits behind <base>` (+ update-branch action iff `viewerCanUpdateBranch`) |
| | compare failed | blocker `behind: out of date with <base>` + `degraded:["behind"]` |
| `behind_by>0`, mss ≠ BEHIND | | field only, no blocker |
| unresolved>0 | BPR visible ∧ `requiresConversationResolution` | blocker `threads: <N> unresolved -> resolve via gh pr-review` |
| | otherwise | count-only in `unresolved_threads` |
| `locked==true` (OPEN) | | nothing — locking does not block merge |

Dedup: (a) DIRTY/CONFLICTING emit one conflict blocker; (b) queue membership suppresses `behind`; (c) `MISSING` and `NOT_REPORTED` never duplicate a name already reported as EXPECTED/pending, and print a name once when BPR and a ruleset, or two rulesets, require it.

**A missing check is not "ready to enqueue".** In a repository with a merge queue, a PR that lacks a required check and a PR that only has to be queued both read `BLOCKED` with every reported required check green. The `MISSING` row tells them apart (§2.3, `BLOCKED`). primer/react requires 11 checks by a ruleset. On 2026-12-27, 8 of the 25 approved open PRs that a search returned lacked between 3 and 11 of them ([#8842](https://github.com/primer/react/pull/8842) lacked 3), and each of the 25 merged PRs that a search returned held all 11.

**An absent check waits while another is unfinished.** GitHub adds a job that waits for others (`needs`) to the rollup only when those have ended. In five `ci.yml` runs of akira-toriyama/dotfiles, the required `ci-gate` was created in the second in which the last job before it ended, 2 to 18 minutes after the first job (read on 2026-12-27). So while any check is unfinished, an absent one gets the `NOT_REPORTED` row and exit 2, and once none is, the `MISSING` row and exit 1. An empty rollup holds no unfinished check, so it gives `MISSING`. Right after a push that is too early, but prq cannot tell that moment from a PR on which no workflow starts, and exit 2 would keep a loop waiting there for good: the rollup of [cli/cli#13781](https://github.com/cli/cli/pull/13781) was still empty almost five months after its last commit. The rule has that cost where an optional commit status stays `PENDING`, as `tide` had for a month on [kubernetes/kubernetes#117174](https://github.com/kubernetes/kubernetes/pull/117174): a PR that lacks a required check and nothing else stays at exit 2 there, and `pending` names the check.

**Which checks count.** The rollup keeps every workflow run of the head commit. A second run on one commit is ordinary: a label, an edited title or a review starts one. Of the runs that one event started of one workflow, only the newest counts, and prq reads none of the checks of the older ones. `current` in `internal/synth` does this before any row above. It follows GitHub, whose `mergeStateStatus` was read on 2026-12-23 on pull requests in glyph-livefire that were closed without merging. The older check was red in each row but the last:

| On one commit | `mergeStateStatus` | The older run |
|---|---|---|
| a newer green run of the same workflow and event ([#245](https://github.com/akira-toriyama/glyph-livefire/pull/245)) | `CLEAN` | does not count |
| the same, with the older run re-run after it, red again (#245) | `CLEAN` | does not count |
| a newer run that skipped the check (#245) | `CLEAN` | does not count |
| a newer run without a check of that name ([#247](https://github.com/akira-toriyama/glyph-livefire/pull/247)) | `CLEAN` | does not count |
| a newer green run that another event started (#247) | `BLOCKED` if required, `UNSTABLE` if optional | counts |
| a newer green run of another workflow ([#248](https://github.com/akira-toriyama/glyph-livefire/pull/248)) | `BLOCKED` if required, `UNSTABLE` if optional | counts |
| the same, where the two workflow files have one `name:` (#248) | `UNSTABLE`; measured on an optional check only | counts |
| a red and a green check of one name in the same run ([#246](https://github.com/akira-toriyama/glyph-livefire/pull/246)) | `BLOCKED` if required, `UNSTABLE` if optional | both count |
| a newer run without a required check that was green in the older one (#245) | `BLOCKED` | does not count: prq prints `MISSING` |

- Where several checks of one name count, prq shows the worst one.
- Not measured: two pull requests with one head commit, whose runs the rollup holds together. prq lets the newest run stand for both. If GitHub does not, `mergeStateStatus` still says `BLOCKED` or `UNSTABLE`, and prq's `state` follows it.
- Checks that no workflow run started need no rule here: of two that the Checks API added to one suite under one name, the rollup held only the newer (#246).
- `ci` stays the rollup's own `state` (D18), which does count the older runs: it read `FAILURE` in each `CLEAN` row above. Where those runs hold the only red checks, `ci_note` says so, and the reader does not have to look for a red check that is not there. Leaving the older runs out of `ci` would give the field a new meaning, which needs a major version (README, "Compatibility").

### 2.3 `mergeStateStatus` — every enum value (live enum: `DIRTY, UNKNOWN, BLOCKED, BEHIND, UNSTABLE, HAS_HOOKS, CLEAN`; no `DRAFT` in live schema — draft comes from `isDraft`)

| value | handling | exit |
|---|---|---|
| `CLEAN` | no blocker; state CLEAN | 0 |
| `HAS_HOOKS` | state CLEAN; non_blocking `hooks: pre-receive hooks run on merge`; `merge_state` field surfaces it (D9) | 0 |
| `UNSTABLE` | state UNSTABLE; optional failing/pending → non_blocking; mergeable right now | 0 |
| `BEHIND` | `behind` blocker → BLOCKED | 1 |
| `DIRTY` | conflict blocker (deduped with `mergeable==CONFLICTING`) → BLOCKED | 1 |
| `BLOCKED` | **no direct blocker.** Full §2.2 decomposition. If it yields nothing and pending[] is empty: (a) if `isMergeQueueEnabled` ∧ rollup ok ∧ review ok → state CLEAN + `queue:{"required":true}` + non_blocking `queue: ready to enqueue …` (next verb is enqueue, not merge — UNVERIFIED inference, see final section); (b) else residual blocker `blocked: cause not visible to this token (…; <K> unresolved threads)` — the honest answer to cli/cli#10775, verified real on cli/cli#13665 (APPROVED + all-green + still BLOCKED) | 1/2/0 |
| `UNKNOWN` | OPEN → retry loop §3.3; non-OPEN → ignored. After budget: component blockers win if present (BLOCKED/1); else state UNKNOWN + pending `mergeable: still computing …` | 1/2 |

### 2.4 Degraded handling

go-gh populates the response struct **before** returning `*GraphQLError` (source-verified through the version D1 records; go.mod is the one home for the version in use), so prq always synthesizes from whatever arrived:

- `reviewThreads` errored → omit `unresolved_threads`, `degraded:["threads"]`, threads blocker disabled.
- `isRequired` errored on any context → `degraded:["required"]`, because GitHub returns `null` for the whole check, its name and conclusion included (measured 2026-12-29); **conservative fallback**: every failing check becomes a blocker (detail suffixed `(required?)`), every pending check → pending[]. Over-block rather than false-CLEAN.
- `mergeStateStatus`/`mergeable` null → `degraded:["merge_state"]`, synthesize from components only.
- `annotations` errored, on any page of contexts → left out, and no token: a token would turn a mergeable PR into exit 3 for the loss of an explanation.
- Pagination caps hit → `degraded:["checks_truncated"|"threads_truncated"]` + non_blocking notice; `ci`/`checks` stay exact via aggregates and `totalCount`; `unresolved_threads` becomes a lower bound.
- `statusCheckRollup` errored, or its pages were cut off (`degraded` holds `checks` or `checks_truncated`) → no `MISSING` or `NOT_REPORTED` row: a required check may have reported on the part that prq did not read.
- BPR null (the normal non-admin case — verified) is **not** degradation; the rows that need it simply don't fire.
- `rules` errored → no token, and a check that only a ruleset requires gets no `MISSING` or `NOT_REPORTED` row. If nothing else blocks the PR, the residual blocker (§2.3) stands.

Degradation changes the exit code only when it undermines a green/wait verdict (§4.3).

---

## 3. GraphQL design

### 3.1 Single-PR query — 1 HTTP request, cost 1 (verified)

`$headRef` = `"refs/pull/<N>/head"`, constructed from the PR number (judge re-verified: fork PR compare works, cost 1).

```graphql
query PRState($owner:String!,$name:String!,$number:Int!,$headRef:String!) {
  repository(owner:$owner,name:$name) {
    pullRequest(number:$number) {
      id number state isDraft headRefOid
      mergeable mergeStateStatus reviewDecision baseRefName
      isMergeQueueEnabled viewerCanUpdateBranch
      mergeQueueEntry { position state estimatedTimeToMerge }
      reviewRequests(first:20) { nodes { asCodeOwner } }
      reviewThreads(first:100) {
        totalCount pageInfo { hasNextPage endCursor } nodes { isResolved }
      }
      baseRef {
        compare(headRef:$headRef) { behindBy }
        branchProtectionRule {
          requiresConversationResolution requiredStatusCheckContexts
        }
        rules(first:100) { nodes { parameters {
          ... on RequiredStatusChecksParameters { requiredStatusChecks { context } }
        } } }
      }
      statusCheckRollup {
        state
        contexts(first:100) {
          totalCount
          pageInfo { hasNextPage endCursor }
          nodes {
            __typename
            ... on CheckRun {
              name status conclusion detailsUrl
              isRequired(pullRequestNumber:$number)
              checkSuite { workflowRun { databaseId event workflow { databaseId } } }
              annotations(first:50) { nodes { annotationLevel path message } }
            }
            ... on StatusContext {
              context state targetUrl
              isRequired(pullRequestNumber:$number)
            }
          }
        }
      }
    }
  }
}
```

Verified load-bearing facts: `PullRequest.statusCheckRollup` exists directly (no `commits(last:1)` hop); `isRequired` **requires** `pullRequestId` or `pullRequestNumber` even PR-rooted (error: "A pull request ID or pull request number is required", node nulled, partial data delivered); `mergeStateStatus` needs no preview header; `branchProtectionRule` returns silently-null for non-admins; `rules`, the rules of the active rulesets that apply to the branch, needs no admin right (read on primer/react with permission `READ`) and adds no rate-limit cost (1 with it and without it, on five PRs; both measured 2026-12-27); `contexts(first:101)` → `EXCESSIVE_PAGINATION` **and nulls the rollup subtree** — never over-ask. The codeowner suffix is derived from `reviewRequests[].asCodeOwner`, not `requiresCodeOwnerReviews`; fields the synthesizer never reads (`locked`, `isCrossRepository`, `isInMergeQueue`, `aheadBy`, `requiresStrictStatusChecks`, and the per-state count aggregates) are deliberately not selected — the query above is exactly what ships.

The reason of a red check comes from its annotations and not from a comment that a bot writes on the pull request. The annotations sit under the check that the query already reads, so they need no request of their own: on akira-toriyama/facet#540, with 17 checks, the rate-limit cost is 1 with `annotations(first:50)` and without it (measured 2026-12-23). The page is 50 because a job can write ten warnings before the error that gives its reason: a check of akira-toriyama/glyph-livefire#240 holds ten. A comment is a separate field with a long Markdown body, and prq would have to know which bot wrote it and how it is laid out.

### 3.2 Pagination

- **contexts**: page size 100 (hard max); follow `endCursor` up to 3 more pages (400 total), contexts-only follow-up query with the same `isRequired` arg. Past cap: `degraded:["checks_truncated"]`, non_blocking `+N more checks not shown`; per-state aggregates keep `ci`/`checks` exact.
- **reviewThreads**: 100/page, up to 5 pages (500). Past cap: `degraded:["threads_truncated"]`, `unresolved_threads` = lower bound, `totalCount` exact.
- `--mine` never paginates; per-line truncation flags.

### 3.3 UNKNOWN-mergeable retry policy

- Applies **only** when `pr.state==OPEN && mergeable==UNKNOWN` (D5/D6). Verified: fresh PRs pair `mergeable:UNKNOWN` with `mergeStateStatus:UNKNOWN` — never trust the rest of an UNKNOWN response's merge state.
- **5 attempts total** (1 full + up to 4 slim). Slim probe fetches only `pullRequest { state mergeable mergeStateStatus }` (cost 1, ~120 B). Sleeps before probes: **0.5 s, 1 s, 2 s, 4 s** (±10% jitter). Worst-case added wall time 7.5 s.
- `--retry-budget <dur>` (default `8s`; `0` disables, alias `--no-retry`): stop when the next sleep would exceed the budget.
- On resolution: re-run the full query once and synthesize from the fresh snapshot.
- Exhaustion is not an error: `mergeable:"UNKNOWN"` in output, pending entry, state UNKNOWN, exit 2 — unless other blockers exist (blockers win, exit 1). fp includes `m=UNKNOWN`, so the next poll detects resolution. Verified: UNKNOWN can persist >60 s on real PRs; the budget bounds the spin.
- `--mine`: no per-PR loops — one slim batch re-query for all UNKNOWN OPEN PRs after a single 2 s wait, then accept.

### 3.4 `--mine` — exactly 2 HTTP requests (3+ only when chunking)

`isRequired` cannot be evaluated inside `search()` nodes and its argument cannot vary per node in a static selection (verified) — hence two phases:

**Request 1 — discovery + cheap facts** (`$q = "is:pr is:open author:@me archived:false sort:updated-desc repo:a/x repo:a/y"`; multiple `repo:` qualifiers OR — verified):

```graphql
query Mine($q:String!,$limit:Int!,$owner0:String!,$name0:String!) {
  search(type:ISSUE, query:$q, first:$limit) {
    issueCount
    nodes { ... on PullRequest {
      id number repository { nameWithOwner }
      state isDraft mergeable mergeStateStatus reviewDecision baseRefName
      isMergeQueueEnabled mergeQueueEntry { position state }
      reviewThreads(first:100) { totalCount nodes { isResolved } }
      statusCheckRollup { state contexts(first:1) { totalCount } }
    } }
  }
  repo0: repository(owner:$owner0, name:$name0, followRenames:false) { id }
}
```

The query holds one `repoN` lookup per repository in scope, and none when the scope is every repository. The search needs them: for a `repo:` qualifier that matches no repository it returns zero results and no error, the same answer as for a repository without open PRs. The lookup of such a repository returns `NOT_FOUND` with the path `["repoN"]`, so prq can name it (exit 3, §4.3). `followRenames` is off because the search does not follow a rename: `repo:facebook/jest` finds 0 open PRs where `repo:jestjs/jest` finds 171, while a lookup that follows renames resolves both. All of this was measured on 2026-12-23. The same day a query with 43 lookups had cost 1.

**Request 2 — check detail**, only for PRs where rollup ≠ SUCCESS or merge_state == BLOCKED (all-green boards skip it): dynamically built aliased document, **25 aliases per chunk**, using server-issued node IDs (verified pattern):

```graphql
query {
  p0: node(id:"PR_kwDO…") { ... on PullRequest {
    statusCheckRollup { contexts(first:50) { nodes {
      __typename
      ... on CheckRun { name status conclusion detailsUrl
        isRequired(pullRequestId:"PR_kwDO…")
        checkSuite { workflowRun { databaseId event workflow { databaseId } } } }
      ... on StatusContext { context state targetUrl
        isRequired(pullRequestId:"PR_kwDO…") }
    } } } } }
  p1: …
}
```

A partial error of request 2 degrades only the PR whose alias starts its path (`["p1","statusCheckRollup","contexts","nodes",0,"isRequired"]`, measured 2026-12-29), by the same rules as a single PR (§2.4), so its line can exit 3 (§4.3). An error without a path degrades every PR of the chunk.

IDs are JSON-string-escaped defensively despite being server-issued. `issueCount > limit` → trailing `{"truncated":true,"total":N}` line.

---

## 4. CLI surface

### 4.1 Invocation

```
prq                        # current branch → PR (git remote + headRefName lookup)
prq 123                    # number; repo from cwd / GH_REPO
prq 123 -R owner/repo
prq owner/repo#123
prq https://github.com/owner/repo/pull/123
prq my-branch -R o/r
prq --mine [-R a/x | --repos a/x,a/y] [--limit 30]
```

Branch resolution: `pullRequests(headRefName:…, states:OPEN, first:10)`; prefer same-head-repo match, then `@me`-authored, else newest (fork head-name collisions are real — verified). No PR found → stderr `no_pr_found`, exit 4.

### 4.2 Flags (complete set)

| flag | default | purpose |
|---|---|---|
| `-R, --repo o/r` | cwd remote; with `--mine`, none | repo context; with `--mine`, the same as `--repos o/r` |
| `--mine` | off | NDJSON multi-PR mode |
| `--repos a/x,a/y` | all `author:@me` | scope for `--mine` (implies it); with neither `--repos` nor `-R`, `--mine` covers all `author:@me`; together with `-R` → exit 64 |
| `--limit N` | 30 (max 100) | `--mine` discovery cap |
| `--retry-budget dur` | `8s` | UNKNOWN retry wall budget; `0` disables |
| `--no-retry` | off | alias for `--retry-budget 0` |
| `--timeout dur` | `30s` | whole-invocation deadline |
| `--version` | | print version, exit 0 |

No `--json` (JSON is the output), no color/TTY handling, no `--watch` (loops live outside; fp exists for them), no subcommands.

### 4.3 Exit codes

| code | meaning | exact condition |
|---|---|---|
| **0** | nothing prevents merge | state ∈ {CLEAN, UNSTABLE, MERGED} and rule-3 below doesn't fire. MERGED = 0 + `final:true`. With `draft:true` the merge still needs `gh pr ready` first |
| **1** | blocked; an actor must act | state ∈ {BLOCKED, CLOSED} (incl. queue UNMERGEABLE). **Degraded inputs never downgrade a 1** — visible blockers are trustworthy |
| **2** | time will change it; poll again | state ∈ {PENDING, QUEUED, UNKNOWN} with `degraded` empty |
| **3** | verdict not certifiable / auth | (a) `degraded` non-empty **and** computed state ∈ {CLEAN, UNSTABLE, PENDING, QUEUED, UNKNOWN} — a loop must never treat an unverifiable green as mergeable; (b) hard permission failures: HTTP 401, `FORBIDDEN` on the pullRequest path, SAML enforcement, repo/PR `NOT_FOUND` (masks private-vs-missing — verified). Under `--mine` one such repo in the scope fails the whole invocation, and the message names it |
| **4** | no answer; retry later is meaningful | rate-limit exhausted after one honored `Retry-After` wait (cap 30 s), 5xx, network failure, `--timeout` exceeded, `no_pr_found`, unparsable response |
| **64** | usage | bad flags/selector, `-R` together with `--repos`; stdout empty |

`--mine` rollup: 3 or 4, by the conditions above, if the whole invocation failed; else 3 if any line would exit 3; else 1 if any 1; else 2 if any 2; else 0. (Certifiability > blockedness > pendingness.) Per-PR failures become error lines, not invocation failures, unless all targets failed.

Agent next-action map: 0 → merge (after `gh pr ready` if `draft`; or enqueue if `queue.required`) / stop; 1 → execute blockers in order (each carries its own command where one exists); 2 → sleep, re-poll, diff `fp`; 3 → fix auth / escalate; 4 → retry later or read stderr; 64 → fix invocation.

### 4.4 stderr contract

stdout: valid JSON or empty, always. On exits 4/64 and hard-3 (case b): stdout empty, exactly one JSON line on stderr:

```json
{"error":{"code":"rate_limited","message":"secondary rate limit","retry_after_s":30,"hint":"retry after the delay; consider --retry-budget 0"}}
```

`code` ∈ `usage | no_pr_found | not_found_or_forbidden | auth | saml_blocked | rate_limited | server_error | network | timeout | schema`. `hint` = next command to try, when one exists. On soft-3 (degraded verdict): stdout carries the verdict, stderr stays empty — degradation is data, not an error. `GH_DEBUG` passthrough excepted, stderr is otherwise silent.

GHES: out of scope for v1. Host ≠ github.com → proceed best-effort with `degraded:["ghes"]`; schema validation errors on missing fields degrade per §2.4 rather than hard-fail where partial data arrived.

---

## 5. Go architecture

**Dependencies: stdlib + `github.com/cli/go-gh/v2`** (D1; go.mod is the one home for its version, the floor and the toolchain). **No cobra** (D16): one command, ≤8 flags; stdlib `flag`.

v1 folded the six packages first sketched here (`cli`/`ghx`/`query`/`output`/`run`) into `cmd/prq` plus four `internal/` packages; the responsibilities are unchanged, only the boundaries:

```
cmd/prq/main.go          # thin entry: os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, deps))
                         # + ambient git helpers (current repo/branch, origin-URL parsing)
cmd/prq/run.go           # flag parsing (stdlib flag) + selector parsing (number/URL/o#N/branch),
                         # orchestration (resolve → fetch → synth → print), §4.3 exit-code mapping,
                         # error-taxonomy emit, deterministic JSON writer (SetEscapeHTML(false));
                         # the retry clock is injected as deps.sleep (a fetch.SleepFunc)
internal/gh/             # type Doer interface { Do(ctx, query, vars, out) error }; prod impl wraps
                         # go-gh api.GraphQLClient.DoWithContext; Classify(*api.HTTPError /
                         # *api.GraphQLError) → typed prq errors; Partial/PartialItems degradation
internal/fetch/          # query constants, typed response structs, pagination walker, normalize,
                         # UNKNOWN slim-probe ladder (fetch.go); --mine two-phase + 25-alias chunk
                         # builder (mine.go)
internal/synth/          # PURE: Synthesize/Summarize(Input) Report — the §2 tables; zero I/O; also
                         # owns the wire Report struct, fp canonicalization + sha256, and the caps
internal/version/        # build identity: ldflags-injected Version/Commit/Date, falling back to the
                         # module version (go install) or the VCS stamps (a checkout)
```

(`internal/output`'s job is split — synth owns the `Report` struct + fp, run.go owns `writeJSON`; `internal/run` is just `cmd/prq/run.go`.)

Test seams (both used):
1. `synth.Synthesize`/`Summarize` take plain `Input` structs — the whole §2 decision table tests with zero HTTP (internal/synth/synth_test.go).
2. The `gh.Doer` interface is the one transport seam: tests substitute a package-local `fakeDoer` that replays canned `{body, err}` responses in order, matching go-gh's real contract (a response may carry BOTH a partial body AND an `*api.GraphQLError`, so the degraded paths test exactly). Fixtures are inline JSON string literals, not captured files; `fakeDoer` records the queries/vars it saw, so tests assert operation names (PRProbe/PRContexts/PRThreads/MineDetail), cursors, and the `isRequired(pullRequestId:)` chunk shape.
3. Sleeps inject via `deps.sleep`; `run(args, stdout, stderr, deps)` returns the exit code directly — no subprocesses, no golden files. Determinism is asserted by running a fixture twice and comparing bytes (run_test.go), and the §1.5 byte budgets by `len()` bounds (≤1024 single, ≤256 per --mine line).

### 5.1 Test plan (ordered; all headless; `go build ./... && go vet ./... && go test ./...` green)

| # | case | fixture/source | asserts |
|---|---|---|---|
| 1 | clean PR | synthetic | exact stdout, `blockers:[]`, exit 0, ≤140 B |
| 2 | review + failing required + behind + threads | synthetic busy | 4 blockers in precedence order, exact cifail string, len ≤ 1024 |
| 3 | checkless draft (`statusCheckRollup:null`) | live #13781 capture | `ci:"NONE"`, `draft:true`, review blocker only |
| 4 | BLOCKED with all-green / zero required contexts | live #13665/#13787 captures | residual `blocked:` blocker; with BPR or ruleset fixture → `MISSING` blockers instead |
| 5 | app check with null `workflowRun` | mutated #13665 | detailsUrl fallback form |
| 6 | merged PR | live #13786 capture | MERGED, `final:true`, exit 0, **zero retry requests** despite UNKNOWN |
| 7 | closed PR w/ stale BLOCKED | live #13782 capture | CLOSED, exit 1, stale merge_state ignored |
| 8 | every MergeStateStatus × exit code | table on `synth.Synthesize` | §2.3 rows |
| 9 | every CheckConclusionState / CheckStatusState / StatusState | table | §2.2 mapping incl. STALE, ACTION_REQUIRED, EXPECTED |
| 10 | UNKNOWN resolves on attempt 3 | scripted responses | exactly 3 HTTP calls, fake-clock sleeps 0.5 s + 1 s, verdict from fresh full query |
| 11 | UNKNOWN exhausted | scripted 5× UNKNOWN | 5 calls, pending entry, state UNKNOWN, exit 2; with a coexisting blocker → exit 1 |
| 12 | queue entry × 5 states | synthetic | QUEUED/AWAITING_CHECKS/MERGEABLE/LOCKED → exit 2; UNMERGEABLE → blocker, exit 1; `behind` suppressed while queued |
| 13 | ready-to-enqueue inference | synthetic (BLOCKED, all green, queue enabled) | state CLEAN, `queue:{"required":true}`, exit 0 |
| 14 | threads: gated blocker vs count-only | BPR-visible vs BPR-null fixtures | blocker fires only with `requiresConversationResolution` |
| 15 | contexts 150 across 2 pages | scripted pages | merged verdict; page-2 request carries cursor |
| 16 | contexts > 400 / threads > 500 | scripted | truncation degraded notes; `ci` from aggregates; lower-bound thread count |
| 17 | degraded threads (partial data + FORBIDDEN item) | fixture | field omitted, `degraded:["threads"]`, exit 3 when otherwise clean, exit 1 when blocked |
| 18 | degraded isRequired | UNPROCESSABLE items | conservative blockers with `(required?)`, `degraded:["required"]` |
| 19 | fp invariants | property-style pairs | check-order permutation ⇒ equal; behind 3→7 ⇒ equal; optional check added ⇒ equal; push w/ identical verdict ⇒ equal; run-id change / thread resolved / approval ⇒ differ; `v1\|` prefix present |
| 20 | `--mine`: 3 PRs / 2 repos / 1 needs detail | scripted | exactly 2 HTTP requests; NDJSON sorted; per-line fp; rollup exit; ≤256 B/line; 25-alias chunking at 30 PRs |
| 21 | `--mine` partial failure + truncation | scripted | error line + `truncated` line, outcome exit preserved |
| 22 | rate limit 403 → Retry-After → 200; then exhausted variant | scripted, fake clock | one wait then success; exhausted → error object, exit 4 |
| 23 | 401 / SAML / NOT_FOUND | fixtures | exit 3, codes `auth`/`saml_blocked`/`not_found_or_forbidden` |
| 24 | branch resolution fork collision | fixture | prefers same-head-repo, then @me |
| 25 | stdout purity + determinism | all error cases; any fixture ×2 | stdout empty on failure, stderr object parses; byte-identical reruns |
| 26 | usage errors | arg table | exit 64 |

---

## Unverified / implementation-time checks

**Live re-checks 2026-07-12** (github.com GraphQL, gh authenticated): items **1**, **2**, **3**, **5**, **6**, **7**, **8**, and **9** are confirmed (✓) — the day's later passes used a probe PR plus a temporary repository ruleset on this repo (prq#10), live observation of populated / queue-enabled public repos, and a real fine-grained PAT. Item 4 (GHES-only) stays open, and item 5's SAML sub-shape remains docs-based; both fail-safe as shipped.

1. **Live merge-queue entry payload** — ✓ verified 2026-07-12 on a populated public queue (erigontech/erigon#22387/#22389): `position` is **1-based** (head entry = 1), `state` was `AWAITING_CHECKS`, and `estimatedTimeToMerge` came back a **non-null Int** (2223 / 4157, seconds), stable across four sweeps ~4 min apart; a queued PR's `mergeStateStatus` is `CLEAN`. prq rendered both PRs `QUEUED` with `queue.position/state/eta_s` end-to-end. Schema-wise `estimatedTimeToMerge` stays a nullable Int (confirmed by introspection), so the null path (`-1` sentinel, `eta_s` omitted) remains and `normalize` keeps handling it.
2. **`NEUTRAL`/`SKIPPED` satisfying required checks** — ✓ verified 2026-07-12 (probe PR prq#10 + a temporary repository ruleset requiring them): a check concluding `SKIPPED` (job-level `if: false`) and one concluding `NEUTRAL` (Checks API) both **satisfy** the required rule — `mergeStateStatus` stayed `UNSTABLE` (an unrelated optional failure), not `BLOCKED`, with both contexts `isRequired: true` — and prq counted them `req_ok` with no blockers. The docs-claimed behavior is real.
3. **Ready-to-enqueue inference** (BLOCKED + all green + `isMergeQueueEnabled` ⇒ CLEAN + `queue.required`) — ✓ verified 2026-07-12 on live queue-enabled repos: apache/datafusion#23336, primer/react#8116, and mastodon/mastodon#39485 were each `mergeStateStatus: BLOCKED` with green required checks and approval, and prq synthesized `CLEAN` + `queue:{required:true}` + the "ready to enqueue" notice for all three. A same-shape PR whose required check had failed (DataDog/integrations-core#24230) correctly stayed `BLOCKED` with the check named — the residual fallback holds. BLOCKED semantics may still drift upstream (cli/cli#10775); the fallback covers that.
4. **`HAS_HOOKS` in the wild** — GHES-only (pre-receive hooks); not reproducible on github.com. Revisit if a GHES user reports.
5. **Fine-grained PAT / SAML error shapes** — ✓ (PAT half) verified 2026-07-12 with a live fine-grained token ("All repositories" access, default metadata-only permissions): GraphQL is supported (single-PR and `--mine` calls succeed on public repos — the historical blanket 401 is gone), and an inaccessible private repo masks the whole `repository` node as a standard `NOT_FOUND` error item — the same envelope classic tokens get — so the classifier needs no fine-grained branch (the real shape is in the fixtures). The SAML sub-shape remains docs-based: no SAML-enforcing org was reachable from this account; the 403-substring match stays as shipped.
6. **`isRequired` under repository rulesets** (vs classic branch protection) and the positive fork case (fork PR with *reported* required checks) — ✓ verified 2026-07-12: on the same PR and commit (prq#10), `isRequired` flipped false→true when a `required_status_checks` ruleset was created (and reverted on delete) — ruleset-required contexts report exactly like classic protection; and a live cross-repository PR (cilium/cilium#47106) reported six contexts `isRequired: true` (both `CheckRun` and legacy `StatusContext`), evaluated against base-repo rules.
7. **`refs/pull/N/head` compare on closed / GC'd PRs** — ✓ verified 2026-07-12: `baseRef.compare(headRef:"refs/pull/N/head")` resolves cleanly on both closed-unmerged (cli/cli#13845, #13829) and *merged* (cli/cli#13832, #13830) PRs — the ref is not GC'd on close, so the compare does not fail. (The same probes re-confirmed D5: merged → `mergeable`/`mergeStateStatus` `UNKNOWN`, closed-unmerged → stale `mergeStateStatus:BLOCKED`.) The `behind: out of date` + `degraded:["behind"]` fallback stays as a belt-and-braces path.
8. **reviewThreads page-size max = 100** — ✓ verified 2026-07-12: `reviewThreads(first:101)` returns `EXCESSIVE_PAGINATION` ("exceeds the `first` limit of 100 records") and nulls the PR — the same shape as contexts. 100 is the correct page size.
9. **`--mine` at scale** — ✓ verified 2026-07-12: a real 25-alias `node(id:)` document (each `contexts(first:50)` with per-node `isRequired(pullRequestId:)`, over 25 live PRs) resolves with no node-budget error. Per-PR contexts are capped at `first:50` (→ ≤~1275 context nodes per 25-alias chunk, far under GitHub's node limit), and any PR with >50 contexts trips `hasNextPage` → `checks_truncated`, so the budget is bounded by design. Discovery beyond `first:100` stays unpaginated (`truncated` line).

---

## v1 implementation deviations (deliberate, small)

1. **No jitter on the retry ladder** — a singleton CLI has no thundering-herd
   problem; determinism keeps tests byte-exact. Ladder/budget otherwise as §3.3.
2. **`--mine` skips the one-shot UNKNOWN batch re-probe** — UNKNOWN lines carry
   `m=UNKNOWN` in their fp and exit 2; the next poll self-heals. (§3.4 note)
3. **No automatic `Retry-After` wait on rate limits** — classified as
   `rate_limited`/exit 4 with `retry_after_s` surfaced when the header is
   present; the caller owns the sleep.
4. **`unresolved_threads` is omitted when 0 or unknown** — the `degraded`
   token carries the unknown case (§1.1 simplification).
5. **`checks` counts come from the walked contexts only** (≤400); past the cap
   `checks_truncated` is the honest signal (aggregate reconciliation deferred),
   and no `+N more checks not shown` non_blocking notice accompanies it — the
   degraded token alone carries the fact.
6. **Degraded vocabulary gains `"checks"`** — a wholly unreadable
   `statusCheckRollup` subtree (distinct from `required`, which means the
   contexts arrived but their required-ness didn't). Pure-enrichment subtrees
   (`compare`, `reviewRequests`, `annotations`) degrade silently: synthesis
   re-reports the behind case itself, and the codeowner suffix and the
   annotations are best-effort.
7. **Ready-to-enqueue reads "rollup ok" as "no required check failing or
   pending"** (i.e. blockers and pending both empty), not "rollup state ==
   SUCCESS" — optional-check failures must not demote an enqueueable PR to the
   residual blocker.
8. **The fingerprint hashes state `UNSTABLE` as `CLEAN`** — §1.4 lists
   optional-check churn as fp-invariant, but such churn alone flips
   CLEAN↔UNSTABLE, and `state` is in the canonical string. The invariant wins:
   both hash as CLEAN (their exit codes are identical, so no actionable
   transition is hidden).
9. **`--mine` emits no per-PR error lines** — v1 has no per-PR hard-failure
   path (a search failure fails the whole call; a phase-2 detail failure
   degrades the row). The §1.2 error-line shape is reserved for when one
   exists.
10. **Actions are capped at 120 runes (§1.3) by dropping, entries at 140 by
    truncation** — a >120-rune action (giant targetUrl) is dropped whole
    rather than truncated into something un-pasteable; the line cap is wider
    than §1.5's nominal 120 because the fixed §1.3 vocabulary itself runs to
    ~130 runes. Fingerprints hash the uncapped text.
