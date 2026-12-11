# Frontend protocol

The server (`server/`) is the completion engine. A frontend is the editor that
shows its completions: the Neovim plugin (`lua/cursortab/`) is one. Each
frontend starts its own server and talks with it over the stdin and stdout of
the server. The server exits when its stdin closes.

The frontend starts the server as
`cursortab-server -log <dir>/cursortab-<pid>.log`, with the process id of the
editor: the directory holds the state of the server, which removes there the
week-old logs of editors that exited.

The Go types are in `server/protocol`; this page describes the exchange.

## Transport

Messages are [JSON-RPC 2.0](https://www.jsonrpc.org/specification), each
preceded by a `Content-Length` header, as in LSP:

```
Content-Length: 52\r\n
\r\n
{"jsonrpc":"2.0","method":"event","params":{...}}
```

Both sides send requests and notifications. The server handles the messages of
the frontend one at a time, in the order they came. Each side answers a request
it does not know with the error `-32601` and ignores a notification it does not
know. Text is UTF-8: the server replaces invalid bytes.

`doc` is a string. Fields this page calls optional are left out when empty;
others are always present.

Positions: lines (`row`, `line`) are 1-indexed, columns are 0-indexed byte
offsets, except where a field says otherwise.

## Session

The frontend starts with the `initialize` request:

| Field          | Meaning                                                                                   |
| -------------- | ----------------------------------------------------------------------------------------- |
| `protocol`     | The protocol version the frontend speaks: 2                                               |
| `client`       | `{name, version, os}` of the editor, for logs and telemetry                               |
| `capabilities` | `{diagnostics, syntax, related, copilot, windsurf}`: the optional requests it answers     |
| `config`       | The session options the user set: provider and behavior (`Session` in `server/config`)    |

The server fills in the defaults of the options the frontend leaves out, some of
which depend on `provider.type`, so a frontend sends only what its user chose.
An unknown option is an error.

The result is `{pid, version, log, config}`: the server process, its version,
the path of its log, and the session options in effect, defaults included and
without `provider.api_key`. On an error, such as another protocol version or an
invalid configuration, the server answers with the error and exits. The server
sends nothing before this answer.

Messages sent after `initialize` reach the session: the frontend does not wait
for the answer.

## Documents

The server has one current document: the one the user edits. The frontend sends
it in full with the `document/open` notification:

| Field       | Meaning                                                         |
| ----------- | --------------------------------------------------------------- |
| `doc`       | Identifies the document for the frontend                        |
| `version`   | Grows with every change of the text: equal versions, equal text |
| `path`      | Absolute file path, or a name for a document that is not a file |
| `workspace` | Absolute path of the project root                               |
| `language`  | Such as `go`, empty when unknown                                |
| `lines`     | The text                                                        |

It sends it when the user enters a document, when its path, language or
workspace changes, and when the server asks for it. Opening another document
drops what the server shows and computes for the previous one.

Each change of the text of the current document follows as a `document/change`
notification `{doc, version, changes}`: each change `{start, end, lines}`
replaces the lines `[start, end)`, 0-indexed, with `lines`, in order. `version`
is the version once they are applied. A document has at least one line: changes
that leave none leave one empty line, as in an editor.

The frontend sends the changes of the current document as they happen, its own
edits included, and before the event that comes with them. How it splits them
into `document/change` notifications is up to it: the event names the version
once they are all applied.

### Resync

When the server cannot apply a change, or an event names another version than
its copy has, it drops what it shows and sends the `resync` notification
`{doc}`. It then ignores the changes and events of that document until the
frontend sends it again with `document/open`.

## Events

The `event` notification `{type, state}` reports what the user did. `state` is
the editor once they did it:

| Field      | Meaning                                                                                                                                        |
| ---------- | ---------------------------------------------------------------------------------------------------------------------------------------------- |
| `doc`      | The current document                                                                                                                           |
| `version`  | Its version                                                                                                                                    |
| `row`      | Cursor line                                                                                                                                    |
| `col`      | Cursor column                                                                                                                                  |
| `mode`     | `insert` (also typing over text) or `normal`                                                                                                   |
| `modified` | Changed since last written                                                                                                                     |
| `viewport` | `{top, bottom}`: the lines of the first and last rows of the window, inclusive; `bottom` is past the end of a document shorter than the window |
| `shown`    | The display id the event is about, 0 for other events                                                                                          |

| Type                 | When                                                       |
| -------------------- | ---------------------------------------------------------- |
| `text_changed`       | The user changed the text                                  |
| `cursor_moved`       | The user moved the cursor without changing the text        |
| `insert_enter`       | Insert mode starts                                         |
| `insert_leave`       | Insert mode ends                                           |
| `esc`                | The user dismisses what is shown                           |
| `trigger_completion` | The user asks for a completion                             |
| `accept`             | The frontend applied the `accept` edit of display `shown`  |
| `partial_accept`     | The frontend applied the `partial` edit of display `shown` |
| `display_failed`     | The frontend could not show display `shown`                |
| `file_synced`        | The document was written or read: it equals its file       |

The frontend's own edits, applied for an accept, send no `text_changed` or
`cursor_moved` event. The state of an `accept` or `partial_accept` is the editor
once the edit applied, its cursor included.

## Displays

The server shows one display at a time with the `show` notification:

| Field     | Meaning                                                                        |
| --------- | ------------------------------------------------------------------------------ |
| `doc`     | The document it is for                                                         |
| `version` | The version it was made for                                                    |
| `id`      | Display id. A completion shown again after typing or a partial accept keeps it |
| `kind`    | `completion`, or `target`: a line the cursor can jump to                       |
| `groups`  | The changes of a completion, in the order to render them; optional             |
| `line`    | The line of a target; optional                                                 |
| `accept`  | The edit that accepts the display                                              |
| `partial` | The edit that accepts the next part of a completion; optional                  |

A `show` replaces what is shown. `clear` removes it. The server sends either at
any time, as when a request it made in the background answers. The frontend
drops a `show` for another document or version than the current one, and removes
what it shows: the change that made it stale is on its way to the server, which
shows again or clears.

The next part that `partial` accepts is the next word of an appended line, a
deleted run of lines, or the next line of the first change; its cursor ends
after it. When the completion is that one part, `partial` accepts all of it, as
`accept` does, though its cursor can differ.

### Groups

| Field                    | Meaning                                                                                  |
| ------------------------ | ---------------------------------------------------------------------------------------- |
| `type`                   | `modification`, `addition` or `deletion`                                                 |
| `buffer_line`            | First line of the group in the document                                                  |
| `start_line`, `end_line` | Lines of the group within the completion, inclusive                                      |
| `lines`                  | New text                                                                                 |
| `old_lines`              | Text it replaces (modifications)                                                         |
| `render_hint`            | `append_chars`, `replace_chars` or `delete_chars` for a change within one line; optional |
| `col_start`, `col_end`   | Byte columns of that change                                                              |

How to lay out a modification, beside the old lines or below them, is up to the
frontend.

### Accepting

The user accepts what they see. On the accept key, the frontend applies the
`accept` edit (or `partial`) when the document is at the `version` of the show
and the user has not moved since, then sends `accept` (or `partial_accept`) with
`shown` set to the display id. Otherwise the display is about to be shown again
or cleared: the frontend takes the key without effect.

The server checks that the document changed as the edit does, and moves on: it
shows the next part, the next stage, or a cursor target, or clears. An accept it
cannot match, as for a display it replaced meanwhile, counts as typing. Either
way, it answers every `accept` and `partial_accept` with a `show` or a `clear`:
until then, the frontend can take a repeated accept key without effect. More can
follow, as a cursor target once a background request answers.

An edit is a list of operations, applied in order:

| `op`        | Fields                                | Effect                                                        |
| ----------- | ------------------------------------- | ------------------------------------------------------------- |
| `set_lines` | `start`, `end`, `lines`               | Replace lines `[start, end)`, 0-indexed                       |
| `set_text`  | `row`, `start_col`, `end_col`, `text` | Replace bytes `[start_col, end_col)` of line `row`, 0-indexed |
| `cursor`    | `row`, `col`                          | Move the cursor; `row` is 1-indexed                           |
| `jump_mark` | -                                     | Remember the cursor position, for the editor's jump back      |
| `center`    | `row`                                 | Scroll to show line `row` in the middle; 1-indexed            |

`jump_mark` and `center` only change the view: a frontend without them skips
them. The text of `set_text` has no newline.

## Status

The `status` notification `{state, pending}` reports the engine state, such as
`Idle` or `HasCompletion`, and whether a request is in flight, for statuslines.

The `settle` request, without params, answers `{state}` once the server handled
every message before it and nothing is in flight. Tests use it.

## Context

The server asks for optional context with requests, only with the capability the
frontend declared. Each answer has a 2 s deadline, after which the server goes
on without it.

| Request               | Capability    | Params                     | Result                                                             |
| --------------------- | ------------- | -------------------------- | ------------------------------------------------------------------ |
| `context/diagnostics` | `diagnostics` | -                          | `[{message, source, severity, range}]`; `range` lines 0-indexed    |
| `context/scopes`      | `syntax`      | `{row, col}`               | Syntax node types from the position up to the root                 |
| `context/symbols`     | `syntax`      | `{row, col, max_siblings}` | `{enclosing_signature, siblings, imports, syntax_ranges}`, or null |
| `context/related`     | `related`     | -                          | `[{path, lines}]`: text related to the current document            |

`context/related` gives what the frontend knows the document relates to, most
relevant first, such as the files it references or, for a chat prompt, the
conversation. `path` names each for the model and need not exist. The providers
that read the recent files get them first, as just accessed, within the same
limit.

The `copilot` and `windsurf` providers run through the language server of their
editor plugin, so they need their capability:

| Request         | Params    | Result                                                                                             |
| --------------- | --------- | -------------------------------------------------------------------------------------------------- |
| `copilot/nes`   | `{focus}` | The edits Copilot suggests at the cursor of the current document, or null without a Copilot client |
| `windsurf/info` | -         | `{healthy, port, api_key}` of the Windsurf language server                                         |

With `focus`, the frontend first tells Copilot that the document has the focus.
The server sets it on the requests about a document until one gets edits.
