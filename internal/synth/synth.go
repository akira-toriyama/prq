// Package synth turns the raw facts of a pull request into an actionable
// verdict: what, if anything, is preventing the merge.
//
// The package is pure — stdlib only, no I/O. fetch feeds it an Input; the
// Report it returns is the CLI's entire product. The decision tables live in
// docs/design.md §2; the string vocabulary in §1.3; keep them in sync.
package synth

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// States (the prq verdict enum, §2.1). Exit mapping lives in cmd/prq.
const (
	StateClean    = "CLEAN"
	StateUnstable = "UNSTABLE"
	StatePending  = "PENDING"
	StateBlocked  = "BLOCKED"
	StateQueued   = "QUEUED"
	StateMerged   = "MERGED"
	StateClosed   = "CLOSED"
	StateUnknown  = "UNKNOWN"
)

// Display caps (§1.1/§1.2). Fingerprints hash the uncapped sets, so the fp is
// identical across single and --mine modes.
const (
	capBlockers     = 8
	capPending      = 8
	capNonBlocking  = 5
	capAnnotations  = 5
	capMineList     = 3
	collapseRunning = 3 // >3 required running checks collapse into one line
	// maxActionRunes enforces §1.3 (action ≤120 chars); a longer action —
	// typically a giant targetUrl — is dropped rather than truncated into
	// something un-pasteable. maxLineRunes bounds the whole entry for the
	// §1.5 byte ceiling; it is wider than the action cap because the fixed
	// §1.3 vocabulary itself runs up to ~130 runes (the residual-blocked
	// line with its thread hint).
	maxActionRunes = 120
	maxLineRunes   = 140
	// maxMessageRunes bounds an annotation's message, which is another
	// program's prose and so has no action to protect: it is truncated.
	maxMessageRunes = 400
)

type Queue struct {
	Position int
	State    string // MergeQueueEntryState
	ETASec   int    // estimatedTimeToMerge seconds; -1 = null
}

type Context struct {
	Kind       string // "check" (CheckRun) | "status" (StatusContext)
	Name       string
	Status     string // CheckStatusState (checks only)
	Conclusion string // CheckConclusionState (checks) or StatusState (statuses)
	Required   bool
	RunID      int64  // Actions workflow run id for the cifail handoff (0 = none)
	URL        string // detailsUrl / targetUrl
	// WorkflowID and Event say what started the run (0 and "" = no run); see current.
	WorkflowID int64
	Event      string
	// Annotations is what the check attached to itself (checks only).
	Annotations []Annotation
}

type Annotation struct {
	Level   string // CheckAnnotationLevel: FAILURE | WARNING | NOTICE
	Path    string // the annotated file, or jobPath
	Message string
}

// Input holds no GraphQL types, so the decision tables can be tested on plain
// values.
type Input struct {
	Repo           string // owner/name
	Number         int
	PRState        string // OPEN | CLOSED | MERGED
	IsDraft        bool
	Head           string // SHA of the head commit; "" when not fetched (--mine)
	Mergeable      string // MERGEABLE | CONFLICTING | UNKNOWN | ""
	MergeState     string // MergeStateStatus | ""
	ReviewDecision string // "" = no review requirement
	CodeOwnerWait  bool   // a review request with asCodeOwner=true is pending
	BaseRef        string
	BehindBy       int // commits behind base; -1 = unobtainable
	CanUpdate      bool
	QueueEnabled   bool
	Queue          *Queue
	RollupPresent  bool
	RollupState    string
	Contexts       []Context
	// RequiredKnown is false when required-ness was not fetched (coarse
	// multi pass) or errored; synthesis then over-blocks rather than
	// false-greens (§2.4).
	RequiredKnown bool
	// MissingRequired lists the contexts that the base branch requires, by branch
	// protection (BPR) or by a ruleset. It can name one twice, and contexts that did
	// report: decompose filters it.
	MissingRequired []string
	// ConvResolution is BPR requiresConversationResolution (false when BPR
	// is unreadable — the normal non-admin case).
	ConvResolution    bool
	UnresolvedThreads int
	ThreadsKnown      bool
	Degraded          []string // design §1.1 `degraded` vocabulary
}

