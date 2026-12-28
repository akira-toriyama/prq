package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"

	"github.com/akira-toriyama/prq/internal/gh"
)

type fakeDoer struct {
	t         *testing.T
	responses []fakeResp
	vars      []map[string]interface{}
}

type fakeResp struct {
	body string
	err  error
}

func (f *fakeDoer) Do(_ context.Context, query string, vars map[string]interface{}, response interface{}) error {
	f.vars = append(f.vars, vars)
	if len(f.responses) == 0 {
		f.t.Fatalf("unexpected call:\n%s", query)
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

func testDeps(t *testing.T, doer *fakeDoer) deps {
	return deps{
		client:        func() (gh.Doer, error) { return doer, nil },
		currentRepo:   func() (string, string, string, error) { return "github.com", "cur", "rent", nil },
		currentBranch: func() (string, error) { return "feat/x", nil },
		sleep:         func(time.Duration) {},
	}
}

const draftBlockedBody = `{"repository":{"pullRequest":{
	"id":"PR_x","number":13781,"state":"OPEN","isDraft":true,
	"mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED",
	"reviewDecision":"REVIEW_REQUIRED","baseRefName":"trunk","headRefOid":"ea979d1",
	"baseRef":{"compare":{"aheadBy":2,"behindBy":0},"branchProtectionRule":null},
	"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
	"statusCheckRollup":null}}}`

func TestRunSingleGolden(t *testing.T) {
	var stdout, stderr bytes.Buffer
	d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: draftBlockedBody}}})

	code := run([]string{"13781", "-R", "cli/cli"}, &stdout, &stderr, d)

	if code != 1 {
		t.Fatalf("exit = %d, want 1 (blocked); stderr: %s", code, stderr.String())
	}
	got := stdout.String()
	var doc struct {
		PR       string   `json:"pr"`
		State    string   `json:"state"`
		Draft    bool     `json:"draft"`
		FP       string   `json:"fp"`
		Blockers []string `json:"blockers"`
		CI       string   `json:"ci"`
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.PR != "cli/cli#13781" || doc.State != "BLOCKED" || !doc.Draft || doc.CI != "NONE" {
		t.Errorf("doc = %+v", doc)
	}
	// The draft mark is a field: the review is the one thing left to act on.
	if len(doc.Blockers) != 1 || doc.Blockers[0] != "review: REVIEW_REQUIRED" {
		t.Errorf("blockers = %q", doc.Blockers)
	}
	if len(doc.FP) != 16 {
		t.Errorf("fp = %q, want 16 hex chars", doc.FP)
	}
	// The field order is part of the contract (§1.1).
	if !strings.HasPrefix(got, `{"pr":"cli/cli#13781","state":"BLOCKED","draft":true,"head":"ea979d1","fp":"`) || !strings.HasSuffix(got, "}\n") {
		t.Errorf("wire shape drifted: %s", got)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr not empty: %s", stderr.String())
	}
	if len(got) > 1024 {
		t.Errorf("output %d bytes, budget 1024", len(got))
	}
}

