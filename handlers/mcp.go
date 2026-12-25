package handlers

import (
	"bytes"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"redchef/db"
)

const (
	mcpServerName       = "redchef"
	mcpServerVersion    = "1.0.0"
	mcpLegacyProtocol   = "2025-11-25"
	mcpMaxRequestBody   = 4 << 20
	mcpDefaultListLimit = 20
	mcpMaxListLimit     = 100
	// mcpEnvTokenVar is an optional deployment-level fallback credential. When
	// non-empty it grants read-only, full-data access (drafts included) mapped
	// to the earliest admin account (or earliest user) for user-scoped reads.
	mcpEnvTokenVar = "REDCHEF_MCP_TOKEN"
)

// mcpPublicPostWhere mirrors db.publicPostWhere (unexported) for the few
// summary queries that need the lazy-scheduling visibility predicate.
const mcpPublicPostWhere = "status = 'published' AND (scheduled_at IS NULL OR scheduled_at <= datetime('now'))"

// mcpPrincipal is the authenticated caller of the MCP endpoint: either the
// owner of a personal API token or the deployment fallback env token.
type mcpPrincipal struct {
	UserID   int64
	TokenID  int64
	FullData bool
	// EnvToken marks the deployment fallback REDCHEF_MCP_TOKEN. It grants
	// full-data reads and admin-scoped writes, but never regular user-scoped
	// ownership actions (comments, favourites, notification prefs, devices).
	EnvToken bool
}

type mcpPrincipalKey struct{}

func mcpPrincipalFrom(r *http.Request) mcpPrincipal {
	p, _ := r.Context().Value(mcpPrincipalKey{}).(mcpPrincipal)
	return p
}

// MCPAuth guards the MCP endpoint (reads and writes). Only Authorization:
// Bearer credentials are accepted (no session cookie, no CSRF). It wraps the
// route so non-POST methods receive a JSON-RPC 405 with Allow: POST before any
// credential is examined. Missing/invalid/revoked/expired credentials yield
// 401 JSON with WWW-Authenticate: Bearer.
func MCPAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeMCPJSON(w, http.StatusMethodNotAllowed, rpcResponse{
				JSONRPC: "2.0",
				ID:      rpcNullID,
				Error:   &rpcError{Code: -32600, Message: "method not allowed; use POST"},
			})
			return
		}
		p, ok := authenticateMCPRequest(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeMCPJSON(w, http.StatusUnauthorized, rpcResponse{
				JSONRPC: "2.0",
				ID:      rpcNullID,
				Error:   &rpcError{Code: -32001, Message: "unauthorized"},
			})
			return
		}
		ctx := context.WithValue(r.Context(), mcpPrincipalKey{}, p)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func mcpBearerToken(r *http.Request) string {
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, prefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(h, prefix))
}

func authenticateMCPRequest(r *http.Request) (mcpPrincipal, bool) {
	raw := mcpBearerToken(r)
	if raw == "" {
		return mcpPrincipal{}, false
	}
	if envToken := os.Getenv(mcpEnvTokenVar); envToken != "" {
		if subtle.ConstantTimeCompare([]byte(raw), []byte(envToken)) == 1 {
			return mcpPrincipal{UserID: mcpFallbackOwnerID(), FullData: true, EnvToken: true}, true
		}
	}
	t, err := db.GetApiTokenByHash(hashApiToken(raw))
	if err != nil || t == nil {
		return mcpPrincipal{}, false
	}
	db.TouchApiToken(t.ID)
	return mcpPrincipal{UserID: t.UserID, TokenID: t.ID}, true
}

