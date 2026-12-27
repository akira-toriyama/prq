#!/bin/sh
# check.sh — the full local verification, runnable by you or by Claude Code with
# no TTY. Mirrors what CI enforces (build.yml → shared go-ci reusable: module
# hygiene / vendorHash / build / vet / race-test / lint; plus govulncheck). It does not
# run the gates whose scripts are in akira-toriyama/.github: go-bite and go-deadcode (each
# has a page in docs/ there). Like CI (setup-go with go-version-file: go.mod), it
# leaves GOTOOLCHAIN unset so go honors go.mod's `toolchain` line and every step
# (govulncheck included) sees the exact stdlib CI sees. GOTOOLCHAIN=local would
# instead use whatever go is on PATH, which both diverges from CI and can carry
# open stdlib vulns. First run may download the toolchain once (network); an
# explicit GOTOOLCHAIN in the environment wins.
set -eu
cd "$(dirname "$0")/.."

echo "→ module hygiene (go mod tidy -diff + verify)"
go mod tidy -diff
go mod verify

# Needs no nix: only the re-pin itself does.
echo "→ vendorHash stamps (flake.nix re-pinned for this go.sum and these imports)"
sh scripts/repin-vendorhash.sh --check

echo "→ go build"
go build ./...

echo "→ go vet"
go vet ./...

echo "→ go test -race"
go test -race ./...

if command -v golangci-lint >/dev/null 2>&1; then
  echo "→ golangci-lint"
  golangci-lint run ./...
else
  echo "→ golangci-lint (skipped — not installed; CI runs it)"
fi

if command -v govulncheck >/dev/null 2>&1; then
  echo "→ govulncheck"
  govulncheck ./...
else
  echo "→ govulncheck (skipped — not installed; CI runs it)"
fi

echo "→ build binary for live checks"
go build -o bin/prq ./cmd/prq
BIN="$(pwd)/bin/prq"

echo "→ smoke: --version / --help"
"$BIN" --version >/dev/null
"$BIN" --help >/dev/null
echo "✓ all checks passed"
