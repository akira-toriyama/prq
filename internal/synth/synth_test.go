package synth

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func open() Input {
	return Input{
		Repo:          "o/r",
		Number:        1,
		PRState:       "OPEN",
		Mergeable:     "MERGEABLE",
		MergeState:    "CLEAN",
		BaseRef:       "main",
		RequiredKnown: true,
		ThreadsKnown:  true,
	}
}

func reqFail(name string, runID int64) Context {
	return Context{Kind: "check", Name: name, Status: "COMPLETED", Conclusion: "FAILURE", Required: true, RunID: runID}
}

func TestDecisionTable(t *testing.T) {
	cases := []struct {
		name     string
		in       func() Input
		state    string
		blockers []string
		pending  []string
		nonBlock []string
	}{
		{name: "clean", in: open, state: StateClean},
		{
			name: "merged is terminal: stale UNKNOWN and draft ignored",
			in: func() Input {
				i := open()
				i.PRState = "MERGED"
				i.IsDraft = true
				i.Mergeable = "UNKNOWN"
				i.MergeState = "UNKNOWN"
				return i
			},
			state: StateMerged,
		},
		{
			name: "closed is terminal blocked, stale BLOCKED ignored",
			in: func() Input {
				i := open()
				i.PRState = "CLOSED"
				i.MergeState = "BLOCKED"
				return i
			},
			state:    StateClosed,
			blockers: []string{"closed: PR closed without merge"},
		},
		{
			name: "has_hooks is clean with a hooks note",
			in: func() Input {
				i := open()
				i.MergeState = "HAS_HOOKS"
				return i
			},
			state:    StateClean,
			nonBlock: []string{"hooks: pre-receive hooks run on merge"},
		},
		{
			name: "unstable: optional failures stay non-blocking",
			in: func() Input {
				i := open()
				i.MergeState = "UNSTABLE"
				i.Contexts = []Context{
					{Kind: "check", Name: "bench", Status: "COMPLETED", Conclusion: "FAILURE", RunID: 7},
					{Kind: "status", Name: "ci/opt", Conclusion: "PENDING"},
				}
				return i
			},
			state:    StateUnstable,
			nonBlock: []string{"check: 'bench' FAILING (optional) -> cifail --run 7 -R o/r", "1 optional checks pending"},
		},
		{
			name: "a draft with nothing else in the way is clean",
			in: func() Input {
				i := open()
				i.IsDraft = true
				return i
			},
			state: StateClean,
		},
		{
			name: "a draft still waits for its required checks",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.IsDraft = true
				i.RollupPresent = true
				i.RollupState = "PENDING"
				i.Contexts = []Context{{Kind: "check", Name: "ci", Status: "IN_PROGRESS", Required: true}}
				return i
			},
			state:   StatePending,
			pending: []string{"check: 'ci' RUNNING"},
		},
		{
			name: "a draft keeps its real blockers, and the mark is not one of them",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.IsDraft = true
				i.ReviewDecision = "REVIEW_REQUIRED"
				i.CodeOwnerWait = true
				return i
			},
			state:    StateBlocked,
			blockers: []string{"review: REVIEW_REQUIRED (codeowners)"},
		},
		{
			name: "failing required check emits the cifail handoff",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.Contexts = []Context{reqFail("lint", 987654)}
				return i
			},
			state:    StateBlocked,
			blockers: []string{"check: 'lint' FAILING -> cifail --run 987654 -R o/r"},
		},
		{
			name: "non-FAILURE conclusions are spelled out",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				c := reqFail("slow", 9)
				c.Conclusion = "TIMED_OUT"
				i.Contexts = []Context{c}
				return i
			},
			state:    StateBlocked,
			blockers: []string{"check: 'slow' TIMED_OUT -> cifail --run 9 -R o/r"},
		},
		{
			name: "ACTION_REQUIRED is not a cifail case",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				c := reqFail("deploy", 9)
				c.Conclusion = "ACTION_REQUIRED"
				i.Contexts = []Context{c}
				return i
			},
			state:    StateBlocked,
			blockers: []string{"check: 'deploy' ACTION_REQUIRED (needs manual approval)"},
		},
		{
			name: "STALE points at re-run, not cifail",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				c := reqFail("ci", 9)
				c.Conclusion = "STALE"
				i.Contexts = []Context{c}
				return i
			},
			state:    StateBlocked,
			blockers: []string{"check: 'ci' STALE -> re-run after push"},
		},
		{
			name: "failing required status context falls back to its URL",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.Contexts = []Context{{Kind: "status", Name: "ci/jenkins", Conclusion: "ERROR", Required: true, URL: "https://ci.example.com/42"}}
				return i
			},
			state:    StateBlocked,
			blockers: []string{"check: 'ci/jenkins' FAILING -> https://ci.example.com/42"},
		},
		{
			name: "running and expected required contexts are pending",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.Contexts = []Context{
					{Kind: "check", Name: "build", Status: "IN_PROGRESS", Required: true},
					{Kind: "status", Name: "ci/x", Conclusion: "EXPECTED", Required: true},
				}
				return i
			},
			state:   StatePending,
			pending: []string{"check: 'build' RUNNING", "check: 'ci/x' EXPECTED"},
		},
		{
			name: "more than three running required checks collapse",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				for _, n := range []string{"a", "b", "c", "d"} {
					i.Contexts = append(i.Contexts, Context{Kind: "check", Name: n, Status: "QUEUED", Required: true})
				}
				return i
			},
			state:   StatePending,
			pending: []string{"checks: 4 required running"},
		},
		{
			name: "residual blocked names the honest cause with thread hint",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.UnresolvedThreads = 2
				return i
			},
			state:    StateBlocked,
			blockers: []string{"blocked: cause not visible to this token (hidden protection rule, required deployment, or push restriction; 2 unresolved threads)"},
		},
		{
			name: "ready to enqueue: blocked + all green + queue enabled",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.ReviewDecision = "APPROVED"
				i.QueueEnabled = true
				return i
			},
			state:    StateClean,
			nonBlock: []string{"queue: ready to enqueue (merge queue enabled)"},
		},
		{
			name: "behind with count and update action",
			in: func() Input {
				i := open()
				i.MergeState = "BEHIND"
				i.BehindBy = 7
				i.CanUpdate = true
				return i
			},
			state:    StateBlocked,
			blockers: []string{"behind: 7 commits behind main -> gh pr update-branch 1 -R o/r"},
		},
		{
			name: "behind without a count degrades honestly",
			in: func() Input {
				i := open()
				i.MergeState = "BEHIND"
				i.BehindBy = -1
				return i
			},
			state:    StateBlocked,
			blockers: []string{"behind: out of date with main"},
		},
		{
			name: "dirty and conflicting dedupe into one blocker",
			in: func() Input {
				i := open()
				i.MergeState = "DIRTY"
				i.Mergeable = "CONFLICTING"
				return i
			},
			state:    StateBlocked,
			blockers: []string{"conflict: merge conflicts with main"},
		},
		{
			name: "unknown after retries is pending but hard blockers win",
			in: func() Input {
				i := open()
				i.MergeState = "UNKNOWN"
				i.Mergeable = "UNKNOWN"
				i.ReviewDecision = "CHANGES_REQUESTED"
				return i
			},
			state:    StateBlocked,
			blockers: []string{"review: CHANGES_REQUESTED"},
			pending:  []string{"mergeable: still computing (retry budget exhausted)"},
		},
		{
			name: "unknown with nothing else",
			in: func() Input {
				i := open()
				i.MergeState = "UNKNOWN"
				i.Mergeable = "UNKNOWN"
				return i
			},
			state:   StateUnknown,
			pending: []string{"mergeable: still computing (retry budget exhausted)"},
		},
		{
			name: "queue progressing is QUEUED and suppresses behind",
			in: func() Input {
				i := open()
				i.MergeState = "BEHIND"
				i.BehindBy = 3
				i.Queue = &Queue{Position: 2, State: "AWAITING_CHECKS", ETASec: 90}
				return i
			},
			state:   StateQueued,
			pending: []string{"queue: position 2 AWAITING_CHECKS (~2m)"},
		},
		{
			name: "queue unmergeable blocks",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.Queue = &Queue{Position: 1, State: "UNMERGEABLE", ETASec: -1}
				return i
			},
			state:    StateBlocked,
			blockers: []string{"queue: entry UNMERGEABLE (will be ejected)"},
		},
		{
			name: "threads block only under a conversation-resolution rule",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.UnresolvedThreads = 4
				i.ConvResolution = true
				return i
			},
			state:    StateBlocked,
			blockers: []string{"threads: 4 unresolved -> resolve via gh pr-review"},
		},
		{
			name: "missing required contexts fire only under BLOCKED",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.MissingRequired = []string{"present", "absent"}
				i.Contexts = []Context{{Kind: "status", Name: "present", Conclusion: "SUCCESS", Required: true}}
				return i
			},
			state:    StateBlocked,
			blockers: []string{"check: 'absent' MISSING (required, never reported)"},
		},
		{
			name: "a missing required context listed twice is one blocker",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.MissingRequired = []string{"b", "a", "b"}
				return i
			},
			state: StateBlocked,
			blockers: []string{
				"check: 'a' MISSING (required, never reported)",
				"check: 'b' MISSING (required, never reported)",
			},
		},
		{
			name: "a missing required context waits for an unfinished required check",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.MissingRequired = []string{"gate", "build", "gate"}
				i.Contexts = []Context{{Kind: "check", Name: "build", Status: "IN_PROGRESS", Required: true}}
				return i
			},
			state: StatePending,
			pending: []string{
				"check: 'build' RUNNING",
				"check: 'gate' NOT_REPORTED (required, other checks unfinished)",
			},
		},
		{
			name: "a missing required context waits for an unfinished optional check",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.MissingRequired = []string{"gate"}
				i.Contexts = []Context{{Kind: "status", Name: "matrix", Conclusion: "PENDING"}}
				return i
			},
			state:    StatePending,
			pending:  []string{"check: 'gate' NOT_REPORTED (required, other checks unfinished)"},
			nonBlock: []string{"1 optional checks pending"},
		},
		{
			name: "a red check blocks while a missing required context waits",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.MissingRequired = []string{"gate"}
				i.Contexts = []Context{reqFail("lint", 1), {Kind: "check", Name: "matrix", Status: "QUEUED"}}
				return i
			},
			state:    StateBlocked,
			blockers: []string{"check: 'lint' FAILING -> cifail --run 1 -R o/r"},
			pending:  []string{"check: 'gate' NOT_REPORTED (required, other checks unfinished)"},
			nonBlock: []string{"1 optional checks pending"},
		},
		{
			name: "a missing required context does not wait for a replaced run",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.MissingRequired = []string{"gate"}
				i.Contexts = []Context{
					{Kind: "check", Name: "build", Status: "IN_PROGRESS", RunID: 1, WorkflowID: 7, Event: "pull_request"},
					{Kind: "check", Name: "build", Status: "COMPLETED", Conclusion: "SUCCESS", RunID: 2, WorkflowID: 7, Event: "pull_request"},
				}
				return i
			},
			state:    StateBlocked,
			blockers: []string{"check: 'gate' MISSING (required, never reported)"},
		},
		{
			name: "missing required does not override a CLEAN verdict",
			in: func() Input {
				i := open()
				i.MissingRequired = []string{"stale-config"}
				return i
			},
			state: StateClean,
		},
		{
			name: "coarse pass over-blocks with the required? suffix",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.RequiredKnown = false
				i.Contexts = []Context{
					{Kind: "check", Name: "a", Status: "COMPLETED", Conclusion: "FAILURE", RunID: 5},
					{Kind: "check", Name: "b", Status: "IN_PROGRESS"},
				}
				return i
			},
			state:    StateBlocked,
			blockers: []string{"check: 'a' FAILING (required?) -> cifail --run 5 -R o/r"},
			pending:  []string{"check: 'b' RUNNING (required?)"},
		},
		{
			name: "neutral and skipped satisfy required checks",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.ReviewDecision = "REVIEW_REQUIRED"
				i.Contexts = []Context{
					{Kind: "check", Name: "n", Status: "COMPLETED", Conclusion: "NEUTRAL", Required: true},
					{Kind: "check", Name: "s", Status: "COMPLETED", Conclusion: "SKIPPED", Required: true},
				}
				return i
			},
			state:    StateBlocked,
			blockers: []string{"review: REVIEW_REQUIRED"},
		},
		{
			name: "duplicate context names count once",
			in: func() Input {
				i := open()
				i.MergeState = "BLOCKED"
				i.Contexts = []Context{reqFail("lint", 1), reqFail("lint", 2)}
				return i
			},
			state:    StateBlocked,
			blockers: []string{"check: 'lint' FAILING -> cifail --run 1 -R o/r"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := Synthesize(tc.in())
			if r.State != tc.state {
				t.Fatalf("state = %q, want %q (report %+v)", r.State, tc.state, r)
			}
			wantBlockers := tc.blockers
			if wantBlockers == nil {
				wantBlockers = []string{}
			}
			if !reflect.DeepEqual(r.Blockers, wantBlockers) {
				t.Errorf("blockers = %q, want %q", r.Blockers, wantBlockers)
			}
			if !reflect.DeepEqual(r.Pending, tc.pending) {
				t.Errorf("pending = %q, want %q", r.Pending, tc.pending)
			}
			if !reflect.DeepEqual(r.NonBlocking, tc.nonBlock) {
				t.Errorf("non_blocking = %q, want %q", r.NonBlocking, tc.nonBlock)
			}
		})
	}
}

