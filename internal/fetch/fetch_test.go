package fetch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"

	"github.com/akira-toriyama/prq/internal/gh"
	"github.com/akira-toriyama/prq/internal/synth"
)

// fakeDoer replays canned responses in order; a response may carry both a
// partial body and an error, exactly like go-gh's GraphQL client.
type fakeDoer struct {
	t         *testing.T
	responses []fakeResp
	queries   []string
	vars      []map[string]interface{}
}

type fakeResp struct {
	body string
	err  error
}

func (f *fakeDoer) Do(_ context.Context, query string, vars map[string]interface{}, response interface{}) error {
	f.queries = append(f.queries, query)
	f.vars = append(f.vars, vars)
	if len(f.responses) == 0 {
		f.t.Fatalf("unexpected call #%d:\n%s", len(f.queries), query)
	}
	r := f.responses[0]
	f.responses = f.responses[1:]
	if r.body != "" {
		if err := json.Unmarshal([]byte(r.body), response); err != nil {
			f.t.Fatalf("bad fixture: %v", err)
		}
	}
	return r.err
}

func noSleep(time.Duration) {}

func ctxTest() context.Context { return context.Background() }

func prBody(state, mergeable, mergeState string) string {
	return `{"repository":{"pullRequest":{
		"id":"PR_x","number":1,"state":"` + state + `","isDraft":false,
		"mergeable":"` + mergeable + `","mergeStateStatus":"` + mergeState + `",
		"reviewDecision":"","baseRefName":"main","headRefOid":"abc",
		"baseRef":{"compare":{"aheadBy":1,"behindBy":0},"branchProtectionRule":null},
		"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
		"statusCheckRollup":null}}}`
}

