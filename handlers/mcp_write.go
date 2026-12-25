package handlers

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"

	"redchef/db"
)

// ── Principal / authorization helpers ──

// mcpRequireUser resolves the current account for a regular user-scoped write.
// The deployment fallback env token is deliberately rejected here: it is an
// operator credential for admin-scoped actions and reads, not a user identity.
func mcpRequireUser(principal mcpPrincipal) (*db.User, error) {
	if principal.EnvToken || principal.TokenID == 0 || principal.UserID <= 0 {
		return nil, fmt.Errorf("this tool requires a personal API token bound to a user account")
	}
	user, err := db.GetUserByID(principal.UserID)
	if err != nil || user == nil {
		return nil, fmt.Errorf("token owner account not found")
	}
	return user, nil
}

// mcpRequireAdmin enforces the current admin role from the database for both
// personal tokens and the deployment fallback token. A normal user token can
// never reach an admin tool, and a demoted admin loses access immediately.
func mcpRequireAdmin(principal mcpPrincipal) (*db.User, error) {
	if principal.UserID <= 0 {
		return nil, fmt.Errorf("admin access required")
	}
	user, err := db.GetUserByID(principal.UserID)
	if err != nil || user == nil {
		return nil, fmt.Errorf("admin access required")
	}
	if user.Role != "admin" {
		return nil, fmt.Errorf("admin access required")
	}
	return user, nil
}

func mcpVisiblePost(id int64) (*db.Post, error) {
	post, err := db.GetPost(id)
	if err != nil || !post.IsVisible() {
		return nil, fmt.Errorf("post not found")
	}
	return post, nil
}

// mcpInvokeHandler reuses an existing REST handler in-process for MCP writes so
// validation, side effects and response shapes stay identical. The synthetic
// request carries only the resolved user id (never a session cookie or CSRF
// header) and path values.
func mcpInvokeHandler(h http.HandlerFunc, method, target string, userID int64, body []byte, contentType string, pathValues map[string]string) (any, error) {
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if userID > 0 {
		req.Header.Set("X-User-ID", strconv.FormatInt(userID, 10))
	}
	for k, v := range pathValues {
		req.SetPathValue(k, v)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code >= http.StatusBadRequest {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(rec.Body.Bytes(), &e) == nil && strings.TrimSpace(e.Error) != "" {
			return nil, fmt.Errorf("%s", e.Error)
		}
		return nil, fmt.Errorf("request failed with status %d", rec.Code)
	}
	if len(bytes.TrimSpace(rec.Body.Bytes())) == 0 {
		return map[string]any{"ok": true}, nil
	}
	var out any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		return nil, fmt.Errorf("failed to parse handler response")
	}
	return out, nil
}

func mcpBuildMultipart(fields map[string]string, fieldName, filename string, data []byte) ([]byte, string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return nil, "", err
		}
	}
	part, err := mw.CreateFormFile(fieldName, filename)
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(data); err != nil {
		return nil, "", err
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

func mcpDecodeUpload(contentBase64, filename string) ([]byte, string, error) {
	encoded := strings.TrimSpace(contentBase64)
	if encoded == "" {
		return nil, "", fmt.Errorf("file_content_base64 is required")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, "", fmt.Errorf("file_content_base64 must be valid base64")
	}
	if len(data) == 0 {
		return nil, "", fmt.Errorf("file_content_base64 must not be empty")
	}
	if len(data) > mcpMaxRequestBody {
		return nil, "", fmt.Errorf("file too large")
	}
	name := strings.TrimSpace(filename)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || filepath.Base(name) != name {
		return nil, "", fmt.Errorf("filename is required and must not contain path separators")
	}
	return data, name, nil
}

// ── Tool definitions ──

func mcpRecipeSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "Optional recipe metadata.",
		"properties": map[string]any{
			"ingredients":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"steps":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"servings":     map[string]any{"type": "integer", "minimum": 0},
			"prep_minutes": map[string]any{"type": "integer", "minimum": 0},
			"cook_minutes": map[string]any{"type": "integer", "minimum": 0},
		},
		"additionalProperties": false,
	}
}

func mcpWriteToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "create_comment",
			"description": "Create a comment on a publicly visible post as the token owner. Requires a personal API token (the deployment env token cannot act as a user).",
			"inputSchema": mcpInputSchema(map[string]any{
				"post_id":   map[string]any{"type": "integer", "minimum": 1, "description": "Post ID."},
				"body":      map[string]any{"type": "string", "description": "Comment text."},
				"parent_id": map[string]any{"type": "integer", "minimum": 1, "description": "Optional parent comment ID for a reply."},
			}, "post_id", "body"),
		},
		{
			"name":        "toggle_favourite",
			"description": "Toggle the token owner's favourite on a publicly visible post. Requires a personal API token.",
			"inputSchema": mcpInputSchema(map[string]any{
				"post_id": map[string]any{"type": "integer", "minimum": 1, "description": "Post ID."},
			}, "post_id"),
		},
		{
			"name":        "remove_favourite",
			"description": "Remove the token owner's favourite from a publicly visible post. Requires a personal API token.",
			"inputSchema": mcpInputSchema(map[string]any{
				"post_id": map[string]any{"type": "integer", "minimum": 1, "description": "Post ID."},
			}, "post_id"),
		},
		{
			"name":        "update_notification_preferences",
			"description": "Update the token owner's notification preferences (new posts, email, push). Omitted fields keep their current value. Requires a personal API token.",
			"inputSchema": mcpInputSchema(map[string]any{
				"new_posts": map[string]any{"type": "boolean", "description": "In-app new-post notifications."},
				"email":     map[string]any{"type": "boolean", "description": "Email notifications."},
				"push":      map[string]any{"type": "boolean", "description": "Push notifications."},
			}),
		},
		{
			"name":        "register_device",
			"description": "Register an FCM/APNS device token for the token owner. Requires a personal API token.",
			"inputSchema": mcpInputSchema(map[string]any{
				"token":    map[string]any{"type": "string", "description": "Device push token."},
				"platform": map[string]any{"type": "string", "description": "Device platform (default android)."},
			}, "token"),
		},
		{
			"name":        "unregister_device",
			"description": "Unregister one of the token owner's device tokens. Requires a personal API token.",
			"inputSchema": mcpInputSchema(map[string]any{
				"token": map[string]any{"type": "string", "description": "Device push token."},
			}, "token"),
		},
		{
			"name":        "subscribe_webpush",
			"description": "Save a Web Push subscription for the token owner. Requires a personal API token.",
			"inputSchema": mcpInputSchema(map[string]any{
				"endpoint": map[string]any{"type": "string", "description": "Push service endpoint URL."},
				"p256dh":   map[string]any{"type": "string", "description": "Subscription p256dh key."},
				"auth":     map[string]any{"type": "string", "description": "Subscription auth secret."},
			}, "endpoint", "p256dh", "auth"),
		},
		{
			"name":        "unsubscribe_webpush",
			"description": "Remove one of the token owner's Web Push subscriptions. Requires a personal API token.",
			"inputSchema": mcpInputSchema(map[string]any{
				"endpoint": map[string]any{"type": "string", "description": "Push service endpoint URL."},
			}, "endpoint"),
		},
		{
			"name":        "create_post",
			"description": "Admin only: upload media and create a post. The file is base64-encoded; the total MCP request body is limited to 4 MiB. Media processing runs asynchronously.",
			"inputSchema": mcpInputSchema(map[string]any{
				"file_content_base64": map[string]any{"type": "string", "description": "Base64-encoded image or video file."},
				"filename":            map[string]any{"type": "string", "description": "Original filename including extension (jpg, jpeg, png, gif, webp, mp4, webm, mov)."},
				"title":               map[string]any{"type": "string", "description": "Post title (defaults to today's date)."},
				"description":         map[string]any{"type": "string", "description": "Post description."},
				"locked":              map[string]any{"type": "boolean", "description": "Whether the recipe is locked to paid/admin viewers."},
				"tags":                map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Tag names."},
				"recipe":              mcpRecipeSchema(),
				"status":              map[string]any{"type": "string", "enum": []string{"draft", "published"}, "description": "Lifecycle status (default published)."},
				"scheduled_at":        map[string]any{"type": "string", "description": "Optional publish time (RFC3339 or YYYY-MM-DDTHH:MM)."},
			}, "file_content_base64", "filename"),
		},
		{
			"name":        "update_post",
			"description": "Admin only: update a post's title, description, lock state, recipe, tags, status or schedule.",
			"inputSchema": mcpInputSchema(map[string]any{
				"id":             map[string]any{"type": "integer", "minimum": 1, "description": "Post ID."},
				"locked":         map[string]any{"type": "boolean", "description": "Whether the recipe is locked."},
				"title":          map[string]any{"type": "string", "description": "New title (must not be empty)."},
				"description":    map[string]any{"type": "string", "description": "New description."},
				"recipe":         mcpRecipeSchema(),
				"tags":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Replacement tag names."},
				"status":         map[string]any{"type": "string", "enum": []string{"draft", "published"}, "description": "Lifecycle status."},
				"scheduled_at":   map[string]any{"type": "string", "description": "Publish time (RFC3339 or YYYY-MM-DDTHH:MM)."},
				"clear_schedule": map[string]any{"type": "boolean", "description": "Remove the schedule."},
			}, "id"),
		},
		{
			"name":        "delete_post",
			"description": "Admin only: delete a post and its media files.",
			"inputSchema": mcpInputSchema(map[string]any{
				"id": map[string]any{"type": "integer", "minimum": 1, "description": "Post ID."},
			}, "id"),
		},
		{
			"name":        "replace_post_media",
			"description": "Admin only: replace the media file of an existing post. The file is base64-encoded; the total MCP request body is limited to 4 MiB.",
			"inputSchema": mcpInputSchema(map[string]any{
				"id":                  map[string]any{"type": "integer", "minimum": 1, "description": "Post ID."},
				"file_content_base64": map[string]any{"type": "string", "description": "Base64-encoded image or video file."},
				"filename":            map[string]any{"type": "string", "description": "Original filename including extension."},
			}, "id", "file_content_base64", "filename"),
		},
		{
			"name":        "set_post_links",
			"description": "Admin only: replace the linked posts of a post. Pass an empty array to clear links.",
			"inputSchema": mcpInputSchema(map[string]any{
				"id":         map[string]any{"type": "integer", "minimum": 1, "description": "Post ID."},
				"linked_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer", "minimum": 1}, "description": "Linked post IDs in display order."},
			}, "id", "linked_ids"),
		},
		{
			"name":        "admin_update_user",
			"description": "Admin only: update a user's paid flag and/or role. User deletion is not exposed over MCP.",
			"inputSchema": mcpInputSchema(map[string]any{
				"id":   map[string]any{"type": "integer", "minimum": 1, "description": "User ID."},
				"paid": map[string]any{"type": "boolean", "description": "Paid access flag."},
				"role": map[string]any{"type": "string", "enum": []string{"admin", "normal"}, "description": "Account role."},
			}, "id"),
		},
		{
			"name":        "delete_comment",
			"description": "Admin only: delete a comment by ID.",
			"inputSchema": mcpInputSchema(map[string]any{
				"id": map[string]any{"type": "integer", "minimum": 1, "description": "Comment ID."},
			}, "id"),
		},
	}
}

