# Step link

A step is one shared agent run. A step link is its URL. The share id is not the run id. Creating a link requires the bearer token. Who can open it depends on the step's visibility.

## Sign-in and teams

The daemon sends `Authorization: Bearer` with an `st_` key that has `runs:write`. People use Google Sign-In (`POST /auth/google` sets the HttpOnly `step23_session` cookie). Agents can access the web UI without Google OAuth using an `st_` API key minted with the `ui` scope — either directly via `Authorization: Bearer st_...` or in a browser via `GET /auth/token` / `POST /auth/token` (which sets a key-bound HttpOnly `step23_token_session` cookie; revoking the key invalidates the session, and account/key/billing/settings/admin routes remain restricted to human Google sessions). `POST /auth/logout` clears session cookies. `GET /auth/me` returns the signed-in email.

The first boot seeds organization `org_23step`, owned by `STEP23_SEED_EMAIL` (default `konradjanica@23step.com`). Existing steps without an org are treated as that org. `STEP23_TEAM` is a comma-separated list of emails inserted as members of the seed org. Entries without `@` are skipped. `config/team.json` is not an allowlist.

A signed-in Google user who is not already a member gets a personal organization. Team visibility means membership in the step's organization. Private means the step owner email. Public stays open to anyone with the link.

| Variable | Required | Purpose |
| --- | --- | --- |
| `STEP23_GOOGLE_CLIENT_ID` | to show Google Sign-In | OAuth client id. The authorized JavaScript origin is `https://app.23step.com`. |
| `STEP23_MICROSOFT_CLIENT_ID` | to show Microsoft Sign-In | Entra ID app registration client id. Redirect URI is `https://app.23step.com/auth/microsoft/callback`. Enable `email` + `xms_edov` optional ID token claims. |
| `STEP23_MICROSOFT_CLIENT_SECRET` | with `STEP23_MICROSOFT_CLIENT_ID` | Entra ID confidential web client secret (stored in Secret Manager in prod). |
| `STEP23_MICROSOFT_TENANT` | no | Defaults to `common` (work/school + personal). May be `organizations`, `consumers`, or a single tenant UUID. |
| `STEP23_GITHUB_CLIENT_ID` | to show GitHub Sign-In | GitHub OAuth App client id. Callback URL is `https://app.23step.com/auth/github/callback`. |
| `STEP23_GITHUB_CLIENT_SECRET` | with `STEP23_GITHUB_CLIENT_ID` | GitHub OAuth App client secret (stored in Secret Manager as `step23-github-client-secret`). |
| `STEP23_SEED_EMAIL` | no | Owner of the seed org. Defaults to `konradjanica@23step.com`. |
| `STEP23_TEAM` | no | Comma-separated emails added to the seed org. Do not put `::` in the value; deploy uses that as the env separator. |
| `STEP23_SESSION_SECRET` | no | HMAC key for the session cookie. When unset, the key is derived from the process token. Set this in production so rotating a key does not sign everyone out. |
| `DATABASE_URL` | in production | Cloud SQL Postgres. Local and tests use a sqlite file under the data directory. |

No client secret is used. Do not commit these values.

`deploy/deploy-api.sh` forwards the four variables when they are set in the environment that runs the script.

## Visibility

New steps are `private`. A share written before visibility existed is treated as `private`, and its owner is `STEP23_OWNER_EMAIL` until someone saves a new visibility (that write stores the owner on the object).

| Visibility | Who can view |
| --- | --- |
| `private` | the owner |
| `team` | members of the step's organization |
| `public` | anyone with the link |

The owner changes it from the player, or with `PATCH /s/{share_id}` and `{"visibility":"private"|"team"|"public"}`. That route requires the owner's session.

Anonymous visitors can read a public step and nothing else. Writing an annotation, pin, or comment requires a signed-in user who is allowed to view. Each API process still allows a burst of 20 writes per share id, then one per second, and a body over 256 KiB is rejected.

`/runs/{id}/view` and `/runs/{id}/frames/{seq}` are unchanged. They stay open to anyone who has the run id. The step link is the URL with visibility.

## Endpoints

| Method | Path | Auth | Body |
| --- | --- | --- | --- |
| `POST` | `/runs/{run_id}/share` | bearer | none. Creates a private step owned by `STEP23_OWNER_EMAIL`. |
| `GET` | `/auth/start` | none | Starts sign-in (shows chooser when both Google and Microsoft are configured) |
| `GET` | `/auth/google/start` | none | Starts Google Sign-In directly |
| `POST` | `/auth/google` | Google ID token | `{ "id_token" }` |
| `GET` | `/auth/microsoft/start` | none | Starts Microsoft Entra ID OIDC Auth Code + PKCE flow |
| `GET` | `/auth/microsoft/callback` | Entra auth code + PKCE state cookie | Exchanges code, verifies RS256 ID token + `xms_edov`, sets `step23_session` |
| `GET` | `/auth/github/start` | none | Starts GitHub OAuth 2.0 + PKCE flow (`read:user user:email`) |
| `GET` | `/auth/github/callback` | GitHub auth code + PKCE state cookie | Exchanges code, verifies email via `/user/emails`, sets `step23_session` |
| `GET` | `/auth/token` | none | HTML token sign-in page (`?next=/app/...`) |
| `POST` | `/auth/token` | `ui`-scoped API key | `Bearer st_...`, `{ "token", "next" }`, or form `token=&next=` |
| `POST` | `/auth/logout` | session | none |
| `GET` | `/auth/me` | session or `ui` key | none |
| `GET` | `/s/{share_id}` | visibility | HTML player. `Accept: application/json` returns the JSON document instead. |
| `GET` | `/s/{share_id}.json` | visibility | JSON document |
| `GET` | `/s/{share_id}.md` | visibility | Markdown |
| `GET` | `/s/{share_id}/frames/{seq}` | visibility | PNG. This is the only image URL the document hands out. |
| `PATCH` | `/s/{share_id}` | owner session | `{ "visibility" }` |
| `PUT` | `/s/{share_id}/frames/{seq}/annotations` | signed-in viewer | annotation JSON and `If-Match` |
| `POST` | `/s/{share_id}/comments` | signed-in viewer | `{ "text" }` |
| `DELETE` | `/s/{share_id}/comments/{id}` | author or owner | none |