// Checks is the check-count gauge (§1.1 `checks`, single-PR only).
type Checks struct {
	ReqOK   int `json:"req_ok,omitempty"`
	ReqFail int `json:"req_fail,omitempty"`
	ReqRun  int `json:"req_run,omitempty"`
	OptFail int `json:"opt_fail,omitempty"`
	OptRun  int `json:"opt_run,omitempty"`
}

// QueueOut is the wire form of the queue field (§1.1).
type QueueOut struct {
	Position int    `json:"position,omitempty"`
	State    string `json:"state,omitempty"`
	ETASec   int    `json:"eta_s,omitempty"`
	Required bool   `json:"required,omitempty"`
}

// Report is the output document. Struct order IS the wire order (§1.1).
type Report struct {
	PR                string    `json:"pr"`
	State             string    `json:"state"`
	Draft             bool      `json:"draft,omitempty"`
	Head              string    `json:"head,omitempty"`
	FP                string    `json:"fp"`
	Blockers          []string  `json:"blockers"`
	Pending           []string  `json:"pending,omitempty"`
	NonBlocking       []string  `json:"non_blocking,omitempty"`
	Annotations       []string  `json:"annotations,omitempty"`
	Checks            *Checks   `json:"checks,omitempty"`
	UnresolvedThreads int       `json:"unresolved_threads,omitempty"`
	BehindBy          int       `json:"behind_by,omitempty"`
	CI                string    `json:"ci,omitempty"`
	CINote            string    `json:"ci_note,omitempty"`
	Review            string    `json:"review,omitempty"`
	Mergeable         string    `json:"mergeable,omitempty"`
	MergeState        string    `json:"merge_state,omitempty"`
	Queue             *QueueOut `json:"queue,omitempty"`
	Degraded          []string  `json:"degraded,omitempty"`
	Final             bool      `json:"final,omitempty"`
}

type entry struct {
	prec    int    // topic precedence (§1.3)
	key     string // secondary sort key (check name, bytewise)
	text    string
	running bool // a required CheckRun still executing — collapsible (§1.3)
}

const (
	precClosed = iota
	precReview
	precCheck
	precConflict
	precBehind
	precThreads
	precQueue
	precBlocked
)

func Synthesize(in Input) Report {
	r := Report{
		PR:       fmt.Sprintf("%s#%d", in.Repo, in.Number),
		Head:     in.Head,
		Blockers: []string{},
		Review:   in.ReviewDecision,
		Degraded: sortedCopy(in.Degraded),
	}
	// The draft mark is the author's own to lift, so it is a field and never
	// a blocker (§2.2): the verdict says what stands between the PR and its
	// merge once it is marked ready. GitHub's merge state leaves the mark out
	// too, so nothing below has to discount it.
	r.Draft = in.IsDraft && in.PRState == "OPEN"
	if in.Mergeable != "MERGEABLE" {
		r.Mergeable = in.Mergeable
	}
	if in.UnresolvedThreads > 0 && in.ThreadsKnown {
		r.UnresolvedThreads = in.UnresolvedThreads
	}
	if in.BehindBy > 0 {
		r.BehindBy = in.BehindBy
	}
	if in.RollupPresent {
		r.CI = in.RollupState
		r.CINote = ciNote(in)
	}

	// Terminal gate (§2.1 rules 1-2): stale merge facts on non-OPEN PRs are
	// ignored entirely — merged PRs report mergeable UNKNOWN forever and
	// closed PRs keep a stale BLOCKED merge state.
	switch in.PRState {
	case "MERGED":
		r.State = StateMerged
		r.Final = true
		r.Mergeable = ""
		r.BehindBy = 0
		in.MergeState = ""
		finish(&r, in, nil, nil)
		return r
	case "CLOSED":
		r.State = StateClosed
		r.Final = true
		r.Mergeable = ""
		r.BehindBy = 0
		in.MergeState = ""
		r.Blockers = []string{"closed: PR closed without merge"}
		finish(&r, in, []entry{{prec: precClosed, text: r.Blockers[0]}}, nil)
		return r
	}

	blockers, pending := decompose(&r, in)

	// §2.3 BLOCKED with nothing visible: ready-to-enqueue or the honest
	// residual blocker.
	if in.MergeState == "BLOCKED" && len(blockers) == 0 && len(pending) == 0 {
		reviewOK := in.ReviewDecision == "" || in.ReviewDecision == "APPROVED"
		if in.QueueEnabled && reviewOK && in.Queue == nil {
			r.Queue = &QueueOut{Required: true}
			r.NonBlocking = append(r.NonBlocking, "queue: ready to enqueue (merge queue enabled)")
		} else {
			msg := "blocked: cause not visible to this token (hidden protection rule, required deployment, or push restriction"
			if in.UnresolvedThreads > 0 {
				msg += fmt.Sprintf("; %d unresolved threads", in.UnresolvedThreads)
			}
			msg += ")"
			blockers = append(blockers, entry{prec: precBlocked, text: msg})
		}
	}

	// State derivation (§2.1 rules 3-9, first match wins). The pending entry
	// the UNKNOWN condition itself generates does not count as rule-6
	// pendingness — otherwise rule 7 would be unreachable.
	switch {
	case in.Queue != nil && in.Queue.State == "UNMERGEABLE":
		r.State = StateBlocked
	case in.Queue != nil:
		r.State = StateQueued
	case len(blockers) > 0:
		r.State = StateBlocked
	case in.Mergeable == "UNKNOWN" && onlyComputing(pending):
		r.State = StateUnknown
	case len(pending) > 0:
		r.State = StatePending
	case in.Mergeable == "UNKNOWN":
		r.State = StateUnknown
	case in.MergeState == "UNSTABLE":
		r.State = StateUnstable
	default:
		r.State = StateClean
	}

	if !in.RollupPresent && r.State == StateBlocked {
		r.CI = "NONE"
	}
	finish(&r, in, blockers, pending)
	return r
}