func TestFieldPresence(t *testing.T) {
	t.Run("merge_state omitted when equal to state", func(t *testing.T) {
		i := open()
		i.MergeState = "BLOCKED"
		i.ReviewDecision = "CHANGES_REQUESTED"
		if r := Synthesize(i); r.MergeState != "" {
			t.Errorf("merge_state = %q, want omitted (equals state)", r.MergeState)
		}
	})
	t.Run("draft set on an open draft", func(t *testing.T) {
		i := open()
		i.IsDraft = true
		if r := Synthesize(i); !r.Draft {
			t.Error("draft = false on an open draft")
		}
	})
	t.Run("draft omitted once the PR is no longer open", func(t *testing.T) {
		i := open()
		i.PRState = "MERGED"
		i.IsDraft = true
		if r := Synthesize(i); r.Draft {
			t.Error("draft = true on a merged PR")
		}
	})
	t.Run("merge_state shown when the verdict diverges", func(t *testing.T) {
		i := open()
		i.MergeState = "HAS_HOOKS"
		if r := Synthesize(i); r.MergeState != "HAS_HOOKS" {
			t.Errorf("merge_state = %q, want HAS_HOOKS", r.MergeState)
		}
	})
	t.Run("mergeable omitted when MERGEABLE", func(t *testing.T) {
		if r := Synthesize(open()); r.Mergeable != "" {
			t.Errorf("mergeable = %q, want omitted", r.Mergeable)
		}
	})
	t.Run("ci NONE only when blocked without a rollup", func(t *testing.T) {
		i := open()
		i.MergeState = "BLOCKED"
		i.ReviewDecision = "CHANGES_REQUESTED"
		if r := Synthesize(i); r.CI != "NONE" {
			t.Errorf("ci = %q, want NONE", r.CI)
		}
		if r := Synthesize(open()); r.CI != "" {
			t.Errorf("ci = %q, want omitted on clean checkless PR", r.CI)
		}
	})
	t.Run("checks gauge counts", func(t *testing.T) {
		i := open()
		i.MergeState = "BLOCKED"
		i.Contexts = []Context{
			{Kind: "check", Name: "ok", Status: "COMPLETED", Conclusion: "SUCCESS", Required: true},
			reqFail("bad", 1),
			{Kind: "check", Name: "run", Status: "IN_PROGRESS", Required: true},
			{Kind: "check", Name: "optbad", Status: "COMPLETED", Conclusion: "FAILURE"},
			{Kind: "check", Name: "optrun", Status: "QUEUED"},
		}
		r := Synthesize(i)
		want := &Checks{ReqOK: 1, ReqFail: 1, ReqRun: 1, OptFail: 1, OptRun: 1}
		if !reflect.DeepEqual(r.Checks, want) {
			t.Errorf("checks = %+v, want %+v", r.Checks, want)
		}
	})
}

