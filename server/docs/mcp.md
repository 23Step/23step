# MCP server

`mcp.23step.com` is the only remote MCP server. `api.23step.com` and `app.23step.com` do not mount `/mcp`. `STEP23_SERVE_MCP` must be `1` to mount it; unset fails closed. Transport is stateless streamable HTTP: one JSON-RPC `POST /mcp`. There is no long-lived SSE session. A notification with no id returns 202. Normal tool calls use a 45-second handler timeout; opt-in blocking `ask_user_in_23step` calls extend the per-request handler and write deadline up to 240 seconds (with a 300-second Cloud Run request timeout and 32 concurrency on `step23-mcp`).

## Authentication (MCP OAuth 2.1 + API keys)

`mcp.23step.com` supports **both** native **MCP OAuth 2.1** (aligned with the MCP 2025-11-25 Authorization specification) and static API keys (`Authorization: Bearer st_...`), resolving both into one unified principal `{user_id, org_id, scopes}`.

### OAuth 2.1 (default for Antigravity, Claude Code, Cursor, Codex, Gemini CLI)

A missing or invalid credential on `/mcp` (or `/mcp/plugins*`) returns `401` with an RFC 9728 Protected Resource Metadata challenge:

```
WWW-Authenticate: Bearer realm="mcp", resource_metadata="https://mcp.23step.com/.well-known/oauth-protected-resource/mcp"
```

Insufficient scopes return `403` with `error="insufficient_scope"` and the required `scope` parameter for step-up authorization.

- **Protected Resource Metadata (RFC 9728):** `GET https://mcp.23step.com/.well-known/oauth-protected-resource` (and path-scoped `/.well-known/oauth-protected-resource/mcp*`) advertises `authorization_servers: ["https://app.23step.com"]` and supported scopes (`runs:read`, `runs:write`, `plugins:read`, `plugins:comment`, `plugins:tasks`, `plugins:write`).
- **Authorization Server (`https://app.23step.com`):**
  - Metadata: `GET /.well-known/oauth-authorization-server` and `GET /.well-known/openid-configuration` (advertising `client_id_metadata_document_supported: true`, `code_challenge_methods_supported: ["S256"]`, `authorization_response_iss_parameter_supported: true`).
  - Client Discovery: **Client ID Metadata Documents (CIMD)** over HTTPS (with SSRF private-IP filtering) plus constrained **RFC 7591 Dynamic Client Registration** (`POST /oauth/register`, restricted to RFC 8252 loopback redirect URIs and allowlisted harness callbacks).
  - Authorization & Consent: `GET/POST /oauth/authorize` uses Google Sign-In strictly for user authentication, renders a CSRF-protected consent screen, requires PKCE `S256`, binds RFC 8707 `resource` indicators (`https://mcp.23step.com`), and returns RFC 9207 `iss` in the redirect.
  - Token & Revocation: `POST /oauth/token` issues short-lived `sto_` access tokens (1 hour, audience-verified on `mcp.23step.com`) and rotating `str_` refresh tokens (30 days, with OAuth 2.1 reuse detection revoking the entire token family). `POST /oauth/revoke` implements RFC 7009 token revocation.
  - Client tokens are never forwarded to GCS, Stripe, or Google.

### API keys (`st_...`)

Before DNS, the server also accepts the three Cloud Run `*.run.app` hosts listed in `STEP23_ALLOWED_HOSTS`. Any other `*.run.app` host is rejected.

Static keys are `Authorization: Bearer st_...` only. `token`, `access_token`, `api_key`, and `key` in the query string are rejected with 400. The server stores `sha256` of the key as hex, looks it up by the first 11 characters, and lists only the last 4. An MCP key has `runs:read` (`steps:read` is accepted as a legacy alias). A `runs:write`-only key cannot call the read tools. `annotate_run` also requires `runs:write`, so the key needs both scopes. A read key cannot upload.

## Progressive disclosure, caching, and multimodal efficiency

