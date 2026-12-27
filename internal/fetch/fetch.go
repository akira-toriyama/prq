// Package fetch runs the GraphQL round trips and normalizes GitHub's answer
// into a synth.Input. It owns the query text (docs/design.md §3), the
// mergeable-UNKNOWN retry ladder, pagination, and the degraded bookkeeping.
package fetch

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/akira-toriyama/prq/internal/gh"
	"github.com/akira-toriyama/prq/internal/synth"
)

// SleepFunc lets tests replace the retry backoff.
type SleepFunc func(time.Duration)

// ladder is the §3.3 retry schedule for mergeable == UNKNOWN: GitHub computes
// mergeability in the background once someone asks, so asking again soon is what
// gets the answer.
var ladder = []time.Duration{500 * time.Millisecond, 1 * time.Second, 2 * time.Second, 4 * time.Second}

// Pagination caps (§3.2): contexts 4×100, threads 5×100; past the cap the
// output carries a degraded token instead of silently truncating.
const (
	maxContextPages = 4
	maxThreadPages  = 5
)

// ctxNodeFields is the CheckRun/StatusContext selection shared by the core
// query and the contexts-pagination follow-up so the two can never drift.
// Both evaluate isRequired against $number; the --mine detail query keys it on
// a node id instead (mine.go) and so does not share this fragment.
//
// The page of annotations is 50 and not 10, because a job can write ten warnings
// before the error that gives its reason. It costs no extra rate-limit point
// (docs/design.md §3.1).
const ctxNodeFields = `
          nodes {
            __typename
            ... on CheckRun {
              name
              status
              conclusion
              detailsUrl
              isRequired(pullRequestNumber: $number)
              checkSuite { workflowRun { databaseId event workflow { databaseId } } }
              annotations(first: 50) { nodes { annotationLevel path message } }
            }
            ... on StatusContext {
              context
              state
              targetUrl
              isRequired(pullRequestNumber: $number)
            }
          }`

// prCoreQuery is the single-PR fetch (§3.1). It selects only fields the
// synthesizer reads: locked, isInMergeQueue, aheadBy, and
// requiresStrictStatusChecks are deliberately NOT fetched — nothing consumes
// them (the merge-queue verdict comes from mergeQueueEntry).
const prCoreQuery = `
query PRState($owner: String!, $name: String!, $number: Int!, $headRef: String!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      id
      number
      state
      isDraft
      headRefOid
      mergeable
      mergeStateStatus
      reviewDecision
      baseRefName
      isMergeQueueEnabled
      viewerCanUpdateBranch
      mergeQueueEntry { position state estimatedTimeToMerge }
      reviewRequests(first: 20) { nodes { asCodeOwner } }
      reviewThreads(first: 100) {
        totalCount
        pageInfo { hasNextPage endCursor }
        nodes { isResolved }
      }
      baseRef {
        compare(headRef: $headRef) { behindBy }
        branchProtectionRule {
          requiresConversationResolution
          requiredStatusCheckContexts
        }
        rules(first: 100) {
          nodes {
            parameters {
              ... on RequiredStatusChecksParameters { requiredStatusChecks { context } }
            }
          }
        }
      }
      statusCheckRollup {
        state
        contexts(first: 100) {
          totalCount
          pageInfo { hasNextPage endCursor }` + ctxNodeFields + `
        }
      }
    }
  }
}`

// probeQuery is slim because the ladder may send it four times (§3.3).
const probeQuery = `
query PRProbe($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) { state mergeable mergeStateStatus }
  }
}`

const contextsPageQuery = `
query PRContexts($owner: String!, $name: String!, $number: Int!, $cursor: String!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      statusCheckRollup {
        contexts(first: 100, after: $cursor) {
          pageInfo { hasNextPage endCursor }` + ctxNodeFields + `
        }
      }
    }
  }
}`

const threadsPageQuery = `
query PRThreads($owner: String!, $name: String!, $number: Int!, $cursor: String!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviewThreads(first: 100, after: $cursor) {
        pageInfo { hasNextPage endCursor }
        nodes { isResolved }
      }
    }
  }
}`

