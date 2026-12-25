# redchef

## MCP Server

RedChef exposes a [Model Context Protocol](https://modelcontextprotocol.io/)
server over Streamable HTTP at `POST /api/mcp` (JSON-RPC 2.0) with read tools
and safe write tools. It accepts only `Authorization: Bearer` credentials —
never a browser session cookie and no CSRF token — and exposes no secrets
(passwords, session tokens, API token hashes, device tokens, Web Push keys or
commenter emails are never returned).

Authentication:

- **Personal API token** (`rc_...`): create one in **Profile → Public API
  Access** (or `POST /api/tokens`). Reads and regular user writes are scoped to
  that user; admin-only tools require the token owner to currently have the
  `admin` role. Unknown, revoked and expired tokens return `401` with
  `WWW-Authenticate: Bearer`.
- **`REDCHEF_MCP_TOKEN`** (optional deployment fallback): when this server-side
  environment variable is non-empty, its value is accepted as a bearer token
  using a constant-time comparison. It grants **full-data** read scope
  (including drafts and scheduled posts) and may use admin-only write tools
  when the mapped account is an admin, but it cannot perform regular
  user-scoped writes (comments, favourites, notification preferences, device
  or Web Push registration). Empty or unset disables it.

Read tools:

| Tool | Description |
|---|---|
| `list_posts` | Published posts with `search`, `tag`, `type`, `sort`, `status` and `limit`/`offset` (`draft`/`all` require a full-data token) |
| `get_post` | One post's recipe, tags, engagement counts and linked posts; locked recipes stay hidden unless the token owner has access |
| `list_tags` | Tags in use on publicly visible posts with post counts |
| `list_favourites` | The token owner's favourite posts |
| `list_comments` | Comments on one post (commenter emails omitted) |
| `get_summary` | Post counts by status/media type, tag count, comment count and latest post date |

User write tools (personal `rc_...` token only):

| Tool | Description |
|---|---|
| `create_comment` | Comment on a publicly visible post as the token owner |
| `toggle_favourite` | Toggle the token owner's favourite on a publicly visible post |
| `remove_favourite` | Remove the token owner's favourite |
| `update_notification_preferences` | Update `new_posts`, `email` and/or `push` preferences |
| `register_device` | Register an FCM/APNS device token for the token owner |
| `unregister_device` | Unregister one of the token owner's device tokens |
| `subscribe_webpush` | Save a Web Push subscription for the token owner |
| `unsubscribe_webpush` | Remove one of the token owner's Web Push subscriptions |

Admin write tools (admin role required):

| Tool | Description |
|---|---|
| `create_post` | Upload base64 media and create a post (title, description, tags, recipe, lock, status, schedule) |
| `update_post` | Update a post's title, description, lock, recipe, tags, status or schedule |
| `delete_post` | Delete a post and its media files |
| `replace_post_media` | Replace a post's media file with base64-encoded media |
| `set_post_links` | Replace a post's linked posts (empty array clears) |
| `admin_update_user` | Update a user's `paid` flag and/or `role` (user deletion is not exposed) |
| `delete_comment` | Delete a comment by ID |

Deliberately not exposed over MCP: account deletion, password reset/change,
API token management, tips/paywall actions, raw email/Gotify/FCM/VAPID or
other secret settings, notification test sends, setup/backup/restore routes,
and anonymous participant actions.

Limits are clamped to a maximum of 100 per request. Request bodies larger
than 4 MiB are rejected with `413` (including base64 media uploads).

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