// The whole line, because the field order is part of the contract (§1.1).
func TestRunRedGateGolden(t *testing.T) {
	body := `{"repository":{"pullRequest":{
		"id":"PR_x","number":237,"state":"OPEN","isDraft":true,
		"headRefOid":"0123456789abcdef0123456789abcdef01234567",
		"mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED","baseRefName":"main",
		"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
		"statusCheckRollup":{"state":"FAILURE","contexts":{
			"totalCount":2,"pageInfo":{"hasNextPage":false},
			"nodes":[
				{"__typename":"CheckRun","name":"review-gate / gate","status":"COMPLETED","conclusion":"FAILURE",
				 "isRequired":true,"checkSuite":{"workflowRun":{"databaseId":42}},
				 "annotations":{"nodes":[
					{"annotationLevel":"FAILURE","path":".github","message":"Process completed with exit code 1."},
					{"annotationLevel":"FAILURE","path":".github","message":"the label \"reviewed\" is absent — then runs: gh pr edit 237"}]}},
				{"__typename":"CheckRun","name":"bench","status":"COMPLETED","conclusion":"FAILURE",
				 "isRequired":false,"checkSuite":{"workflowRun":{"databaseId":43}},"annotations":{"nodes":[]}}]}}}}}`
	var stdout, stderr bytes.Buffer
	d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: body}}})

	if code := run([]string{"237", "-R", "o/r"}, &stdout, &stderr, d); code != 1 {
		t.Fatalf("exit = %d, want 1 (blocked); stderr: %s", code, stderr.String())
	}
	var doc struct {
		FP string `json:"fp"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	want := `{"pr":"o/r#237","state":"BLOCKED","draft":true,"head":"0123456789abcdef0123456789abcdef01234567","fp":"` + doc.FP + `",` +
		`"blockers":["check: 'review-gate / gate' FAILING -> cifail --run 42 -R o/r"],` +
		`"non_blocking":["check: 'bench' FAILING (optional) -> cifail --run 43 -R o/r"],` +
		`"annotations":["check: 'review-gate / gate' says: the label \"reviewed\" is absent — then runs: gh pr edit 237"],` +
		`"checks":{"req_fail":1,"opt_fail":1},"ci":"FAILURE"}` + "\n"
	if got := stdout.String(); got != want {
		t.Errorf("stdout =\n%swant\n%s", got, want)
	}
}

// The red run is an older one of the same workflow, so the pull request is CLEAN while
// GitHub's own total still says FAILURE.
func TestRunReplacedRedRunGolden(t *testing.T) {
	body := `{"repository":{"pullRequest":{
		"id":"PR_x","number":88,"state":"OPEN","headRefOid":"abc",
		"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","baseRefName":"main",
		"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
		"statusCheckRollup":{"state":"FAILURE","contexts":{
			"totalCount":2,"pageInfo":{"hasNextPage":false},
			"nodes":[
				{"__typename":"CheckRun","name":"verdict / verdict","status":"COMPLETED","conclusion":"CANCELLED",
				 "isRequired":true,"checkSuite":{"workflowRun":{"databaseId":42,"event":"pull_request","workflow":{"databaseId":7}}},
				 "annotations":{"nodes":[]}},
				{"__typename":"CheckRun","name":"verdict / verdict","status":"COMPLETED","conclusion":"SUCCESS",
				 "isRequired":true,"checkSuite":{"workflowRun":{"databaseId":43,"event":"pull_request","workflow":{"databaseId":7}}},
				 "annotations":{"nodes":[]}}]}}}}}`
	var stdout, stderr bytes.Buffer
	d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: body}}})

	if code := run([]string{"88", "-R", "o/r"}, &stdout, &stderr, d); code != 0 {
		t.Fatalf("exit = %d, want 0 (clean); stderr: %s", code, stderr.String())
	}
	var doc struct {
		FP string `json:"fp"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	want := `{"pr":"o/r#88","state":"CLEAN","head":"abc","fp":"` + doc.FP + `","blockers":[],"checks":{"req_ok":1},` +
		`"ci":"FAILURE","ci_note":"no current check is red; GitHub's total still counts runs that a newer run replaced"}` + "\n"
	if got := stdout.String(); got != want {
		t.Errorf("stdout =\n%swant\n%s", got, want)
	}
}

func TestRunDeterministicBytes(t *testing.T) {
	out := func() string {
		var stdout, stderr bytes.Buffer
		d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: draftBlockedBody}}})
		run([]string{"13781", "-R", "cli/cli"}, &stdout, &stderr, d)
		return stdout.String()
	}
	first, second := out(), out()
	if first != second {
		t.Error("identical facts produced different bytes")
	}
}

func TestRunSelectorForms(t *testing.T) {
	for _, args := range [][]string{
		{"-R", "cli/cli", "13781"},
		{"https://github.com/cli/cli/pull/13781"},
		{"cli/cli#13781"},
	} {
		var stdout, stderr bytes.Buffer
		d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: draftBlockedBody}}})
		if code := run(args, &stdout, &stderr, d); code != 1 {
			t.Errorf("%v: exit = %d, want 1; stderr: %s", args, code, stderr.String())
		}
		if !strings.Contains(stdout.String(), `"pr":"cli/cli#13781"`) {
			t.Errorf("%v: wrong pr key: %s", args, stdout.String())
		}
	}
}