// ── Regular user write tools ──

type mcpCreateCommentArgs struct {
	PostID   int64  `json:"post_id"`
	Body     string `json:"body"`
	ParentID *int64 `json:"parent_id"`
}

func toolCreateComment(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpCreateCommentArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	user, err := mcpRequireUser(principal)
	if err != nil {
		return nil, err
	}
	if args.PostID <= 0 {
		return nil, fmt.Errorf("post_id is required and must be a positive integer")
	}
	if strings.TrimSpace(args.Body) == "" {
		return nil, fmt.Errorf("body is required")
	}
	if _, err := mcpVisiblePost(args.PostID); err != nil {
		return nil, err
	}
	if args.ParentID != nil {
		if *args.ParentID <= 0 {
			return nil, fmt.Errorf("parent_id must be a positive integer")
		}
		if _, err := db.GetComment(*args.ParentID); err != nil {
			return nil, fmt.Errorf("parent comment not found")
		}
	}
	comment, err := db.CreateComment(args.PostID, user.ID, args.ParentID, args.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to create comment")
	}
	// Deliberately omit Username, which is the commenter's email.
	return mcpComment{
		ID:        comment.ID,
		PostID:    comment.PostID,
		UserID:    comment.UserID,
		ParentID:  comment.ParentID,
		Body:      comment.Body,
		CreatedAt: comment.CreatedAt,
	}, nil
}

type mcpPostTargetArgs struct {
	PostID int64 `json:"post_id"`
}