// mcpFallbackOwnerID resolves the admin/owner user the env token acts as for
// user-scoped reads (favourites). Returns 0 when no user exists yet.
func mcpFallbackOwnerID() int64 {
	var id int64
	if err := db.DB.QueryRow(`SELECT id FROM users WHERE role = 'admin' ORDER BY id ASC LIMIT 1`).Scan(&id); err == nil {
		return id
	}
	if err := db.DB.QueryRow(`SELECT id FROM users ORDER BY id ASC LIMIT 1`).Scan(&id); err == nil {
		return id
	}
	return 0
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

var rpcNullID = json.RawMessage("null")

func writeMCPJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// MCP serves a Model Context Protocol server over Streamable HTTP (JSON-RPC
// 2.0) with read and safe write tools. It must be wrapped by MCPAuth, which
// supplies the principal.
func MCP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")

	principal := mcpPrincipalFrom(r)
	if principal.UserID == 0 && !principal.FullData {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeMCPJSON(w, http.StatusUnauthorized, rpcResponse{
			JSONRPC: "2.0",
			ID:      rpcNullID,
			Error:   &rpcError{Code: -32001, Message: "unauthorized"},
		})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, mcpMaxRequestBody+1))
	if err != nil {
		writeMCPJSON(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      rpcNullID,
			Error:   &rpcError{Code: -32700, Message: "failed to read request body"},
		})
		return
	}
	if len(body) > mcpMaxRequestBody {
		writeMCPJSON(w, http.StatusRequestEntityTooLarge, rpcResponse{
			JSONRPC: "2.0",
			ID:      rpcNullID,
			Error:   &rpcError{Code: -32600, Message: "request body too large"},
		})
		return
	}

	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "[") {
		writeMCPJSON(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      rpcNullID,
			Error:   &rpcError{Code: -32600, Message: "JSON-RPC batch requests are not supported"},
		})
		return
	}

	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeMCPJSON(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      rpcNullID,
			Error:   &rpcError{Code: -32700, Message: "parse error"},
		})
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		id := req.ID
		if len(id) == 0 {
			id = rpcNullID
		}
		writeMCPJSON(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: -32600, Message: "invalid JSON-RPC request"},
		})
		return
	}

	w.Header().Set("MCP-Protocol-Version", mcpNegotiateProtocol(req, r))

	// JSON-RPC notifications have no id and expect no response body.
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	result, rpcErr := dispatchMCP(r.Context(), principal, req)
	if rpcErr != nil {
		writeMCPJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: rpcErr})
		return
	}
	writeMCPJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result})
}

// mcpSupportedProtocols lists the MCP revisions this server supports during
// the initialize handshake.
var mcpSupportedProtocols = []string{
	"2024-11-05",
	"2025-03-26",
	"2025-06-18",
	"2025-11-25",
}

func mcpSupportedProtocol(version string) bool {
	for _, v := range mcpSupportedProtocols {
		if version == v {
			return true
		}
	}
	return false
}

func mcpNegotiateProtocol(req rpcRequest, r *http.Request) string {
	if req.Method == "initialize" && len(req.Params) > 0 {
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(req.Params, &params) == nil && mcpSupportedProtocol(params.ProtocolVersion) {
			return params.ProtocolVersion
		}
	}
	if h := r.Header.Get("MCP-Protocol-Version"); mcpSupportedProtocol(h) {
		return h
	}
	return mcpLegacyProtocol
}