func TestRunCurrentBranchResolution(t *testing.T) {
	var stdout, stderr bytes.Buffer
	resolve := `{"repository":{"pullRequests":{"nodes":[{"number":13781,"isCrossRepository":false}]}}}`
	d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: resolve}, {body: draftBlockedBody}}})
	if code := run(nil, &stdout, &stderr, d); code != 1 {
		t.Fatalf("exit = %d, want 1; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"pr":"cur/rent#13781"`) {
		t.Errorf("current-branch PR not resolved: %s", stdout.String())
	}
}

func TestRunDegradedGreenIsExitThree(t *testing.T) {
	cleanBody := `{"repository":{"pullRequest":{
		"id":"PR_x","number":1,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN",
		"baseRefName":"main","headRefOid":"abc",
		"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
		"statusCheckRollup":null}}}`
	gqlErr := &api.GraphQLError{Errors: []api.GraphQLErrorItem{{
		Type: "FORBIDDEN", Path: []interface{}{"repository", "pullRequest", "reviewThreads"},
	}}}
	var stdout, stderr bytes.Buffer
	d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: cleanBody, err: gqlErr}}})

	code := run([]string{"1", "-R", "o/r"}, &stdout, &stderr, d)
	if code != 3 {
		t.Fatalf("exit = %d, want 3 (unverifiable green)", code)
	}
	if !strings.Contains(stdout.String(), `"state":"CLEAN"`) || !strings.Contains(stdout.String(), `"degraded":["threads"]`) {
		t.Errorf("stdout should carry the degraded verdict: %s", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("soft-3 must keep stderr empty: %s", stderr.String())
	}
}

func TestRunDegradedBlockedStaysExitOne(t *testing.T) {
	body := `{"repository":{"pullRequest":{
		"id":"PR_x","number":1,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED",
		"reviewDecision":"CHANGES_REQUESTED","baseRefName":"main","headRefOid":"abc",
		"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
		"statusCheckRollup":null}}}`
	gqlErr := &api.GraphQLError{Errors: []api.GraphQLErrorItem{{
		Type: "FORBIDDEN", Path: []interface{}{"repository", "pullRequest", "reviewThreads"},
	}}}
	var stdout, stderr bytes.Buffer
	d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: body, err: gqlErr}}})
	if code := run([]string{"1", "-R", "o/r"}, &stdout, &stderr, d); code != 1 {
		t.Fatalf("exit = %d, want 1 (visible blockers are trustworthy)", code)
	}
}