// Summarize projects Synthesize onto the compact --mine row (§1.2): same
// schema minus head, non_blocking, annotations, checks, and queue ETA; tighter
// list caps. The fp computation is identical to single-PR mode (hashed
// pre-cap) — though the two modes can still hash different values when they
// saw different facts (the coarse pass has no compare, so its degraded set
// differs).
func Summarize(in Input) Report {
	r := Synthesize(in)
	r.Head = ""
	r.NonBlocking = nil
	r.Annotations = nil
	r.Checks = nil
	if r.Queue != nil {
		q := *r.Queue
		q.ETASec = 0
		r.Queue = &q
	}
	r.Blockers = recap(r.Blockers, capMineList)
	r.Pending = recap(r.Pending, capMineList)
	return r
}

// decompose runs the §2.2 additive rows. Blockers and pending lines are returned
// and not written to r, because the fingerprint needs them before the caps.
func decompose(r *Report, in Input) (blockers, pending []entry) {
	prNum := in.Number
	in.Contexts = current(in.Contexts)

	switch in.ReviewDecision {
	case "CHANGES_REQUESTED":
		blockers = append(blockers, entry{prec: precReview, text: "review: CHANGES_REQUESTED"})
	case "REVIEW_REQUIRED":
		text := "review: REVIEW_REQUIRED"
		if in.CodeOwnerWait {
			text += " (codeowners)"
		}
		blockers = append(blockers, entry{prec: precReview, text: text})
	}

	cb, cp, counts := analyzeContexts(r, in)
	blockers = append(blockers, cb...)
	pending = append(pending, cp...)
	if counts != (Checks{}) && in.RequiredKnown {
		c := counts
		r.Checks = &c
	}

	// Required contexts absent from the rollup (§2.2). Only meaningful while GitHub
	// says BLOCKED (or said nothing at all — the degraded merge_state case
	// synthesizes from components, §2.4); firing it under a greener verdict GitHub
	// already computed would override it. Dedup against rollup names, and against
	// the list itself.
	if in.MergeState == "BLOCKED" || in.MergeState == "" {
		seen := map[string]bool{}
		unfinished := false
		for _, c := range in.Contexts {
			seen[c.Name] = true
			_, waiting := classify(c)
			unfinished = unfinished || waiting
		}
		for _, name := range in.MissingRequired {
			if seen[name] {
				continue
			}
			seen[name] = true
			// GitHub lists a job that waits for another (`needs`) only once that one has
			// ended, so while a check is unfinished an absent one may still come.
			if unfinished {
				pending = append(pending, entry{prec: precCheck, key: name,
					text: fmt.Sprintf("check: '%s' NOT_REPORTED (required, other checks unfinished)", name)})
			} else {
				blockers = append(blockers, entry{prec: precCheck, key: name,
					text: fmt.Sprintf("check: '%s' MISSING (required, never reported)", name)})
			}
		}
	}

	if in.Mergeable == "CONFLICTING" || in.MergeState == "DIRTY" {
		blockers = append(blockers, entry{prec: precConflict,
			text: "conflict: merge conflicts with " + base(in)})
	}

	// behind: only when GitHub says so, and never while queued (the queue
	// rebases). behind_by>0 with another merge state stays a field only.
	if in.MergeState == "BEHIND" && in.Queue == nil {
		switch {
		case in.BehindBy > 0:
			text := fmt.Sprintf("behind: %d commits behind %s", in.BehindBy, base(in))
			if in.CanUpdate {
				text += fmt.Sprintf(" -> gh pr update-branch %d -R %s", prNum, in.Repo)
			}
			blockers = append(blockers, entry{prec: precBehind, text: text})
		default:
			blockers = append(blockers, entry{prec: precBehind,
				text: "behind: out of date with " + base(in)})
			r.Degraded = appendToken(r.Degraded, "behind")
		}
	}

	if in.UnresolvedThreads > 0 && in.ConvResolution {
		blockers = append(blockers, entry{prec: precThreads,
			text: fmt.Sprintf("threads: %d unresolved -> resolve via gh pr-review", in.UnresolvedThreads)})
	}

	if in.Queue != nil {
		if in.Queue.State == "UNMERGEABLE" {
			blockers = append(blockers, entry{prec: precQueue,
				text: "queue: entry UNMERGEABLE (will be ejected)"})
		} else {
			text := fmt.Sprintf("queue: position %d %s", in.Queue.Position, in.Queue.State)
			if in.Queue.ETASec > 0 {
				text += fmt.Sprintf(" (~%dm)", (in.Queue.ETASec+59)/60)
			}
			pending = append(pending, entry{prec: precQueue, text: text})
		}
		r.Queue = &QueueOut{Position: in.Queue.Position, State: in.Queue.State}
		if in.Queue.ETASec > 0 {
			r.Queue.ETASec = in.Queue.ETASec
		}
	}

	if in.PRState == "OPEN" && in.Mergeable == "UNKNOWN" {
		pending = append(pending, entry{prec: precBlocked, text: computingText})
	}

	return blockers, pending
}

