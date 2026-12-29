package fetch

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/akira-toriyama/prq/internal/gh"
	"github.com/akira-toriyama/prq/internal/synth"
)

// Multi-PR mode (§3.4) is a compact two-phase poll: one search call for the
// caller's open PRs (isRequired cannot be evaluated under search nodes —
// live-verified), then one aliased node(id:) query fetching check detail only
// for the PRs that need it. All-green boards cost a single request.

// chunkSize caps the aliases of one phase-2 request (§3.4).
const chunkSize = 25

// mineQuery takes the variable declarations and the lookups of the repos in
// scope, which mineRequest writes.
const mineQuery = `
query Mine($q: String!, $limit: Int!%s) {
  search(type: ISSUE, query: $q, first: $limit) {
    issueCount
    nodes {
      ... on PullRequest {
        id
        number
        repository { nameWithOwner }
        state
        isDraft
        mergeable
        mergeStateStatus
        reviewDecision
        baseRefName
        isMergeQueueEnabled
        mergeQueueEntry { position state }
        reviewThreads(first: 100) { totalCount nodes { isResolved } }
        statusCheckRollup { state contexts(first: 1) { totalCount } }
      }
    }
  }
%s}`

// mineRequest builds the phase-1 request. The search answers a repo: qualifier
// that matches no repository with zero results and no error, so each repo in
// scope is also looked up by name in the same request. followRenames is off
// because the search does not follow a rename either.
func mineRequest(repos []string, limit int) (query string, vars map[string]interface{}) {
	var q, decls, lookups strings.Builder
	q.WriteString("is:pr is:open author:@me archived:false sort:updated-desc")
	vars = map[string]interface{}{"limit": limit}
	for i, r := range repos {
		owner, name, _ := strings.Cut(r, "/")
		q.WriteString(" repo:" + r)
		fmt.Fprintf(&decls, ", $owner%d: String!, $name%d: String!", i, i)
		fmt.Fprintf(&lookups, "  %s: repository(owner: $owner%d, name: $name%d, followRenames: false) { id }\n",
			repoAlias(i), i, i)
		vars[fmt.Sprintf("owner%d", i)] = owner
		vars[fmt.Sprintf("name%d", i)] = name
	}
	vars["q"] = q.String()
	return fmt.Sprintf(mineQuery, decls.String(), lookups.String()), vars
}

func repoAlias(i int) string { return fmt.Sprintf("repo%d", i) }

// missingRepos names the repos in scope that GitHub reports as NOT_FOUND.
func missingRepos(err error, repos []string) []string {
	roots := gh.NotFoundRoots(err)
	var missing []string
	for i, r := range repos {
		if slices.Contains(roots, repoAlias(i)) {
			missing = append(missing, r)
		}
	}
	return missing
}

type mineResp struct {
	Search struct {
		IssueCount int      `json:"issueCount"`
		Nodes      []prNode `json:"nodes"`
	} `json:"search"`
}

type MineResult struct {
	Inputs    []synth.Input
	Total     int // issueCount from search; > len(Inputs) means truncation
	Truncated bool
}