func TestPRRetryLadder(t *testing.T) {
	var slept []time.Duration
	d := &fakeDoer{t: t, responses: []fakeResp{
		{body: prBody("OPEN", "UNKNOWN", "UNKNOWN")},                                      // full
		{body: `{"repository":{"pullRequest":{"state":"OPEN","mergeable":"UNKNOWN"}}}`},   // probe 1
		{body: `{"repository":{"pullRequest":{"state":"OPEN","mergeable":"MERGEABLE"}}}`}, // probe 2 resolves
		{body: prBody("OPEN", "MERGEABLE", "CLEAN")},                                      // fresh full
	}}
	in, err := PR(ctxTest(), d, func(s time.Duration) { slept = append(slept, s) }, "o", "r", 1, 8*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if in.Mergeable != "MERGEABLE" || in.MergeState != "CLEAN" {
		t.Errorf("got %s/%s, want fresh MERGEABLE/CLEAN", in.Mergeable, in.MergeState)
	}
	if len(d.queries) != 4 {
		t.Errorf("made %d calls, want 4 (full, probe, probe, full)", len(d.queries))
	}
	want := []time.Duration{500 * time.Millisecond, time.Second}
	if len(slept) != 2 || slept[0] != want[0] || slept[1] != want[1] {
		t.Errorf("ladder = %v, want %v", slept, want)
	}
	if !strings.Contains(d.queries[1], "PRProbe") {
		t.Error("retry should use the slim probe query")
	}
}

func TestPRRetryBudgetExhausted(t *testing.T) {
	d := &fakeDoer{t: t}
	d.responses = append(d.responses, fakeResp{body: prBody("OPEN", "UNKNOWN", "UNKNOWN")})
	for i := 0; i < 4; i++ {
		d.responses = append(d.responses, fakeResp{body: `{"repository":{"pullRequest":{"state":"OPEN","mergeable":"UNKNOWN"}}}`})
	}
	var slept time.Duration
	in, err := PR(ctxTest(), d, func(s time.Duration) { slept += s }, "o", "r", 1, 8*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.queries) != 5 {
		t.Errorf("made %d calls, want 5 (1 full + 4 probes)", len(d.queries))
	}
	if slept != 7500*time.Millisecond {
		t.Errorf("total sleep = %v, want 7.5s", slept)
	}
	if in.Mergeable != "UNKNOWN" {
		t.Errorf("mergeable = %q, want UNKNOWN passthrough", in.Mergeable)
	}
}

func TestPRNoRetryOnZeroBudgetAndNonOpen(t *testing.T) {
	d := &fakeDoer{t: t, responses: []fakeResp{{body: prBody("OPEN", "UNKNOWN", "UNKNOWN")}}}
	if _, err := PR(ctxTest(), d, noSleep, "o", "r", 1, 0); err != nil {
		t.Fatal(err)
	}
	if len(d.queries) != 1 {
		t.Errorf("budget 0: made %d calls, want 1", len(d.queries))
	}

	// Merged PRs report mergeable UNKNOWN forever — never probe them.
	d2 := &fakeDoer{t: t, responses: []fakeResp{{body: prBody("MERGED", "UNKNOWN", "UNKNOWN")}}}
	in, err := PR(ctxTest(), d2, noSleep, "o", "r", 1, 8*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(d2.queries) != 1 {
		t.Errorf("merged PR: made %d calls, want 1 (no probes)", len(d2.queries))
	}
	if in.PRState != "MERGED" {
		t.Errorf("state = %q", in.PRState)
	}
}

func TestPRNotFound(t *testing.T) {
	d := &fakeDoer{t: t, responses: []fakeResp{{body: `{"repository":{"pullRequest":null}}`}}}
	_, err := PR(ctxTest(), d, noSleep, "o", "r", 404, 0)
	var nf *gh.NotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("err = %v, want NotFoundError", err)
	}
}

func TestPRPartialResponseDegrades(t *testing.T) {
	gqlErr := &api.GraphQLError{Errors: []api.GraphQLErrorItem{{
		Type: "FORBIDDEN",
		Path: []interface{}{"repository", "pullRequest", "reviewThreads"},
	}}}
	d := &fakeDoer{t: t, responses: []fakeResp{{body: prBody("OPEN", "MERGEABLE", "CLEAN"), err: gqlErr}}}
	in, err := PR(ctxTest(), d, noSleep, "o", "r", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Degraded) != 1 || in.Degraded[0] != "threads" {
		t.Errorf("degraded = %q, want [threads]", in.Degraded)
	}
}

func TestPRHardErrorClassified(t *testing.T) {
	d := &fakeDoer{t: t, responses: []fakeResp{{err: &api.HTTPError{StatusCode: 401}}}}
	_, err := PR(ctxTest(), d, noSleep, "o", "r", 1, 0)
	var ghErr *gh.Error
	if !errors.As(err, &ghErr) || ghErr.Code != "auth" || ghErr.Exit != 3 {
		t.Fatalf("err = %v, want auth/exit3", err)
	}
}

func TestPRNormalization(t *testing.T) {
	body := `{"repository":{"pullRequest":{
		"id":"PR_x","number":9,"state":"OPEN","isDraft":true,
		"mergeable":"MERGEABLE","mergeStateStatus":"BEHIND",
		"reviewDecision":"REVIEW_REQUIRED","baseRefName":"trunk","headRefOid":"abc",
		"isMergeQueueEnabled":true,"viewerCanUpdateBranch":true,
		"mergeQueueEntry":{"position":2,"state":"AWAITING_CHECKS","estimatedTimeToMerge":300},
		"reviewRequests":{"nodes":[{"asCodeOwner":true}]},
		"reviewThreads":{"totalCount":3,"pageInfo":{"hasNextPage":false},
			"nodes":[{"isResolved":true},{"isResolved":false},{"isResolved":false}]},
		"baseRef":{"compare":{"aheadBy":2,"behindBy":7},
			"branchProtectionRule":{"requiresConversationResolution":true,"requiredStatusCheckContexts":["ci/x"]}},
		"statusCheckRollup":{"state":"FAILURE","contexts":{
			"totalCount":1,"pageInfo":{"hasNextPage":false},
			"nodes":[{"__typename":"CheckRun","name":"lint","status":"COMPLETED","conclusion":"FAILURE",
				"isRequired":true,"checkSuite":{"workflowRun":{"databaseId":42,"event":"push","workflow":{"databaseId":7}}}}]}}}}}`
	d := &fakeDoer{t: t, responses: []fakeResp{{body: body}}}
	in, err := PR(ctxTest(), d, noSleep, "o", "r", 9, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !in.IsDraft || !in.CodeOwnerWait || !in.CanUpdate || !in.QueueEnabled || !in.ConvResolution {
		t.Errorf("flags not normalized: %+v", in)
	}
	if in.BehindBy != 7 {
		t.Errorf("behindBy = %d, want 7 (in-query compare)", in.BehindBy)
	}
	if in.UnresolvedThreads != 2 {
		t.Errorf("unresolved = %d, want 2", in.UnresolvedThreads)
	}
	if in.Queue == nil || in.Queue.Position != 2 || in.Queue.ETASec != 300 {
		t.Errorf("queue = %+v", in.Queue)
	}
	want := []synth.Context{{Kind: "check", Name: "lint", Status: "COMPLETED", Conclusion: "FAILURE",
		Required: true, RunID: 42, WorkflowID: 7, Event: "push"}}
	if !reflect.DeepEqual(in.Contexts, want) {
		t.Errorf("contexts = %+v, want %+v", in.Contexts, want)
	}
	if len(in.MissingRequired) != 1 || in.MissingRequired[0] != "ci/x" {
		t.Errorf("missingRequired = %v", in.MissingRequired)
	}
	if v, _ := d.vars[0]["headRef"].(string); v != "refs/pull/9/head" {
		t.Errorf("headRef var = %q", v)
	}
}

// TestPRNamesTheRequiredChecksThatNeverReported goes through synth, because what
// matters is the blocker line and not which list a name came from.
func TestPRNamesTheRequiredChecksThatNeverReported(t *testing.T) {
	const (
		noProtection = `null`
		protection   = `{"requiresConversationResolution":false,"requiredStatusCheckContexts":["gate","lint"]}`
		// GitHub answers {} for the parameters of a rule of another type, and null
		// for a rule that has none.
		oneRuleset = `{"nodes":[{"parameters":{}},{"parameters":null},
			{"parameters":{"requiredStatusChecks":[{"context":"gate"},{"context":"ci"}]}}]}`
		twoRulesets = `{"nodes":[{"parameters":{"requiredStatusChecks":[{"context":"gate"}]}},
			{"parameters":{"requiredStatusChecks":[{"context":"gate"},{"context":"history"}]}}]}`
		hidden = "blocked: cause not visible to this token (hidden protection rule, required deployment, or push restriction)"
	)
	missing := func(name string) string { return "check: '" + name + "' MISSING (required, never reported)" }
	unreadable := &api.GraphQLError{Errors: []api.GraphQLErrorItem{{
		Type: "FORBIDDEN", Path: []interface{}{"repository", "pullRequest", "baseRef", "rules"},
	}}}

	if want := "... on RequiredStatusChecksParameters { requiredStatusChecks { context } }"; !strings.Contains(prCoreQuery, want) {
		t.Errorf("the core query lacks %q", want)
	}

	// The rollup holds one check, a green ci.
	cases := map[string]struct {
		protection, rules string
		err               error
		want              []string
	}{
		"required by a ruleset":                  {noProtection, oneRuleset, nil, []string{missing("gate")}},
		"required by two rulesets":               {noProtection, twoRulesets, nil, []string{missing("gate"), missing("history")}},
		"required by protection and by rulesets": {protection, twoRulesets, nil, []string{missing("gate"), missing("history"), missing("lint")}},
		"rules unreadable":                       {noProtection, `null`, unreadable, []string{hidden}},
		"rules unreadable beside protection":     {protection, `null`, unreadable, []string{missing("gate"), missing("lint")}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			body := `{"repository":{"pullRequest":{
				"id":"PR_x","number":1,"state":"OPEN","headRefOid":"abc",
				"mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED","baseRefName":"main",
				"baseRef":{"compare":{"behindBy":0},"branchProtectionRule":` + tc.protection + `,"rules":` + tc.rules + `},
				"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
				"statusCheckRollup":{"state":"SUCCESS","contexts":{
					"totalCount":1,"pageInfo":{"hasNextPage":false},
					"nodes":[{"__typename":"CheckRun","name":"ci","status":"COMPLETED","conclusion":"SUCCESS",
						"isRequired":true}]}}}}}`
			d := &fakeDoer{t: t, responses: []fakeResp{{body: body, err: tc.err}}}
			in, err := PR(ctxTest(), d, noSleep, "o", "r", 1, 0)
			if err != nil {
				t.Fatal(err)
			}
			got := synth.Synthesize(in)
			if !slices.Equal(got.Blockers, tc.want) {
				t.Errorf("blockers = %q, want %q", got.Blockers, tc.want)
			}
			if len(got.Degraded) != 0 {
				t.Errorf("degraded = %q, want none: a mergeable PR would exit 3", got.Degraded)
			}
		})
	}
}

// The required check reported, on a part of the list that prq could not read.
func TestPRCallsNoCheckMissingFromAnIncompleteList(t *testing.T) {
	core := func(rollup string) string {
		return `{"repository":{"pullRequest":{
			"id":"PR_x","number":1,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED",
			"baseRef":{"rules":{"nodes":[{"parameters":{"requiredStatusChecks":[{"context":"gate"}]}}]}},
			"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
			"statusCheckRollup":` + rollup + `}}}`
	}
	forbidden := &api.GraphQLError{Errors: []api.GraphQLErrorItem{{
		Type: "FORBIDDEN", Path: []interface{}{"repository", "pullRequest", "statusCheckRollup"},
	}}}
	cases := map[string]struct {
		responses []fakeResp
		degraded  string
	}{
		"no list":       {[]fakeResp{{body: core(`null`), err: forbidden}}, "checks"},
		"a page failed": {[]fakeResp{{body: core(`{"contexts":{"pageInfo":{"hasNextPage":true,"endCursor":"C"},"nodes":[]}}`)}, {body: `{}`, err: forbidden}}, "checks_truncated"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			in, err := PR(ctxTest(), &fakeDoer{t: t, responses: tc.responses}, noSleep, "o", "r", 1, 0)
			if err != nil {
				t.Fatal(err)
			}
			got := synth.Synthesize(in)
			if len(got.Blockers) != 1 || strings.Contains(got.Blockers[0], "MISSING") {
				t.Errorf("blockers = %q, want only the one for a hidden cause", got.Blockers)
			}
			if !slices.Equal(got.Degraded, []string{tc.degraded}) {
				t.Errorf("degraded = %q, want %q", got.Degraded, tc.degraded)
			}
		})
	}
}

