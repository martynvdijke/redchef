# redchef

## MCP Server

RedChef exposes a read-only [Model Context Protocol](https://modelcontextprotocol.io/)
server over Streamable HTTP at `POST /api/mcp` (JSON-RPC 2.0). It accepts only
`Authorization: Bearer` credentials — never a browser session cookie and no
CSRF token — and exposes no secrets (passwords, session tokens, API token
hashes or commenter emails are never returned).

Authentication:

- **Personal API token** (`rc_...`): create one in **Profile → Public API
  Access** (or `POST /api/tokens`). All reads are scoped as that user; their
  favourites are visible via `list_favourites`. Unknown, revoked and expired
  tokens return `401` with `WWW-Authenticate: Bearer`.
- **`REDCHEF_MCP_TOKEN`** (optional deployment fallback): when this server-side
  environment variable is non-empty, its value is accepted as a bearer token
  using a constant-time comparison. It grants read-only **full-data** scope
  (including drafts and scheduled posts), mapped to the earliest admin account
  (or earliest user) for user-scoped reads such as `list_favourites`. Empty or
  unset disables it.

Supported tools:

| Tool | Description |
|---|---|
| `list_posts` | Published posts with `search`, `tag`, `type`, `sort`, `status` and `limit`/`offset` (`draft`/`all` require a full-data token) |
| `get_post` | One post's recipe, tags, engagement counts and linked posts; locked recipes stay hidden unless the token owner has access |
| `list_tags` | Tags in use on publicly visible posts with post counts |
| `list_favourites` | The token owner's favourite posts |
| `list_comments` | Comments on one post (commenter emails omitted) |
| `get_summary` | Post counts by status/media type, tag count, comment count and latest post date |

Limits are clamped to a maximum of 100 per request. Request bodies larger
than 4 MiB are rejected with `413`.

Example OpenCode remote MCP configuration:

```json
{
  "mcp": {
    "servers": {
      "redchef": {
        "type": "remote",
        "url": "https://redchef.vandijke.xyz/api/mcp",
        "headers": {
          "Authorization": "Bearer {env:REDCHEF_MCP_TOKEN}"
        },
        "oauth": false,
        "disabled": false,
        "codemode": false
      }
    }
  }
}
```

Set `REDCHEF_MCP_TOKEN` in the environment OpenCode runs in (and/or in the
RedChef deployment). Alternatively store a personal `rc_...` API token in a
secret file and use `"Authorization": "Bearer {file:/root/.config/opencode/secrets/redchef_token}"`,
keeping that file readable only by its owner (`chmod 600`). See
[docs/api-tokens.md](docs/api-tokens.md) for token management.