func TestRunMineNDJSON(t *testing.T) {
	search := `{"search":{"issueCount":40,"nodes":[
		{"id":"PR_a","number":5,"repository":{"nameWithOwner":"o/x"},"state":"OPEN",
		 "mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","baseRefName":"main",
		 "reviewThreads":{"totalCount":0,"nodes":[]},"statusCheckRollup":null},
		{"id":"PR_b","number":7,"repository":{"nameWithOwner":"o/x"},"state":"OPEN","isDraft":true,
		 "mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED","reviewDecision":"CHANGES_REQUESTED","baseRefName":"main",
		 "reviewThreads":{"totalCount":0,"nodes":[]},"statusCheckRollup":null}]}}`
	var stdout, stderr bytes.Buffer
	d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: search}}})

	code := run([]string{"--mine", "--repos", "o/x", "--limit", "30"}, &stdout, &stderr, d)
	if code != 1 {
		t.Fatalf("exit = %d, want 1 (rollup: blocked beats clean); stderr: %s", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	if len(lines) != 3 { // 2 PRs + truncated
		t.Fatalf("lines = %d, want 3:\n%s", len(lines), stdout.String())
	}
	for i, l := range lines {
		if !json.Valid([]byte(l)) {
			t.Errorf("line %d is not valid JSON: %s", i, l)
		}
		if len(l) > 256 {
			t.Errorf("line %d is %d bytes, budget 256", i, len(l))
		}
	}
	if !strings.Contains(lines[2], `"truncated":true`) || !strings.Contains(lines[2], `"total":40`) {
		t.Errorf("missing truncation line: %s", lines[2])
	}
	if strings.Contains(stdout.String(), "non_blocking") || strings.Contains(stdout.String(), `"checks"`) {
		t.Error("--mine rows must omit non_blocking and checks")
	}
	if strings.Contains(lines[0], `"draft"`) || !strings.Contains(lines[1], `"state":"BLOCKED","draft":true,`) {
		t.Errorf("--mine rows must carry the draft mark of a draft and of nothing else:\n%s", stdout.String())
	}
}

func TestRunMineRepoFlagIsTheScope(t *testing.T) {
	search := func(args ...string) string {
		var stdout, stderr bytes.Buffer
		doer := &fakeDoer{t: t, responses: []fakeResp{{body: `{"search":{"issueCount":0,"nodes":[]}}`}}}
		if code := run(args, &stdout, &stderr, testDeps(t, doer)); code != 0 {
			t.Fatalf("%v: exit = %d, want 0; stderr: %s", args, code, stderr.String())
		}
		q, _ := doer.vars[0]["q"].(string)
		return q
	}
	viaR, viaRepos := search("--mine", "-R", "o/x"), search("--mine", "--repos", "o/x")
	if !strings.HasSuffix(viaR, " repo:o/x") {
		t.Errorf("--mine -R o/x searched %q, want it limited to repo:o/x", viaR)
	}
	if viaR != viaRepos {
		t.Errorf("-R searched %q, --repos searched %q, want the same", viaR, viaRepos)
	}
}

func TestRunMineMissingRepoIsExitThree(t *testing.T) {
	// The PR of the visible repo must not reach stdout: a partial board would
	// read as the whole one.
	body := `{"search":{"issueCount":1,"nodes":[
		{"id":"PR_a","number":5,"repository":{"nameWithOwner":"o/x"},"state":"OPEN",
		 "mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","baseRefName":"main",
		 "reviewThreads":{"totalCount":0,"nodes":[]},"statusCheckRollup":null}]},
		"repo0":{"id":"R_x"},"repo1":null}`
	gqlErr := &api.GraphQLError{Errors: []api.GraphQLErrorItem{{
		Type: "NOT_FOUND", Path: []interface{}{"repo1"},
		Message: "Could not resolve to a Repository with the name 'o/typo'.",
	}}}
	var stdout, stderr bytes.Buffer
	d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: body, err: gqlErr}}})

	if code := run([]string{"--mine", "--repos", "o/x,o/typo"}, &stdout, &stderr, d); code != 3 {
		t.Fatalf("exit = %d, want 3; stderr: %s", code, stderr.String())
	}
	want := `{"error":{"code":"not_found_or_forbidden","message":"not found (or no access): o/typo"}}` + "\n"
	if stderr.String() != want {
		t.Errorf("stderr = %s, want %s", stderr.String(), want)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout not empty: %s", stdout.String())
	}
}

func TestRunUsageErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"mine with positional", []string{"--mine", "123"}},
		{"two targets", []string{"1", "2"}},
		{"bad repo flag", []string{"1", "-R", "nodash"}},
		{"bad url", []string{"https://github.com/cli/cli/issues/1"}},
		{"unknown flag", []string{"--nope"}},
		{"bad limit", []string{"--mine", "--limit", "0"}},
		{"mine with -R and --repos", []string{"--mine", "-R", "o/x", "--repos", "o/y"}},
		{"--repos with -R, --mine implied", []string{"--repos", "o/y", "-R", "o/x"}},
		{"mine with a bad -R", []string{"--mine", "-R", "nodash"}},
		{"mine with a list in -R", []string{"--mine", "-R", "o/x,o/y"}},
		{"mine with an empty -R", []string{"--mine", "-R", ""}},
		{"empty --repos, --mine implied", []string{"--repos", ""}},
		{"repos entry without a name", []string{"--repos", "o/"}},
		{"repos entry with a third part", []string{"--repos", "o/x/y"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			d := testDeps(t, &fakeDoer{t: t})
			if code := run(tc.args, &stdout, &stderr, d); code != 64 {
				t.Fatalf("exit = %d, want 64", code)
			}
			var e struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(stderr.Bytes(), &e); err != nil {
				t.Fatalf("stderr is not an error object: %s", stderr.String())
			}
			if e.Error.Code != "usage" {
				t.Errorf("code = %q, want usage", e.Error.Code)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout not empty on usage error: %s", stdout.String())
			}
		})
	}
}

