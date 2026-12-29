// Package gh constructs the GitHub GraphQL client (reusing gh CLI auth) and
// classifies its failures into prq's error taxonomy (docs/design.md §4.3/§4.4):
// exit 3 = auth/permission (retrying is pointless), exit 4 = transient or
// execution failure (retrying later is meaningful).
package gh

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/cli/go-gh/v2/pkg/api"
)

// Doer is the one seam between prq and the GitHub GraphQL API, so that everything
// behind it runs in tests without a network.
type Doer interface {
	Do(ctx context.Context, query string, variables map[string]interface{}, response interface{}) error
}

type client struct{ gql *api.GraphQLClient }

func (c client) Do(ctx context.Context, query string, variables map[string]interface{}, response interface{}) error {
	return c.gql.DoWithContext(ctx, query, variables, response)
}

// NewClient takes the credentials the way gh does (keyring, config, GH_TOKEN), so
// prq needs no setup of its own.
func NewClient() (Doer, error) {
	gql, err := api.NewGraphQLClient(api.ClientOptions{})
	if err != nil {
		// The dominant failure here is missing credentials.
		return nil, &Error{Code: "auth", Exit: 3, Message: err.Error(),
			Hint: "run `gh auth login` or set GH_TOKEN"}
	}
	return client{gql: gql}, nil
}

// Error is a classified failure. Code vocabulary (§4.4): auth | saml_blocked |
// not_found_or_forbidden | rate_limited | server_error | network | timeout |
// schema. Exit is 3 or 4 per §4.3.
type Error struct {
	Code       string
	Exit       int
	Message    string
	Hint       string
	RetryAfter int // seconds; 0 = unknown
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// NotFoundError: the repo/PR does not exist as far as this token can see.
// GitHub deliberately masks private-vs-missing, so this maps to exit 3.
type NotFoundError struct{ What string }

func (e *NotFoundError) Error() string { return "not found (or no access): " + e.What }

// Classify maps a transport error onto the taxonomy. what names the target
// for not-found messages (e.g. "cli/cli#13781").
func Classify(err error, what string) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Code: "timeout", Exit: 4, Message: "invocation deadline exceeded",
			Hint: "raise --timeout"}
	}
	var httpErr *api.HTTPError
	if errors.As(err, &httpErr) {
		switch {
		case httpErr.StatusCode == 401:
			return &Error{Code: "auth", Exit: 3, Message: httpErr.Message,
				Hint: "run `gh auth login` or refresh GH_TOKEN"}
		case httpErr.StatusCode == 403 && strings.Contains(strings.ToLower(httpErr.Message), "saml"):
			return &Error{Code: "saml_blocked", Exit: 3, Message: httpErr.Message,
				Hint: "authorize the token for the org's SAML SSO"}
		case httpErr.StatusCode == 403 && strings.Contains(strings.ToLower(httpErr.Message), "rate limit"):
			return &Error{Code: "rate_limited", Exit: 4, Message: httpErr.Message,
				RetryAfter: retryAfter(httpErr), Hint: "retry after the delay"}
		case httpErr.StatusCode == 403:
			return &Error{Code: "auth", Exit: 3, Message: httpErr.Message}
		case httpErr.StatusCode == 404:
			return &NotFoundError{What: what}
		case httpErr.StatusCode >= 500:
			return &Error{Code: "server_error", Exit: 4, Message: httpErr.Message,
				Hint: "retry later"}
		}
		return &Error{Code: "server_error", Exit: 4, Message: httpErr.Message}
	}
	var gqlErr *api.GraphQLError
	if errors.As(err, &gqlErr) && len(gqlErr.Errors) > 0 {
		allNotFound := true
		for _, item := range gqlErr.Errors {
			switch item.Type {
			case "RATE_LIMITED":
				return &Error{Code: "rate_limited", Exit: 4, Message: item.Message,
					Hint: "retry after the delay"}
			case "FORBIDDEN":
				return &Error{Code: "not_found_or_forbidden", Exit: 3, Message: item.Message}
			case "NOT_FOUND":
			default:
				allNotFound = false
			}
		}
		if allNotFound {
			return &NotFoundError{What: what}
		}
		return &Error{Code: "schema", Exit: 4, Message: gqlErr.Error()}
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		code := "network"
		if netErr.Timeout() {
			code = "timeout"
		}
		return &Error{Code: code, Exit: 4, Message: err.Error(), Hint: "retry later"}
	}
	return &Error{Code: "network", Exit: 4, Message: err.Error(), Hint: "retry later"}
}