const headSHA = "0123456789abcdef0123456789abcdef01234567"

func gate(messages ...string) Context {
	c := reqFail("review-gate / gate", 42)
	for _, m := range messages {
		c.Annotations = append(c.Annotations, jobError(m))
	}
	return c
}

func jobError(message string) Annotation {
	return Annotation{Level: "FAILURE", Path: ".github", Message: message}
}

func blockedBy(contexts ...Context) Input {
	i := open()
	i.MergeState = "BLOCKED"
	i.Head = headSHA
	i.Contexts = contexts
	return i
}

func TestRedReviewGateSaysWhatToDo(t *testing.T) {
	const addLabel = "gh pr edit 237 --repo o/r --add-label reviewed"
	// The first four are the `reason=` texts of .github's scripts/review-gate.sh.
	// The last one stands for a gate that asks for an approval and not for a label.
	cases := map[string]string{
		"review-needed":        `312 changed lines exceed the threshold 10 and the label "reviewed" is absent — an agent other than the author reviews the diff, then runs: ` + addLabel,
		"no-record":            `the label "reviewed" is present, and no record says which commit was reviewed — the reviewer adds the label again: ` + addLabel,
		"reviewed-commit-gone": `the reviewed commit d8d1ca0 is not in the branch's history any more, so the lines changed since cannot be measured — review again, then run: ` + addLabel,
		"re-review":            `89 lines changed since the review at d8d1ca0, over the threshold 10 — an agent other than their author reviews them, then runs: ` + addLabel,
		"approval":             `312 changed lines exceed the threshold 10 and no approval covers them — an agent other than the author reviews the diff, then runs: review-mark 237`,
	}
	for verdict, reason := range cases {
		t.Run(verdict, func(t *testing.T) {
			r := Synthesize(blockedBy(gate("Process completed with exit code 1.", reason)))
			if want := []string{"check: 'review-gate / gate' says: " + reason}; !reflect.DeepEqual(r.Annotations, want) {
				t.Errorf("annotations = %q, want %q", r.Annotations, want)
			}
			if r.Head != headSHA {
				t.Errorf("head = %q, want %q", r.Head, headSHA)
			}
			if want := []string{"check: 'review-gate / gate' FAILING -> cifail --run 42 -R o/r"}; !reflect.DeepEqual(r.Blockers, want) {
				t.Errorf("blockers = %q, want %q", r.Blockers, want)
			}
		})
	}
}