// analyzeContexts classifies the rollup (§2.2 check rows). mergeable-state
// PRs (CLEAN/HAS_HOOKS/UNSTABLE) route every non-required failure to
// non_blocking; elsewhere unknown required-ness over-blocks (§2.4).
func analyzeContexts(r *Report, in Input) (blockers, pending []entry, counts Checks) {
	mergeableState := in.MergeState == "CLEAN" || in.MergeState == "HAS_HOOKS" || in.MergeState == "UNSTABLE"
	if in.MergeState == "HAS_HOOKS" {
		r.NonBlocking = append(r.NonBlocking, "hooks: pre-receive hooks run on merge")
	}

	var optFailLines []string
	var reqFailed, optFailed []Context
	optPendingCount := 0

	// Dedup by (kind, name), keeping the WORST occurrence: GitHub counts each of
	// the checks that current leaves under one name (two workflows, two events, a
	// matrix), so a green duplicate must not shadow a red one.
	var order []string
	best := map[string]Context{}
	rank := func(c Context) int {
		failing, waiting := classify(c)
		switch {
		case failing:
			return 2
		case waiting:
			return 1
		}
		return 0
	}
	for _, c := range in.Contexts {
		key := c.Kind + "\x00" + c.Name
		prev, seen := best[key]
		if !seen {
			order = append(order, key)
			best[key] = c
		} else if rank(c) > rank(prev) {
			best[key] = c
		}
	}

	for _, key := range order {
		c := best[key]
		failing, waiting := classify(c)
		required := c.Required && in.RequiredKnown
		unknownReq := !in.RequiredKnown
		suffix := ""
		if unknownReq && !mergeableState {
			// Over-block and say so, rather than report a false green (§2.4).
			required = true
			suffix = " (required?)"
		}

		switch {
		case !failing && !waiting:
			if required {
				counts.ReqOK++
			}
		case required && failing:
			counts.ReqFail++
			reqFailed = append(reqFailed, c)
			blockers = append(blockers, entry{prec: precCheck, key: c.Name,
				text: failedLine(in, c, suffix)})
		case required && waiting:
			counts.ReqRun++
			pending = append(pending, entry{prec: precCheck, key: c.Name,
				text:    fmt.Sprintf("check: '%s' %s%s", c.Name, waitWord(c), suffix),
				running: c.Kind == "check"})
		case failing:
			counts.OptFail++
			optFailed = append(optFailed, c)
			optFailLines = append(optFailLines, failedLine(in, c, " (optional)"))
		default:
			counts.OptRun++
			optPendingCount++
		}
	}

	sort.Strings(optFailLines)
	// Do NOT pre-cap here: finish() runs the single recap over the whole
	// non_blocking list (hooks note + these lines + the pending aggregate).
	// A second cap with a different summary phrasing ("+N more checks not
	// shown" vs recap's "+N more") only corrupts the count, since recap does
	// not recognize the former as a fold line (§1.3 note).
	r.NonBlocking = append(r.NonBlocking, optFailLines...)
	if optPendingCount > 0 {
		r.NonBlocking = append(r.NonBlocking, fmt.Sprintf("%d optional checks pending", optPendingCount))
	}
	r.Annotations = append(annotationLines(reqFailed), annotationLines(optFailed)...)
	return blockers, pending, counts
}