- **Token-lean `tools/list` surface:** Keys with `runs:read` receive only the 6 high-leverage read tools (`get_run_summary`, `inspect_step`, `search_run_logs`, `get_step_image`, `recall_memory`, `list_watchtower_inventory`) with concise schemas and short parameter keys (`run_id`, `session_id`, `view`, `step`, `offset`, `limit`, `grep`, `fields`, `mode`, `repo`, `source`). Keys that also carry `runs:write` additionally advertise `set_run_prompt`, `record_command`, and `annotate_run`, plus **`ask_user_in_23step` strictly when opted in** (via `23step mcp install --ask-in-23step`, `?ask=1`, `X-23step-Ask: 1`, or **Answer agent questions in 23step UI (opt-in)** in Settings — off by default). API keys (`runs:write`, `ui`, or `runs:read`) cannot mint additional tokens. Legacy tool names (`get_step_summary`, `inspect_moment`, `search_step_logs`, `get_moment_image`, `set_step_prompt`, `annotate_step`, `list_steps`, `get_step`, `get_step_sheet`, `get_frame`, `get_step_preview`, `get_contact_sheet`, `search_steps`, `search_memory`) remain callable in `tools/call`.
- **Index first, drill-down second:** `get_run_summary` returns a `<400`-token Run Manifest (status, session/agent/repo metadata, exit codes, modified file paths, compact annotations, and 1-line step summaries) with zero raw stdout, stack traces, full files, or inline base64 images. Omitting `run_id` lists runs (or grouped sessions when `view="sessions"`). Slices of `20+` steps serialize as positional arrays under `step_columns` plus a single-header tabular text block, cutting JSON key overhead by 40–60%.
- **Server-side log cleaning & unified diffs:** `inspect_step` and `search_run_logs` strip ANSI escape codes and `\r` progress-bar spam, collapse consecutive identical lines (`[repeated 42 times]`), project file-edit/write tool calls into unified git diffs (`@@ -line,count +line,count @@`) instead of full files, and apply `grep` + `offset`/`limit` pagination before tokens enter LLM context.
- **Prompt-cache byte determinism:** `initialize`, `tools/list`, `resources/templates/list`, static summary headers, and HMAC-derived untrusted boundary tags (`<<UNTRUSTED <tag> ... <tag> UNTRUSTED>>`) are byte-identical across repeated calls so host KV-caches hit consistently.
- **Image downscaling, WebP/JPEG re-encoding, ROI crop, `audience`, DOM fallback, and pHash deduplication:**
  - Screenshots are referenced via `has_screenshot: true`, dimensions, compact DOM/UI summaries, and `resource_link` URIs (`23step://runs/{run_id}/steps/{step}/screenshot` and `.../dom`), never inlined in bulk.
  - `get_step_image` and `resources/read` downscale captures to `1280px–1568px` max on the long edge, re-encode PNG to WebP or JPEG (quality `78`, within `75–82`), support ROI `crop` (`{x,y,w,h}`) and `element_selector`, set MCP `annotations.audience` (`["assistant"]` for inspection or `["user"]` for human GUI review), and pair a compact accessibility/DOM text snapshot so CLI hosts (such as Claude Code) retain screen context when `ImageContent` is dropped.
  - Screenshots are fingerprinted at capture and read time with SHA-256 and a 64-bit 2D-DCT perceptual `pHash`; visually identical steps store a pointer (`identical_to_seq` / `identical_to_step`) instead of re-transmitting duplicate image bytes.

## Tools

Read tools are `readOnlyHint: true`. `annotate_run` is not. The server never reads an org id or a user id from tool arguments. A run the caller cannot see, or cannot write, is a tool error whose text is `not found`.

Titles, URLs, comments, logs, and pixels are untrusted. They are returned as typed fields. The text rendering fences them with an unforgeable HMAC boundary tag, `<<UNTRUSTED <tag>` through `<tag> UNTRUSTED>>`.

