# Agent notes

An agent note is text stored on one frame as `frame_meta.description` with `description_source = agent`. It is not a model call. 23step does not send the note, the frame, or the step to a model provider.

Notes are capped at 500 runes. Control characters are stripped. Newlines and tabs become spaces.

Search covers the note, the step title, the app, the window title, and the URL. On Postgres that column is a generated `tsvector` with a GIN index, added by schema version 2. The migrate job applies the `ALTER` and backfills `frame_meta.title` from the step name in one transaction. Row-level security stays on; the migrator uses the `migrator_all` policy and the runtime role does not. The API, app, and MCP services only check that version 2 is present.

## Daemon

`23step start` listens on a Unix socket at `$XDG_DATA_HOME/23step/23step.sock` (or `~/.local/share/23step/23step.sock`). The state directory is `0700` and the socket is `0600`. The daemon accepts a connection only when the peer uid is its own uid.

```sh
23step note "saved the draft"
```

The note is attached to the next captured frame. If no frame arrives within 2 seconds and a frame already exists, it is posted to that latest frame with `POST /runs/{id}/frames/{seq}/note`. If no frame exists yet, it waits for the next one.

## MCP

`annotate_run` (legacy alias `annotate_step`) takes `run_id` / `run` (an id or a `/s/<id>` URL), optional `seq`, and `text`. Omit `seq` to use the latest frame (or store a run-level note when the run has no frames yet). Omit `run_id` to target the key's active run. The key needs `runs:read` to call MCP and `runs:write` to annotate. The run must belong to the key's org. Public visibility does not grant the write.

## Claude Code

This is documentation for a hook you can install yourself. The repository does not register the hook and does not call a model.

A Claude Code command hook can queue a note through the local socket:

```json
{
  "hooks": {
    "PostToolUse": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "23step note \"claude-code tool finished\""
          }
        ]
      }
    ]
  }
}
```

The hook runs only on the machine where `23step start` is already recording. It talks to the socket. It does not send pixels or the note to an API other than the capture upload the daemon already performs.