// current leaves out the checks of a workflow run that a newer run has replaced.
// The rollup keeps every run of a commit, but of the runs that one event started of
// one workflow, GitHub decides the merge by the newest alone (measured,
// docs/design.md §2.2). Newest is by run id and not by check: a re-run keeps its run
// id, so re-running an older run does not make it count again.
func current(contexts []Context) []Context {
	type source struct {
		workflow int64
		event    string
	}
	newest := map[source]int64{}
	for _, c := range contexts {
		src := source{c.WorkflowID, c.Event}
		newest[src] = max(newest[src], c.RunID)
	}
	return slices.DeleteFunc(slices.Clone(contexts), func(c Context) bool {
		return c.WorkflowID != 0 && c.RunID < newest[source{c.WorkflowID, c.Event}]
	})
}

const replacedRunsNote = "no current check is red; GitHub's total still counts runs that a newer run replaced"

// ciNote explains a red ci when the only red checks are of replaced runs, which the
// report does not list (see current). A red check prq could not read would make the note
// false, so a list with a gap gets none. GitHub nulls a check whose isRequired errors.
func ciNote(in Input) string {
	if in.RollupState != "FAILURE" || !in.RequiredKnown ||
		slices.Contains(in.Degraded, "checks") || slices.Contains(in.Degraded, "checks_truncated") {
		return ""
	}
	red := func(c Context) bool {
		failing, _ := classify(c)
		return failing
	}
	if slices.ContainsFunc(current(in.Contexts), red) || !slices.ContainsFunc(in.Contexts, red) {
		return ""
	}
	return replacedRunsNote
}

// jobPath is the path GitHub gives an annotation that names no file: what a job
// says about itself, against a finding on a line of the diff.
const jobPath = ".github"

// runnerExitNote is the annotation the runner puts on every failed step. It
// repeats the red mark and gives no reason.
var runnerExitNote = regexp.MustCompile(`^Process completed with exit code -?\d+\.$`)

// annotationLines renders what the failing checks said about themselves (§1.3).
// Findings on files stay out: they can be many, and cifail prints them.
func annotationLines(failed []Context) []string {
	slices.SortStableFunc(failed, func(a, b Context) int { return strings.Compare(a.Name, b.Name) })
	var lines []string
	for _, c := range failed {
		for _, a := range c.Annotations {
			msg := strings.Join(strings.Fields(a.Message), " ")
			if a.Level != "FAILURE" || a.Path != jobPath || msg == "" || runnerExitNote.MatchString(msg) {
				continue
			}
			lines = append(lines, fmt.Sprintf("check: '%s' says: %s", c.Name, truncate(msg, maxMessageRunes)))
		}
	}
	return lines
}