func TestRunErrorTaxonomy(t *testing.T) {
	t.Run("auth exit 3", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		d := testDeps(t, nil)
		d.client = func() (gh.Doer, error) {
			return nil, &gh.Error{Code: "auth", Exit: 3, Message: "no token"}
		}
		if code := run([]string{"1", "-R", "o/r"}, &stdout, &stderr, d); code != 3 {
			t.Fatalf("exit = %d, want 3", code)
		}
		if !strings.Contains(stderr.String(), `"code":"auth"`) {
			t.Errorf("stderr = %s", stderr.String())
		}
	})
	t.Run("not found exit 3 (masks private-vs-missing)", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: `{"repository":{"pullRequest":null}}`}}})
		if code := run([]string{"1", "-R", "o/r"}, &stdout, &stderr, d); code != 3 {
			t.Fatalf("exit = %d, want 3", code)
		}
		if !strings.Contains(stderr.String(), `"code":"not_found_or_forbidden"`) {
			t.Errorf("stderr = %s", stderr.String())
		}
	})
	t.Run("no PR for branch exit 4", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: `{"repository":{"pullRequests":{"nodes":[]}}}`}}})
		if code := run([]string{"gone-branch", "-R", "o/r"}, &stdout, &stderr, d); code != 4 {
			t.Fatalf("exit = %d, want 4", code)
		}
		if !strings.Contains(stderr.String(), `"code":"no_pr_found"`) {
			t.Errorf("stderr = %s", stderr.String())
		}
	})
	t.Run("rate limited exit 4 with retry hint", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		d := testDeps(t, nil)
		d.client = func() (gh.Doer, error) {
			return nil, &gh.Error{Code: "rate_limited", Exit: 4, Message: "slow down", RetryAfter: 30}
		}
		if code := run([]string{"1", "-R", "o/r"}, &stdout, &stderr, d); code != 4 {
			t.Fatalf("exit = %d, want 4", code)
		}
		if !strings.Contains(stderr.String(), `"retry_after_s":30`) {
			t.Errorf("stderr = %s", stderr.String())
		}
	})
}

func TestRunVersionAndHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	d := testDeps(t, &fakeDoer{t: t})
	if code := run([]string{"--version"}, &stdout, &stderr, d); code != 0 {
		t.Fatalf("--version exit = %d", code)
	}
	if !strings.HasPrefix(stdout.String(), "prq ") {
		t.Errorf("version output = %q", stdout.String())
	}
	stdout.Reset()
	if code := run([]string{"-h"}, &stdout, &stderr, d); code != 0 {
		t.Fatalf("-h exit = %d", code)
	}
	if !strings.Contains(stdout.String(), "usage:") {
		t.Errorf("help output = %q", stdout.String())
	}
}