func dispatchMCP(ctx context.Context, principal mcpPrincipal, req rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		version := mcpLegacyProtocol
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 && json.Unmarshal(req.Params, &params) == nil && mcpSupportedProtocol(params.ProtocolVersion) {
			version = params.ProtocolVersion
		}
		return map[string]any{
			"protocolVersion": version,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    mcpServerName,
				"version": mcpServerVersion,
			},
			"instructions": "Read and write access to redchef recipes and posts. Read tools: list_posts, get_post, list_tags, list_comments, list_favourites, get_summary. Drafts are only visible to a full-data (admin) token and locked recipes stay hidden unless the token owner has access. Personal rc_ API tokens can write as their owner (create_comment, toggle_favourite, remove_favourite, update_notification_preferences, register_device, unregister_device, subscribe_webpush, unsubscribe_webpush). Admin-only tools (create_post, update_post, delete_post, replace_post_media, set_post_links, admin_update_user, delete_comment) require an admin account; the deployment env token can use admin tools but not regular user-scoped writes. Secrets, tokens, emails and push keys are never returned.",
		}, nil

	case "ping":
		return map[string]any{}, nil

	case "tools/list":
		return map[string]any{"tools": mcpToolDefinitions()}, nil

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			return nil, &rpcError{Code: -32602, Message: "tools/call requires a tool name"}
		}
		if !mcpToolExists(params.Name) {
			return nil, &rpcError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", params.Name)}
		}
		result, err := callMCPToolFn(ctx, principal, params.Name, params.Arguments)
		if err != nil {
			return mcpToolErrorResult(err.Error()), nil
		}
		return mcpToolResult(result), nil

	case "notifications/initialized", "notifications/cancelled":
		return map[string]any{}, nil

	default:
		if strings.HasPrefix(req.Method, "notifications/") {
			return map[string]any{}, nil
		}
		return nil, &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}
	}
}

func mcpToolErrorResult(message string) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": message}},
		"isError": true,
	}
}

func mcpToolResult(v any) map[string]any {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return mcpToolErrorResult("failed to encode tool result")
	}
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(b)}},
		"structuredContent": v,
	}
}

func mcpInputSchema(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	s := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func mcpLimitSchema() map[string]any {
	return map[string]any{
		"type":        "integer",
		"minimum":     1,
		"maximum":     mcpMaxListLimit,
		"description": "Maximum number of items to return (default 20, max 100; clamped).",
	}
}

func mcpOffsetSchema() map[string]any {
	return map[string]any{
		"type":        "integer",
		"minimum":     0,
		"description": "Number of items to skip (default 0).",
	}
}

func mcpToolDefinitions() []map[string]any {
	tools := []map[string]any{
		{
			"name":        "list_posts",
			"description": "List published posts with optional search, tag, media type and status filters. Drafts and scheduled posts require a full-data token.",
			"inputSchema": mcpInputSchema(map[string]any{
				"search": map[string]any{"type": "string", "description": "Case-insensitive text search across title, description and recipe."},
				"status": map[string]any{
					"type":        "string",
					"enum":        []string{"published", "draft", "all"},
					"description": "Status filter. Default (omitted) returns publicly visible published posts; draft/all require a full-data token.",
				},
				"tag":    map[string]any{"type": "string", "description": "Only posts carrying this tag name."},
				"type":   map[string]any{"type": "string", "enum": []string{"photo", "video"}, "description": "Filter by media type."},
				"sort":   map[string]any{"type": "string", "enum": []string{"newest", "oldest"}, "description": "Sort order by creation date (default newest)."},
				"limit":  mcpLimitSchema(),
				"offset": mcpOffsetSchema(),
			}),
		},
		{
			"name":        "get_post",
			"description": "Get full details for one post, including recipe, tags, engagement counts and linked posts. Locked recipes stay hidden unless the token owner has access.",
			"inputSchema": mcpInputSchema(map[string]any{
				"id": map[string]any{"type": "integer", "minimum": 1, "description": "Post ID."},
			}, "id"),
		},
		{
			"name":        "list_tags",
			"description": "List tags in use on publicly visible posts with their post counts, most-used first.",
			"inputSchema": mcpInputSchema(map[string]any{}),
		},
		{
			"name":        "list_favourites",
			"description": "List the token owner's favourite posts, newest favourite first.",
			"inputSchema": mcpInputSchema(map[string]any{
				"limit":  mcpLimitSchema(),
				"offset": mcpOffsetSchema(),
			}),
		},
		{
			"name":        "list_comments",
			"description": "List comments on one post in chronological order. Commenter emails are never exposed.",
			"inputSchema": mcpInputSchema(map[string]any{
				"post_id": map[string]any{"type": "integer", "minimum": 1, "description": "Post ID."},
				"limit":   mcpLimitSchema(),
				"offset":  mcpOffsetSchema(),
			}, "post_id"),
		},
		{
			"name":        "get_summary",
			"description": "Get read-only library statistics: post counts by status and media type, tag count, comment count and latest post date.",
			"inputSchema": mcpInputSchema(map[string]any{}),
		},
	}
	return append(tools, mcpWriteToolDefinitions()...)
}

func mcpToolExists(name string) bool {
	for _, t := range mcpToolDefinitions() {
		if t["name"] == name {
			return true
		}
	}
	return false
}

func decodeMCPArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid tool arguments: %v", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("invalid tool arguments: trailing data")
	}
	return nil
}

