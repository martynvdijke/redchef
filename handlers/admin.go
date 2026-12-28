package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"redchef/db"
)

// ProcessWG tracks in-flight media processing goroutines for test cleanup.
var ProcessWG sync.WaitGroup

type AnalyticsSettingsRequest struct {
	UmamiScriptURL  string `json:"umami_script_url"`
	UmamiWebsiteID  string `json:"umami_website_id"`
	TrackingEnabled bool   `json:"tracking_enabled"`
}

type EmailSettingsRequest struct {
	SMTPHost    string `json:"smtp_host"`
	SMTPPort    int    `json:"smtp_port"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	FromAddr    string `json:"from_addr"`
	Encryption  string `json:"encryption"`
	GotifyURL   string `json:"gotify_url"`
	GotifyToken string `json:"gotify_token"`
}

var uploadDir string

func init() {
	uploadDir = os.Getenv("UPLOAD_DIR")
	if uploadDir == "" {
		uploadDir = "/app/media"
	}
	os.MkdirAll(uploadDir, 0755)
}

// ── Posts ──

func AdminListPosts(w http.ResponseWriter, r *http.Request) {
	// Admins see everything; optional ?status=draft|published narrows.
	filter := &db.PostFilter{IncludeUnpublished: true}
	if status := r.URL.Query().Get("status"); status != "" {
		if status != db.PostStatusDraft && status != db.PostStatusPublished {
			jsonError(w, "invalid status filter: must be 'draft' or 'published'", http.StatusBadRequest)
			return
		}
		filter.Status = status
	}
	posts, err := db.GetPosts(filter)
	if err != nil {
		jsonError(w, "failed to list posts", http.StatusInternalServerError)
		return
	}
	if posts == nil {
		posts = []db.Post{}
	}
	for i := range posts {
		tags, _ := db.GetTagsForPost(posts[i].ID)
		posts[i].Tags = tags
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(posts)
}

// detectUploadMedia sniffs the first bytes of an upload and maps them to the
// same media families the rest of the pipeline understands. It rewinds the
// reader so callers can persist the full file afterwards. A file whose content
// does not agree with its extension is rejected.
func detectUploadMedia(f io.ReadSeeker, ext string) (string, error) {
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	head = head[:n]
	mime := http.DetectContentType(head)

	switch mime {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		if ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".gif" || ext == ".webp" {
			return "photo", nil
		}
	case "video/mp4", "video/webm":
		if ext == ".mp4" || ext == ".webm" || ext == ".mov" {
			return "video", nil
		}
	}

	// Go's sniffer reports common ISO-BMFF/MOV files as octet-stream. Accept
	// an ftyp box (optionally QuickTime "qt  ") for video extensions.
	if len(head) >= 12 && string(head[4:8]) == "ftyp" {
		if ext == ".mp4" || ext == ".webm" || ext == ".mov" {
			return "video", nil
		}
	}
	return "", fmt.Errorf("unsupported content type %q", mime)
}

func AdminUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 50<<20)

	if err := r.ParseMultipartForm(10 << 20); err != nil {
		jsonError(w, "file too large or invalid form", http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		jsonError(w, "missing file", http.StatusBadRequest)
		return
	}
	defer file.Close()

	title := r.FormValue("title")
	description := r.FormValue("description")
	lockedStr := r.FormValue("locked")
	locked := lockedStr == "true" || lockedStr == "on"

	if title == "" {
		title = time.Now().Format("January 2, 2006")
	}

	ext := strings.ToLower(filepath.Ext(header.Filename))
	var mediaType string
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp":
		mediaType = "photo"
	case ".mp4", ".webm", ".mov":
		mediaType = "video"
	default:
		jsonError(w, "unsupported file type: "+ext, http.StatusBadRequest)
		return
	}

	// Confirm the bytes match the claimed media family; extensions alone are
	// attacker-controlled. detectUploadMedia also rewinds the file for saving.
	detected, err := detectUploadMedia(file, ext)
	if err != nil || detected != mediaType {
		jsonError(w, "unsupported or invalid file content", http.StatusBadRequest)
		return
	}

	// Save original file temporarily
	filename := fmt.Sprintf("_raw_%d%s", generateID(), ext)
	dst, err := os.Create(filepath.Join(uploadDir, filename))
	if err != nil {
		jsonError(w, "failed to save file", http.StatusInternalServerError)
		return
	}
	if _, err := io.Copy(dst, file); err != nil {
		dst.Close()
		os.Remove(filepath.Join(uploadDir, filename))
		jsonError(w, "failed to save file", http.StatusInternalServerError)
		return
	}
	if err := dst.Close(); err != nil {
		os.Remove(filepath.Join(uploadDir, filename))
		jsonError(w, "failed to save file", http.StatusInternalServerError)
		return
	}

	// Create post immediately with processing=true
	post, err := db.CreatePost(title, description, mediaType, filename, filename, locked)
	if err != nil {
		os.Remove(filepath.Join(uploadDir, filename))
		jsonError(w, "failed to create post", http.StatusInternalServerError)
		return
	}

	// Optional recipe metadata: JSON object in the "recipe" form field.
	if recipeStr := r.FormValue("recipe"); strings.TrimSpace(recipeStr) != "" {
		var recipe db.RecipeData
		if err := json.Unmarshal([]byte(recipeStr), &recipe); err != nil {
			os.Remove(filepath.Join(uploadDir, filename))
			db.DeletePost(post.ID)
			jsonError(w, "invalid recipe JSON", http.StatusBadRequest)
			return
		}
		db.NormalizeRecipe(&recipe)
		if err := db.ValidateRecipeData(&recipe); err != nil {
			os.Remove(filepath.Join(uploadDir, filename))
			db.DeletePost(post.ID)
			jsonError(w, "invalid recipe: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := db.UpdatePostRecipe(post.ID, recipe); err != nil {
			jsonError(w, "failed to save recipe", http.StatusInternalServerError)
			return
		}
	}

	// Optional tags: comma-separated names in the "tags" form field.
	if tagsStr := r.FormValue("tags"); strings.TrimSpace(tagsStr) != "" {
		names := strings.Split(tagsStr, ",")
		if len(names) > db.MaxTagsPerPost {
			os.Remove(filepath.Join(uploadDir, filename))
			db.DeletePost(post.ID)
			jsonError(w, fmt.Sprintf("tags: at most %d tags allowed", db.MaxTagsPerPost), http.StatusBadRequest)
			return
		}
		for _, tag := range names {
			if len(strings.TrimSpace(tag)) > db.MaxTagLength {
				os.Remove(filepath.Join(uploadDir, filename))
				db.DeletePost(post.ID)
				jsonError(w, fmt.Sprintf("tags: each tag must be at most %d characters", db.MaxTagLength), http.StatusBadRequest)
				return
			}
		}
		if err := db.SetPostTags(post.ID, names); err != nil {
			jsonError(w, "failed to save tags", http.StatusInternalServerError)
			return
		}
	}

	// Optional lifecycle: status (draft|published) and scheduled_at
	// (RFC3339 or datetime-local). Defaults to published immediately.
	status := strings.TrimSpace(r.FormValue("status"))
	if status == "" {
		status = db.PostStatusPublished
	}
	var scheduledAt *time.Time
	if schedStr := strings.TrimSpace(r.FormValue("scheduled_at")); schedStr != "" {
		t, err := parseScheduleTime(schedStr)
		if err != nil {
			os.Remove(filepath.Join(uploadDir, filename))
			db.DeletePost(post.ID)
			jsonError(w, "invalid scheduled_at: must be RFC3339 or YYYY-MM-DDTHH:MM", http.StatusBadRequest)
			return
		}
		scheduledAt = &t
	}
	if err := db.SetPostStatus(post.ID, status, scheduledAt); err != nil {
		os.Remove(filepath.Join(uploadDir, filename))
		db.DeletePost(post.ID)
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Notify all users about the new post (async, best-effort)
	go SendNewPostNotification(*post, getUserID(r))
	go PushNewPostNotification(*post, getUserID(r))

	auditRequest(r, AuditEvent{
		Action:     "post.create",
		EntityType: "post",
		EntityID:   strconv.FormatInt(post.ID, 10),
		Summary:    auditActorName(r) + " created post #" + strconv.FormatInt(post.ID, 10) + " (" + post.Title + ")",
		HTTPStatus: http.StatusCreated,
		Metadata: map[string]any{
			"title":      post.Title,
			"media_type": post.MediaType,
			"status":     status,
			"locked":     post.Locked,
		},
	})

	// Process media asynchronously
	ProcessWG.Add(1)
	go func() {
		defer ProcessWG.Done()
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[media] Panic processing post %d: %v", post.ID, r)
			}
		}()
		processMedia(post.ID, filename, mediaType, ext)
	}()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"id":         post.ID,
		"title":      post.Title,
		"media_type": post.MediaType,
		"locked":     post.Locked,
		"created_at": post.CreatedAt,
		"processing": true,
		"message":    "Upload accepted, processing...",
	})
}

// AdminReplaceMedia replaces the media file of an existing post. The post's
// ID, title, description and lock state are preserved. Old media files are
// only removed once no other post still references them — legacy posts may
// share filenames due to the pre-fix ID collision bug.
func AdminReplaceMedia(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		jsonError(w, "invalid id", http.StatusBadRequest)
		return
	}

	post, err := db.GetPost(id)
	if err != nil {
		jsonError(w, "post not found", http.StatusNotFound)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 50<<20)
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		jsonError(w, "file too large or invalid form", http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		jsonError(w, "missing file", http.StatusBadRequest)
		return
	}
	defer file.Close()

	ext := strings.ToLower(filepath.Ext(header.Filename))
	var mediaType string
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp":
		mediaType = "photo"
	case ".mp4", ".webm", ".mov":
		mediaType = "video"
	default:
		jsonError(w, "unsupported file type: "+ext, http.StatusBadRequest)
		return
	}

	// Save the upload to a temporary raw file, then process it under the post
	// ID so the resulting filename is unique to this post.
	rawFilename := fmt.Sprintf("_raw_%d%s", generateID(), ext)
	dst, err := os.Create(filepath.Join(uploadDir, rawFilename))
	if err != nil {
		jsonError(w, "failed to save file", http.StatusInternalServerError)
		return
	}
	io.Copy(dst, file)
	dst.Close()
	srcPath := filepath.Join(uploadDir, rawFilename)
	defer os.Remove(srcPath)

	var newFilename, newThumbnail string
	switch mediaType {
	case "photo":
		newFilename, err = processImage(post.ID, srcPath, ext)
	case "video":
		newFilename, newThumbnail, err = processVideo(post.ID, srcPath)
	}
	if err != nil {
		log.Printf("[media] Error replacing post %d media: %v", post.ID, err)
		jsonError(w, "failed to process media", http.StatusInternalServerError)
		return
	}

	// Point the post at the new media first, then clean up the old files.
	if err := db.UpdatePostProcessing(post.ID, newFilename, newThumbnail); err != nil {
		log.Printf("[media] Error updating post %d after media replace: %v", post.ID, err)
		jsonError(w, "failed to update post", http.StatusInternalServerError)
		return
	}

	if newFilename != post.Filename {
		removeIfUnreferenced(post.Filename)
	}
	if newThumbnail != post.Thumbnail {
		removeIfUnreferenced(post.Thumbnail)
	}

	log.Printf("[media] Post %d media replaced: %s", post.ID, newFilename)
	auditRequest(r, AuditEvent{
		Action:     "post.media.replace",
		EntityType: "post",
		EntityID:   strconv.FormatInt(post.ID, 10),
		Summary:    auditActorName(r) + " replaced media for post #" + strconv.FormatInt(post.ID, 10) + " (" + post.Title + ")",
		HTTPStatus: http.StatusOK,
		Metadata:   map[string]any{"media_type": mediaType},
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"id":        post.ID,
		"filename":  newFilename,
		"thumbnail": newThumbnail,
		"message":   "Media replaced",
	})
}

// removeIfUnreferenced deletes a media file from disk unless another post
// still references it (legacy posts may share filenames).
func removeIfUnreferenced(filename string) {
	if filename == "" {
		return
	}
	var refs int
	if err := db.DB.QueryRow("SELECT COUNT(*) FROM posts WHERE filename = ? OR thumbnail = ?", filename, filename).Scan(&refs); err != nil {
		log.Printf("[media] Could not check references for %s: %v", filename, err)
		return
	}
	if refs <= 0 {
		if err := os.Remove(filepath.Join(uploadDir, filename)); err != nil && !os.IsNotExist(err) {
			log.Printf("[media] Could not remove old media %s: %v", filename, err)
		}
	}
}

type UpdatePostRequest struct {
	Locked      *bool          `json:"locked"`
	Title       *string        `json:"title"`
	Description *string        `json:"description"`
	Recipe      *db.RecipeData `json:"recipe"`
	Tags        *[]string      `json:"tags"`
	Status      *string        `json:"status"`
	// ScheduledAt accepts RFC3339 or datetime-local ("2006-01-02T15:04").
	ScheduledAt *string `json:"scheduled_at"`
	// ClearSchedule removes the schedule (publishes a scheduled post now,
	// keeping its status).
	ClearSchedule bool `json:"clear_schedule"`
}

// parseScheduleTime normalizes client-supplied schedule times to UTC.
func parseScheduleTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	formats := []string{
		time.RFC3339,
		"2006-01-02T15:04",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
	}
	for _, f := range formats {
		if t, err := time.Parse(f, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot parse schedule time: %q", s)
}

func AdminUpdatePost(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		jsonError(w, "invalid id", http.StatusBadRequest)
		return
	}

	var req UpdatePostRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.Locked == nil && req.Title == nil && req.Description == nil &&
		req.Recipe == nil && req.Tags == nil && req.Status == nil &&
		req.ScheduledAt == nil && !req.ClearSchedule {
		jsonError(w, "at least one field (locked, title, description, recipe, tags, status, scheduled_at) is required", http.StatusBadRequest)
		return
	}

	// Verify post exists first
	if _, err := db.GetPost(id); err != nil {
		jsonError(w, "post not found", http.StatusNotFound)
		return
	}

	if req.Locked != nil {
		if _, err := db.UpdatePostLock(id, *req.Locked); err != nil {
			jsonError(w, "failed to update lock state", http.StatusInternalServerError)
			return
		}
	}

	if req.Title != nil || req.Description != nil {
		post, _ := db.GetPost(id)
		title := post.Title
		description := post.Description
		if req.Title != nil {
			title = strings.TrimSpace(*req.Title)
			if title == "" {
				jsonError(w, "title cannot be empty", http.StatusBadRequest)
				return
			}
		}
		if req.Description != nil {
			description = *req.Description
		}
		if _, err := db.UpdatePostDetails(id, title, description); err != nil {
			jsonError(w, "failed to update post", http.StatusInternalServerError)
			return
		}
	}

	if req.Status != nil || req.ScheduledAt != nil || req.ClearSchedule {
		post, _ := db.GetPost(id)
		status := post.Status
		if req.Status != nil {
			status = strings.TrimSpace(*req.Status)
			if status == "" {
				status = db.PostStatusPublished
			}
			if status != db.PostStatusDraft && status != db.PostStatusPublished {
				jsonError(w, "status must be 'draft' or 'published'", http.StatusBadRequest)
				return
			}
		}
		var scheduledAt *time.Time
		if req.ClearSchedule {
			scheduledAt = nil
		} else if req.ScheduledAt != nil && strings.TrimSpace(*req.ScheduledAt) != "" {
			t, err := parseScheduleTime(*req.ScheduledAt)
			if err != nil {
				jsonError(w, "invalid scheduled_at: must be RFC3339 or YYYY-MM-DDTHH:MM", http.StatusBadRequest)
				return
			}
			scheduledAt = &t
		} else {
			scheduledAt = post.ScheduledAt
		}
		if err := db.SetPostStatus(id, status, scheduledAt); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	if req.Recipe != nil {
		db.NormalizeRecipe(req.Recipe)
		if err := db.ValidateRecipeData(req.Recipe); err != nil {
			jsonError(w, "invalid recipe: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := db.UpdatePostRecipe(id, *req.Recipe); err != nil {
			jsonError(w, "failed to update recipe", http.StatusInternalServerError)
			return
		}
	}

	if req.Tags != nil {
		if len(*req.Tags) > db.MaxTagsPerPost {
			jsonError(w, fmt.Sprintf("tags: at most %d tags allowed", db.MaxTagsPerPost), http.StatusBadRequest)
			return
		}
		for _, tag := range *req.Tags {
			if len(strings.TrimSpace(tag)) > db.MaxTagLength {
				jsonError(w, fmt.Sprintf("tags: each tag must be at most %d characters", db.MaxTagLength), http.StatusBadRequest)
				return
			}
		}
		if err := db.SetPostTags(id, *req.Tags); err != nil {
			jsonError(w, "failed to update tags", http.StatusInternalServerError)
			return
		}
	}

	post, err := db.GetPost(id)
	if err != nil {
		jsonError(w, "post not found", http.StatusNotFound)
		return
	}

	changed := []string{}
	if req.Locked != nil {
		changed = append(changed, "locked")
	}
	if req.Title != nil {
		changed = append(changed, "title")
	}
	if req.Description != nil {
		changed = append(changed, "description")
	}
	if req.Status != nil || req.ScheduledAt != nil || req.ClearSchedule {
		changed = append(changed, "status")
	}
	if req.Recipe != nil {
		changed = append(changed, "recipe")
	}
	if req.Tags != nil {
		changed = append(changed, "tags")
	}
	auditRequest(r, AuditEvent{
		Action:     "post.update",
		EntityType: "post",
		EntityID:   strconv.FormatInt(post.ID, 10),
		Summary:    auditActorName(r) + " updated post #" + strconv.FormatInt(post.ID, 10) + " (" + post.Title + ")",
		HTTPStatus: http.StatusOK,
		Metadata: map[string]any{
			"changed_fields": changed,
			"title":          post.Title,
			"status":         post.Status,
			"locked":         post.Locked,
		},
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(post)
}

func AdminDeletePost(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		jsonError(w, "invalid id", http.StatusBadRequest)
		return
	}

	post, err := db.GetPost(id)
	if err != nil {
		jsonError(w, "post not found", http.StatusNotFound)
		return
	}

	// Delete files from disk
	filePath := filepath.Join(uploadDir, post.Filename)
	os.Remove(filePath)
	if post.Thumbnail != "" && post.Thumbnail != post.Filename {
		os.Remove(filepath.Join(uploadDir, post.Thumbnail))
	}
	// Also remove raw file if exists
	os.Remove(filepath.Join(uploadDir, fmt.Sprintf("_raw_%d*", id)))

	if err := db.DeletePost(id); err != nil {
		jsonError(w, "failed to delete post", http.StatusInternalServerError)
		return
	}

	auditRequest(r, AuditEvent{
		Action:     "post.delete",
		EntityType: "post",
		EntityID:   strconv.FormatInt(id, 10),
		Summary:    auditActorName(r) + " deleted post #" + strconv.FormatInt(id, 10) + " (" + post.Title + ")",
		HTTPStatus: http.StatusOK,
		Metadata:   map[string]any{"title": post.Title, "media_type": post.MediaType},
	})

	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"ok":true}`))
}