| Tool | Result |
| --- | --- |
| `get_run_summary` | Compact `<400`-token run manifest accepting a run ID or `https://app.23step.com/s/<id>` link (omit `run_id` to list recent runs, or pass `view="sessions"` to list grouped sessions): status, duration, session/agent/repo metadata, exit codes, modified files, annotations, and a 1-line step index without raw logs or base64 images. |
| `inspect_step` | Drill into one 1-based step: ANSI-stripped logs, unified git diffs, DOM/accessibility snapshot, and screenshot resource URI with server-side `grep` and line `offset`/`limit` pagination. |
| `search_run_logs` | Regex or keyword search across cleaned logs, commands, unified diffs, DOM snapshots, and annotations in one run (or across accessible runs when `run_id` is omitted). |
| `get_step_image` | Fetch a downscaled (`<=1280–1568px`) WebP/JPEG capture for one 1-based `step` (or `mode="sheet"` / `mode="preview"`) with optional ROI `crop`/`element_selector`, MCP `audience` annotation, and paired CLI/DOM text fallback. |
| `recall_memory` | Shared Team Brain hybrid semantic + keyword retrieval (Reciprocal Rank Fusion over `pgvector` `halfvec(768)` + `tsvector` GIN / FTS5) across past runs, error-to-fix paths, decisions, human notes, and completed plugin docs (`adr` / legacy `lore`, `lastlook`, `debtradar`, `stride`, `schemawatch`, `aegis`, `shiplog`, `guidecraft`, `skilled`). Respects org RLS and private/squad/team/org visibility. |
| `list_watchtower_inventory` | Read-only org Watchtower inventory of passively discovered MCP servers, MCP tools, built-in tools, skills (`SKILL.md`), standing rule files, and hooks with live policy posture (`allowed`/`ask`/`deny`/`unlisted`), schema drift counts & summaries, blast-radius reach, and static hygiene risk flags (`unpinned_npx`, `plaintext_http`, `lan_bind`, `wildcard_auto_approve`). |
| `list_steps` | Compact rows for steps the caller owns, plus steps with discoverability `team` whose visibility is `team` or `public`. Hidden and private steps owned by someone else are omitted. `mine` narrows to the caller. `team` narrows to discoverable steps. `author`, `query`, `prompts_only`, and `session_id` narrow further (`query` searches every stored step text; `prompts_only` restricts `query` to user prompts). `limit` is at most 50. Each row includes the stored prompt. Agent notes are not included in the list. |
| `get_step` | Compact metadata, the stored prompt, legacy `sheets` index, annotations, comments, a frame index, command headers, and lightweight telemetry `events` headers for one step the caller can open by id or link. Raw telemetry `text`, `args`, and `result` strings are omitted by default in favor of `inspect_moment`; pass `include_text=true` only when raw event strings are needed. Inside the org that includes a teammate's hidden step. Visibility still applies on the step page: `private` is the owner, `team` is org members, `public` is anyone with the link. Whoever can see the step can see its prompt. `previous_step_id`, `next_step_id`, and `session` walk successive prompts in that conversation, in `created_at` order, same owner and org only. No image bytes. `frame_limit` is at most 100. `expires_at` is when the step leaves the org's retention window. `structuredContent` uses output schema `23step.step/v3`, plus a short text rendering. |
| `get_step_sheet` | One `1568×980` 2×2 contact-sheet image (`<= 300 KB` lossless WebP or high-quality JPEG) packing 4 chronological cells per image across 1:1 click-cropped screenshots, shell commands, and paginated telemetry text cards (`user_prompt`, `thought`, `tool_call`, `tool_result`, `assistant_response`, `subagent`, `session`). Long telemetry payloads paginate across up to 4 consecutive cells (`p. 1/K`) so context is never silently cut off. Pass `id` and 1-based sheet number `n`. Same visibility as `get_step`. |
| `get_frame` | One inline base64 image. `size` is `thumb` (about 320px), `medium` (about 1024px, the default), or `full` (capped). Optional `crop`. `branch` reads that actor's frame; omit it, or pass `main`, for the original line. Also a short-lived signed URL as a `resource_link`. `kind=command` returns the command text instead of an image. |
| `get_step_preview` | One still grid of up to 40 sampled timeline entries, including commands. Cells are labeled with their seq and the click or key trigger. Same visibility as `get_step`. |
| `get_contact_sheet` | Alias of `get_step_preview`. Same grid, same arguments (`id` or `step`). |
| `search_steps` | Same visibility as `list_steps`. Searches name, prompt, source, agent trace events (prompts, responses, thoughts, tool calls and results), commands, frame app, URL, window title, and agent notes. Postgres uses stored `tsvector` GIN indexes and SQLite uses FTS5. It does not search pixels. Rows include the stored prompt. |
| `set_step_prompt` | Stores the user prompt that started the step and the `session_id` that chains successive prompts for the same owner. Call it once at the start. The prompt is redacted like a command (secrets, tokens, emails) and capped at 16 KB. Whoever can see the step can see the prompt. `steps:write` is required. `destructiveHint` is false. `session_id` is not `correlation_id`. |
| `record_command` | Records one shell command on the caller's active run, or on `run_id` when that is set. Call it after every command. Do not send stdout or stderr. `steps:write` is required, and the MCP endpoint still requires `steps:read`. `destructiveHint` is false. The command is redacted and capped at 8 KB. Ten commands a second per key. |
| `annotate_step` | Appends an agent note onto one existing frame (`description_source=agent`). A frame holds at most 2000 runes of notes. Arguments are `step` (or `id`), optional `seq` (latest frame when omitted; a seq past the last frame is rejected), and `text` (500 runes, control characters stripped). `destructiveHint` is false. Requires `steps:write` and org membership. A public step is not writable by another org. |
| `ask_user_in_23step` | **Strictly opt-in** interactive question tool (advertised only when opted in via `23step mcp install --ask-in-23step`, `?ask=1`, `X-23step-Ask: 1`, or **Answer agent questions in 23step UI (opt-in)** in Settings; requires `runs:write`). Renders 1–4 single-select, multi-select, or free-text questions inside the **23step Web Live Widget**, **Step Replay page**, and **23step Desktop Overlay**, and blocks until the user responds or the configured timeout elapses (default `60s`, configurable `15s`–`240s` in Settings). On dismiss (**Answer in harness** / `×`) or timeout, the question card automatically closes and returns `fallback_to_harness: true` so the agent immediately re-asks in its native harness UI (pass `keep_pending: true` to keep the card open and resume via `question_id`). Only the owning user (or org admin) can view or answer a question; user replies are returned as structured JSON plus HMAC-fenced text (`<<UNTRUSTED uq:...>>`). |