func TestParseSelectors(t *testing.T) {
	urls := []struct {
		raw    string
		owner  string
		number int
		ok     bool
	}{
		{"https://github.com/cli/cli/pull/13781", "cli", 13781, true},
		{"https://github.com/cli/cli/pull/13781/files", "cli", 13781, true},
		{"https://github.com/cli/cli/pull/13781#discussion_r1", "cli", 13781, true},
		{"https://github.com/cli/cli/pull/13781?diff=split", "cli", 13781, true},
		{"github.com/cli/cli/pull/2", "cli", 2, true},
		{"https://github.com/cli/cli/issues/1", "", 0, false},
		{"https://github.com/cli/cli", "", 0, false},
		{"https://github.com/cli/cli/pull/zero", "", 0, false},
	}
	for _, tc := range urls {
		owner, _, number, err := parsePRURL(tc.raw)
		if tc.ok && (err != nil || owner != tc.owner || number != tc.number) {
			t.Errorf("parsePRURL(%q) = (%s, %d, %v)", tc.raw, owner, number, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("parsePRURL(%q) succeeded, want error", tc.raw)
		}
	}

	repoNums := []struct {
		raw string
		ok  bool
	}{
		{"cli/cli#13781", true},
		{"o/r#1", true},
		{"o/r#0", false},
		{"o#1", false},
		{"o/r/x#1", false},
		{"plain-branch", false},
		{"feature#test", false},
	}
	for _, tc := range repoNums {
		_, _, _, ok := parseRepoNumber(tc.raw)
		if ok != tc.ok {
			t.Errorf("parseRepoNumber(%q) ok = %v, want %v", tc.raw, ok, tc.ok)
		}
	}
}

func TestRunMergedDegradedStaysExitZero(t *testing.T) {
	mergedBody := `{"repository":{"pullRequest":{
		"id":"PR_x","number":2,"state":"MERGED","mergeable":"UNKNOWN","mergeStateStatus":"UNKNOWN",
		"baseRefName":"main","headRefOid":"abc",
		"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
		"statusCheckRollup":null}}}`
	gqlErr := &api.GraphQLError{Errors: []api.GraphQLErrorItem{{
		Type: "FORBIDDEN", Path: []interface{}{"repository", "pullRequest", "reviewThreads"},
	}}}
	var stdout, stderr bytes.Buffer
	d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: mergedBody, err: gqlErr}}})
	if code := run([]string{"2", "-R", "o/r"}, &stdout, &stderr, d); code != 0 {
		t.Fatalf("exit = %d, want 0 (MERGED is final, degradation irrelevant)", code)
	}
	if !strings.Contains(stdout.String(), `"final":true`) {
		t.Errorf("stdout = %s", stdout.String())
	}
}

func TestParseOriginURL(t *testing.T) {
	cases := []struct {
		url   string
		owner string
		name  string
		ok    bool
	}{
		{"git@github.com:cli/cli.git", "cli", "cli", true},
		{"github.com.akira-toriyama:akira-toriyama/prq.git", "akira-toriyama", "prq", true},
		{"git@github.com.work:o/r.git", "o", "r", true},
		{"ssh://git@github.com/o/r.git", "o", "r", true},
		{"https://github.com/o/r", "o", "r", true},
		{"https://github.com/o/r.git", "o", "r", true},
		{"git@gitlab.com:o/r.git", "", "", false},
		{"gh-alias:o/r.git", "", "", false},
		{"github.community:o/r.git", "", "", false},
		{"git@github.com:broken", "", "", false},
	}
	for _, tc := range cases {
		host, owner, name, err := parseOriginURL(tc.url)
		if tc.ok && (err != nil || owner != tc.owner || name != tc.name || host != "github.com") {
			t.Errorf("parseOriginURL(%q) = (%s, %s, %s, %v)", tc.url, host, owner, name, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("parseOriginURL(%q) succeeded, want error", tc.url)
		}
	}
}

func TestRunMineTruncatedLineByteOrder(t *testing.T) {
	search := `{"search":{"issueCount":40,"nodes":[
		{"id":"PR_a","number":5,"repository":{"nameWithOwner":"o/x"},"state":"OPEN",
		 "mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","baseRefName":"main",
		 "reviewThreads":{"totalCount":0,"nodes":[]},"statusCheckRollup":null}]}}`
	var stdout, stderr bytes.Buffer
	d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: search}}})
	run([]string{"--mine", "--repos", "o/x"}, &stdout, &stderr, d)
	lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	last := lines[len(lines)-1]
	if last != `{"truncated":true,"total":40}` {
		t.Errorf("truncated line = %q, want normative key order", last)
	}
}