// runFields is what tells an older run from the newest one.
const runFields = "workflowRun { databaseId event workflow { databaseId } }"

func TestPRReadsARedGateInOneRequest(t *testing.T) {
	body := `{"repository":{"pullRequest":{
		"id":"PR_x","number":237,"state":"OPEN","isDraft":true,"headRefOid":"abc",
		"mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED","baseRefName":"main",
		"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
		"statusCheckRollup":{"state":"FAILURE","contexts":{
			"totalCount":2,"pageInfo":{"hasNextPage":false},
			"nodes":[
				{"__typename":"CheckRun","name":"review-gate / gate","status":"COMPLETED","conclusion":"FAILURE",
				 "isRequired":true,"checkSuite":{"workflowRun":{"databaseId":42}},
				 "annotations":{"nodes":[
					{"annotationLevel":"FAILURE","path":".github","message":"Process completed with exit code 1."},
					{"annotationLevel":"FAILURE","path":".github","message":"a review is needed"}]}},
				{"__typename":"CheckRun","name":"app","status":"COMPLETED","conclusion":"SUCCESS",
				 "isRequired":true,"checkSuite":{"workflowRun":null},"annotations":null}]}}}}}`
	d := &fakeDoer{t: t, responses: []fakeResp{{body: body}}}
	in, err := PR(ctxTest(), d, noSleep, "o", "r", 237, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.queries) != 1 {
		t.Fatalf("made %d calls, want 1: the annotations belong in the core query", len(d.queries))
	}
	for _, want := range []string{"headRefOid", runFields, "annotations(first: 50) { nodes { annotationLevel path message } }"} {
		if !strings.Contains(d.queries[0], want) {
			t.Errorf("query lacks %q:\n%s", want, d.queries[0])
		}
	}
	if in.Head != "abc" {
		t.Errorf("head = %q, want abc", in.Head)
	}
	if len(in.Contexts) != 2 {
		t.Fatalf("contexts = %+v, want 2", in.Contexts)
	}
	want := []synth.Annotation{
		{Level: "FAILURE", Path: ".github", Message: "Process completed with exit code 1."},
		{Level: "FAILURE", Path: ".github", Message: "a review is needed"},
	}
	if got := in.Contexts[0].Annotations; !slices.Equal(got, want) {
		t.Errorf("annotations = %+v, want %+v", got, want)
	}
	if got := in.Contexts[1].Annotations; got != nil {
		t.Errorf("annotations of a check without any = %+v, want none", got)
	}
}