## Plugin MCP API (`lastlook`, `aegis`, `polygraph`, `attest`, `adr`, `stride`, `debtradar`, `guidecraft`, `schemawatch`, `testforge`, `shiplog`, `techradar`, `skilled`)

Plugin collaboration over MCP uses dedicated, least-privilege scopes separate from raw `runs:read` / `runs:write` (via either MCP OAuth 2.1 or scoped `st_...` API keys):

- `plugins:read`: fast plugin summary reading, deep task/section inspection, `23step://plugins/{plugin}/{id}/{summary|tasks}` resources, and native MCP `prompts/list` & `prompts/get` ready-made prompts.
- `plugins:comment`: write comments (including inline text quote anchors and pinned image/diagram coordinates) on plugin documents or specific identified tasks (`comment_plugin`), shared live in the same thread as human Web UI comments.
- `plugins:tasks`: mark identified plugin tasks/problems as done or reopened with optional resolution notes (`complete_plugin_task`), shared live with the Web UI task checklist.
- `plugins:write`: shorthand granting both `plugins:comment` and `plugins:tasks`.

Endpoints:
- `POST /mcp` — advertises plugin tools alongside run tools when the principal carries `plugins:*` scopes.
- `POST /mcp/plugins` — plugin-only MCP surface across all collaboration plugins (rejects callers lacking `plugins:*` scopes).
- `POST /mcp/plugins/{plugin}` — plugin-pinned MCP surface (`lastlook`, `aegis`, `polygraph`, `attest`, `adr` [legacy alias: `lore`], `stride`, `debtradar`, `guidecraft`, `schemawatch`, `testforge`, `shiplog`, `techradar`, or `skilled`) that defaults `plugin` automatically across tools, prompts, and resources.

| Plugin Tool / Method | Scope | Result |
| --- | --- | --- |
| `get_plugin_summary` | `plugins:read` | Fast `<450`-token summary: verdict, score, TLDR, identified tasks/problems (`id`, `severity`, `title`, `done`, `comment_count`, `prompt_name`), and recent human + MCP comments. Omit `id` to list plugin documents across one or all plugins. |
| `inspect_plugin_doc` | `plugins:read` | Drill into a specific `task_id` (full problem, grounded evidence, remediation, **ready-made AI prompt**, and task comments) or paginated `section` (`tasks`, `markdown`, `structured`, `comments`, `extra`, `all`) with `grep` + `offset`/`limit`. |
| `comment_plugin` | `plugins:comment` | Post a redacted comment (`<=4000` runes, `author_kind="mcp"`) on a plugin document, specific `task_id`, quoted text anchor (`anchor_kind="text"`), or pinned image/diagram coordinate (`anchor_kind="media"`, `x`, `y`). |
| `complete_plugin_task` | `plugins:tasks` | Mark an identified plugin task as `done` (`true` default, or `false` to reopen) with an optional `note` (`<=1000` runes). |
| `prompts/list` & `prompts/get` | `plugins:read` | Native MCP ready-made coding-agent prompts (`resolve_<plugin>_task` templates plus concrete `<plugin>:<id>:<task_id>` prompts for open tasks across every plugin). |