func clampMCPLimit(limit int) int {
	if limit <= 0 {
		return mcpDefaultListLimit
	}
	if limit > mcpMaxListLimit {
		return mcpMaxListLimit
	}
	return limit
}

func clampMCPOffset(offset int) int {
	if offset < 0 {
		return 0
	}
	return offset
}

func mcpTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// mcpViewer holds the access hints derived from the token principal used to
// gate locked recipe content the same way the public REST API does.
type mcpViewer struct {
	UserID   int64
	Paid     bool
	FullData bool
}

func mcpViewerFor(p mcpPrincipal) mcpViewer {
	v := mcpViewer{UserID: p.UserID, FullData: p.FullData, Paid: p.FullData}
	if !p.FullData && p.UserID > 0 {
		if u, err := db.GetUserByID(p.UserID); err == nil {
			v.Paid = u.Paid || u.Role == "admin"
		}
	}
	return v
}

func (v mcpViewer) unlocked(p *db.Post) bool {
	if !p.Locked || v.Paid {
		return true
	}
	if v.UserID > 0 {
		if purchased, err := db.HasUserPurchased(v.UserID, p.ID); err == nil && purchased {
			return true
		}
	}
	return false
}

type mcpPostSummary struct {
	ID             int64    `json:"id"`
	Title          string   `json:"title"`
	Description    string   `json:"description"`
	MediaType      string   `json:"media_type"`
	Thumbnail      string   `json:"thumbnail"`
	Locked         bool     `json:"locked"`
	CreatedAt      string   `json:"created_at"`
	Tags           []string `json:"tags"`
	FavouriteCount int      `json:"favourite_count"`
	TipCount       int      `json:"tip_count"`
	CommentCount   int      `json:"comment_count"`
	MediaURL       string   `json:"media_url,omitempty"`
}

type mcpPostDetail struct {
	ID             int64         `json:"id"`
	Title          string        `json:"title"`
	Description    string        `json:"description"`
	MediaType      string        `json:"media_type"`
	Thumbnail      string        `json:"thumbnail"`
	Locked         bool          `json:"locked"`
	Processing     bool          `json:"processing"`
	CreatedAt      string        `json:"created_at"`
	Status         string        `json:"status"`
	ScheduledAt    string        `json:"scheduled_at,omitempty"`
	Recipe         db.RecipeData `json:"recipe"`
	Tags           []string      `json:"tags"`
	MediaURL       string        `json:"media_url,omitempty"`
	Unlocked       bool          `json:"unlocked"`
	Favourited     bool          `json:"favourited"`
	FavouriteCount int           `json:"favourite_count"`
	TipCount       int           `json:"tip_count"`
	CommentCount   int           `json:"comment_count"`
	LinkedPosts    []db.PostLink `json:"linked_posts"`
}

func mcpTagsFor(postID int64) []string {
	tags, err := db.GetTagsForPost(postID)
	if err != nil || tags == nil {
		return []string{}
	}
	return tags
}

func mcpCommentCount(postID int64) int {
	var n int
	if err := db.DB.QueryRow("SELECT COUNT(*) FROM comments WHERE post_id = ?", postID).Scan(&n); err != nil {
		return 0
	}
	return n
}