func TestPRUnreadableAnnotationsDoNotDegrade(t *testing.T) {
	gqlErr := &api.GraphQLError{Errors: []api.GraphQLErrorItem{{
		Type: "FORBIDDEN",
		Path: []interface{}{"repository", "pullRequest", "statusCheckRollup", "contexts", "nodes", float64(0), "annotations"},
	}}}
	body := `{"repository":{"pullRequest":{
		"id":"PR_x","number":1,"state":"OPEN","headRefOid":"abc",
		"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","baseRefName":"main",
		"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
		"statusCheckRollup":{"state":"SUCCESS","contexts":{
			"totalCount":1,"pageInfo":{"hasNextPage":false},
			"nodes":[{"__typename":"CheckRun","name":"ci","status":"COMPLETED","conclusion":"SUCCESS",
				"isRequired":true,"annotations":null}]}}}}}`
	d := &fakeDoer{t: t, responses: []fakeResp{{body: body, err: gqlErr}}}
	in, err := PR(ctxTest(), d, noSleep, "o", "r", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Degraded) != 0 || !in.RequiredKnown {
		t.Errorf("degraded = %q, requiredKnown = %v: a mergeable PR would exit 3", in.Degraded, in.RequiredKnown)
	}
}

func TestPRPaginatesContexts(t *testing.T) {
	page1 := `{"repository":{"pullRequest":{
		"id":"PR_x","number":1,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED",
		"baseRefName":"main","headRefOid":"abc",
		"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
		"statusCheckRollup":{"state":"FAILURE","contexts":{
			"totalCount":101,"pageInfo":{"hasNextPage":true,"endCursor":"C1"},
			"nodes":[{"__typename":"CheckRun","name":"a","status":"COMPLETED","conclusion":"SUCCESS","isRequired":true}]}}}}}`
	page2 := `{"repository":{"pullRequest":{"statusCheckRollup":{"contexts":{
		"pageInfo":{"hasNextPage":false},
		"nodes":[{"__typename":"CheckRun","name":"b","status":"COMPLETED","conclusion":"FAILURE","isRequired":true,
			"checkSuite":{"workflowRun":{"databaseId":42}}}]}}}}}`
	d := &fakeDoer{t: t, responses: []fakeResp{{body: page1}, {body: page2}}}
	in, err := PR(ctxTest(), d, noSleep, "o", "r", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Contexts) != 2 || in.Contexts[1].Name != "b" || in.Contexts[1].RunID != 42 {
		t.Fatalf("stitched contexts = %+v", in.Contexts)
	}
	if !strings.Contains(d.queries[1], "PRContexts") {
		t.Error("expected the contexts page query")
	}
	if c, _ := d.vars[1]["cursor"].(string); c != "C1" {
		t.Errorf("cursor = %q", c)
	}
}

func TestPRUnreadableAnnotationsKeepAContextsPage(t *testing.T) {
	page1 := `{"repository":{"pullRequest":{
		"id":"PR_x","number":1,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN",
		"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
		"statusCheckRollup":{"state":"SUCCESS","contexts":{
			"totalCount":101,"pageInfo":{"hasNextPage":true,"endCursor":"C1"},"nodes":[]}}}}}`
	page2 := `{"repository":{"pullRequest":{"statusCheckRollup":{"contexts":{
		"pageInfo":{"hasNextPage":false},
		"nodes":[{"__typename":"CheckRun","name":"b","status":"COMPLETED","conclusion":"SUCCESS","isRequired":true,
			"annotations":null}]}}}}}`
	for field, want := range map[string][]string{"annotations": nil, "isRequired": {"checks_truncated"}} {
		t.Run(field, func(t *testing.T) {
			gqlErr := &api.GraphQLError{Errors: []api.GraphQLErrorItem{{
				Type: "FORBIDDEN",
				Path: []interface{}{"repository", "pullRequest", "statusCheckRollup", "contexts", "nodes", float64(0), field},
			}}}
			d := &fakeDoer{t: t, responses: []fakeResp{{body: page1}, {body: page2, err: gqlErr}}}
			in, err := PR(ctxTest(), d, noSleep, "o", "r", 1, 0)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(in.Degraded, want) {
				t.Errorf("degraded = %q, want %q", in.Degraded, want)
			}
			if want == nil && len(in.Contexts) != 1 {
				t.Errorf("contexts = %+v, want the check of page 2", in.Contexts)
			}
		})
	}
}

