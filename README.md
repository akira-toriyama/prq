# prq

> Why is this pull request blocked? One call returns the merge state, the CI state and the next action as one line of JSON.

**prq** is a read-only CLI for AI coding agents (Go, reuses `gh` auth).
`gh pr view` answers with an opaque `BLOCKED` enum; diagnosing it takes 3–5
stitched API calls, unresolved review-thread counts aren't exposed at all
(cli/cli#12273), and `mergeable` starts out `UNKNOWN` so agents burn turns
re-polling (cli/cli#2544). prq does the whole loop in one call and returns a
synthesized verdict: compact, deterministic JSON with pasteable next actions.

```console
$ prq 13781 -R cli/cli
{"pr":"cli/cli#13781","state":"BLOCKED","draft":true,
 "head":"2071526f740ff790c11f84d97e6fcad9e6db3451","fp":"0a6cea420a21cbcd","blockers":[
 "review: REVIEW_REQUIRED","conflict: merge conflicts with trunk"],"behind_by":1183,
 "ci":"NONE","review":"REVIEW_REQUIRED","mergeable":"CONFLICTING","merge_state":"DIRTY"}
$ echo $?
1
```

**When to reach for which.** Use prq to learn whether a pull request can merge
and what stands in the way: before a merge, and in a loop that waits for one.
prq never merges, re-runs, or mutates anything, so the action stays with the
command a blocker prints: `gh pr update-branch`, or
[cifail](https://github.com/akira-toriyama/cifail) for the log of a failing
check. For a red check, read `annotations` before that log: they hold the reason,
where the job itself gave one. Reading and answering review threads belongs to
[gh pr-review](https://github.com/agynio/gh-pr-review); prq reports only their
unresolved count.

## Install

```sh
brew install akira-toriyama/tap/prq
# or
go install github.com/akira-toriyama/prq/cmd/prq@latest
# or from a checkout
./install.sh            # → ~/.local/bin/prq
# or with nix
nix run github:akira-toriyama/prq -- --help
```

> `go install …@latest` builds with whatever Go you have locally — Go never
> downgrades to the go.mod floor, so keep that toolchain patched (`govulncheck`
> clean). The other three channels build with a pinned, patched toolchain.

Each [release](https://github.com/akira-toriyama/prq/releases) has archives for
Linux and macOS (amd64 and arm64) and `checksums.txt`. To check that an archive
was built by a workflow of this repository, run
`gh attestation verify <archive> --repo akira-toriyama/prq`.

Auth comes from the ambient `gh` CLI login (keyring /
`GH_TOKEN`), via [go-gh](https://github.com/cli/go-gh).

## Quickstart

```console
prq                        # PR of the current branch (repo derived from cwd)
prq 123                    # by number (repo from cwd or -R)
prq 123 -R owner/repo
prq owner/repo#123
prq https://github.com/owner/repo/pull/123
prq my-branch -R owner/repo
prq --mine                 # my open PRs, NDJSON one line per PR (~150 B each)
prq --mine -R owner/repo   # only that repo
prq --mine --repos a/x,b/y --limit 30
```

## Claude Code / agent integration

**The contract is `prq -h`**, printed by the binary rather than kept here: the
targets and flags, the fields to branch on (`state`, `blockers`, `annotations`,
`pending`, `draft`, `head`, `fp`, `degraded`), the exit codes, and what goes to
stdout and to stderr.

**Compatibility.** These change only with a new major version: the flags, the exit
codes, the JSON fields with their meaning, the values of `state`, and the form of a
blocker line. A minor version can add a field or a flag. The value of `fp` can
change in any version, so a loop that compares it can wake once after an upgrade.

What `-h` has no room for:

- **`annotations`** — the errors that a job reports without naming a file, as
  `echo "::error::<reason>"` does. A check that waits for something other than a
  fix can say so there, and the reader needs no log:
  `check: 'review-gate / gate' says: 89 lines changed since the review at d8d1ca0,
  over the threshold 10 — an agent other than their author reviews them, …`.
  Errors on a line of a file stay in the log that `cifail` prints.
- **`fp`** — queue-position drift, base-branch advancement, optional-check
  churn, annotation text, and no-op pushes don't change it, so a loop that
  compares it wakes only when the actionable state moved. A push does change
  `head`.
- **`mergeable: UNKNOWN` retry built in** — slim probes (0.5/1/2/4 s ladder,
  `--retry-budget`) instead of wasted agent turns.
- **`draft`** — the draft mark is the author's own to lift, which is why it is
  a field and not a blocker: a draft with green checks is `CLEAN`, and one
  whose checks still run is `PENDING`.
- **`unresolved_threads`** — the count `gh` doesn't expose.

## Design

The full contract — output schema, blocker grammar, the complete
`mergeStateStatus` decision table, GraphQL queries, and the fingerprint
canonicalization — lives in [docs/design.md](docs/design.md). Facts there were
verified against the live GitHub GraphQL schema.

## Development

```sh
sh scripts/check.sh         # module hygiene, vendorHash stamps, build, vet, go test -race, golangci-lint, govulncheck, smoke
go build -o prq ./cmd/prq   # local binary
```

## License

[MIT](LICENSE)