func toolToggleFavourite(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpPostTargetArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	user, err := mcpRequireUser(principal)
	if err != nil {
		return nil, err
	}
	if args.PostID <= 0 {
		return nil, fmt.Errorf("post_id is required and must be a positive integer")
	}
	if _, err := mcpVisiblePost(args.PostID); err != nil {
		return nil, err
	}
	favourited, err := db.ToggleFavourite(user.ID, args.PostID)
	if err != nil {
		return nil, fmt.Errorf("failed to toggle favourite")
	}
	count, _ := db.GetFavouriteCount(args.PostID)
	return map[string]any{
		"post_id":         args.PostID,
		"favourited":      favourited,
		"favourite_count": count,
	}, nil
}

func toolRemoveFavourite(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpPostTargetArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	user, err := mcpRequireUser(principal)
	if err != nil {
		return nil, err
	}
	if args.PostID <= 0 {
		return nil, fmt.Errorf("post_id is required and must be a positive integer")
	}
	if _, err := mcpVisiblePost(args.PostID); err != nil {
		return nil, err
	}
	if err := db.RemoveFavourite(user.ID, args.PostID); err != nil {
		return nil, fmt.Errorf("failed to remove favourite")
	}
	count, _ := db.GetFavouriteCount(args.PostID)
	return map[string]any{
		"post_id":         args.PostID,
		"favourited":      false,
		"favourite_count": count,
	}, nil
}

type mcpNotificationPrefsArgs struct {
	NewPosts *bool `json:"new_posts"`
	Email    *bool `json:"email"`
	Push     *bool `json:"push"`
}

func toolUpdateNotificationPreferences(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpNotificationPrefsArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	user, err := mcpRequireUser(principal)
	if err != nil {
		return nil, err
	}
	if args.NewPosts == nil && args.Email == nil && args.Push == nil {
		return nil, fmt.Errorf("at least one of new_posts, email or push is required")
	}
	prefs, err := db.GetNotificationPrefs(user.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get preferences")
	}
	if args.NewPosts != nil {
		prefs.NewPosts = *args.NewPosts
	}
	if args.Email != nil {
		prefs.Email = *args.Email
	}
	if args.Push != nil {
		prefs.Push = *args.Push
	}
	if err := db.UpsertNotificationPrefs(prefs); err != nil {
		return nil, fmt.Errorf("failed to save preferences")
	}
	saved, err := db.GetNotificationPrefs(user.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get preferences")
	}
	return saved, nil
}

type mcpRegisterDeviceArgs struct {
	Token    string `json:"token"`
	Platform string `json:"platform"`
}

func toolRegisterDevice(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpRegisterDeviceArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	user, err := mcpRequireUser(principal)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(args.Token)
	if token == "" {
		return nil, fmt.Errorf("token is required")
	}
	if len(token) > 4096 {
		return nil, fmt.Errorf("token is too long")
	}
	platform := strings.TrimSpace(args.Platform)
	if len(platform) > 64 {
		return nil, fmt.Errorf("platform is too long")
	}
	if err := db.SaveDeviceToken(user.ID, token, platform); err != nil {
		return nil, fmt.Errorf("failed to save device token")
	}
	// Never echo the device token back.
	return map[string]any{"ok": true}, nil
}

type mcpDeviceTokenArgs struct {
	Token string `json:"token"`
}

func toolUnregisterDevice(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpDeviceTokenArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	user, err := mcpRequireUser(principal)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(args.Token)
	if token == "" {
		return nil, fmt.Errorf("token is required")
	}
	if err := db.DeleteDeviceToken(user.ID, token); err != nil {
		return nil, fmt.Errorf("failed to delete device token")
	}
	return map[string]any{"ok": true}, nil
}

type mcpSubscribeWebPushArgs struct {
	Endpoint string `json:"endpoint"`
	P256dh   string `json:"p256dh"`
	Auth     string `json:"auth"`
}

func toolSubscribeWebPush(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpSubscribeWebPushArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	user, err := mcpRequireUser(principal)
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimSpace(args.Endpoint)
	p256dh := strings.TrimSpace(args.P256dh)
	auth := strings.TrimSpace(args.Auth)
	if endpoint == "" || p256dh == "" || auth == "" {
		return nil, fmt.Errorf("endpoint, p256dh and auth are required")
	}
	if len(endpoint) > 4096 || len(p256dh) > 512 || len(auth) > 512 {
		return nil, fmt.Errorf("web push subscription fields are too long")
	}
	if err := db.SaveWebPushSubscription(user.ID, endpoint, p256dh, auth, "mcp"); err != nil {
		return nil, fmt.Errorf("failed to save subscription")
	}
	// Never echo endpoint or subscription keys back.
	return map[string]any{"ok": true}, nil
}