func TestPRContextPageCap(t *testing.T) {
	page := func(hasNext bool) string {
		next := "false"
		if hasNext {
			next = "true"
		}
		return `{"repository":{"pullRequest":{"statusCheckRollup":{"contexts":{
			"pageInfo":{"hasNextPage":` + next + `,"endCursor":"C"},"nodes":[]}}}}}`
	}
	first := `{"repository":{"pullRequest":{
		"id":"PR_x","number":1,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED",
		"baseRefName":"main","headRefOid":"abc",
		"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
		"statusCheckRollup":{"state":"FAILURE","contexts":{
			"totalCount":600,"pageInfo":{"hasNextPage":true,"endCursor":"C"},"nodes":[]}}}}}`
	d := &fakeDoer{t: t, responses: []fakeResp{
		{body: first}, {body: page(true)}, {body: page(true)}, {body: page(true)},
	}}
	in, err := PR(ctxTest(), d, noSleep, "o", "r", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.queries) != 4 { // full + pages 2..4; page 5 hits the cap
		t.Errorf("made %d calls, want 4", len(d.queries))
	}
	found := false
	for _, tok := range in.Degraded {
		if tok == "checks_truncated" {
			found = true
		}
	}
	if !found {
		t.Errorf("degraded = %v, want checks_truncated", in.Degraded)
	}
}

func TestResolveCurrentPR(t *testing.T) {
	t.Run("prefers same-repo head over fork collisions", func(t *testing.T) {
		d := &fakeDoer{t: t, responses: []fakeResp{{body: `{"repository":{"pullRequests":{"nodes":[
			{"number":30,"isCrossRepository":true,"viewerDidAuthor":false},
			{"number":7,"isCrossRepository":false,"viewerDidAuthor":false}]}}}`}}}
		n, err := ResolveCurrentPR(ctxTest(), d, "o", "r", "feat")
		if err != nil || n != 7 {
			t.Fatalf("got (%d, %v), want (7, nil)", n, err)
		}
	})
	t.Run("falls back to own PR then newest", func(t *testing.T) {
		d := &fakeDoer{t: t, responses: []fakeResp{{body: `{"repository":{"pullRequests":{"nodes":[
			{"number":30,"isCrossRepository":true,"viewerDidAuthor":false},
			{"number":8,"isCrossRepository":true,"viewerDidAuthor":true}]}}}`}}}
		n, err := ResolveCurrentPR(ctxTest(), d, "o", "r", "feat")
		if err != nil || n != 8 {
			t.Fatalf("got (%d, %v), want (8, nil)", n, err)
		}
	})
	t.Run("no PR is a typed no_pr_found", func(t *testing.T) {
		d := &fakeDoer{t: t, responses: []fakeResp{{body: `{"repository":{"pullRequests":{"nodes":[]}}}`}}}
		_, err := ResolveCurrentPR(ctxTest(), d, "o", "r", "gone")
		var ghErr *gh.Error
		if !errors.As(err, &ghErr) || ghErr.Code != "no_pr_found" || ghErr.Exit != 4 {
			t.Fatalf("err = %v, want no_pr_found/exit4", err)
		}
	})
}

const mineSearchBody = `{"search":{"issueCount":2,"nodes":[
	{"id":"PR_a","number":5,"repository":{"nameWithOwner":"o/x"},"state":"OPEN",
	 "mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED","reviewDecision":"","baseRefName":"main",
	 "reviewThreads":{"totalCount":0,"nodes":[]},
	 "statusCheckRollup":{"state":"FAILURE","contexts":{"totalCount":1}}},
	{"id":"PR_b","number":6,"repository":{"nameWithOwner":"o/y"},"state":"OPEN",
	 "mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","reviewDecision":"","baseRefName":"main",
	 "reviewThreads":{"totalCount":0,"nodes":[]},
	 "statusCheckRollup":{"state":"SUCCESS","contexts":{"totalCount":1}}}
]}}`

func TestMineTwoPhase(t *testing.T) {
	detail := `{"a0":{"statusCheckRollup":{"contexts":{"totalCount":1,"pageInfo":{"hasNextPage":false},
		"nodes":[{"__typename":"CheckRun","name":"lint","status":"COMPLETED","conclusion":"FAILURE",
			"isRequired":true,"checkSuite":{"workflowRun":{"databaseId":99}}}]}}}}`
	d := &fakeDoer{t: t, responses: []fakeResp{{body: mineSearchBody}, {body: detail}}}

	res, err := Mine(ctxTest(), d, []string{"o/x", "o/y"}, 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Inputs) != 2 || res.Truncated {
		t.Fatalf("inputs = %d truncated=%v", len(res.Inputs), res.Truncated)
	}
	if q, _ := d.vars[0]["q"].(string); !strings.Contains(q, "repo:o/x repo:o/y") {
		t.Errorf("search query missing repo scope: %q", q)
	}
	if len(d.queries) != 2 || !strings.Contains(d.queries[1], "MineDetail") {
		t.Fatalf("expected exactly one detail query, got %d calls", len(d.queries))
	}
	if !strings.Contains(d.queries[1], `isRequired(pullRequestId: "PR_a")`) {
		t.Error("detail query should use node-id isRequired")
	}
	if !strings.Contains(d.queries[1], runFields) {
		t.Errorf("detail query lacks %q, so an older run would still count", runFields)
	}
	for _, q := range d.queries {
		if strings.Contains(q, "annotations") || strings.Contains(q, "headRefOid") {
			t.Errorf("--mine fetches what its rows leave out:\n%s", q)
		}
	}
	blocked := res.Inputs[0] // sorted: o/x#5 first
	if !blocked.RequiredKnown || len(blocked.Contexts) != 1 || !blocked.Contexts[0].Required {
		t.Errorf("detail not applied: %+v", blocked)
	}
	clean := res.Inputs[1]
	if clean.RequiredKnown || len(clean.Contexts) != 0 {
		t.Errorf("clean PR should stay coarse: %+v", clean)
	}
}