// ── Users (admin) ──

func AdminListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := db.ListUsers()
	if err != nil {
		jsonError(w, "failed to list users", http.StatusInternalServerError)
		return
	}
	if users == nil {
		users = []db.User{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(users)
}

type UpdateUserRequest struct {
	Paid *bool   `json:"paid"`
	Role *string `json:"role"`
}

func AdminUpdateUser(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		jsonError(w, "invalid id", http.StatusBadRequest)
		return
	}

	var req UpdateUserRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.Paid != nil {
		if err := db.UpdateUserPaid(id, *req.Paid); err != nil {
			jsonError(w, "failed to update user", http.StatusInternalServerError)
			return
		}
	}

	if req.Role != nil {
		role := *req.Role
		if role != "admin" && role != "normal" {
			jsonError(w, "role must be 'admin' or 'normal'", http.StatusBadRequest)
			return
		}

		// Prevent demoting the only remaining admin
		if role == "normal" {
			var adminCount int
			db.DB.QueryRow("SELECT COUNT(*) FROM users WHERE role = 'admin' AND id != ?", id).Scan(&adminCount)
			if adminCount == 0 {
				auditFailure(r, "user.update.denied", "user", strconv.FormatInt(id, 10), auditActorName(r)+" tried to demote the last admin user #"+strconv.FormatInt(id, 10), http.StatusBadRequest, map[string]any{"reason": "last_admin"})
				jsonError(w, "cannot demote the last admin user", http.StatusBadRequest)
				return
			}
		}

		if err := db.UpdateUserRole(id, role); err != nil {
			jsonError(w, "failed to update user role", http.StatusInternalServerError)
			return
		}
	}

	if req.Paid == nil && req.Role == nil {
		jsonError(w, "at least one field (paid, role) is required", http.StatusBadRequest)
		return
	}

	user, _ := db.GetUserByID(id)
	meta := map[string]any{}
	parts := []string{}
	if req.Paid != nil {
		meta["paid"] = *req.Paid
		parts = append(parts, "paid="+strconv.FormatBool(*req.Paid))
	}
	if req.Role != nil {
		meta["role"] = *req.Role
		parts = append(parts, "role="+*req.Role)
	}
	if user != nil {
		meta["username"] = user.Email
	}
	auditRequest(r, AuditEvent{
		Action:     "user.update",
		EntityType: "user",
		EntityID:   strconv.FormatInt(id, 10),
		Summary:    auditActorName(r) + " updated user #" + strconv.FormatInt(id, 10) + " (" + strings.Join(parts, ", ") + ")",
		HTTPStatus: http.StatusOK,
		Metadata:   meta,
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(user)
}

func AdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		jsonError(w, "invalid id", http.StatusBadRequest)
		return
	}

	user, err := db.GetUserByID(id)
	if err != nil {
		jsonError(w, "user not found", http.StatusNotFound)
		return
	}
	if demoDeletionBlocked(w, user, false) {
		return
	}

	if err := db.DeleteUser(id); err != nil {
		switch {
		case errors.Is(err, db.ErrLastAdmin):
			jsonError(w, err.Error(), http.StatusBadRequest)
		case errors.Is(err, db.ErrUserNotFound):
			jsonError(w, err.Error(), http.StatusNotFound)
		default:
			jsonError(w, "failed to delete user", http.StatusInternalServerError)
		}
		return
	}

	auditRequest(r, AuditEvent{
		Action:     "user.delete",
		EntityType: "user",
		EntityID:   strconv.FormatInt(id, 10),
		Summary:    auditActorName(r) + " deleted user #" + strconv.FormatInt(id, 10) + " (" + user.Email + ")",
		HTTPStatus: http.StatusOK,
		Metadata:   map[string]any{"username": user.Email, "role": user.Role},
	})

	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"ok":true}`))
}

// ── Analytics Settings ──

func AdminGetAnalyticsSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := db.GetAnalyticsSettings()
	if err != nil {
		jsonError(w, "failed to get settings", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(settings)
}

func AdminUpdateAnalyticsSettings(w http.ResponseWriter, r *http.Request) {
	var req AnalyticsSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.UmamiScriptURL != "" {
		if !strings.HasPrefix(req.UmamiScriptURL, "https://") && !strings.HasPrefix(req.UmamiScriptURL, "http://") {
			jsonError(w, "script URL must start with http:// or https://", http.StatusBadRequest)
			return
		}
	}

	if err := db.UpdateAnalyticsSettings(req.UmamiScriptURL, req.UmamiWebsiteID, req.TrackingEnabled); err != nil {
		jsonError(w, "failed to save settings", http.StatusInternalServerError)
		return
	}

	settings, _ := db.GetAnalyticsSettings()
	auditRequest(r, AuditEvent{
		Action:     "settings.analytics.update",
		EntityType: "settings",
		EntityID:   "analytics",
		Summary:    auditActorName(r) + " updated analytics settings",
		HTTPStatus: http.StatusOK,
		Metadata: map[string]any{
			"tracking_enabled": req.TrackingEnabled,
			"script_url_set":   req.UmamiScriptURL != "",
			"website_id_set":   req.UmamiWebsiteID != "",
		},
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(settings)
}

// ── Email Settings (admin) ──

func AdminGetEmailSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := db.GetEmailSettings()
	if err != nil {
		jsonError(w, "failed to get email settings", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(settings)
}

func AdminUpdateEmailSettings(w http.ResponseWriter, r *http.Request) {
	var req EmailSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.SMTPPort == 0 {
		req.SMTPPort = 587
	}
	if req.Encryption == "" {
		req.Encryption = "tls"
	}

	if err := db.UpdateEmailSettings(req.SMTPHost, req.SMTPPort, req.Username, req.Password, req.FromAddr, req.Encryption, req.GotifyURL, req.GotifyToken); err != nil {
		jsonError(w, "failed to save email settings", http.StatusInternalServerError)
		return
	}

	settings, _ := db.GetEmailSettings()
	auditRequest(r, AuditEvent{
		Action:     "settings.email.update",
		EntityType: "settings",
		EntityID:   "email",
		Summary:    auditActorName(r) + " updated email settings",
		HTTPStatus: http.StatusOK,
		Metadata: map[string]any{
			"smtp_host":        req.SMTPHost,
			"smtp_port":        req.SMTPPort,
			"from_addr":        req.FromAddr,
			"encryption":       req.Encryption,
			"password_changed": req.Password != "",
			"gotify_enabled":   req.GotifyURL != "" && req.GotifyToken != "",
		},
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(settings)
}

func AdminTestEmail(w http.ResponseWriter, r *http.Request) {
	s, err := db.GetEmailSettings()
	if err != nil {
		jsonError(w, "failed to get email settings", http.StatusInternalServerError)
		return
	}

	to := r.FormValue("to")
	if to == "" {
		// Get admin email
		userID := getUserID(r)
		user, err := db.GetUserByID(userID)
		if err == nil {
			to = user.Email
		}
	}
	if to == "" {
		jsonError(w, "no recipient email available", http.StatusBadRequest)
		return
	}

	err = SendEmail(to, "Test e-mail — Red Copper Chef 🍳",
		`Dit is een test-e-mail van Red Copper Chef.