func mcpPostSummaryFor(p *db.Post, viewer mcpViewer) mcpPostSummary {
	favCount, _ := db.GetFavouriteCount(p.ID)
	tipCount, _ := db.GetTipCount(p.ID)
	s := mcpPostSummary{
		ID:             p.ID,
		Title:          p.Title,
		Description:    p.Description,
		MediaType:      p.MediaType,
		Thumbnail:      p.Thumbnail,
		Locked:         p.Locked,
		CreatedAt:      mcpTime(p.CreatedAt),
		Tags:           mcpTagsFor(p.ID),
		FavouriteCount: favCount,
		TipCount:       tipCount,
		CommentCount:   mcpCommentCount(p.ID),
	}
	if viewer.unlocked(p) {
		s.MediaURL = "/uploads/" + p.Filename
	}
	return s
}

func mcpPostDetailFor(p *db.Post, viewer mcpViewer) mcpPostDetail {
	favCount, _ := db.GetFavouriteCount(p.ID)
	tipCount, _ := db.GetTipCount(p.ID)
	links, _ := db.GetPostLinks(p.ID)
	if links == nil {
		links = []db.PostLink{}
	}
	unlocked := viewer.unlocked(p)
	recipe := p.Recipe
	if !unlocked {
		// Locked posts never expose ingredient or step content.
		recipe.Ingredients = []string{}
		recipe.Steps = []string{}
	}
	if recipe.Ingredients == nil {
		recipe.Ingredients = []string{}
	}
	if recipe.Steps == nil {
		recipe.Steps = []string{}
	}
	favourited := false
	if viewer.UserID > 0 {
		favourited, _ = db.GetUserFavourited(viewer.UserID, p.ID)
	}
	d := mcpPostDetail{
		ID:             p.ID,
		Title:          p.Title,
		Description:    p.Description,
		MediaType:      p.MediaType,
		Thumbnail:      p.Thumbnail,
		Locked:         p.Locked,
		Processing:     p.Processing,
		CreatedAt:      mcpTime(p.CreatedAt),
		Status:         p.Status,
		Recipe:         recipe,
		Tags:           mcpTagsFor(p.ID),
		Unlocked:       unlocked,
		Favourited:     favourited,
		FavouriteCount: favCount,
		TipCount:       tipCount,
		CommentCount:   mcpCommentCount(p.ID),
		LinkedPosts:    links,
	}
	if p.ScheduledAt != nil {
		d.ScheduledAt = mcpTime(*p.ScheduledAt)
	}
	if unlocked {
		d.MediaURL = "/uploads/" + p.Filename
	}
	return d
}