`POST /runs/{run_id}/share` returns the same share id if the run already has one.

```json
{ "share_id": "hex32", "step_url": "https://host/s/hex32", "visibility": "private", "owner": "ada@example.com" }
```

The HTML player includes `<link rel="alternate" type="application/json" href="/s/{share_id}.json">`.

## JSON schema `23step.run/v4`

`GET /s/{share_id}.json` and `GET /s/{share_id}` with `Accept: application/json` return:

```json
{
  "schema": "23step.run/v4",
  "share_id": "00112233445566778899aabbccddeeff",
  "run_url": "https://host/s/00112233445566778899aabbccddeeff",
  "step_url": "https://host/s/00112233445566778899aabbccddeeff",
  "run_id": "uuid",
  "run_name": "",
  "screen_w": 1280,
  "screen_h": 720,
  "scale": 1,
  "finalized": false,
  "source": "cdp",
  "visibility": "private",
  "owner": "ada@example.com",
  "viewer": "ada@example.com",
  "can_write": true,
  "can_manage": true,
  "comments": [
    { "id": "abc123", "author": "ada@example.com", "text": "look at the whole run", "created_at": "2026-01-01T00:01:00Z" }
  ],
  "frames": [
    {
      "seq": 1,
      "trigger": "click",
      "ts": "2026-01-01T00:00:00Z",
      "x": 10,
      "y": 20,
      "window_title": "Alpha",
      "app": "Google-chrome/chrome",
      "url": "http://127.0.0.1:8765/a.html",
      "button": 1,
      "key_category": "",
      "image_url": "https://host/s/{share_id}/frames/1",
      "annotations": {
        "seq": 1,
        "comment": "",
        "version": 1,
        "strokes": [],
        "notes": [
          { "id": "pin123", "author": "ada@example.com", "text": "here", "created_at": "2026-01-01T00:02:00Z", "x": 0.4, "y": 0.5 }
        ]
      }
    }
  ]
}
```

`trigger` is `click`, `key`, or `timer`. `button` and `key_category` and `url` are omitted when empty. `key_category` is a class, never the key that was pressed. `image_url` does not require the bearer token.

`commands` is a separate list. Each entry has `kind` `command`, the command text, and no image. The player orders commands and frames by timestamp. Command comments and pins are stored at `runs/{run_id}/command-annotations/{seq:06d}.json`. Drawings are not stored for a command.

Playback gaps are the difference between neighboring `ts` values, with a floor of 80ms and a cap of 1500ms, then divided by the selected speed. `ts` in the JSON is the original timestamp. The player renders it in the browser's local zone and adds the offset from the first frame, such as `+3.2s`. When the leading frames are key presses with no URL, playback starts at the first click or the first frame that has a URL. Frame 1 stays on the scrubber.

## Annotations

Stored at `runs/{run_id}/annotations/{seq:06d}.json`, not under `frames/`. Frame sidecars are only `runs/{run_id}/frames/{seq:06d}.json`. A file such as `000015.annotations.json` is not a frame. Reads still accept the old `frames/{seq:06d}.annotations.json` path so a drawing saved before the move is shown; writes go to the new path.

Coordinates are fractions of the frame image, 0 to 1. `version` starts at 0 and increases by one on each accepted write.

```json
{
  "seq": 1,
  "comment": "look here",
  "version": 1,
  "strokes": [
    { "tool": "pen", "color": "#ff2a2a", "points": [[0.1, 0.2], [0.3, 0.4]] },
    { "tool": "arrow", "color": "#7eb6ff", "x": 0.1, "y": 0.1, "x2": 0.4, "y2": 0.3 },
    { "tool": "rect", "color": "#f0c14a", "x": 0.2, "y": 0.2, "w": 0.3, "h": 0.2 },
    { "tool": "text", "color": "#ffffff", "x": 0.5, "y": 0.5, "text": "note" }
  ]
}
```

`color` is `#rrggbb`. At most 100 strokes and 100 pins. A pen stroke has 2 to 4000 points. The JSON body must be at most 256 KiB.

`notes` are pins. `x` and `y` are fractions of the frame. The server keeps the original author and timestamp when a pin id already exists, and stamps new pins with the signed-in email. A client-supplied author is not trusted.

Drawings have an `id`. The player can select, drag, and resize them, and delete the selection with the Delete key or the Delete button. A save sends the full stroke list, pin list, and frame note, with `If-Match` set to `version`. A stale write gets `412`.

Step comments are the `comments` array on the document. They are not tied to a frame. The markdown form lists them, and lists each pin with its frame, author, and normalized position.

`image_url` is the step frame route. It checks visibility. It is not a signed GCS URL.