func TestAnnotations(t *testing.T) {
	optional := func(name string, messages ...string) Context {
		c := gate(messages...)
		c.Name, c.Required = name, false
		return c
	}
	required := func(name string, messages ...string) Context {
		c := gate(messages...)
		c.Name = name
		return c
	}
	with := func(a Annotation) Context {
		c := gate()
		c.Annotations = []Annotation{a}
		return c
	}
	green := gate("left over")
	green.Conclusion = "SUCCESS"
	running := gate("left over")
	running.Status, running.Conclusion = "IN_PROGRESS", ""

	cases := []struct {
		name     string
		contexts []Context
		want     []string
	}{
		{"an optional red check speaks too", []Context{optional("lint", "ruff failed (exit 1)")},
			[]string{"check: 'lint' says: ruff failed (exit 1)"}},
		{"required checks first, then by name", []Context{optional("a", "1"), required("z", "2"), optional("B", "3"), required("c", "4", "5")},
			[]string{"check: 'c' says: 4", "check: 'c' says: 5", "check: 'z' says: 2", "check: 'B' says: 3", "check: 'a' says: 1"}},
		{"a finding on a file is left to cifail", []Context{with(Annotation{Level: "FAILURE", Path: "docs/design.md", Message: "m"})}, nil},
		{"a finding on a file under .github too", []Context{with(Annotation{Level: "FAILURE", Path: ".github/workflows/ci.yml", Message: "m"})}, nil},
		{"the runner's exit-code line gives no reason", []Context{gate("Process completed with exit code 127.", "Process completed with exit code -1.")}, nil},
		{"a message that only quotes the exit-code line stays", []Context{gate("make: Process completed with exit code 2.")},
			[]string{"check: 'review-gate / gate' says: make: Process completed with exit code 2."}},
		{"a warning is not why the check is red", []Context{with(Annotation{Level: "WARNING", Path: ".github", Message: "m"})}, nil},
		{"a green check", []Context{green}, nil},
		{"a running check", []Context{running}, nil},
		{"an empty message", []Context{gate(" \n")}, nil},
		{"line breaks and runs of spaces fold into one space", []Context{gate("a\r\n\n  b\tc -> d")},
			[]string{"check: 'review-gate / gate' says: a b c -> d"}},
		{"400 characters are whole", []Context{gate(strings.Repeat("字", 400))},
			[]string{"check: 'review-gate / gate' says: " + strings.Repeat("字", 400)}},
		{"401 are cut to 400, ellipsis included", []Context{gate(strings.Repeat("字", 401))},
			[]string{"check: 'review-gate / gate' says: " + strings.Repeat("字", 399) + "…"}},
		{"five are shown, and the rest counted", []Context{gate("1", "2", "3", "4"), optional("lint", "5", "6", "7")},
			[]string{"check: 'review-gate / gate' says: 1", "check: 'review-gate / gate' says: 2",
				"check: 'review-gate / gate' says: 3", "check: 'review-gate / gate' says: 4",
				"check: 'lint' says: 5", "+2 more"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Synthesize(blockedBy(tc.contexts...)).Annotations; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("annotations = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSummarizeDropsHeadAndAnnotations(t *testing.T) {
	s := Summarize(blockedBy(gate("reason")))
	if s.Head != "" || s.Annotations != nil {
		t.Errorf("head = %q, annotations = %q, want neither in a --mine row", s.Head, s.Annotations)
	}
}

func TestCaps(t *testing.T) {
	i := open()
	i.MergeState = "BLOCKED"
	for n := 0; n < 12; n++ {
		i.Contexts = append(i.Contexts, reqFail("c-"+strings.Repeat("x", n+1), int64(n+1)))
	}
	r := Synthesize(i)
	if len(r.Blockers) != capBlockers+1 {
		t.Fatalf("blockers = %d entries, want %d + summary", len(r.Blockers), capBlockers)
	}
	if got := r.Blockers[capBlockers]; got != "+4 more" {
		t.Errorf("summary = %q, want +4 more", got)
	}

	s := Summarize(i)
	if len(s.Blockers) != capMineList+1 {
		t.Fatalf("summary blockers = %d entries, want %d + summary", len(s.Blockers), capMineList)
	}
	if got := s.Blockers[capMineList]; got != "+9 more" {
		t.Errorf("mine summary = %q, want +9 more (12 real - 3 shown)", got)
	}
}

func TestFingerprint(t *testing.T) {
	base := Synthesize(open())

	same := func(t *testing.T, mut func(*Input), why string) {
		t.Helper()
		i := open()
		mut(&i)
		if got := Synthesize(i); got.FP != base.FP {
			t.Errorf("fp changed: %s", why)
		}
	}
	diff := func(t *testing.T, mut func(*Input), why string) {
		t.Helper()
		i := open()
		mut(&i)
		if got := Synthesize(i); got.FP == base.FP {
			t.Errorf("fp did not change: %s", why)
		}
	}

	t.Run("stable across identical input", func(t *testing.T) {
		same(t, func(*Input) {}, "identical input")
	})
	t.Run("push with identical verdict does not wake the loop", func(t *testing.T) {
		same(t, func(i *Input) { i.Head = headSHA }, "only the head commit moved")
	})
	t.Run("a check's annotations do not wake the loop", func(t *testing.T) {
		if Synthesize(blockedBy(gate("89 lines"))).FP != Synthesize(blockedBy(gate("90 lines"))).FP {
			t.Error("fp changed when only the annotation moved")
		}
	})
	t.Run("optional check churn does not wake the loop", func(t *testing.T) {
		same(t, func(i *Input) {
			i.MergeState = "UNSTABLE"
			i.Contexts = []Context{{Kind: "check", Name: "bench", Status: "COMPLETED", Conclusion: "FAILURE"}}
		}, "optional failure flipped CLEAN to UNSTABLE")
	})
	t.Run("blocker changes wake the loop", func(t *testing.T) {
		diff(t, func(i *Input) { i.ReviewDecision = "CHANGES_REQUESTED" }, "review blocker appeared")
	})
	t.Run("the draft mark wakes the loop", func(t *testing.T) {
		diff(t, func(i *Input) { i.IsDraft = true }, "marked as draft")
	})
	t.Run("behind count churn does not wake the loop", func(t *testing.T) {
		i1 := open()
		i1.MergeState = "BEHIND"
		i1.BehindBy = 3
		i2 := open()
		i2.MergeState = "BEHIND"
		i2.BehindBy = 7
		if Synthesize(i1).FP != Synthesize(i2).FP {
			t.Error("fp changed when only the behind count moved")
		}
	})
	t.Run("queue position churn does not wake the loop", func(t *testing.T) {
		i1 := open()
		i1.Queue = &Queue{Position: 5, State: "QUEUED", ETASec: 600}
		i2 := open()
		i2.Queue = &Queue{Position: 1, State: "QUEUED", ETASec: 30}
		if Synthesize(i1).FP != Synthesize(i2).FP {
			t.Error("fp changed on queue position/ETA drift")
		}
	})
	t.Run("run id changes wake the loop", func(t *testing.T) {
		i1 := open()
		i1.MergeState = "BLOCKED"
		i1.Contexts = []Context{reqFail("lint", 1)}
		i2 := open()
		i2.MergeState = "BLOCKED"
		i2.Contexts = []Context{reqFail("lint", 2)}
		if Synthesize(i1).FP == Synthesize(i2).FP {
			t.Error("fp identical across a re-run of the failing check")
		}
	})
	t.Run("context order permutation is invariant", func(t *testing.T) {
		i1 := open()
		i1.MergeState = "BLOCKED"
		i1.Contexts = []Context{reqFail("a", 1), reqFail("b", 2)}
		i2 := open()
		i2.MergeState = "BLOCKED"
		i2.Contexts = []Context{reqFail("b", 2), reqFail("a", 1)}
		if Synthesize(i1).FP != Synthesize(i2).FP {
			t.Error("fp depends on context order")
		}
	})
	t.Run("thread count changes wake the loop", func(t *testing.T) {
		diff(t, func(i *Input) { i.UnresolvedThreads = 1 }, "unresolved thread appeared")
	})
	t.Run("degradation changes wake the loop", func(t *testing.T) {
		diff(t, func(i *Input) { i.Degraded = []string{"threads"} }, "degraded set changed")
	})
	t.Run("summarize keeps the single-mode fp", func(t *testing.T) {
		i := open()
		i.MergeState = "BLOCKED"
		i.IsDraft = true
		if Synthesize(i).FP != Summarize(i).FP {
			t.Error("fp diverges between modes")
		}
	})
}

func TestReviewFixes(t *testing.T) {
	t.Run("worst occurrence wins the same-name dedup", func(t *testing.T) {
		i := open()
		i.MergeState = "BLOCKED"
		i.Contexts = []Context{
			{Kind: "check", Name: "lint", Status: "COMPLETED", Conclusion: "SUCCESS", Required: true},
			reqFail("lint", 7), // a green duplicate must not shadow this
		}
		r := Synthesize(i)
		want := []string{"check: 'lint' FAILING -> cifail --run 7 -R o/r"}
		if !reflect.DeepEqual(r.Blockers, want) {
			t.Errorf("blockers = %q, want %q", r.Blockers, want)
		}
		if r.Checks == nil || r.Checks.ReqFail != 1 || r.Checks.ReqOK != 0 {
			t.Errorf("checks = %+v, want req_fail:1 only", r.Checks)
		}
	})
	t.Run("optional ACTION_REQUIRED and STALE keep the optional marker", func(t *testing.T) {
		i := open()
		i.MergeState = "UNSTABLE"
		i.Contexts = []Context{
			{Kind: "check", Name: "a", Status: "COMPLETED", Conclusion: "ACTION_REQUIRED"},
			{Kind: "check", Name: "s", Status: "COMPLETED", Conclusion: "STALE"},
		}
		r := Synthesize(i)
		want := []string{
			"check: 'a' ACTION_REQUIRED (optional) (needs manual approval)",
			"check: 's' STALE (optional) -> re-run after push",
		}
		if !reflect.DeepEqual(r.NonBlocking, want) {
			t.Errorf("non_blocking = %q, want %q", r.NonBlocking, want)
		}
	})
	t.Run("fp sees through the running-checks collapse", func(t *testing.T) {
		mk := func(names ...string) Input {
			i := open()
			i.MergeState = "BLOCKED"
			for _, n := range names {
				i.Contexts = append(i.Contexts, Context{Kind: "check", Name: n, Status: "QUEUED", Required: true})
			}
			return i
		}
		r1 := Synthesize(mk("a", "b", "c", "d"))
		r2 := Synthesize(mk("a", "b", "c", "e")) // same count, one swapped
		if len(r1.Pending) != 1 || r1.Pending[0] != "checks: 4 required running" {
			t.Fatalf("display not collapsed: %q", r1.Pending)
		}
		if r1.FP == r2.FP {
			t.Error("fp identical although the running set changed under the collapse")
		}
		if r1.FP != Synthesize(mk("d", "c", "b", "a")).FP {
			t.Error("fp depends on running-check order")
		}
	})
	t.Run("a missing required check that starts does not wake a loop", func(t *testing.T) {
		i := open()
		i.MergeState = "BLOCKED"
		i.MissingRequired = []string{"gate"}
		i.Contexts = []Context{{Kind: "check", Name: "matrix", Status: "IN_PROGRESS"}}
		absent := Synthesize(i)
		i.Contexts = []Context{
			{Kind: "check", Name: "matrix", Status: "COMPLETED", Conclusion: "SUCCESS"},
			{Kind: "check", Name: "gate", Status: "QUEUED", Required: true},
		}
		if started := Synthesize(i); absent.FP != started.FP {
			t.Errorf("fp changed between %q and %q", absent.Pending, started.Pending)
		}
	})
	t.Run("missing-required fires when merge state is unavailable", func(t *testing.T) {
		i := open()
		i.MergeState = ""
		i.Mergeable = ""
		i.MissingRequired = []string{"ci/x"}
		r := Synthesize(i)
		want := []string{"check: 'ci/x' MISSING (required, never reported)"}
		if !reflect.DeepEqual(r.Blockers, want) {
			t.Errorf("blockers = %q, want %q", r.Blockers, want)
		}
	})
}

func TestOnlyTheNewestRunCounts(t *testing.T) {
	const workflow, otherWorkflow = 7, 8
	probe := func(runID, workflowID int64, event, conclusion string) Context {
		c := Context{Kind: "check", Name: "probe", Status: "COMPLETED", Conclusion: conclusion,
			RunID: runID, WorkflowID: workflowID, Event: event}
		if conclusion == "" {
			c.Status = "IN_PROGRESS"
		}
		if conclusion == "FAILURE" {
			c.Annotations = []Annotation{jobError("no")}
		}
		return c
	}
	red := probe(1, workflow, "pull_request", "FAILURE")
	other := probe(2, workflow, "pull_request", "SUCCESS")
	other.Name = "other"

	// red is the older run in every case; the word is how prq reads the pair.
	cases := map[string]struct {
		second Context
		want   string // "red <run id>" | "green" | "running"
	}{
		"a newer green run replaces it":              {probe(2, workflow, "pull_request", "SUCCESS"), "green"},
		"a newer run that skipped it replaces it":    {probe(2, workflow, "pull_request", "SKIPPED"), "green"},
		"a newer run that still runs replaces it":    {probe(2, workflow, "pull_request", ""), "running"},
		"a newer red run is the one shown":           {probe(2, workflow, "pull_request", "FAILURE"), "red 2"},
		"the run of another event does not":          {probe(2, workflow, "push", "SUCCESS"), "red 1"},
		"the run of another workflow does not":       {probe(2, otherWorkflow, "pull_request", "SUCCESS"), "red 1"},
		"a green check of the same run does not":     {probe(1, workflow, "pull_request", "SUCCESS"), "red 1"},
		"a check that no workflow started does not":  {probe(0, 0, "", "SUCCESS"), "red 1"},
		"a newer run without that check replaces it": {other, "green"},
	}
	for name, tc := range cases {
		for _, required := range []bool{true, false} {
			for _, newestFirst := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/required=%v/newestFirst=%v", name, required, newestFirst), func(t *testing.T) {
					contexts := []Context{red, tc.second}
					if newestFirst {
						contexts = []Context{tc.second, red}
					}
					for i := range contexts {
						contexts[i].Required = required
					}
					in := open()
					in.Contexts = contexts
					r := Synthesize(in)

					failures, suffix := r.Blockers, ""
					if !required {
						failures, suffix = r.NonBlocking, " (optional)"
					}
					var runID int64
					if _, err := fmt.Sscanf(tc.want, "red %d", &runID); err == nil {
						want := []string{fmt.Sprintf("check: 'probe' FAILING%s -> cifail --run %d -R o/r", suffix, runID)}
						if !reflect.DeepEqual(failures, want) || len(r.Annotations) != 1 {
							t.Errorf("failures = %q, annotations = %q, want %q and one annotation", failures, r.Annotations, want)
						}
						return
					}
					if out := fmt.Sprint(r.Blockers, r.NonBlocking, r.Annotations); strings.Contains(out, "FAILING") || strings.Contains(out, "says") {
						t.Errorf("the replaced run is still shown: %s", out)
					}
					waits := r.Checks != nil && r.Checks.ReqRun+r.Checks.OptRun == 1
					if waits != (tc.want == "running") {
						t.Errorf("checks = %+v, want %s", r.Checks, tc.want)
					}
				})
			}
		}
	}
}

func TestCINoteOnlyWhereReplacedRunsAreAllThatIsRed(t *testing.T) {
	check := func(runID int64, conclusion string) Context {
		c := Context{Kind: "check", Name: "verdict", Status: "COMPLETED", Conclusion: conclusion,
			RunID: runID, WorkflowID: 7, Event: "pull_request"}
		if conclusion == "" {
			c.Status = "IN_PROGRESS"
		}
		return c
	}
	replaced := check(1, "CANCELLED")
	otherRed := Context{Kind: "status", Name: "bench", Conclusion: "FAILURE"}
	cases := map[string]struct {
		rollup   string
		contexts []Context
		degraded string
		want     string
	}{
		"the newest run is green":          {"FAILURE", []Context{replaced, check(2, "SUCCESS")}, "", replacedRunsNote},
		"the newest run is unfinished":     {"FAILURE", []Context{replaced, check(2, "")}, "", replacedRunsNote},
		"the newest run is red too":        {"FAILURE", []Context{replaced, check(2, "FAILURE")}, "", ""},
		"another check is red":             {"FAILURE", []Context{replaced, check(2, "SUCCESS"), otherRed}, "", ""},
		"the replaced run was green":       {"FAILURE", []Context{check(1, "SUCCESS"), check(2, "SUCCESS")}, "", ""},
		"ci is not red":                    {"PENDING", []Context{replaced, check(2, "")}, "", ""},
		"part of the checks was not read":  {"FAILURE", []Context{replaced, check(2, "SUCCESS")}, "checks_truncated", ""},
		"the checks could not all be read": {"FAILURE", []Context{replaced, check(2, "SUCCESS")}, "checks", ""},
		"required-ness was not read":       {"FAILURE", []Context{replaced, check(2, "SUCCESS")}, "required", ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			in := open()
			in.RollupPresent, in.RollupState, in.Contexts = true, tc.rollup, tc.contexts
			in.RequiredKnown = tc.degraded != "required"
			if tc.degraded != "" {
				in.Degraded = []string{tc.degraded}
			}
			for mode, r := range map[string]Report{"single": Synthesize(in), "mine": Summarize(in)} {
				if r.CI != tc.rollup || r.CINote != tc.want {
					t.Errorf("%s: ci = %q, ci_note = %q, want %q and %q", mode, r.CI, r.CINote, tc.rollup, tc.want)
				}
			}
		})
	}
}