// Mine polls the caller's open PRs. repos narrows the poll to those owner/name
// repositories; empty means every repository.
func Mine(ctx context.Context, c gh.Doer, repos []string, limit int) (MineResult, error) {
	query, vars := mineRequest(repos, limit)

	var resp mineResp
	var partials []gh.PartialItem
	err := c.Do(ctx, query, vars, &resp)
	if err != nil {
		if missing := missingRepos(err, repos); len(missing) > 0 {
			return MineResult{}, &gh.NotFoundError{What: strings.Join(missing, ", ")}
		}
		ok, items := gh.PartialItems(err)
		if !ok {
			return MineResult{}, gh.Classify(err, fmt.Sprintf("search: %s", vars["q"]))
		}
		partials = items
	}

	res := MineResult{Total: resp.Search.IssueCount}
	ids := make([]string, 0, len(resp.Search.Nodes))
	nodeToInput := make(map[int]int, len(resp.Search.Nodes))
	for i := range resp.Search.Nodes {
		pr := &resp.Search.Nodes[i]
		if pr.Number == 0 { // non-PR search node (defensive)
			continue
		}
		in := normalize(pr, "")
		// The coarse pass fetches no context nodes; required-ness (and the
		// context list itself) arrives in phase 2 for the PRs that need it.
		in.RequiredKnown = false
		if pr.ReviewThreads.TotalCount > len(pr.ReviewThreads.Nodes) {
			// No pagination in --mine: past one page the count is a lower bound.
			in.Degraded = append(in.Degraded, "threads_truncated")
		}
		nodeToInput[i] = len(res.Inputs)
		res.Inputs = append(res.Inputs, in)
		ids = append(ids, pr.ID)
	}
	res.Truncated = res.Total > len(res.Inputs)

	// Attribute each partial error to the search node its path names; only
	// node-less errors degrade the whole board.
	for _, p := range partials {
		if p.Token == "" {
			continue
		}
		targets := res.Inputs
		if p.Node >= 0 {
			idx, ok := nodeToInput[p.Node]
			if !ok {
				continue
			}
			targets = res.Inputs[idx : idx+1]
		}
		for t := range targets {
			in := &targets[t]
			in.Degraded = appendToken(in.Degraded, p.Token)
			if p.Token == "threads" {
				in.ThreadsKnown = false
				in.UnresolvedThreads = 0
			}
		}
	}

	resolveDetail(ctx, c, res.Inputs, ids)

	sort.SliceStable(res.Inputs, func(i, j int) bool {
		if res.Inputs[i].Repo != res.Inputs[j].Repo {
			return res.Inputs[i].Repo < res.Inputs[j].Repo
		}
		return res.Inputs[i].Number < res.Inputs[j].Number
	})
	return res, nil
}

// needsDetail says whether a PR's verdict depends on per-context data: any
// non-green rollup, or a BLOCKED state whose cause may be a check.
func needsDetail(in synth.Input) bool {
	if !in.RollupPresent {
		return false
	}
	return in.RollupState != "SUCCESS" || in.MergeState == "BLOCKED"
}

// resolveDetail is phase 2 (see the top of this file). A failure degrades the
// PRs of its chunk and leaves the rest of the poll usable.
func resolveDetail(ctx context.Context, c gh.Doer, inputs []synth.Input, ids []string) {
	var idx []int
	for i := range inputs {
		if needsDetail(inputs[i]) {
			idx = append(idx, i)
		}
	}
	for start := 0; start < len(idx); start += chunkSize {
		chunk := idx[start:min(start+chunkSize, len(idx))]

		var b strings.Builder
		b.WriteString("query MineDetail {\n")
		for k, i := range chunk {
			fmt.Fprintf(&b, `a%d: node(id: %q) { ... on PullRequest {
  statusCheckRollup { contexts(first: 50) {
    totalCount
    pageInfo { hasNextPage }
    nodes {
      __typename
      ... on CheckRun { name status conclusion detailsUrl
        isRequired(pullRequestId: %q)
        checkSuite { workflowRun { databaseId event workflow { databaseId } } } }
      ... on StatusContext { context state targetUrl
        isRequired(pullRequestId: %q) }
    }
  } }
} }
`, k, ids[i], ids[i], ids[i])
		}
		b.WriteString("}")

		resp := map[string]*struct {
			StatusCheckRollup *rollup `json:"statusCheckRollup"`
		}{}
		var partials []gh.PartialItem
		if err := c.Do(ctx, b.String(), nil, &resp); err != nil {
			ok, items := gh.PartialItems(err)
			if !ok {
				for _, i := range chunk {
					inputs[i].Degraded = append(inputs[i].Degraded, "required")
				}
				continue
			}
			partials = items
		}
		for k, i := range chunk {
			in, alias := &inputs[i], fmt.Sprintf("a%d", k)
			detail := resp[alias]
			if detail == nil || detail.StatusCheckRollup == nil {
				in.Degraded = append(in.Degraded, "required")
				continue
			}
			ru := detail.StatusCheckRollup
			in.Contexts = appendContexts(nil, ru.Contexts.Nodes)
			in.RequiredKnown = true
			if ru.Contexts.PageInfo.HasNextPage {
				in.Degraded = append(in.Degraded, "checks_truncated")
			}
			// GitHub nulls a check whose isRequired errors, so the list alone does
			// not show that one is gone. An error without a path is about no one PR.
			for _, p := range partials {
				if p.Token == "" || (p.Root != "" && p.Root != alias) {
					continue
				}
				in.Degraded = appendToken(in.Degraded, p.Token)
				if p.Token == "required" {
					in.RequiredKnown = false
				}
			}
		}
	}
}

func appendToken(list []string, token string) []string {
	for _, t := range list {
		if t == token {
			return list
		}
	}
	return append(list, token)
}