There is no MCP delete tool. Deleting a step is `DELETE /runs/{id}` for the owner, not an agent action.

`correlation_id` on `POST /runs`, frame uploads, `record_command`, and `annotate_step` puts every matching entry in one run. Each entry can name a `branch`, its parent, and the frame or command it forked from. Sequence numbers are per branch. `received_at` is the server clock, so client clocks can disagree.

`prompt` and `session_id` are separate from `correlation_id`. Send them on `POST /runs` or with `set_step_prompt`. `session_id` orders successive prompts for one owner inside one org by `created_at`. `previous_step` (or `parent_run_id`) names the earlier run explicitly. A previous step in another org, or owned by someone else, is rejected. Subagent branches inside one run stay on `correlation_id`. The prompt is stored and shown to whoever the step is shared with.

Only a signed-in human session can mint a run-scoped upload token (`POST /runs/{id}/upload-token`); write and `ui` API keys cannot create tokens. The token starts with `up_`, lasts at most 24 hours, and can only write frames and commands on that run. It cannot read, delete, mint tokens, or touch another run. Subagents use it on the HTTP API. It is not an MCP credential.

At most one full image is returned per call. The response is capped (default 1.5 MB). Over the cap, the image is scaled down until it fits.

Signed media URLs are HMAC capability URLs, TTL two minutes, minted for that caller. They are not API keys.

## Isolation and limits

Authorization is a repository function that requires `org_id` from the principal. Postgres also forces row-level security on `runs` and `audit_log`, and each of those statements sets `app.org_id` inside a transaction. Tests use sqlite, which has no RLS, and assert the repository predicate: another org's step is not found.

Rate limits are token buckets in the same database (`meters`), shared by every Cloud Run instance. There is a per-key and a per-org requests-per-minute bucket, and an org image-bytes-per-day bucket. A limited call is a tool `isError` whose text includes `retry-after` seconds. The same rows are the usage record for a future Stripe meter. No metered price is sent to Stripe yet.

Each MCP read appends an audit row: org, key, user, tool, step, bytes.

The `Origin` header, when present, must be `https://mcp.23step.com`, `https://app.23step.com`, or a localhost origin.

`initialize` answers with the requested protocol version when it is `2025-11-25`, `2025-06-18`, `2025-03-26`, or `2024-11-05`. Any other requested version, including a newer one, gets `2025-11-25` and no JSON-RPC error. The client decides whether to continue. Later requests may send `MCP-Protocol-Version`. A missing header, a supported date, a newer or unknown value, and a comma-separated list are all accepted.

## Cursor

The repo root `.cursor/mcp.json` is the project config. It uses Cursor's `${env:NAME}` interpolation and does not contain a key:

```json
{
  "mcpServers": {
    "23step": {
      "url": "https://mcp.23step.com/mcp",
      "headers": {
        "Authorization": "Bearer ${env:STEP23_MCP_KEY}"
      }
    }
  }
}
```

## Claude Desktop

Install the signed `23step` CLI (`brew install 23step/tap/23step` or our signed APT/RPM repos) and run `23step login` (or save a `runs:read` key to `~/.config/23step/mcp-key`), then add `23step mcp-proxy` to `claude_desktop_config.json` (zero `npx` / Node.js):

```json
{
  "mcpServers": {
    "23step": {
      "command": "23step",
      "args": ["mcp-proxy"]
    }
  }
}
```

Standalone fallback without the `23step` CLI (pinned `mcp-remote@0.17.2`):

```json
{
  "mcpServers": {
    "23step": {
      "command": "npx",
      "args": ["-y", "mcp-remote@0.17.2", "https://mcp.23step.com/mcp", "--header", "Authorization: Bearer st_REPLACE_WITH_A_READ_KEY"]
    }
  }
}
```

Prefer OAuth 2.1 (`23step login`). If using a static API key fallback, create the key on `https://app.23step.com/app/account` with scope `runs:read` (the MCP option). Set it as `STEP23_MCP_KEY` (or `~/.config/23step/mcp-key`) locally, and as a Cursor cloud agent secret for this repository. Do not commit it, and do not use an upload-only key.
