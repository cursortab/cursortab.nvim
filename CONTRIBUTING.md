# Contributing

Contributions are welcome! Please open an issue or a pull request.

## Prerequisites

- Go 1.25.0+
- [just](https://github.com/casey/just) command runner
- Neovim 0.11+ for the Lua tests and the Neovim scenario tests (the scenario
  tests are skipped when `nvim` is missing)
- [deadcode](https://pkg.go.dev/golang.org/x/tools/cmd/deadcode) for
  `just lint`: `go install golang.org/x/tools/cmd/deadcode@latest`

## Architecture

- **Lua plugin** (`lua/cursortab/`): the Neovim frontend. `server.lua` starts
  the server and `rpc.lua` talks to it. `document.lua` keeps the current
  document of the server in sync with its buffer and sends the events about it;
  `events.lua` turns keys and autocommands into those events, for the buffers
  `buffer.lua` does not skip. `display.lua` handles what the server shows and
  applies accepts, `ui.lua` renders it. `context.lua` and `bridge.lua` answer
  the requests of the server.
- **Server** (`server/`): a Go binary. Each editor starts its own server and
  talks JSON-RPC with it over stdin and stdout (`server/jsonrpc`); the server
  exits when the editor closes. It owns the completion engine, the context
  collection, and the providers (`server/provider/`). The messages are in
  `server/protocol` and [docs/protocol.md](docs/protocol.md); the frontend and
  the server check the protocol version in `initialize` (`protocol.Version`).
- **Engine** (`server/engine/`): a state machine (Idle, PendingCompletion,
  StreamingCompletion, HasCompletion, HasCursorTarget) over its copy of the
  current document. It never edits the document: each display carries the edit
  that accepts it, which the frontend applies. The diagram and the transition
  table are in `server/engine/events.go`.

## Build & Test

```bash
just build             # build the server
just test              # all tests (Go, Lua, scenarios, E2E pipeline, eval baseline check)
just test TestName     # run specific Go test(s)
just test-lua          # Lua tests in headless Neovim (scripts/*-test.lua), part of just test
just fmt               # format Go code
just lint              # check for dead code
```

## E2E Pipeline Tests

Pipeline tests verify ComputeDiff, CreateStages, and ToLuaFormat. They run as
part of `just test`. Fixtures are `.txtar` files in `server/text/testdata/`,
each containing `old.txt`, `new.txt`, and an `expected` section.

| Command                                               | Who runs it                              |
| ----------------------------------------------------- | ---------------------------------------- |
| `just test-e2e` (run + generate HTML report)          | agent or human                           |
| `just update-e2e [name]` (regenerate expected output) | agent or human                           |
| Review `server/text/testdata/report.html`             | **human only**                           |
| `just verify-e2e [name]` (mark as reviewed)           | human; agents only when explicitly asked |

The HTML report is written only by `just test-e2e` (the `-report` flag) and is
not tracked by git. Updated fixtures are marked as **unverified** and fail
`just test` until the human runs `just verify-e2e <name>`. Verification state is
tracked in `server/text/testdata/verified.json` (a SHA256 manifest). In the
report, verified passing tests are collapsed while unverified or failing tests
are expanded.

To add a new fixture, create a `.txtar` file in `server/text/testdata/` with
`old.txt`, `new.txt` sections, then run `just update-e2e <name>` to generate the
initial expected output. Stop there: the human reviews the report and runs
`just verify-e2e <name>`.

## Scenarios

Behavior scenarios and eval scenarios share one `.txtar` format.

```
Typing the start of a shown append keeps the prediction without a new request.
row: 2
col: 2
-- buffer.txt --
function add(a, b) {

}
-- steps --
respond 2-2
  | "  return a + b;"
request-completion manual
expect shown requests=1
  display:
    | modification 2 append_chars
type "ret"
expect shown requests=1 cursor=2:5
accept
expect hidden cursor=2:15
  buffer:
    | "function add(a, b) {"
    | "  return a + b;"
    | "}"
```

The first line is a free-text description. Header fields:

| Field                           | Meaning                                                                                    |
| ------------------------------- | ------------------------------------------------------------------------------------------ |
| `id`                            | Scenario ID (default: the file name)                                                       |
| `language`, `file`              | Language and file path of the buffer                                                       |
| `row`, `col`                    | Cursor: row 1-indexed, col 0-indexed                                                       |
| `fim-row`, `fim-col`            | Cursor for FIM targets, when it differs                                                    |
| `viewportTop`, `viewportBottom` | Visible lines                                                                              |
| `modified`                      | Whether the buffer has unsaved changes (default `true`)                                    |
| `targets`                       | Eval only: comma-separated targets from `server/scenario/targets.go`                       |
| `cursor-positions`              | Eval only: extra `row:col, ...` positions, each run as its own scenario `<id>@<row>:<col>` |
| `provider`                      | Behavior only: `sweep` (default) or `scripted`                                             |

Sections: `buffer.txt` (the starting buffer), `steps`, `expected` (eval only:
the ideal final buffer; omit it for a suppress scenario, which checks that
nothing is shown), and the optional `history` (recent edits, as `<|file|> name`
followed by `<|old|>` and `<|new|>` blocks).

| Step                 | Syntax                                    | Effect                                                        |
| -------------------- | ----------------------------------------- | ------------------------------------------------------------- |
| `request-completion` | `request-completion [manual]`             | Request a completion. `manual` bypasses the request gates.    |
| `respond`            | `respond <start>-<end>` + `  \| "line"`   | Behavior only: the next provider answer replaces those lines. |
| `accept`             | `accept`                                  | Accept the completion or jump to the cursor target (Tab).     |
| `partial-accept`     | `partial-accept`                          | Accept the next word or line (S-Tab).                         |
| `reject`             | `reject`                                  | Press Esc: leave insert mode and clear.                       |
| `type`               | `type "text"`                             | Type at the cursor one key at a time, entering insert mode.   |
| `move`               | `move <row>:<col>`                        | Move the cursor.                                              |
| `wait`               | `wait <duration>`                         | Let a positive duration pass (e.g. `50ms`, `1s`).             |
| `expect`             | `expect [flags]` + `buffer:` / `display:` | Check what is observed now.                                   |

`expect` flags: `shown` or `hidden` (a completion is displayed), `target=<line>`
or `target=none` (cursor target), `state=<Name>` (exact engine state name, e.g.
`Idle` or `HasCompletion`), `requests=<n>` (provider requests so far),
`cursor=<row>:<col>`. An indented `buffer:` section lists the expected buffer
lines as quoted strings; `display:` lists the displayed groups as
`<type> <line> [x<lines>] [<hint>]`.

Parsing is strict: an unknown header, section, step or flag, or a malformed
number or position, fails with `file:line`. A `respond` that no request uses
also fails. To write the expectations of a new scenario, start with bare
`expect` lines: a bare `expect` fails and prints the observed step, ready to
paste in.

Each step ends when the engine settles: it handled every event, a pending text
change debounce fires as if the user paused, and no request is in flight.

## Behavior Scenarios

Behavior scenarios check what a user sees. They live in
`server/scenario/testdata/` and run as part of `just test`, twice:

- `TestScenarios` runs the engine in process, with a fake frontend
  (`server/protocol/protocoltest`, which the engine tests share) and clock.
- `TestScenariosInNeovim` runs them in a headless Neovim with the plugin, a
  freshly built server, and a fake model server. After the keys of a step, the
  plugin sends a `settle` request, which the server answers once the engine
  settled. It is skipped when `nvim` is not installed or with `go test -short`.

The `respond` steps give the answers of the provider. By default a fake sweep
model serves them to the real sweep provider, so the same file runs in both
runners. `provider: scripted` hands them to the engine as completions instead,
for answers that sweep cannot give (such as a completion with a stale end line);
those run only in process.

## Eval Harness

The eval harness measures completion quality and gating behavior across
providers. Scenarios are in `server/eval/scenarios/`. It replays recorded API
responses (cassettes) offline: no network or API cost. Results appear in the
[benchmarks table](README.md#benchmarks).

```bash
just eval                        # replay, write the baseline on improvement, fail on regression
just eval --accept               # also write the baseline on regression
just eval-check                  # CI: fail if the baseline differs (no update)
just eval --targets mercuryapi   # filter by target
just eval --per-scenario=false   # aggregate table only
```

### Cassettes

Cassettes live next to each scenario, one `<target>.ndjson` per target in a
directory named after the scenario file; all cursor positions of a scenario
share it. Each interaction is keyed by its run, the scenario `id` and the cursor
the run starts at (`fim-row`/`fim-col` for FIM targets), and its step, the
position of the request within the run. Replay answers the n-th request of a run
with the interaction of step n when its request body is the recorded one, up to
key order. Recording redacts the URL and the auth headers, but stores request
bodies as sent, so a provider must not put secrets in its body. A run that gets
a response other than 2xx is not recorded: providers turn it into no completion.
Cassettes hold whole answers: a provider that streams sends its requests without
streaming and gets the answer back as one event, when recording and replaying
alike, so the engine shows its stages as it does for the user. Cassettes pin a
`model_version`; replay fails if it does not match the target model (override
with `--strict-model=false` for local iteration). Cassettes are not the prompt
check: the golden prompt tests in `server/provider/*/testdata` are.

Each target runs with the provider config the plugin gives its user, kept in
`server/scenario/target_configs.json`; the target overrides only its model and
URL. `TestTargetConfigsMatchThePlugin` fails when the plugin defaults change.
Regenerate the file with
`go test ./scenario -run TestTargetConfigsMatchThePlugin -update`, then
re-record the targets that turn stale.

Each run of a scenario for a target has one of three outcomes:

- **scored**: every request got its recorded response.
- **stale**: a request differs from the one recorded for its step. The report
  prints the first difference, with the targets and step. A stale step after a
  scored one is flagged `engine regression?`: the earlier requests are
  unchanged, which points at a change of the engine, such as another cursor
  after an accept, rather than of the prompt.
- **missing**: a request was never recorded for its step.

Stale and missing runs are left out of the scores, counted per target in
`server/eval/baseline.json`, and listed with the command that records them.

### Scoring

- **deltaChrF**: edit quality (character n-gram F-score on the diff region,
  0–100)
- **Show rate**: fraction of quality scenarios where a completion was shown
- **Quiet rate**: fraction of suppress scenarios correctly producing nothing
- **First stage**: for targets that stream, the mean share of the answer
  received when the first stage showed, 100% when it showed only at the end;
  lower shows earlier
- **Score**: `deltaChrF × gateScore / 100` where
  `gateScore = 2 × showRate × quietRate / (showRate + quietRate)` (harmonic
  mean)

Score covers the scored runs of a target, Coverage counts them out of all its
runs. Targets with different coverage are not compared like for like: Common is
the score on the common set, the runs scored for every target with a score.

### Baseline

`server/eval/baseline.json` is committed and acts as a regression ratchet: per
target, the metrics and the scored, stale and missing counts. From the
repository root:

```bash
just eval                              # writes the baseline when nothing regressed
git diff server/eval/baseline.json     # review changes
git add server/eval/baseline.json      # commit alongside your code changes
```

A lower score, or more stale, missing or failed runs, is a regression:
`just eval` exits 1 and leaves the baseline as it is. Fix it, or pass `--accept`
once the regression is intended (e.g. a prompt change, until its runs are
re-recorded). CI runs `just eval-check`, which fails on any difference from the
committed baseline.

### Recording

Cassettes are never recorded automatically. Recording hits the real APIs and
runs the scenarios through the engine and the provider as replay does, so the
recorded requests are those replay sends. It merges into the existing cassette:
a recorded run replaces every interaction of that run. `--scenario` takes a
scenario ID with or without its `@row:col` position. `--missing` selects the
missing runs and `--stale` the stale ones; re-record stale runs only once their
differences are intended, or the recording hides an engine regression.

```bash
# Record the missing runs of a target; --stale also re-records its stale runs
CURSORTAB_EVAL_API_KEY=$KEY just eval-record <target> [--stale]

# Local targets (sweep, zeta) also need the model server URL
CURSORTAB_EVAL_URL=http://localhost:8000 CURSORTAB_EVAL_API_KEY=unused just eval-record zeta-2

# Re-record one scenario
just eval-rerecord <target> <scenario>

# Copilot (a running nvim with Copilot attached)
just eval-record-copilot /tmp/nvim.sock --missing [--stale]
```

Start the Neovim for Copilot with `nvim --listen /tmp/nvim.sock`. Copilot
records by driving the Neovim buffer: it opens the buffer as it was before the
scenario `history`, makes the history edits so that Copilot receives them as
changes, and requests at each `request-completion` step, applying the edits on
`accept`. History edits of other files, or whose text is not once in the buffer
(an excerpt of the file), are skipped with a note.

### Adding a New Provider Type

1. Implement `SetHTTPTransport(rt http.RoundTripper)` on the provider's HTTP
   client.
2. Add a case in `BuildProviderForTarget` (`server/scenario/factory.go`).