const currentPRQuery = `
query CurrentPR($owner: String!, $name: String!, $branch: String!) {
  repository(owner: $owner, name: $name) {
    pullRequests(headRefName: $branch, states: OPEN, first: 10,
                 orderBy: {field: CREATED_AT, direction: DESC}) {
      nodes { number isCrossRepository viewerDidAuthor }
    }
  }
}`

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type ctxNode struct {
	Typename string `json:"__typename"`
	// Set on a CheckRun.
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	IsRequired *bool  `json:"isRequired"` // nil when the coarse query omits it or it errored
	DetailsURL string `json:"detailsUrl"`
	CheckSuite *struct {
		WorkflowRun *struct {
			DatabaseID int64  `json:"databaseId"`
			Event      string `json:"event"`
			Workflow   struct {
				DatabaseID int64 `json:"databaseId"`
			} `json:"workflow"`
		} `json:"workflowRun"`
	} `json:"checkSuite"`
	Annotations struct {
		Nodes []struct {
			AnnotationLevel string `json:"annotationLevel"`
			Path            string `json:"path"`
			Message         string `json:"message"`
		} `json:"nodes"`
	} `json:"annotations"`
	// Set on a StatusContext.
	Context   string `json:"context"`
	State     string `json:"state"`
	TargetURL string `json:"targetUrl"`
}

type contextsConn struct {
	TotalCount int       `json:"totalCount"`
	PageInfo   pageInfo  `json:"pageInfo"`
	Nodes      []ctxNode `json:"nodes"`
}

type rollup struct {
	State    string       `json:"state"`
	Contexts contextsConn `json:"contexts"`
}

type prNode struct {
	ID                    string `json:"id"`
	Number                int    `json:"number"`
	State                 string `json:"state"`
	IsDraft               bool   `json:"isDraft"`
	HeadRefOid            string `json:"headRefOid"` // the single-PR query only
	Mergeable             string `json:"mergeable"`
	MergeStateStatus      string `json:"mergeStateStatus"`
	ReviewDecision        string `json:"reviewDecision"`
	BaseRefName           string `json:"baseRefName"`
	IsMergeQueueEnabled   bool   `json:"isMergeQueueEnabled"`
	ViewerCanUpdateBranch bool   `json:"viewerCanUpdateBranch"`
	Repository            *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"` // populated by the search (multi) query only
	MergeQueueEntry *struct {
		Position             int    `json:"position"`
		State                string `json:"state"`
		EstimatedTimeToMerge *int   `json:"estimatedTimeToMerge"`
	} `json:"mergeQueueEntry"`
	ReviewRequests struct {
		Nodes []struct {
			AsCodeOwner bool `json:"asCodeOwner"`
		} `json:"nodes"`
	} `json:"reviewRequests"`
	ReviewThreads struct {
		TotalCount int      `json:"totalCount"`
		PageInfo   pageInfo `json:"pageInfo"`
		Nodes      []struct {
			IsResolved bool `json:"isResolved"`
		} `json:"nodes"`
	} `json:"reviewThreads"`
	BaseRef *struct {
		Compare *struct {
			BehindBy int `json:"behindBy"`
		} `json:"compare"`
		BranchProtectionRule *struct {
			RequiresConversationResolution bool     `json:"requiresConversationResolution"`
			RequiredStatusCheckContexts    []string `json:"requiredStatusCheckContexts"`
		} `json:"branchProtectionRule"`
		// Rules holds what the active rulesets ask of the branch. GitHub shows it to
		// any reader, and branchProtectionRule to an admin only.
		Rules struct {
			Nodes []struct {
				Parameters struct {
					RequiredStatusChecks []struct {
						Context string `json:"context"`
					} `json:"requiredStatusChecks"`
				} `json:"parameters"`
			} `json:"nodes"`
		} `json:"rules"`
	} `json:"baseRef"`
	StatusCheckRollup *rollup `json:"statusCheckRollup"`
}

type prCoreResp struct {
	Repository struct {
		PullRequest *prNode `json:"pullRequest"`
	} `json:"repository"`
}

// PR fetches one pull request. What the token cannot read is recorded in the
// Input's Degraded and not returned as an error, because most verdicts stand
// without it.
func PR(ctx context.Context, c gh.Doer, sleep SleepFunc, owner, name string, number int, retryBudget time.Duration) (synth.Input, error) {
	what := fmt.Sprintf("%s/%s#%d", owner, name, number)
	vars := map[string]interface{}{
		"owner": owner, "name": name, "number": number,
		"headRef": fmt.Sprintf("refs/pull/%d/head", number),
	}

	pr, degraded, err := fetchFull(ctx, c, vars, what)
	if err != nil {
		return synth.Input{}, err
	}

	// §3.3: only OPEN PRs are worth probing — merged PRs report UNKNOWN forever.
	if pr.State == "OPEN" && pr.Mergeable == "UNKNOWN" && retryBudget > 0 {
		var spent time.Duration
		for _, d := range ladder {
			if spent+d > retryBudget {
				break
			}
			sleep(d)
			spent += d
			probe, perr := fetchProbe(ctx, c, vars, what)
			if perr != nil {
				break // keep the full snapshot we already have
			}
			if probe.State != "OPEN" || probe.Mergeable != "UNKNOWN" {
				if fresh, fdeg, ferr := fetchFull(ctx, c, vars, what); ferr == nil {
					pr, degraded = fresh, fdeg
				}
				break
			}
		}
	}

	in := normalize(pr, owner+"/"+name)
	in.Degraded = append(in.Degraded, degraded...)
	// A partial error on these subtrees means their facts are missing, not
	// merely thin — flip the known-flags so synthesis applies the §2.4
	// conservative fallback instead of trusting zero values.
	for _, token := range degraded {
		switch token {
		case "required":
			in.RequiredKnown = false
		case "threads":
			in.ThreadsKnown = false
			in.UnresolvedThreads = 0
		}
	}
	paginate(ctx, c, vars, pr, &in)
	// A check that looks absent from a list prq could not read to its end may have
	// reported.
	if slices.Contains(in.Degraded, "checks") || slices.Contains(in.Degraded, "checks_truncated") {
		in.MissingRequired = nil
	}
	return in, nil
}