func TestMineLooksUpEachRepoInScope(t *testing.T) {
	empty := `{"search":{"issueCount":0,"nodes":[]}}`
	d := &fakeDoer{t: t, responses: []fakeResp{{body: empty}, {body: empty}}}

	if _, err := Mine(ctxTest(), d, []string{"o/x", "p/y"}, 30); err != nil {
		t.Fatal(err)
	}
	if len(d.queries) != 1 {
		t.Fatalf("made %d calls, want 1: the lookups belong in the search request", len(d.queries))
	}
	for _, want := range []string{
		"query Mine($q: String!, $limit: Int!, $owner0: String!, $name0: String!, $owner1: String!, $name1: String!) {",
		"repo0: repository(owner: $owner0, name: $name0, followRenames: false) { id }",
		"repo1: repository(owner: $owner1, name: $name1, followRenames: false) { id }",
	} {
		if !strings.Contains(d.queries[0], want) {
			t.Errorf("query lacks %q:\n%s", want, d.queries[0])
		}
	}
	for k, want := range map[string]string{"owner0": "o", "name0": "x", "owner1": "p", "name1": "y"} {
		if d.vars[0][k] != want {
			t.Errorf("$%s = %v, want %q", k, d.vars[0][k], want)
		}
	}

	if _, err := Mine(ctxTest(), d, nil, 30); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(d.queries[1], "repository(") {
		t.Errorf("a poll of every repo has nothing to look up:\n%s", d.queries[1])
	}
}

func TestMineMissingRepos(t *testing.T) {
	notFound := func(alias string) api.GraphQLErrorItem {
		return api.GraphQLErrorItem{Type: "NOT_FOUND", Path: []interface{}{alias}}
	}
	threads := api.GraphQLErrorItem{Type: "FORBIDDEN",
		Path: []interface{}{"search", "nodes", float64(0), "reviewThreads"}}
	cases := []struct {
		name  string
		items []api.GraphQLErrorItem
		want  string
	}{
		{"one of three", []api.GraphQLErrorItem{notFound("repo1")}, "o/b"},
		{"two of three, in scope order", []api.GraphQLErrorItem{notFound("repo2"), notFound("repo0")}, "o/a, o/c"},
		{"beside a tolerable error", []api.GraphQLErrorItem{threads, notFound("repo1")}, "o/b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := &fakeDoer{t: t, responses: []fakeResp{{body: mineSearchBody, err: &api.GraphQLError{Errors: tc.items}}}}
			_, err := Mine(ctxTest(), d, []string{"o/a", "o/b", "o/c"}, 30)
			var nf *gh.NotFoundError
			if !errors.As(err, &nf) || nf.What != tc.want {
				t.Errorf("err = %v, want NotFoundError naming %q", err, tc.want)
			}
		})
	}
}

func TestMineAllGreenSkipsPhaseTwo(t *testing.T) {
	body := `{"search":{"issueCount":1,"nodes":[
		{"id":"PR_b","number":6,"repository":{"nameWithOwner":"o/y"},"state":"OPEN",
		 "mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","baseRefName":"main",
		 "reviewThreads":{"totalCount":0,"nodes":[]},
		 "statusCheckRollup":{"state":"SUCCESS","contexts":{"totalCount":1}}}]}}`
	d := &fakeDoer{t: t, responses: []fakeResp{{body: body}}}
	if _, err := Mine(ctxTest(), d, nil, 30); err != nil {
		t.Fatal(err)
	}
	if len(d.queries) != 1 {
		t.Errorf("made %d calls, want 1", len(d.queries))
	}
}

func TestMineDetailFailureDegrades(t *testing.T) {
	d := &fakeDoer{t: t, responses: []fakeResp{
		{body: mineSearchBody},
		{err: &api.HTTPError{StatusCode: 502}},
	}}
	res, err := Mine(ctxTest(), d, nil, 30)
	if err != nil {
		t.Fatal(err)
	}
	blocked := res.Inputs[0]
	found := false
	for _, tok := range blocked.Degraded {
		if tok == "required" {
			found = true
		}
	}
	if !found {
		t.Errorf("degraded = %v, want required", blocked.Degraded)
	}
}

