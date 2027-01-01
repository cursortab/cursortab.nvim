# Frontend protocol

The server (`server/`) is the completion engine. A frontend is the editor that
shows its completions: the Neovim plugin (`lua/cursortab/`) is one. Each
frontend starts its own server and talks with it over the stdin and stdout of
the server. The server exits when its stdin closes.

The frontend starts the server as
`cursortab -log <dir>/cursortab-<pid>.log`, with the process id of the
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
know. Text is UTF-8: byte columns would not match in a document with invalid
bytes, so the server drops it and gives no completions until the next
`document/open`. It asks for one when the document changes again.

`doc` is a string. Fields this page calls optional are left out when empty;
others are always present.

The protocol takes no editor's model: what an editor does on its own, such as
how it scrolls or marks positions to jump back to, is up to its frontend.

### Positions and edits

A position `{line, col}` is a place in a document: its line, 0-indexed, and a
byte offset in the UTF-8 text of the line. A column past the end of its line
stands for the end of the line, as in LSP. A range `{start, end}` spans from one
position to another, the end excluded. Lines are 0-indexed everywhere.

A text edit `{range, text}` replaces the text of a range with `text`, which can
hold newlines. Both sides change documents with lists of text edits that apply
in order, each to the text the one before left.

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
drops what the server shows and computes for the previous one, including its
pending timers and typing sequence. Switching directly to another document ID
at the same path starts fresh edit and rejection history, even with identical
text.

Each change of the text of the current document follows as a `document/change`
notification `{doc, version, changes}`, where `changes` are text edits. `version`
is the version once they are applied.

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
| `cursor`   | Position of the cursor                                                                                                                         |
| `mode`     | `insert` (also typing over text) or `normal`; an editor without modes is always in `insert`                                                    |
| `modified` | Changed since last written                                                                                                                     |
| `viewport` | `{top, bottom}`: the lines of the first and last rows of the window, inclusive; `bottom` is past the end of a document shorter than the window |
| `shown`    | The display id the event is about, 0 for other events                                                                                          |

| Type                 | When                                                       |
| -------------------- | ---------------------------------------------------------- |
| `text_changed`       | The user changed the text                                  |
| `cursor_moved`       | The user moved the cursor without changing the text        |
| `insert_enter`       | Insert mode starts                                         |
| `insert_leave`       | Insert mode ends, or the editor stops taking typed text    |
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
| `groups`  | The changes of a completion by line, in the order to render them; optional     |
| `accept`  | The edit that accepts the display                                              |
| `partial` | The edit that accepts the next part of a completion; optional                  |

An edit `{changes, cursor}` is the text edits that accept a display, then the
position the cursor moves to, which is optional. The server sends the changes
last first, so each range also holds in the text the display was made for: a
frontend can draw them over that text. The edit of a target only moves the
cursor, to the line the target shows.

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

Groups are the changes of a completion by line, for a frontend that renders them
rather than the edit itself.

| Field                  | Meaning                                                                                  |
| ---------------------- | ---------------------------------------------------------------------------------------- |
| `type`                 | `modification`, `addition` or `deletion`                                                 |
| `line`                 | First line of the group in the document                                                  |
| `lines`                | New text, one per line of the group                                                      |
| `old_lines`            | Text it replaces (modifications)                                                         |
| `render_hint`          | `append_chars`, `replace_chars` or `delete_chars` for a change within one line; optional |
| `col_start`, `col_end` | Byte columns of that change                                                              |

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

The frontend applies an edit as one step of its undo history, and does with the
view what fits its editor: Neovim, for one, marks where the cursor was for the
jump back, and centers the line of a target.

## Status

The `status` notification `{state, pending}` reports the engine state, such as
`Idle` or `HasCompletion`, and whether a request is in flight, for statuslines.

The `settle` request, without params, answers `{state}` once the server handled
every message before it and nothing is in flight. Tests use it.

## Context

The server asks for optional context with requests, only with the capability the
frontend declared. Optional context queries share a 200 ms budget within the
completion request. The server continues without missing context when that
budget expires. The exception is `context/scopes` when the user turned
completions off in some scopes (`behavior.disabled_in`): the server waits up to
2 s for it, and requests no completion without an answer. Superseding a request
cancels its lookups; the frontend may still answer, but the server ignores the
late reply.

| Request               | Capability    | Params                      | Result                                                             |
| --------------------- | ------------- | --------------------------- | ------------------------------------------------------------------ |
| `context/diagnostics` | `diagnostics` | -                           | `[{message, source, severity, range}]`                             |
| `context/scopes`      | `syntax`      | `{line, col}`               | Syntax node types from the position up to the root                 |
| `context/symbols`     | `syntax`      | `{line, col, max_siblings}` | `{enclosing_signature, siblings, imports, syntax_ranges}`, or null |
| `context/related`     | `related`     | -                           | `[{path, lines}]`: text related to the current document            |

Each sibling of `context/symbols` is `{name, signature, line}`, and each syntax
range `{start_line, end_line}`, inclusive: the multi-line syntax nodes around
the position, innermost first.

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