func TestRunReposWithOnlyEmptyEntriesIsUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	d := testDeps(t, &fakeDoer{t: t})
	if code := run([]string{"--mine", "--repos", ","}, &stdout, &stderr, d); code != 64 {
		t.Fatalf("exit = %d, want 64 (must not silently widen scope)", code)
	}
}

// A polling loop keeps going on exit 2 and stops on anything else (§4.3).
func TestRunExitTwoPollAgain(t *testing.T) {
	t.Run("queued PR", func(t *testing.T) {
		body := `{"repository":{"pullRequest":{
			"id":"PR_x","number":1,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED",
			"baseRefName":"main",
			"mergeQueueEntry":{"position":2,"state":"AWAITING_CHECKS","estimatedTimeToMerge":600},
			"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
			"statusCheckRollup":null}}}`
		var stdout, stderr bytes.Buffer
		d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: body}}})
		if code := run([]string{"1", "-R", "o/r"}, &stdout, &stderr, d); code != 2 {
			t.Fatalf("exit = %d, want 2 (queued → poll again); stderr: %s", code, stderr.String())
		}
		if !strings.Contains(stdout.String(), `"state":"QUEUED"`) {
			t.Errorf("stdout = %s", stdout.String())
		}
	})
	t.Run("exhausted UNKNOWN with --no-retry", func(t *testing.T) {
		body := `{"repository":{"pullRequest":{
			"id":"PR_x","number":1,"state":"OPEN","mergeable":"UNKNOWN","mergeStateStatus":"UNKNOWN",
			"baseRefName":"main",
			"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
			"statusCheckRollup":null}}}`
		var stdout, stderr bytes.Buffer
		d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: body}}})
		if code := run([]string{"1", "-R", "o/r", "--no-retry"}, &stdout, &stderr, d); code != 2 {
			t.Fatalf("exit = %d, want 2 (UNKNOWN → poll again); stderr: %s", code, stderr.String())
		}
		if !strings.Contains(stdout.String(), `"state":"UNKNOWN"`) {
			t.Errorf("stdout = %s", stdout.String())
		}
	})
	t.Run("running required check is PENDING", func(t *testing.T) {
		body := `{"repository":{"pullRequest":{
			"id":"PR_x","number":1,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED",
			"baseRefName":"main",
			"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
			"statusCheckRollup":{"state":"PENDING","contexts":{"totalCount":1,"pageInfo":{"hasNextPage":false},
				"nodes":[{"__typename":"CheckRun","name":"build","status":"IN_PROGRESS","isRequired":true}]}}}}}`
		var stdout, stderr bytes.Buffer
		d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: body}}})
		if code := run([]string{"1", "-R", "o/r"}, &stdout, &stderr, d); code != 2 {
			t.Fatalf("exit = %d, want 2 (pending → poll again); stderr: %s", code, stderr.String())
		}
		if !strings.Contains(stdout.String(), `"state":"PENDING"`) {
			t.Errorf("stdout = %s", stdout.String())
		}
	})
}

// GHES is out of scope (§4.4): prq answers as well as it can, but a green verdict
// there is not certified, so it must not exit 0.
func TestRunGHESDegradedSoftThree(t *testing.T) {
	resolve := `{"repository":{"pullRequests":{"nodes":[{"number":1,"isCrossRepository":false}]}}}`
	body := `{"repository":{"pullRequest":{
		"id":"PR_x","number":1,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN",
		"baseRefName":"main",
		"reviewThreads":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
		"statusCheckRollup":null}}}`
	d := testDeps(t, &fakeDoer{t: t, responses: []fakeResp{{body: resolve}, {body: body}}})
	d.currentRepo = func() (string, string, string, error) { return "ghe.example.com", "o", "r", nil }
	var stdout, stderr bytes.Buffer
	if code := run(nil, &stdout, &stderr, d); code != 3 {
		t.Fatalf("exit = %d, want 3 (GHES degraded green is not certifiable); stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"degraded":["ghes"]`) {
		t.Errorf("stdout should carry degraded ghes: %s", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("soft-3 keeps stderr empty: %s", stderr.String())
	}
}