func retryAfter(e *api.HTTPError) int {
	if e.Headers == nil {
		return 0
	}
	n, _ := strconv.Atoi(e.Headers.Get("Retry-After"))
	return n
}

// NotFoundRoots lists the top-level response fields (their aliases, where the
// query gives any) that a GraphQL error reports as NOT_FOUND. A caller that
// looks up several targets in one request learns from it which ones are missing.
func NotFoundRoots(err error) []string {
	var gqlErr *api.GraphQLError
	if !errors.As(err, &gqlErr) {
		return nil
	}
	var roots []string
	for _, item := range gqlErr.Errors {
		if item.Type != "NOT_FOUND" || len(item.Path) != 1 {
			continue
		}
		if root, ok := item.Path[0].(string); ok {
			roots = append(roots, root)
		}
	}
	return roots
}

// optionalFields maps response sub-trees prq can answer without to their
// degraded-vocabulary token (design §1.1 `degraded`; "checks" is a documented
// v1 addition for a wholly unreadable rollup). An empty token degrades silently:
// the subtree is pure enrichment (behind counts, codeowner suffix, a red check's
// own words) whose loss synthesis either re-reports itself or safely ignores.
var optionalFields = map[string]string{
	"reviewThreads":     "threads",
	"statusCheckRollup": "checks",
	"contexts":          "checks",
	"isRequired":        "required",
	"annotations":       "",
	"mergeQueueEntry":   "merge_state",
	"compare":           "",
	"baseRef":           "",
	"reviewRequests":    "",
}

// PartialItem is one tolerable GraphQL error: its degraded-vocabulary token
// ("" = silent enrichment loss) and where its path points. Root is the top-level
// field or alias that the path starts with ("" = the error has no path). When the
// path runs through a nodes[i] element (search results), Node is that index (-1 =
// response-wide).
type PartialItem struct {
	Token string
	Root  string
	Node  int
}

// PartialItems reports whether a GraphQL error only touches optional
// sub-fields, so the caller may keep the partial response (go-gh populates it
// before returning the error — source-verified) and degrade precisely what
// each error item touched.
func PartialItems(err error) (degraded bool, items []PartialItem) {
	var gqlErr *api.GraphQLError
	if !errors.As(err, &gqlErr) || len(gqlErr.Errors) == 0 {
		return false, nil
	}
	for _, item := range gqlErr.Errors {
		token, matched, node, prev := "", false, -1, ""
		root := ""
		if len(item.Path) > 0 {
			root, _ = item.Path[0].(string)
		}
		for _, p := range item.Path {
			switch v := p.(type) {
			case string:
				if tk, optional := optionalFields[v]; optional {
					token, matched = tk, true
				}
				prev = v
			case float64:
				if prev == "nodes" {
					node = int(v)
				}
			}
		}
		// isRequired errors surface as UNPROCESSABLE with the field in the
		// message on some shapes; catch those too.
		if !matched && strings.Contains(item.Message, "pull request ID or pull request number") {
			token, matched = "required", true
		}
		if !matched {
			return false, nil
		}
		items = append(items, PartialItem{Token: token, Root: root, Node: node})
	}
	return true, items
}

// Partial is PartialItems flattened to the unique non-silent tokens — the
// right shape for single-PR calls, where every error concerns the one PR.
func Partial(err error) (degraded bool, tokens []string) {
	ok, items := PartialItems(err)
	if !ok {
		return false, nil
	}
	seen := map[string]bool{}
	for _, it := range items {
		if it.Token != "" && !seen[it.Token] {
			seen[it.Token] = true
			tokens = append(tokens, it.Token)
		}
	}
	return true, tokens
}

func Wrap(code string, exit int, format string, args ...interface{}) *Error {
	return &Error{Code: code, Exit: exit, Message: fmt.Sprintf(format, args...)}
}