func TestMineLostCheckDegradesItsOwnPR(t *testing.T) {
	pr := func(n int) string {
		return fmt.Sprintf(`{"id":"PR_%d","number":%d,"repository":{"nameWithOwner":"o/r"},"state":"OPEN",
			"mergeable":"MERGEABLE","mergeStateStatus":"UNSTABLE","baseRefName":"main",
			"reviewThreads":{"totalCount":0,"nodes":[]},
			"statusCheckRollup":{"state":"FAILURE","contexts":{"totalCount":3}}}`, n, n)
	}
	search := `{"search":{"issueCount":2,"nodes":[` + pr(1) + `,` + pr(2) + `]}}`
	// A run that a newer one replaced is all that is red, so ci_note would be due.
	run := func(id int, conclusion string) string {
		return fmt.Sprintf(`{"__typename":"CheckRun","name":"verdict","status":"COMPLETED","conclusion":%q,
			"isRequired":false,"checkSuite":{"workflowRun":{"databaseId":%d,"event":"pull_request","workflow":{"databaseId":7}}}}`,
			conclusion, id)
	}
	rollup := func(third string) string {
		return `{"statusCheckRollup":{"contexts":{"totalCount":3,"pageInfo":{"hasNextPage":false},"nodes":[` +
			run(1, "CANCELLED") + `,` + run(2, "SUCCESS") + third + `]}}}`
	}
	detail := `{"a0":` + rollup("") + `,"a1":` + rollup(",null") + `}`
	const message = "A pull request ID or pull request number is required."
	at := func(field string) []interface{} {
		return []interface{}{"a1", "statusCheckRollup", "contexts", "nodes", float64(2), field}
	}

	cases := []struct {
		name          string
		item          api.GraphQLErrorItem
		first, second []string
	}{
		{"isRequired of the second PR", api.GraphQLErrorItem{Type: "UNPROCESSABLE", Message: message, Path: at("isRequired")},
			nil, []string{"required"}},
		{"another field of the second PR", api.GraphQLErrorItem{Type: "FORBIDDEN", Path: at("name")},
			nil, []string{"checks"}},
		{"no path", api.GraphQLErrorItem{Type: "UNPROCESSABLE", Message: message},
			[]string{"required"}, []string{"required"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := &fakeDoer{t: t, responses: []fakeResp{
				{body: search},
				{body: detail, err: &api.GraphQLError{Errors: []api.GraphQLErrorItem{tc.item}}},
			}}
			res, err := Mine(ctxTest(), d, nil, 30)
			if err != nil {
				t.Fatal(err)
			}
			for i, want := range [][]string{tc.first, tc.second} {
				row := synth.Summarize(res.Inputs[i])
				if !slices.Equal(row.Degraded, want) {
					t.Errorf("%s: degraded = %q, want %q", row.PR, row.Degraded, want)
				}
				if noted := row.CINote != ""; noted != (want == nil) {
					t.Errorf("%s: ci_note = %q with degraded %q", row.PR, row.CINote, row.Degraded)
				}
			}
		})
	}
}

func TestMineTruncation(t *testing.T) {
	body := `{"search":{"issueCount":80,"nodes":[
		{"id":"PR_b","number":6,"repository":{"nameWithOwner":"o/y"},"state":"OPEN",
		 "mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","baseRefName":"main",
		 "reviewThreads":{"totalCount":0,"nodes":[]},"statusCheckRollup":null}]}}`
	d := &fakeDoer{t: t, responses: []fakeResp{{body: body}}}
	res, err := Mine(ctxTest(), d, nil, 30)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || res.Total != 80 {
		t.Errorf("truncated=%v total=%d, want true/80", res.Truncated, res.Total)
	}
}