type mcpUnsubscribeWebPushArgs struct {
	Endpoint string `json:"endpoint"`
}

func toolUnsubscribeWebPush(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpUnsubscribeWebPushArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	user, err := mcpRequireUser(principal)
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimSpace(args.Endpoint)
	if endpoint == "" {
		return nil, fmt.Errorf("endpoint is required")
	}
	if err := db.DeleteWebPushSubscription(user.ID, endpoint); err != nil {
		return nil, fmt.Errorf("failed to delete subscription")
	}
	return map[string]any{"ok": true}, nil
}

// ── Admin write tools ──

type mcpCreatePostArgs struct {
	FileContentBase64 string         `json:"file_content_base64"`
	Filename          string         `json:"filename"`
	Title             string         `json:"title"`
	Description       string         `json:"description"`
	Locked            bool           `json:"locked"`
	Tags              []string       `json:"tags"`
	Recipe            *db.RecipeData `json:"recipe"`
	Status            string         `json:"status"`
	ScheduledAt       string         `json:"scheduled_at"`
}

func toolCreatePost(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpCreatePostArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	admin, err := mcpRequireAdmin(principal)
	if err != nil {
		return nil, err
	}
	data, filename, err := mcpDecodeUpload(args.FileContentBase64, args.Filename)
	if err != nil {
		return nil, err
	}
	status := strings.TrimSpace(args.Status)
	if status != "" && status != db.PostStatusDraft && status != db.PostStatusPublished {
		return nil, fmt.Errorf("status must be 'draft' or 'published'")
	}
	if sched := strings.TrimSpace(args.ScheduledAt); sched != "" {
		if _, err := parseScheduleTime(sched); err != nil {
			return nil, fmt.Errorf("invalid scheduled_at: must be RFC3339 or YYYY-MM-DDTHH:MM")
		}
	}
	if len(args.Tags) > db.MaxTagsPerPost {
		return nil, fmt.Errorf("tags: at most %d tags allowed", db.MaxTagsPerPost)
	}
	for _, tag := range args.Tags {
		if len(strings.TrimSpace(tag)) > db.MaxTagLength {
			return nil, fmt.Errorf("tags: each tag must be at most %d characters", db.MaxTagLength)
		}
	}
	if args.Recipe != nil {
		recipe := *args.Recipe
		db.NormalizeRecipe(&recipe)
		if err := db.ValidateRecipeData(&recipe); err != nil {
			return nil, fmt.Errorf("invalid recipe: %v", err)
		}
		args.Recipe = &recipe
	}

	fields := map[string]string{
		"locked": strconv.FormatBool(args.Locked),
	}
	if strings.TrimSpace(args.Title) != "" {
		fields["title"] = args.Title
	}
	if args.Description != "" {
		fields["description"] = args.Description
	}
	if len(args.Tags) > 0 {
		fields["tags"] = strings.Join(args.Tags, ",")
	}
	if args.Recipe != nil {
		b, err := json.Marshal(args.Recipe)
		if err != nil {
			return nil, fmt.Errorf("invalid recipe")
		}
		fields["recipe"] = string(b)
	}
	if status != "" {
		fields["status"] = status
	}
	if sched := strings.TrimSpace(args.ScheduledAt); sched != "" {
		fields["scheduled_at"] = sched
	}

	body, contentType, err := mcpBuildMultipart(fields, "file", filename, data)
	if err != nil {
		return nil, fmt.Errorf("failed to build upload")
	}
	return mcpInvokeHandler(AdminUpload, http.MethodPost, "/api/posts", admin.ID, body, contentType, nil)
}

type mcpUpdatePostArgs struct {
	ID            int64          `json:"id"`
	Locked        *bool          `json:"locked"`
	Title         *string        `json:"title"`
	Description   *string        `json:"description"`
	Recipe        *db.RecipeData `json:"recipe"`
	Tags          *[]string      `json:"tags"`
	Status        *string        `json:"status"`
	ScheduledAt   *string        `json:"scheduled_at"`
	ClearSchedule bool           `json:"clear_schedule"`
}

