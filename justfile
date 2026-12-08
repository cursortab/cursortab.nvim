build:
    cd server && go build

test *test_cases:
    cd server && go test ./... {{ if test_cases == "" { "" } else { "-run " + replace(test_cases, " ", "|") } }}
    {{ if test_cases == "" { "just test-lua" } else { "" } }}
    cd server && go run ./eval/cmd/cursortab-eval run --scenarios eval/scenarios --baseline eval/baseline.json --check

# Run the Lua tests in headless Neovim.
test-lua:
    for f in scripts/*-test.lua; do nvim --headless -u NONE -l "$f" || exit 1; done

test-e2e *test_cases:
    cd server && go test ./text/... -run 'TestE2E{{ if test_cases == "" { "" } else { "/(" + replace(test_cases, " ", "|") + ")" } }}' -v -report

update-e2e *test_cases:
    cd server && go test ./text/... -run TestE2E {{ if test_cases == "" { "-update" } else { "$(for c in " + test_cases + "; do printf ' -update-only %s' \"$c\"; done)" } }}

verify-e2e *test_cases:
    cd server && go test ./text/... -run TestE2E {{ if test_cases == "" { "-verify-all" } else { "$(for c in " + test_cases + "; do printf ' -verify %s' \"$c\"; done)" } }}

fmt:
    cd server && gofmt -w .

lint:
    cd server && test -z "$(deadcode -test ./... | tee /dev/stderr)"

# Run the eval harness. Replays cassettes offline, prints the quality report,
# and writes eval/baseline.json when the metrics improve. On a regression (lower
# score, more stale or missing runs) it exits 1 without writing the baseline,
# unless --accept is passed.
eval *args:
    cd server && go run ./eval/cmd/cursortab-eval run --scenarios eval/scenarios --baseline eval/baseline.json {{args}}

# Check eval metrics against baseline without updating (for CI).
eval-check *args:
    cd server && go run ./eval/cmd/cursortab-eval run --scenarios eval/scenarios --baseline eval/baseline.json --check {{args}}

# Record the missing runs of a target against the real API. Add --stale to also
# re-record the stale runs, once their differences in the report are intended.
# Requires CURSORTAB_EVAL_API_KEY (and CURSORTAB_EVAL_URL for local targets). Target name is the scenario's
# `targets:` identifier (matches `cassette/<target>.ndjson`). Examples:
#   just eval-record mercuryapi
#   just eval-record zeta-2 --stale --scenario go-map-value-to-slice
eval-record target *args:
    cd server && go run ./eval/cmd/cursortab-eval record --scenarios eval/scenarios --target {{target}} --missing {{args}}

# Re-record a single scenario/target pair (for model upgrades).
eval-rerecord target scenario *args:
    cd server && go run ./eval/cmd/cursortab-eval record --scenarios eval/scenarios --target {{target}} --scenario {{scenario}} {{args}}

# Dry-run the record flow without hitting the network: lists the runs it would record.
eval-dry-record target *args:
    cd server && go run ./eval/cmd/cursortab-eval record --scenarios eval/scenarios --target {{target}} --dry-run --api-key ignored {{args}}

# Record Copilot NES cassettes by driving a running nvim session.
# Requires an nvim instance started with `nvim --listen <socket>` where Copilot
# is installed, authenticated, and attaches to buffers. Example:
#   nvim --listen /tmp/nvim-eval.sock      # in one terminal
#   just eval-record-copilot /tmp/nvim-eval.sock --missing
eval-record-copilot socket *args:
    cd server && go run ./eval/cmd/cursortab-eval record-copilot --scenarios eval/scenarios --nvim {{socket}} {{args}}

# Record Windsurf cassettes by driving a running nvim session.
# Requires an nvim instance started with `nvim --listen <socket>` where Windsurf
# is installed and authenticated and cursortab is loaded. Example:
#   nvim --listen /tmp/nvim-eval.sock      # in one terminal
#   just eval-record-windsurf /tmp/nvim-eval.sock --missing
eval-record-windsurf socket *args:
    cd server && go run ./eval/cmd/cursortab-eval record-windsurf --scenarios eval/scenarios --nvim {{socket}} {{args}}

# Run the harness unit + integration tests (includes the record→replay end-to-end loop).
eval-test *test_cases:
    cd server && go test ./eval/... ./scenario/... {{ if test_cases == "" { "" } else { "-run " + replace(test_cases, " ", "|") } }}