func TestPRPartialErrorsFlipKnownFlags(t *testing.T) {
	t.Run("threads error flips ThreadsKnown", func(t *testing.T) {
		gqlErr := &api.GraphQLError{Errors: []api.GraphQLErrorItem{{
			Type: "FORBIDDEN", Path: []interface{}{"repository", "pullRequest", "reviewThreads"},
		}}}
		d := &fakeDoer{t: t, responses: []fakeResp{{body: prBody("OPEN", "MERGEABLE", "CLEAN"), err: gqlErr}}}
		in, err := PR(ctxTest(), d, noSleep, "o", "r", 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		if in.ThreadsKnown {
			t.Error("ThreadsKnown should flip so synth applies the conservative path")
		}
	})
	t.Run("isRequired error flips RequiredKnown", func(t *testing.T) {
		gqlErr := &api.GraphQLError{Errors: []api.GraphQLErrorItem{{
			Type: "UNPROCESSABLE", Message: "A pull request ID or pull request number is required",
		}}}
		d := &fakeDoer{t: t, responses: []fakeResp{{body: prBody("OPEN", "MERGEABLE", "CLEAN"), err: gqlErr}}}
		in, err := PR(ctxTest(), d, noSleep, "o", "r", 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		if in.RequiredKnown {
			t.Error("RequiredKnown should flip so synth over-blocks instead of false-greening")
		}
	})
}

func TestMineThreadsTruncationFlag(t *testing.T) {
	body := `{"search":{"issueCount":1,"nodes":[
		{"id":"PR_b","number":6,"repository":{"nameWithOwner":"o/y"},"state":"OPEN",
		 "mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","baseRefName":"main",
		 "reviewThreads":{"totalCount":150,"nodes":[{"isResolved":false}]},
		 "statusCheckRollup":null}]}}`
	d := &fakeDoer{t: t, responses: []fakeResp{{body: body}}}
	res, err := Mine(ctxTest(), d, nil, 30)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tok := range res.Inputs[0].Degraded {
		if tok == "threads_truncated" {
			found = true
		}
	}
	if !found {
		t.Errorf("degraded = %v, want threads_truncated (150 > fetched 1)", res.Inputs[0].Degraded)
	}
}

func TestMineNodeScopedDegradation(t *testing.T) {
	// A partial error whose path names search.nodes[1] must degrade ONLY
	// that PR — not smear the whole board.
	gqlErr := &api.GraphQLError{Errors: []api.GraphQLErrorItem{{
		Type: "FORBIDDEN",
		Path: []interface{}{"search", "nodes", float64(1), "reviewThreads"},
	}}}
	d := &fakeDoer{t: t, responses: []fakeResp{{body: mineSearchBody, err: gqlErr}, {body: `{}`}}}
	res, err := Mine(ctxTest(), d, nil, 30)
	if err != nil {
		t.Fatal(err)
	}
	// inputs are sorted by repo: o/x#5 (node 0), o/y#6 (node 1)
	for _, in := range res.Inputs {
		has := false
		for _, tok := range in.Degraded {
			if tok == "threads" {
				has = true
			}
		}
		switch in.Repo {
		case "o/y": // node 1 — the degraded one
			if !has || in.ThreadsKnown {
				t.Errorf("o/y should carry threads degradation: degraded=%v threadsKnown=%v", in.Degraded, in.ThreadsKnown)
			}
		case "o/x":
			if has || !in.ThreadsKnown {
				t.Errorf("o/x must NOT be smeared: degraded=%v threadsKnown=%v", in.Degraded, in.ThreadsKnown)
			}
		}
	}
}

func TestPRPaginatesThreads(t *testing.T) {
	page1 := `{"repository":{"pullRequest":{
		"id":"PR_x","number":1,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN",
		"baseRefName":"main",
		"reviewThreads":{"totalCount":150,"pageInfo":{"hasNextPage":true,"endCursor":"T1"},
			"nodes":[{"isResolved":false},{"isResolved":true}]},
		"statusCheckRollup":null}}}`
	page2 := `{"repository":{"pullRequest":{"reviewThreads":{
		"pageInfo":{"hasNextPage":false},
		"nodes":[{"isResolved":false},{"isResolved":false}]}}}}`
	d := &fakeDoer{t: t, responses: []fakeResp{{body: page1}, {body: page2}}}
	in, err := PR(ctxTest(), d, noSleep, "o", "r", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if in.UnresolvedThreads != 3 { // 1 from page 1 + 2 from page 2
		t.Errorf("unresolved = %d, want 3 (summed across pages)", in.UnresolvedThreads)
	}
	if len(d.queries) != 2 || !strings.Contains(d.queries[1], "PRThreads") {
		t.Fatalf("expected the threads page query, got %d calls", len(d.queries))
	}
	if c, _ := d.vars[1]["cursor"].(string); c != "T1" {
		t.Errorf("cursor = %q, want T1", c)
	}
}

func TestPRThreadPageCap(t *testing.T) {
	first := `{"repository":{"pullRequest":{
		"id":"PR_x","number":1,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN",
		"baseRefName":"main",
		"reviewThreads":{"totalCount":600,"pageInfo":{"hasNextPage":true,"endCursor":"T"},"nodes":[]},
		"statusCheckRollup":null}}}`
	page := `{"repository":{"pullRequest":{"reviewThreads":{
		"pageInfo":{"hasNextPage":true,"endCursor":"T"},"nodes":[]}}}}`
	d := &fakeDoer{t: t, responses: []fakeResp{
		{body: first}, {body: page}, {body: page}, {body: page}, {body: page},
	}}
	in, err := PR(ctxTest(), d, noSleep, "o", "r", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.queries) != 5 { // full + pages 2..5; page 6 hits the cap
		t.Errorf("made %d calls, want 5", len(d.queries))
	}
	found := false
	for _, tok := range in.Degraded {
		if tok == "threads_truncated" {
			found = true
		}
	}
	if !found {
		t.Errorf("degraded = %v, want threads_truncated", in.Degraded)
	}
}

func TestMineChunksBeyond25(t *testing.T) {
	// 26 PRs that all need phase-2 detail (BLOCKED) → two detail requests,
	// chunks of 25 + 1 (design §5.1 case 20: 25-alias chunking).
	var nodes []string
	for n := 1; n <= 26; n++ {
		nodes = append(nodes, fmt.Sprintf(`{"id":"PR_%d","number":%d,"repository":{"nameWithOwner":"o/r"},"state":"OPEN",
			"mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED","baseRefName":"main",
			"reviewThreads":{"totalCount":0,"nodes":[]},
			"statusCheckRollup":{"state":"FAILURE","contexts":{"totalCount":1}}}`, n, n))
	}
	search := `{"search":{"issueCount":26,"nodes":[` + strings.Join(nodes, ",") + `]}}`
	detail := func(count int) string {
		var b strings.Builder
		b.WriteString("{")
		for k := 0; k < count; k++ {
			if k > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `"a%d":{"statusCheckRollup":{"contexts":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}}`, k)
		}
		b.WriteString("}")
		return b.String()
	}
	d := &fakeDoer{t: t, responses: []fakeResp{
		{body: search}, {body: detail(25)}, {body: detail(1)},
	}}
	res, err := Mine(ctxTest(), d, []string{"o/r"}, 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Inputs) != 26 {
		t.Fatalf("inputs = %d, want 26", len(res.Inputs))
	}
	if len(d.queries) != 3 {
		t.Fatalf("made %d calls, want 3 (search + 2 detail chunks)", len(d.queries))
	}
	if !strings.Contains(d.queries[1], "MineDetail") || !strings.Contains(d.queries[2], "MineDetail") {
		t.Error("both phase-2 queries should be MineDetail documents")
	}
	// chunk 1 = 25 aliases a0..a24; chunk 2 = 1 alias a0 (each chunk 0-based).
	if !strings.Contains(d.queries[1], "a24: node(") || strings.Contains(d.queries[1], "a25: node(") {
		t.Error("first chunk should hold exactly 25 aliases a0..a24")
	}
	if !strings.Contains(d.queries[2], "a0: node(") || strings.Contains(d.queries[2], "a1: node(") {
		t.Error("second chunk should hold exactly 1 alias a0")
	}
	for _, in := range res.Inputs {
		if !in.RequiredKnown {
			t.Errorf("%s#%d: phase-2 detail not applied", in.Repo, in.Number)
		}
	}
}