func TestARequiredCheckTheNewestRunLacksIsMissing(t *testing.T) {
	in := blockedBy(
		Context{Kind: "check", Name: "gate", Status: "COMPLETED", Conclusion: "SUCCESS", Required: true, RunID: 1, WorkflowID: 7, Event: "pull_request"},
		Context{Kind: "check", Name: "other", Status: "COMPLETED", Conclusion: "SUCCESS", RunID: 2, WorkflowID: 7, Event: "pull_request"})
	in.MissingRequired = []string{"gate"}
	want := []string{"check: 'gate' MISSING (required, never reported)"}
	if got := Synthesize(in).Blockers; !reflect.DeepEqual(got, want) {
		t.Errorf("blockers = %q, want %q", got, want)
	}
}

func TestLineAndListCaps(t *testing.T) {
	t.Run("over-long action is dropped whole", func(t *testing.T) {
		i := open()
		i.MergeState = "BLOCKED"
		i.Contexts = []Context{{Kind: "status", Name: "ci/x", Conclusion: "ERROR", Required: true,
			URL: "https://ci.example.com/" + strings.Repeat("x", 150)}}
		r := Synthesize(i)
		if len(r.Blockers) != 1 || r.Blockers[0] != "check: 'ci/x' FAILING" {
			t.Errorf("blockers = %q, want bare form without the un-pasteable URL", r.Blockers)
		}
	})
	t.Run("giant check names are truncated to the line cap", func(t *testing.T) {
		i := open()
		i.MergeState = "BLOCKED"
		i.Contexts = []Context{{Kind: "status", Name: strings.Repeat("n", 300), Conclusion: "ERROR", Required: true}}
		r := Synthesize(i)
		if got := len([]rune(r.Blockers[0])); got > 140 {
			t.Errorf("blocker length = %d runes, cap 140", got)
		}
	})
	t.Run("fixed residual vocabulary survives the cap", func(t *testing.T) {
		i := open()
		i.MergeState = "BLOCKED"
		i.UnresolvedThreads = 12
		r := Synthesize(i)
		if !strings.HasSuffix(r.Blockers[0], "12 unresolved threads)") {
			t.Errorf("residual line truncated: %q", r.Blockers[0])
		}
	})
	t.Run("non_blocking is recapped at 5 overall", func(t *testing.T) {
		i := open()
		i.MergeState = "HAS_HOOKS"
		for n := 0; n < 8; n++ {
			i.Contexts = append(i.Contexts, Context{Kind: "check", Name: fmt.Sprintf("opt%d", n),
				Status: "COMPLETED", Conclusion: "FAILURE"})
		}
		i.Contexts = append(i.Contexts,
			Context{Kind: "check", Name: "p1", Status: "QUEUED"},
			Context{Kind: "check", Name: "p2", Status: "QUEUED"})
		r := Synthesize(i)
		if len(r.NonBlocking) != capNonBlocking+1 {
			t.Fatalf("non_blocking = %d entries (%q), want %d + summary", len(r.NonBlocking), r.NonBlocking, capNonBlocking)
		}
		last := r.NonBlocking[len(r.NonBlocking)-1]
		if !strings.HasPrefix(last, "+") || !strings.HasSuffix(last, " more") {
			t.Errorf("summary line = %q", last)
		}
	})
	t.Run("non_blocking overflow count is accurate (single cap)", func(t *testing.T) {
		// 7 optional failing checks, nothing else: the fold line must report
		// the true hidden count (2), not an undercount from a second capping
		// pass over a summary line it could not parse.
		i := open()
		i.MergeState = "UNSTABLE"
		for n := 0; n < 7; n++ {
			i.Contexts = append(i.Contexts, Context{Kind: "check", Name: fmt.Sprintf("opt%d", n),
				Status: "COMPLETED", Conclusion: "FAILURE"})
		}
		r := Synthesize(i)
		if len(r.NonBlocking) != capNonBlocking+1 {
			t.Fatalf("non_blocking = %d entries (%q), want %d + summary", len(r.NonBlocking), r.NonBlocking, capNonBlocking)
		}
		if got := r.NonBlocking[capNonBlocking]; got != "+2 more" {
			t.Errorf("fold line = %q, want %q (7 fails - 5 shown)", got, "+2 more")
		}
	})
}