func callMCPToolFn(ctx context.Context, principal mcpPrincipal, name string, rawArgs json.RawMessage) (any, error) {
	viewer := mcpViewerFor(principal)
	switch name {
	case "list_posts":
		return toolListPosts(principal, viewer, rawArgs)
	case "get_post":
		return toolGetPost(principal, viewer, rawArgs)
	case "list_tags":
		return toolListTags()
	case "list_favourites":
		return toolListFavourites(principal, viewer, rawArgs)
	case "list_comments":
		return toolListComments(principal, rawArgs)
	case "get_summary":
		return toolGetSummary(principal)
	case "create_comment":
		return toolCreateComment(principal, rawArgs)
	case "toggle_favourite":
		return toolToggleFavourite(principal, rawArgs)
	case "remove_favourite":
		return toolRemoveFavourite(principal, rawArgs)
	case "update_notification_preferences":
		return toolUpdateNotificationPreferences(principal, rawArgs)
	case "register_device":
		return toolRegisterDevice(principal, rawArgs)
	case "unregister_device":
		return toolUnregisterDevice(principal, rawArgs)
	case "subscribe_webpush":
		return toolSubscribeWebPush(principal, rawArgs)
	case "unsubscribe_webpush":
		return toolUnsubscribeWebPush(principal, rawArgs)
	case "create_post":
		return toolCreatePost(principal, rawArgs)
	case "update_post":
		return toolUpdatePost(principal, rawArgs)
	case "delete_post":
		return toolDeletePost(principal, rawArgs)
	case "replace_post_media":
		return toolReplacePostMedia(principal, rawArgs)
	case "set_post_links":
		return toolSetPostLinks(principal, rawArgs)
	case "admin_update_user":
		return toolAdminUpdateUser(principal, rawArgs)
	case "delete_comment":
		return toolDeleteComment(principal, rawArgs)
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

type mcpListPostsArgs struct {
	Search string `json:"search"`
	Status string `json:"status"`
	Tag    string `json:"tag"`
	Type   string `json:"type"`
	Sort   string `json:"sort"`
	Limit  int    `json:"limit"`
	Offset int    `json:"offset"`
}

type mcpListPostsResult struct {
	Count  int              `json:"count"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
	Posts  []mcpPostSummary `json:"posts"`
}

func toolListPosts(principal mcpPrincipal, viewer mcpViewer, rawArgs json.RawMessage) (any, error) {
	var args mcpListPostsArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}

	status := strings.ToLower(strings.TrimSpace(args.Status))
	switch status {
	case "", "published":
	case "draft", "all":
		if !principal.FullData {
			return nil, fmt.Errorf("status filter %q requires a full-data token", status)
		}
	default:
		return nil, fmt.Errorf("invalid status filter: must be published, draft or all")
	}

	mediaType := strings.ToLower(strings.TrimSpace(args.Type))
	if mediaType != "" && mediaType != "photo" && mediaType != "video" {
		return nil, fmt.Errorf("invalid type filter: must be photo or video")
	}
	sort := strings.ToLower(strings.TrimSpace(args.Sort))
	if sort != "" && sort != "newest" && sort != "oldest" {
		return nil, fmt.Errorf("invalid sort: must be newest or oldest")
	}

	limit := clampMCPLimit(args.Limit)
	offset := clampMCPOffset(args.Offset)
	filter := &db.PostFilter{
		Q:      strings.TrimSpace(args.Search),
		Tag:    strings.TrimSpace(args.Tag),
		Type:   mediaType,
		Sort:   sort,
		Limit:  limit,
		Offset: offset,
	}
	if principal.FullData {
		switch status {
		case "draft":
			filter.Status = db.PostStatusDraft
		case "published":
			filter.Status = db.PostStatusPublished
		case "all":
			filter.IncludeUnpublished = true
		}
	}

	total, err := db.CountPosts(filter)
	if err != nil {
		return nil, fmt.Errorf("failed to count posts: %v", err)
	}
	posts, err := db.GetPosts(filter)
	if err != nil {
		return nil, fmt.Errorf("failed to list posts: %v", err)
	}
	out := make([]mcpPostSummary, 0, len(posts))
	for i := range posts {
		out = append(out, mcpPostSummaryFor(&posts[i], viewer))
	}
	return mcpListPostsResult{Count: len(out), Total: total, Limit: limit, Offset: offset, Posts: out}, nil
}

type mcpPostIDArgs struct {
	ID int64 `json:"id"`
}

func toolGetPost(principal mcpPrincipal, viewer mcpViewer, rawArgs json.RawMessage) (any, error) {
	var args mcpPostIDArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.ID <= 0 {
		return nil, fmt.Errorf("id is required and must be a positive integer")
	}
	post, err := db.GetPost(args.ID)
	if err != nil {
		return nil, fmt.Errorf("post not found")
	}
	if !principal.FullData && !post.IsVisible() {
		return nil, fmt.Errorf("post not found")
	}
	return mcpPostDetailFor(post, viewer), nil
}

func toolListTags() (any, error) {
	tags, err := db.ListTagsWithCounts()
	if err != nil {
		return nil, fmt.Errorf("failed to list tags: %v", err)
	}
	if tags == nil {
		tags = []db.TagWithCount{}
	}
	return map[string]any{
		"count": len(tags),
		"tags":  tags,
	}, nil
}

type mcpPageArgs struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

type mcpListFavouritesResult struct {
	Count  int              `json:"count"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
	Posts  []mcpPostSummary `json:"posts"`
}

func toolListFavourites(principal mcpPrincipal, viewer mcpViewer, rawArgs json.RawMessage) (any, error) {
	var args mcpPageArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if principal.UserID == 0 {
		return nil, fmt.Errorf("favourites require a token bound to a user account")
	}
	limit := clampMCPLimit(args.Limit)
	offset := clampMCPOffset(args.Offset)
	posts, err := db.ListFavourites(principal.UserID)
	if err != nil {
		return nil, fmt.Errorf("failed to list favourites: %v", err)
	}
	total := len(posts)
	page := posts
	if offset >= len(page) {
		page = nil
	} else {
		page = page[offset:]
	}
	if len(page) > limit {
		page = page[:limit]
	}
	out := make([]mcpPostSummary, 0, len(page))
	for i := range page {
		out = append(out, mcpPostSummaryFor(&page[i], viewer))
	}
	return mcpListFavouritesResult{Count: len(out), Total: total, Limit: limit, Offset: offset, Posts: out}, nil
}

type mcpListCommentsArgs struct {
	PostID int64 `json:"post_id"`
	Limit  int   `json:"limit"`
	Offset int   `json:"offset"`
}

type mcpComment struct {
	ID        int64     `json:"id"`
	PostID    int64     `json:"post_id"`
	UserID    int64     `json:"user_id"`
	ParentID  *int64    `json:"parent_id,omitempty"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

type mcpListCommentsResult struct {
	PostID   int64        `json:"post_id"`
	Count    int          `json:"count"`
	Total    int          `json:"total"`
	Limit    int          `json:"limit"`
	Offset   int          `json:"offset"`
	Comments []mcpComment `json:"comments"`
}

func toolListComments(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpListCommentsArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.PostID <= 0 {
		return nil, fmt.Errorf("post_id is required and must be a positive integer")
	}
	post, err := db.GetPost(args.PostID)
	if err != nil {
		return nil, fmt.Errorf("post not found")
	}
	if !principal.FullData && !post.IsVisible() {
		return nil, fmt.Errorf("post not found")
	}
	limit := clampMCPLimit(args.Limit)
	offset := clampMCPOffset(args.Offset)
	comments, err := db.GetCommentsByPost(post.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to list comments: %v", err)
	}
	total := len(comments)
	page := comments
	if offset >= len(page) {
		page = nil
	} else {
		page = page[offset:]
	}
	if len(page) > limit {
		page = page[:limit]
	}
	out := make([]mcpComment, 0, len(page))
	for _, c := range page {
		// Deliberately omit c.Username, which is the commenter's email.
		out = append(out, mcpComment{
			ID:        c.ID,
			PostID:    c.PostID,
			UserID:    c.UserID,
			ParentID:  c.ParentID,
			Body:      c.Body,
			CreatedAt: c.CreatedAt,
		})
	}
	return mcpListCommentsResult{
		PostID:   post.ID,
		Count:    len(out),
		Total:    total,
		Limit:    limit,
		Offset:   offset,
		Comments: out,
	}, nil
}

type mcpSummary struct {
	Scope          string `json:"scope"`
	TotalPosts     int    `json:"total_posts"`
	PublishedPosts int    `json:"published_posts"`
	DraftPosts     *int   `json:"draft_posts,omitempty"`
	PhotoPosts     int    `json:"photo_posts"`
	VideoPosts     int    `json:"video_posts"`
	TotalTags      int    `json:"total_tags"`
	TotalComments  int    `json:"total_comments"`
	LatestPostAt   string `json:"latest_post_at,omitempty"`
}

func mcpScalarInt(query string, args ...any) (int, error) {
	var n int
	err := db.DB.QueryRow(query, args...).Scan(&n)
	return n, err
}

func mcpLatestPostAt(where string) (string, error) {
	query := "SELECT created_at FROM posts"
	if where != "" {
		query += " WHERE " + where
	}
	query += " ORDER BY created_at DESC, id DESC LIMIT 1"
	var created sql.NullString
	if err := db.DB.QueryRow(query).Scan(&created); err != nil {
		if err == sql.ErrNoRows {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(created.String), nil
}

func toolGetSummary(principal mcpPrincipal) (any, error) {
	s := mcpSummary{}
	if principal.FullData {
		s.Scope = "full"
		all, err := db.CountPosts(&db.PostFilter{IncludeUnpublished: true})
		if err != nil {
			return nil, fmt.Errorf("failed to count posts: %v", err)
		}
		published, err := db.CountPosts(&db.PostFilter{Status: db.PostStatusPublished})
		if err != nil {
			return nil, fmt.Errorf("failed to count posts: %v", err)
		}
		drafts, err := db.CountPosts(&db.PostFilter{Status: db.PostStatusDraft})
		if err != nil {
			return nil, fmt.Errorf("failed to count posts: %v", err)
		}
		photos, err := db.CountPosts(&db.PostFilter{IncludeUnpublished: true, Type: "photo"})
		if err != nil {
			return nil, fmt.Errorf("failed to count posts: %v", err)
		}
		videos, err := db.CountPosts(&db.PostFilter{IncludeUnpublished: true, Type: "video"})
		if err != nil {
			return nil, fmt.Errorf("failed to count posts: %v", err)
		}
		tags, err := mcpScalarInt("SELECT COUNT(*) FROM tags")
		if err != nil {
			return nil, fmt.Errorf("failed to count tags: %v", err)
		}
		comments, err := mcpScalarInt("SELECT COUNT(*) FROM comments")
		if err != nil {
			return nil, fmt.Errorf("failed to count comments: %v", err)
		}
		latest, err := mcpLatestPostAt("")
		if err != nil {
			return nil, fmt.Errorf("failed to load latest post: %v", err)
		}
		s.TotalPosts = all
		s.PublishedPosts = published
		s.DraftPosts = &drafts
		s.PhotoPosts = photos
		s.VideoPosts = videos
		s.TotalTags = tags
		s.TotalComments = comments
		s.LatestPostAt = latest
		return s, nil
	}

	s.Scope = "user"
	visible, err := db.CountPosts(&db.PostFilter{})
	if err != nil {
		return nil, fmt.Errorf("failed to count posts: %v", err)
	}
	photos, err := db.CountPosts(&db.PostFilter{Type: "photo"})
	if err != nil {
		return nil, fmt.Errorf("failed to count posts: %v", err)
	}
	videos, err := db.CountPosts(&db.PostFilter{Type: "video"})
	if err != nil {
		return nil, fmt.Errorf("failed to count posts: %v", err)
	}
	tags, err := db.ListTagsWithCounts()
	if err != nil {
		return nil, fmt.Errorf("failed to list tags: %v", err)
	}
	comments, err := mcpScalarInt(
		"SELECT COUNT(*) FROM comments c JOIN posts p ON p.id = c.post_id WHERE p." + mcpPublicPostWhere,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to count comments: %v", err)
	}
	latest, err := mcpLatestPostAt(mcpPublicPostWhere)
	if err != nil {
		return nil, fmt.Errorf("failed to load latest post: %v", err)
	}
	s.TotalPosts = visible
	s.PublishedPosts = visible
	s.PhotoPosts = photos
	s.VideoPosts = videos
	s.TotalTags = len(tags)
	s.TotalComments = comments
	s.LatestPostAt = latest
	return s, nil
}