func fetchFull(ctx context.Context, c gh.Doer, vars map[string]interface{}, what string) (*prNode, []string, error) {
	var resp prCoreResp
	var degraded []string
	if err := c.Do(ctx, prCoreQuery, vars, &resp); err != nil {
		ok, tokens := gh.Partial(err)
		if !ok {
			return nil, nil, gh.Classify(err, what)
		}
		degraded = tokens
	}
	if resp.Repository.PullRequest == nil {
		return nil, nil, &gh.NotFoundError{What: what}
	}
	return resp.Repository.PullRequest, degraded, nil
}

func fetchProbe(ctx context.Context, c gh.Doer, vars map[string]interface{}, what string) (*prNode, error) {
	pv := map[string]interface{}{"owner": vars["owner"], "name": vars["name"], "number": vars["number"]}
	var resp prCoreResp
	if err := c.Do(ctx, probeQuery, pv, &resp); err != nil {
		if ok, _ := gh.Partial(err); !ok {
			return nil, gh.Classify(err, what)
		}
	}
	if resp.Repository.PullRequest == nil {
		return nil, &gh.NotFoundError{What: what}
	}
	return resp.Repository.PullRequest, nil
}

func normalize(pr *prNode, repo string) synth.Input {
	in := synth.Input{
		Repo:           repo,
		Number:         pr.Number,
		PRState:        pr.State,
		IsDraft:        pr.IsDraft,
		Head:           pr.HeadRefOid,
		Mergeable:      pr.Mergeable,
		MergeState:     pr.MergeStateStatus,
		ReviewDecision: pr.ReviewDecision,
		BaseRef:        pr.BaseRefName,
		BehindBy:       -1,
		CanUpdate:      pr.ViewerCanUpdateBranch,
		QueueEnabled:   pr.IsMergeQueueEnabled,
		RequiredKnown:  true,
		ThreadsKnown:   true,
	}
	if pr.Repository != nil {
		in.Repo = pr.Repository.NameWithOwner
	}
	for _, rr := range pr.ReviewRequests.Nodes {
		if rr.AsCodeOwner {
			in.CodeOwnerWait = true
		}
	}
	if q := pr.MergeQueueEntry; q != nil {
		eta := -1
		if q.EstimatedTimeToMerge != nil {
			eta = *q.EstimatedTimeToMerge
		}
		in.Queue = &synth.Queue{Position: q.Position, State: q.State, ETASec: eta}
	}
	for _, t := range pr.ReviewThreads.Nodes {
		if !t.IsResolved {
			in.UnresolvedThreads++
		}
	}
	if pr.BaseRef != nil {
		if cmp := pr.BaseRef.Compare; cmp != nil {
			in.BehindBy = cmp.BehindBy
		}
		if bpr := pr.BaseRef.BranchProtectionRule; bpr != nil {
			in.ConvResolution = bpr.RequiresConversationResolution
			in.MissingRequired = bpr.RequiredStatusCheckContexts // filtered in synth against the rollup
		}
		for _, rule := range pr.BaseRef.Rules.Nodes {
			for _, check := range rule.Parameters.RequiredStatusChecks {
				in.MissingRequired = append(in.MissingRequired, check.Context)
			}
		}
	}
	if ru := pr.StatusCheckRollup; ru != nil {
		in.RollupPresent = true
		in.RollupState = ru.State
		in.Contexts = appendContexts(in.Contexts, ru.Contexts.Nodes)
	}
	return in
}