func TestQueueOutput(t *testing.T) {
	t.Run("ready to enqueue emits queue.required and CLEAN", func(t *testing.T) {
		i := open()
		i.MergeState = "BLOCKED"
		i.ReviewDecision = "APPROVED"
		i.QueueEnabled = true
		r := Synthesize(i)
		if r.Queue == nil || !r.Queue.Required || r.Queue.Position != 0 || r.Queue.State != "" || r.Queue.ETASec != 0 {
			t.Errorf("queue = %+v, want {required:true} only", r.Queue)
		}
		if r.State != StateClean {
			t.Errorf("state = %q, want CLEAN", r.State)
		}
	})
	t.Run("progressing queue emits position+state+eta", func(t *testing.T) {
		i := open()
		i.Queue = &Queue{Position: 3, State: "AWAITING_CHECKS", ETASec: 840}
		r := Synthesize(i)
		if r.Queue == nil || r.Queue.Position != 3 || r.Queue.State != "AWAITING_CHECKS" || r.Queue.ETASec != 840 {
			t.Errorf("queue = %+v, want {3, AWAITING_CHECKS, 840}", r.Queue)
		}
		if r.Queue.Required {
			t.Error("a progressing queue must not set required")
		}
		if r.State != StateQueued {
			t.Errorf("state = %q, want QUEUED", r.State)
		}
	})
	t.Run("null eta omits eta_s", func(t *testing.T) {
		i := open()
		i.Queue = &Queue{Position: 1, State: "QUEUED", ETASec: -1}
		if r := Synthesize(i); r.Queue == nil || r.Queue.ETASec != 0 {
			t.Errorf("queue eta = %+v, want omitted on null", r.Queue)
		}
	})
	t.Run("summarize drops queue eta but keeps position/state", func(t *testing.T) {
		i := open()
		i.Queue = &Queue{Position: 3, State: "AWAITING_CHECKS", ETASec: 840}
		s := Summarize(i)
		if s.Queue == nil || s.Queue.ETASec != 0 {
			t.Errorf("mine queue = %+v, want eta dropped", s.Queue)
		}
		if s.Queue.Position != 3 || s.Queue.State != "AWAITING_CHECKS" {
			t.Errorf("mine queue lost position/state: %+v", s.Queue)
		}
	})
}