// classify buckets one rollup context: exactly one of failing/waiting, or
// neither (SUCCESS, NEUTRAL, SKIPPED — all satisfy required checks).
func classify(c Context) (failing, waiting bool) {
	if c.Kind == "check" {
		if c.Status != "COMPLETED" {
			return false, true // REQUESTED | QUEUED | IN_PROGRESS | WAITING | PENDING
		}
		switch c.Conclusion {
		case "FAILURE", "TIMED_OUT", "CANCELLED", "ACTION_REQUIRED", "STARTUP_FAILURE", "STALE":
			return true, false
		}
		return false, false
	}
	switch c.Conclusion { // StatusState
	case "FAILURE", "ERROR":
		return true, false
	case "PENDING", "EXPECTED":
		return false, true
	}
	return false, false
}

// failedLine renders a failing context per the §1.3 vocabulary. ACTION_REQUIRED
// and STALE carry their own next actions — cifail cannot fix either.
func failedLine(in Input, c Context, suffix string) string {
	switch c.Conclusion {
	case "ACTION_REQUIRED":
		return fmt.Sprintf("check: '%s' ACTION_REQUIRED%s (needs manual approval)", c.Name, suffix)
	case "STALE":
		return fmt.Sprintf("check: '%s' STALE%s -> re-run after push", c.Name, suffix)
	}
	verb := "FAILING"
	if c.Kind == "check" && c.Conclusion != "FAILURE" {
		verb = c.Conclusion // TIMED_OUT | CANCELLED | STARTUP_FAILURE
	}
	head := fmt.Sprintf("check: '%s' %s%s", c.Name, verb, suffix)
	switch {
	case c.Kind == "check" && c.RunID > 0:
		return fmt.Sprintf("%s -> cifail --run %d -R %s", head, c.RunID, in.Repo)
	case c.URL != "":
		return head + " -> " + c.URL
	}
	return head
}

func waitWord(c Context) string {
	if c.Kind == "check" {
		return "RUNNING"
	}
	return c.Conclusion // PENDING | EXPECTED
}

const computingText = "mergeable: still computing (retry budget exhausted)"

// collapseRunningChecks folds >3 running required checks into one aggregate
// display line (§1.3); other pending entries pass through untouched.
func collapseRunningChecks(pending []entry) []entry {
	running := 0
	for _, e := range pending {
		if e.running {
			running++
		}
	}
	if running <= collapseRunning {
		return pending
	}
	out := make([]entry, 0, len(pending)-running+1)
	inserted := false
	for _, e := range pending {
		if !e.running {
			out = append(out, e)
			continue
		}
		if !inserted {
			inserted = true
			out = append(out, entry{prec: precCheck,
				text: fmt.Sprintf("checks: %d required running", running)})
		}
	}
	return out
}

// onlyComputing reports whether every pending entry is the one the UNKNOWN
// retry exhaustion generates.
func onlyComputing(pending []entry) bool {
	for _, e := range pending {
		if e.text != computingText {
			return false
		}
	}
	return true
}

// finish sorts, caps, fingerprints, and freezes the report. The fingerprint
// hashes the UNCOLLAPSED pending set (real check names), so progress among
// many running checks is visible even while the display shows an aggregate.
func finish(r *Report, in Input, blockers, pending []entry) {
	r.Blockers = flatten(blockers, capBlockers)
	if r.Blockers == nil {
		r.Blockers = []string{}
	}
	r.Pending = flatten(collapseRunningChecks(pending), capPending)
	for i, s := range r.NonBlocking {
		r.NonBlocking[i] = capLine(s)
	}
	r.NonBlocking = recap(r.NonBlocking, capNonBlocking)
	r.Annotations = recap(r.Annotations, capAnnotations)

	if r.MergeState = in.MergeState; r.MergeState == r.State {
		r.MergeState = "" // shown only when the verdict diverges (§1.1)
	}
	if !in.ThreadsKnown {
		r.Degraded = appendToken(r.Degraded, "threads")
	}
	if !in.RequiredKnown && len(in.Contexts) > 0 {
		r.Degraded = appendToken(r.Degraded, "required")
	}
	sort.Strings(r.Degraded)
	r.FP = fingerprint(r, blockers, pending, in)
}

