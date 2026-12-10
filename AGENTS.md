# Instructions for coding agents

## SPEC.md style

SPEC.md is the contract for clients of the uniharness HTTP API. A reader should be
able to write a client from it without reading the Go code. Describe what the
API does now, not how it is implemented or how it used to work.

Before editing, read the section you are changing and one neighboring section,
and match them. After a code change that alters API behavior, update SPEC.md in
the same change.

### Tables

- **One field per row.** Never combine fields in the first column
  (`agent`, `workdir`, `model` in one row is wrong). Each field gets its own
  row and its own description, even when the descriptions are similar.
- Field tables use the columns `Field | Type | Description` for responses and
  `Field | Type | Required | Description` for requests.
- Types are lowercase JSON types: `string`, `bool`, `object`, `string[]`,
  `object[]`.
- `Required` is `yes`, `no`, or a short condition such as `on the first input`.
- Put constraints and defaults in the description, as short sentences:
  "At most 128 characters.", "Default: `ask`."
- Enumerated values go in the description as inline code: `` `allow` or `deny` ``.
  When each value needs its own explanation, give the values their own table
  with one value per row (see "Permission modes" and "Modes").
- Error tables use `Status | When`, with the status written as
  `` `409 busy` `` (HTTP status and error code together).
- Per-agent differences go in a table with one column or one row per agent,
  not in prose.

### Endpoints

- Each endpoint is a `###` heading holding the method and path in code:
  `` ### `POST /v1/sessions/{id}/cancel` ``. Separate endpoints with `---`.
- Add every endpoint to the table under "Endpoints", linking the path to its
  heading anchor.
- Order within an endpoint: one or two sentences on what it does, example
  request, request field table, example response, response field table,
  errors.
- Examples are `json` code blocks. A response example starts with the status
  line (`200 OK`) followed by the body.
- Use realistic example values and shorten long ones with `…`.
- An endpoint with one or two errors states them in a sentence
  ("`404 not_found` if the session does not exist."); more than that gets a
  table.

### Wording

- Present tense, active voice, short declarative sentences: "Closes the
  session", "The stream ends after…".
- The server is "uniharness"; the caller is "the client"; the CLI being wrapped is
  "the agent". Use the product names "Antigravity", "Claude Code" and "Codex"
  in prose and the ids `agy`, `claude`, `codex` in code, in that order.
- Put everything a client types or receives in backticks: field names, values,
  status codes with their error code, headers, flags (`-allow-bypass`), paths.
- Introduce a concept in bold once (**session**, **inputs**, **events**) and
  use the same word for it everywhere after.
- Cross-reference with anchor links instead of repeating a definition:
  `See [permissions](#permissions).`
- State limits as exact numbers with units (`2 MiB`, `8,192 bytes`,
  `10,000 events`) and also list them in the "Limits" table.
- Describe server flags by name and default: `` `-input-timeout` (default 30 minutes) ``.
- No "currently", "new", "now supports" or other history. No implementation
  detail unless a client can observe it.

### Layout

- Wrap prose and list items at about 78 columns. Table rows stay on one line
  however long they get.
- Use bullets for independent rules and numbered lists only for sequences.
- Flows are shown as a plain code block with `→` between steps.
- `##` for top-level topics, `###` for endpoints and subtopics, `####` for
  parts of an endpoint (Request, Result, Errors).

### Checklist for a change

1. Field added or changed: its own row in every table that lists the object,
   and in the JSON examples.
2. New error: the endpoint's errors and the global "Errors" table.
3. New limit: the field's description and the "Limits" table.
4. Agent behavior changed: the "How each agent implements them" table.
5. New event type or event field: the envelope table and the `type` table
   under "Events".