func TestFailedLineFallbacks(t *testing.T) {
	t.Run("app check with null workflowRun falls back to detailsUrl", func(t *testing.T) {
		i := open()
		i.MergeState = "BLOCKED"
		i.Contexts = []Context{{Kind: "check", Name: "CodeQL", Status: "COMPLETED",
			Conclusion: "FAILURE", Required: true, RunID: 0,
			URL: "https://github.com/o/r/security/code-scanning"}}
		r := Synthesize(i)
		want := []string{"check: 'CodeQL' FAILING -> https://github.com/o/r/security/code-scanning"}
		if !reflect.DeepEqual(r.Blockers, want) {
			t.Errorf("blockers = %q, want %q", r.Blockers, want)
		}
	})
	t.Run("failing check with neither run id nor url is bare", func(t *testing.T) {
		i := open()
		i.MergeState = "BLOCKED"
		i.Contexts = []Context{{Kind: "check", Name: "x", Status: "COMPLETED",
			Conclusion: "FAILURE", Required: true}}
		r := Synthesize(i)
		want := []string{"check: 'x' FAILING"}
		if !reflect.DeepEqual(r.Blockers, want) {
			t.Errorf("blockers = %q, want %q", r.Blockers, want)
		}
	})
}

func TestCountOnlyThreads(t *testing.T) {
	// Unresolved threads without a conversation-resolution rule surface only as
	// the unresolved_threads field — no blocker (§2.2).
	i := open()
	i.UnresolvedThreads = 3
	i.ConvResolution = false
	r := Synthesize(i)
	if len(r.Blockers) != 0 {
		t.Errorf("blockers = %q, want none (count-only)", r.Blockers)
	}
	if r.UnresolvedThreads != 3 {
		t.Errorf("unresolved_threads = %d, want 3", r.UnresolvedThreads)
	}
	if r.State != StateClean {
		t.Errorf("state = %q, want CLEAN", r.State)
	}
}