Als je dit leest, werkt de SMTP-configuratie correct!

— Red Copper Chef 🍳`)
	if err != nil {
		jsonError(w, fmt.Sprintf("email test failed: %v", err), http.StatusInternalServerError)
		return
	}

	// Also test Gotify if configured
	if s.GotifyURL != "" && s.GotifyToken != "" {
		SendGotifyNotification("Test notificatie", "Gotify werkt correct! ✅")
	}

	auditRequest(r, AuditEvent{
		Action:     "email.test",
		EntityType: "settings",
		EntityID:   "email",
		Summary:    auditActorName(r) + " sent a test email to " + to,
		HTTPStatus: http.StatusOK,
		Metadata:   map[string]any{"recipient": to},
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"ok":    true,
		"email": to,
	})
}

// ── Admin Profile ──

func AdminGetProfile(w http.ResponseWriter, r *http.Request) {
	userID := getUserID(r)
	user, err := db.GetUserByID(userID)
	if err != nil {
		jsonError(w, "user not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"id":       user.ID,
		"username": user.Username,
		"email":    user.Email,
		"role":     user.Role,
	})
}

type UpdateProfileRequest struct {
	Email string `json:"email"`
}

func AdminUpdateProfile(w http.ResponseWriter, r *http.Request) {
	var req UpdateProfileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	req.Email = strings.TrimSpace(req.Email)
	if req.Email == "" || !strings.Contains(req.Email, "@") {
		jsonError(w, "a valid email is required", http.StatusBadRequest)
		return
	}

	userID := getUserID(r)
	if err := db.UpdateUserEmail(userID, req.Email); err != nil {
		jsonError(w, "failed to update email", http.StatusInternalServerError)
		return
	}

	user, _ := db.GetUserByID(userID)
	auditRequest(r, AuditEvent{
		Action:     "profile.update",
		EntityType: "user",
		EntityID:   strconv.FormatInt(userID, 10),
		Summary:    auditActorName(r) + " updated their profile email to " + req.Email,
		HTTPStatus: http.StatusOK,
		Metadata:   map[string]any{"email": req.Email},
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"ok":       true,
		"id":       user.ID,
		"username": user.Username,
		"email":    user.Email,
	})
}

// ── Setup ──

func Setup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username        string `json:"username"`
		Password        string `json:"password"`
		ConfirmPassword string `json:"confirm_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	hasUsers, err := db.HasUsers()
	if err != nil {
		jsonError(w, "failed to check setup status", http.StatusInternalServerError)
		return
	}
	if hasUsers {
		jsonError(w, "admin already configured", http.StatusForbidden)
		return
	}

	if req.Username == "" {
		jsonError(w, "username is required", http.StatusBadRequest)
		return
	}
	if req.Password == "" {
		jsonError(w, "password is required", http.StatusBadRequest)
		return
	}
	if len(req.Password) < 4 {
		jsonError(w, "password must be at least 4 characters", http.StatusBadRequest)
		return
	}
	if req.Password != req.ConfirmPassword {
		jsonError(w, "passwords do not match", http.StatusBadRequest)
		return
	}

	// Use username as email too (backward compat)
	userID, err := db.CreateUser(req.Username, req.Password)
	if err != nil {
		jsonError(w, "failed to create admin user", http.StatusInternalServerError)
		return
	}

	session, err := db.CreateUserSession(userID)
	if err != nil {
		jsonError(w, "failed to create session", http.StatusInternalServerError)
		return
	}

	auditRequest(r, AuditEvent{
		Action:        "auth.setup",
		EntityType:    "user",
		EntityID:      strconv.FormatInt(userID, 10),
		Summary:       req.Username + " created the first admin account during setup",
		ActorType:     "admin",
		ActorID:       strconv.FormatInt(userID, 10),
		ActorUsername: req.Username,
		ActorRole:     "admin",
		AuthMethod:    "password",
		HTTPStatus:    http.StatusOK,
		Metadata:      map[string]any{"role": "admin"},
	})

	setSessionCookie(w, r, session.Token)

	// A fresh official instance now has its first user; seed the shared demo
	// account immediately instead of waiting for the next restart.
	EnsureDemoUser()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"ok":       true,
		"token":    session.Token,
		"redirect": "/admin.html",
	})
}