func toolUpdatePost(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpUpdatePostArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	admin, err := mcpRequireAdmin(principal)
	if err != nil {
		return nil, err
	}
	if args.ID <= 0 {
		return nil, fmt.Errorf("id is required and must be a positive integer")
	}
	if args.Locked == nil && args.Title == nil && args.Description == nil &&
		args.Recipe == nil && args.Tags == nil && args.Status == nil &&
		args.ScheduledAt == nil && !args.ClearSchedule {
		return nil, fmt.Errorf("at least one field (locked, title, description, recipe, tags, status, scheduled_at) is required")
	}
	if _, err := db.GetPost(args.ID); err != nil {
		return nil, fmt.Errorf("post not found")
	}
	if args.Title != nil && strings.TrimSpace(*args.Title) == "" {
		return nil, fmt.Errorf("title cannot be empty")
	}
	if args.Status != nil {
		status := strings.TrimSpace(*args.Status)
		if status == "" {
			status = db.PostStatusPublished
		}
		if status != db.PostStatusDraft && status != db.PostStatusPublished {
			return nil, fmt.Errorf("status must be 'draft' or 'published'")
		}
	}
	if args.ScheduledAt != nil && strings.TrimSpace(*args.ScheduledAt) != "" {
		if _, err := parseScheduleTime(*args.ScheduledAt); err != nil {
			return nil, fmt.Errorf("invalid scheduled_at: must be RFC3339 or YYYY-MM-DDTHH:MM")
		}
	}
	if args.Recipe != nil {
		recipe := *args.Recipe
		db.NormalizeRecipe(&recipe)
		if err := db.ValidateRecipeData(&recipe); err != nil {
			return nil, fmt.Errorf("invalid recipe: %v", err)
		}
		args.Recipe = &recipe
	}
	if args.Tags != nil {
		if len(*args.Tags) > db.MaxTagsPerPost {
			return nil, fmt.Errorf("tags: at most %d tags allowed", db.MaxTagsPerPost)
		}
		for _, tag := range *args.Tags {
			if len(strings.TrimSpace(tag)) > db.MaxTagLength {
				return nil, fmt.Errorf("tags: each tag must be at most %d characters", db.MaxTagLength)
			}
		}
	}

	reqBody := UpdatePostRequest{
		Locked:        args.Locked,
		Title:         args.Title,
		Description:   args.Description,
		Recipe:        args.Recipe,
		Tags:          args.Tags,
		Status:        args.Status,
		ScheduledAt:   args.ScheduledAt,
		ClearSchedule: args.ClearSchedule,
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("failed to encode request")
	}
	return mcpInvokeHandler(AdminUpdatePost, http.MethodPatch, "/api/admin/posts/"+strconv.FormatInt(args.ID, 10), admin.ID, body, "application/json", map[string]string{"id": strconv.FormatInt(args.ID, 10)})
}

type mcpDeletePostArgs struct {
	ID int64 `json:"id"`
}

func toolDeletePost(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpDeletePostArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	admin, err := mcpRequireAdmin(principal)
	if err != nil {
		return nil, err
	}
	if args.ID <= 0 {
		return nil, fmt.Errorf("id is required and must be a positive integer")
	}
	if _, err := db.GetPost(args.ID); err != nil {
		return nil, fmt.Errorf("post not found")
	}
	idStr := strconv.FormatInt(args.ID, 10)
	if _, err := mcpInvokeHandler(AdminDeletePost, http.MethodDelete, "/api/admin/posts/"+idStr, admin.ID, nil, "", map[string]string{"id": idStr}); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "id": args.ID}, nil
}

type mcpReplaceMediaArgs struct {
	ID                int64  `json:"id"`
	FileContentBase64 string `json:"file_content_base64"`
	Filename          string `json:"filename"`
}

func toolReplacePostMedia(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpReplaceMediaArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	admin, err := mcpRequireAdmin(principal)
	if err != nil {
		return nil, err
	}
	if args.ID <= 0 {
		return nil, fmt.Errorf("id is required and must be a positive integer")
	}
	if _, err := db.GetPost(args.ID); err != nil {
		return nil, fmt.Errorf("post not found")
	}
	data, filename, err := mcpDecodeUpload(args.FileContentBase64, args.Filename)
	if err != nil {
		return nil, err
	}
	body, contentType, err := mcpBuildMultipart(map[string]string{}, "file", filename, data)
	if err != nil {
		return nil, fmt.Errorf("failed to build upload")
	}
	idStr := strconv.FormatInt(args.ID, 10)
	return mcpInvokeHandler(AdminReplaceMedia, http.MethodPut, "/api/admin/posts/"+idStr+"/media", admin.ID, body, contentType, map[string]string{"id": idStr})
}

