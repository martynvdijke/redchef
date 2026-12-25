# API tokens (public API)

API tokens are **only for the public API** — programmatic access from scripts, bots, and external apps.

In-app actions (comments, favourites, tips, paywall unlock/item) require only a logged-in session (cookie). No bearer token is needed when using the website.

Public reads (`GET /api/posts`, `/api/trmnl/latest`, feeds, …) stay open and do not require a token either, but tokens are available for authenticated public-API integrations that need to act as a user.

## Creating a token

In the web UI, sign in, open **Profile** (top nav), scroll to **Public API Access**, enter a name and press **Generate Token**.
The secret (`rc_…`) is shown **once** — copy it immediately; only a SHA-256 hash is stored server-side.

Or via the API (session cookie required):

```sh
curl -X POST https://your-instance/api/tokens \
  -H 'Content-Type: application/json' \
  -b 'session_token=...' \
  -d '{"name":"my-script"}'
```

## Using a token

Add the token as a bearer for public-API requests that support it:

```sh
curl https://your-instance/api/posts \
  -H 'Authorization: Bearer rc_...'
```

Tokens are owned by the session user; mismatched, expired, revoked, or unknown tokens return `401 {"error":"valid API token required"}`.

## Managing tokens

| Action  | Endpoint                     | Notes                          |
|---------|------------------------------|--------------------------------|
| List    | `GET /api/tokens`            | metadata only, never secrets   |
| Revoke  | `DELETE /api/tokens/{id}`    | immediate                      |
| Rotate  | `POST /api/tokens/{id}/rotate` | revokes old, returns new secret once |

## MCP server

The same personal API tokens (`rc_...`) authenticate the MCP server at
`POST /api/mcp` using `Authorization: Bearer rc_...` (bearer only — no session
cookie and no CSRF token). Unknown, revoked or expired tokens get `401` with
`WWW-Authenticate: Bearer`. Read tools and regular user write tools (comments,
favourites, notification preferences, device and Web Push registration) are
scoped to the token owner; admin-only write tools (post management, user
updates, comment deletion) require the token owner to currently have the
`admin` role. Secrets, device tokens, Web Push keys and commenter emails are
never exposed.

For non-interactive deployments, the optional server-side `REDCHEF_MCP_TOKEN`
environment variable can be used instead. When non-empty it is compared in
constant time and grants full-data read scope (including drafts) plus
admin-only write tools when the mapped account is an admin; it cannot perform
regular user-scoped writes. Leave it unset to disable the fallback.

See the [README](../README.md#mcp-server) for the tool list and an OpenCode
configuration example.

## Notes

- Never commit real secrets — use environment variables or secret managers.
- In-app mutations (`POST /api/posts/*`, `POST /api/pay/*`, token management, admin actions) authenticate with the session cookie and are protected by a same-origin Origin/Referer check. No separate mutation token is required.
- Cross-origin API access is disabled by default. Set `CORS_ALLOWED_ORIGINS` (comma-separated, e.g. `https://app.example`) to allow specific browser origins; same-origin and non-browser clients (mobile, curl) keep working without it.