func SetupStatus(w http.ResponseWriter, r *http.Request) {
	hasUsers, err := db.HasUsers()
	if err != nil {
		jsonError(w, "failed to check", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{
		"needs_setup": !hasUsers,
	})
}

// ── Comments (admin) ──

func AdminListComments(w http.ResponseWriter, r *http.Request) {
	comments, err := db.GetAllComments()
	if err != nil {
		jsonError(w, "failed to list comments", http.StatusInternalServerError)
		return
	}
	if comments == nil {
		comments = []db.AdminComment{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(comments)
}

// ── Linked Posts (admin) ──

func AdminGetPostLinks(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	postID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		jsonError(w, "invalid post id", http.StatusBadRequest)
		return
	}

	links, err := db.GetPostLinks(postID)
	if err != nil {
		jsonError(w, "failed to get links", http.StatusInternalServerError)
		return
	}
	if links == nil {
		links = []db.PostLink{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(links)
}

func AdminListAllPostsSimple(w http.ResponseWriter, r *http.Request) {
	posts, err := db.GetPosts(nil)
	if err != nil {
		jsonError(w, "failed to list posts", http.StatusInternalServerError)
		return
	}
	// Return lightweight list for the link picker
	type simplePost struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	}
	result := make([]simplePost, len(posts))
	for i, p := range posts {
		result[i] = simplePost{ID: p.ID, Title: p.Title}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

type SetLinksRequest struct {
	LinkedIDs []int64 `json:"linked_ids"`
}

func AdminSetPostLinks(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	postID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		jsonError(w, "invalid post id", http.StatusBadRequest)
		return
	}

	var req SetLinksRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if err := db.SetPostLinks(postID, req.LinkedIDs); err != nil {
		jsonError(w, "failed to set links", http.StatusInternalServerError)
		return
	}

	links, _ := db.GetPostLinks(postID)
	if links == nil {
		links = []db.PostLink{}
	}

	auditRequest(r, AuditEvent{
		Action:     "post.links.set",
		EntityType: "post",
		EntityID:   strconv.FormatInt(postID, 10),
		Summary:    auditActorName(r) + " set linked posts for post #" + strconv.FormatInt(postID, 10),
		HTTPStatus: http.StatusOK,
		Metadata:   map[string]any{"linked_ids": req.LinkedIDs},
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(links)
}

// ── ID Generator ──

var (
	idMu      sync.Mutex
	idCounter int64
)

func init() {
	// Seed with the current time so generated IDs never collide across
	// process restarts: the counter only ever increments from here, and
	// time only moves forward.
	idCounter = time.Now().UnixNano()
}

func generateID() int64 {
	idMu.Lock()
	defer idMu.Unlock()
	idCounter++
	return idCounter
}

// ── Media Processing ──

func processMedia(postID int64, rawFilename, mediaType, ext string) {
	log.Printf("[media] Processing post %d (%s)...", postID, mediaType)

	srcPath := filepath.Join(uploadDir, rawFilename)
	defer os.Remove(srcPath) // Always clean up raw file

	var processedFilename, thumbnailFilename string
	var err error

	switch mediaType {
	case "photo":
		processedFilename, err = processImage(postID, srcPath, ext)
	case "video":
		processedFilename, thumbnailFilename, err = processVideo(postID, srcPath)
	default:
		err = fmt.Errorf("unknown media type: %s", mediaType)
	}

	if err != nil {
		log.Printf("[media] Error processing post %d: %v", postID, err)
		// Mark post with original file so it's at least viewable
		db.UpdatePostProcessing(postID, rawFilename, rawFilename)
		return
	}

	if err := db.UpdatePostProcessing(postID, processedFilename, thumbnailFilename); err != nil {
		log.Printf("[media] Error updating post %d after processing: %v", postID, err)
	}

	log.Printf("[media] Post %d processed: %s", postID, processedFilename)
}