// flatten returns nil for no entries, so omitempty drops the field from the wire.
func flatten(entries []entry, limit int) []string {
	if len(entries) == 0 {
		return nil
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].prec != entries[j].prec {
			return entries[i].prec < entries[j].prec
		}
		if entries[i].key != entries[j].key {
			return entries[i].key < entries[j].key
		}
		return entries[i].text < entries[j].text
	})
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, capLine(e.text))
	}
	return recap(out, limit)
}

// capLine bounds one emitted entry: an action beyond the §1.3 cap is dropped
// whole (truncating it would leave something un-pasteable), then anything
// still over the line cap is truncated. Fingerprints hash the uncapped text,
// so an action drifting beyond the cap still wakes a loop.
func capLine(s string) string {
	if head, action, ok := strings.Cut(s, " -> "); ok && len([]rune(action)) > maxActionRunes {
		s = head
	}
	if len([]rune(s)) <= maxLineRunes {
		return s
	}
	if head, _, ok := strings.Cut(s, " -> "); ok && len([]rune(head)) <= maxLineRunes {
		return head
	}
	return truncate(s, maxLineRunes)
}

// truncate cuts s to limit runes, the last of which is then an ellipsis.
func truncate(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit-1]) + "…"
}

// recap caps a list to limit entries, folding the tail (including a previous
// "+N more" line) into one summary line.
func recap(list []string, limit int) []string {
	if len(list) <= limit {
		return list
	}
	hidden := len(list) - limit
	last := list[len(list)-1]
	if strings.HasPrefix(last, "+") && strings.HasSuffix(last, " more") {
		var n int
		// A malformed "+… more" line (n unparsed) is folded back as a real item
		// rather than dropping its hidden count.
		if _, err := fmt.Sscanf(last, "+%d more", &n); err == nil {
			hidden = hidden - 1 + n
		}
	}
	out := append([]string{}, list[:limit]...)
	return append(out, fmt.Sprintf("+%d more", hidden))
}

// fingerprint implements §1.4. A change to what it hashes needs a new version
// prefix: it wakes every polling loop once. head, queue churn, behind counts,
// non_blocking and annotations stay out, because none of them changes what an actor
// has to do.
func fingerprint(r *Report, blockers, pending []entry, in Input) string {
	normB := make([]string, 0, len(blockers))
	for _, e := range blockers {
		if e.prec == precBehind {
			normB = append(normB, "behind")
			continue
		}
		normB = append(normB, e.text)
	}
	sort.Strings(normB)

	var pendingChecks []string
	for _, e := range pending {
		if e.prec != precCheck {
			continue
		}
		if e.key != "" {
			pendingChecks = append(pendingChecks, e.key)
		} else {
			pendingChecks = append(pendingChecks, e.text)
		}
	}
	sort.Strings(pendingChecks)

	review := r.Review
	if review == "" {
		review = "-"
	}
	mergeable := in.Mergeable
	if mergeable == "" || in.PRState != "OPEN" {
		mergeable = "MERGEABLE"
	}
	// UNSTABLE differs from CLEAN only by optional-check noise, which must
	// not wake a babysit loop (§1.4 invariants); hash them as one state.
	state := r.State
	if state == StateUnstable {
		state = StateClean
	}

	draft := "0"
	if r.Draft {
		draft = "1"
	}

	canonical := "v2|" + r.PR +
		"|" + state +
		"|draft=" + draft +
		"|" + strings.Join(normB, ";") +
		"|" + strings.Join(pendingChecks, ";") +
		"|r=" + review +
		"|m=" + mergeable +
		"|t=" + strconv.Itoa(in.UnresolvedThreads) +
		"|d=" + strings.Join(r.Degraded, ",")
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:8])
}

func base(in Input) string {
	if in.BaseRef == "" {
		return "base"
	}
	return in.BaseRef
}

func appendToken(list []string, token string) []string {
	for _, t := range list {
		if t == token {
			return list
		}
	}
	return append(list, token)
}

func sortedCopy(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}