func appendContexts(dst []synth.Context, nodes []ctxNode) []synth.Context {
	for _, n := range nodes {
		c := synth.Context{}
		switch n.Typename {
		case "CheckRun":
			c.Kind = "check"
			c.Name = n.Name
			c.Status = n.Status
			c.Conclusion = n.Conclusion
			c.URL = n.DetailsURL
			if n.CheckSuite != nil && n.CheckSuite.WorkflowRun != nil {
				run := n.CheckSuite.WorkflowRun
				c.RunID, c.Event, c.WorkflowID = run.DatabaseID, run.Event, run.Workflow.DatabaseID
			}
			for _, a := range n.Annotations.Nodes {
				c.Annotations = append(c.Annotations,
					synth.Annotation{Level: a.AnnotationLevel, Path: a.Path, Message: a.Message})
			}
		case "StatusContext":
			c.Kind = "status"
			c.Name = n.Context
			c.Conclusion = n.State
			c.URL = n.TargetURL
		default:
			continue
		}
		if n.IsRequired != nil {
			c.Required = *n.IsRequired
		}
		dst = append(dst, c)
	}
	return dst
}

// paginate reports a failure or a cap overrun (§3.2) as degraded output, so what
// the pages before it showed still reaches the verdict.
func paginate(ctx context.Context, c gh.Doer, vars map[string]interface{}, pr *prNode, in *synth.Input) {
	tp := pr.ReviewThreads.PageInfo
	for page := 2; tp.HasNextPage; page++ {
		if page > maxThreadPages {
			in.Degraded = append(in.Degraded, "threads_truncated")
			break
		}
		var resp struct {
			Repository struct {
				PullRequest *struct {
					ReviewThreads struct {
						PageInfo pageInfo `json:"pageInfo"`
						Nodes    []struct {
							IsResolved bool `json:"isResolved"`
						} `json:"nodes"`
					} `json:"reviewThreads"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := c.Do(ctx, threadsPageQuery, withCursor(vars, tp.EndCursor), &resp); err != nil {
			in.Degraded = append(in.Degraded, "threads_truncated")
			break
		}
		if resp.Repository.PullRequest == nil {
			break
		}
		for _, t := range resp.Repository.PullRequest.ReviewThreads.Nodes {
			if !t.IsResolved {
				in.UnresolvedThreads++
			}
		}
		tp = resp.Repository.PullRequest.ReviewThreads.PageInfo
	}

	var cp pageInfo
	if pr.StatusCheckRollup != nil {
		cp = pr.StatusCheckRollup.Contexts.PageInfo
	}
	for page := 2; cp.HasNextPage; page++ {
		if page > maxContextPages {
			in.Degraded = append(in.Degraded, "checks_truncated")
			break
		}
		var resp struct {
			Repository struct {
				PullRequest *struct {
					StatusCheckRollup *struct {
						Contexts contextsConn `json:"contexts"`
					} `json:"statusCheckRollup"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := c.Do(ctx, contextsPageQuery, withCursor(vars, cp.EndCursor), &resp); err != nil {
			// No token means that only annotations are missing: the page counts (§2.4).
			if ok, tokens := gh.Partial(err); !ok || len(tokens) > 0 {
				in.Degraded = append(in.Degraded, "checks_truncated")
				break
			}
		}
		if resp.Repository.PullRequest == nil || resp.Repository.PullRequest.StatusCheckRollup == nil {
			break
		}
		ru := resp.Repository.PullRequest.StatusCheckRollup
		in.Contexts = appendContexts(in.Contexts, ru.Contexts.Nodes)
		cp = ru.Contexts.PageInfo
	}
}

func withCursor(vars map[string]interface{}, cursor string) map[string]interface{} {
	pv := map[string]interface{}{
		"owner": vars["owner"], "name": vars["name"], "number": vars["number"],
		"cursor": cursor,
	}
	return pv
}

// ResolveCurrentPR finds the open PR for a head branch, preferring a
// same-repo head over fork PRs with a colliding branch name, then the
// caller's own PR, then the newest (§4.1).
func ResolveCurrentPR(ctx context.Context, c gh.Doer, owner, name, branch string) (int, error) {
	var resp struct {
		Repository struct {
			PullRequests struct {
				Nodes []struct {
					Number            int  `json:"number"`
					IsCrossRepository bool `json:"isCrossRepository"`
					ViewerDidAuthor   bool `json:"viewerDidAuthor"`
				} `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}
	err := c.Do(ctx, currentPRQuery, map[string]interface{}{
		"owner": owner, "name": name, "branch": branch,
	}, &resp)
	if err != nil {
		return 0, gh.Classify(err, fmt.Sprintf("%s/%s branch %s", owner, name, branch))
	}
	nodes := resp.Repository.PullRequests.Nodes
	if len(nodes) == 0 {
		return 0, gh.Wrap("no_pr_found", 4, "no open PR for branch %q in %s/%s", branch, owner, name)
	}
	for _, n := range nodes {
		if !n.IsCrossRepository {
			return n.Number, nil
		}
	}
	for _, n := range nodes {
		if n.ViewerDidAuthor {
			return n.Number, nil
		}
	}
	return nodes[0].Number, nil
}