type mcpSetPostLinksArgs struct {
	ID        int64    `json:"id"`
	LinkedIDs *[]int64 `json:"linked_ids"`
}

func toolSetPostLinks(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpSetPostLinksArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	admin, err := mcpRequireAdmin(principal)
	if err != nil {
		return nil, err
	}
	if args.ID <= 0 {
		return nil, fmt.Errorf("id is required and must be a positive integer")
	}
	if args.LinkedIDs == nil {
		return nil, fmt.Errorf("linked_ids is required (use an empty array to clear links)")
	}
	if _, err := db.GetPost(args.ID); err != nil {
		return nil, fmt.Errorf("post not found")
	}
	seen := map[int64]bool{}
	ids := make([]int64, 0, len(*args.LinkedIDs))
	for _, linkedID := range *args.LinkedIDs {
		if linkedID <= 0 {
			return nil, fmt.Errorf("linked_ids must contain positive integers")
		}
		if linkedID == args.ID {
			return nil, fmt.Errorf("a post cannot link to itself")
		}
		if seen[linkedID] {
			return nil, fmt.Errorf("linked_ids must not contain duplicates")
		}
		seen[linkedID] = true
		if _, err := db.GetPost(linkedID); err != nil {
			return nil, fmt.Errorf("linked post not found: %d", linkedID)
		}
		ids = append(ids, linkedID)
	}
	body, err := json.Marshal(SetLinksRequest{LinkedIDs: ids})
	if err != nil {
		return nil, fmt.Errorf("failed to encode request")
	}
	idStr := strconv.FormatInt(args.ID, 10)
	res, err := mcpInvokeHandler(AdminSetPostLinks, http.MethodPut, "/api/admin/posts/"+idStr+"/links", admin.ID, body, "application/json", map[string]string{"id": idStr})
	if err != nil {
		return nil, err
	}
	links, ok := res.([]any)
	if !ok || links == nil {
		links = []any{}
	}
	return map[string]any{"post_id": args.ID, "links": links}, nil
}

type mcpAdminUpdateUserArgs struct {
	ID   int64   `json:"id"`
	Paid *bool   `json:"paid"`
	Role *string `json:"role"`
}

func toolAdminUpdateUser(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpAdminUpdateUserArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	admin, err := mcpRequireAdmin(principal)
	if err != nil {
		return nil, err
	}
	if args.ID <= 0 {
		return nil, fmt.Errorf("id is required and must be a positive integer")
	}
	if args.Paid == nil && args.Role == nil {
		return nil, fmt.Errorf("at least one field (paid, role) is required")
	}
	if args.Role != nil && *args.Role != "admin" && *args.Role != "normal" {
		return nil, fmt.Errorf("role must be 'admin' or 'normal'")
	}
	if _, err := db.GetUserByID(args.ID); err != nil {
		return nil, fmt.Errorf("user not found")
	}
	payload := map[string]any{}
	if args.Paid != nil {
		payload["paid"] = *args.Paid
	}
	if args.Role != nil {
		payload["role"] = *args.Role
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to encode request")
	}
	idStr := strconv.FormatInt(args.ID, 10)
	return mcpInvokeHandler(AdminUpdateUser, http.MethodPatch, "/api/admin/users/"+idStr, admin.ID, body, "application/json", map[string]string{"id": idStr})
}

type mcpCommentIDArgs struct {
	ID int64 `json:"id"`
}

func toolDeleteComment(principal mcpPrincipal, rawArgs json.RawMessage) (any, error) {
	var args mcpCommentIDArgs
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	admin, err := mcpRequireAdmin(principal)
	if err != nil {
		return nil, err
	}
	if args.ID <= 0 {
		return nil, fmt.Errorf("id is required and must be a positive integer")
	}
	if _, err := db.GetComment(args.ID); err != nil {
		return nil, fmt.Errorf("comment not found")
	}
	idStr := strconv.FormatInt(args.ID, 10)
	if _, err := mcpInvokeHandler(AdminDeleteComment, http.MethodDelete, "/api/admin/comments/"+idStr, admin.ID, nil, "", map[string]string{"id": idStr}); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "id": args.ID}, nil
}
