package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"

	"redchef/db"
)

func ToggleFavourite(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	postID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		jsonError(w, "invalid post id", http.StatusBadRequest)
		return
	}

	userID := getUserID(r)
	if userID == 0 {
		jsonError(w, "authentication required", http.StatusUnauthorized)
		return
	}

	// Verify post exists and is publicly visible (drafts 404)
	if _, ok := visiblePost(w, postID); !ok {
		return
	}

	favourited, err := db.ToggleFavourite(userID, postID)
	if err != nil {
		jsonError(w, "failed to toggle favourite", http.StatusInternalServerError)
		return
	}

	count, _ := db.GetFavouriteCount(postID)

	summary := auditActorName(r) + " favourited post #" + strconv.FormatInt(postID, 10)
	if !favourited {
		summary = auditActorName(r) + " unfavourited post #" + strconv.FormatInt(postID, 10)
	}
	auditRequest(r, AuditEvent{
		Action:     "favourite.toggle",
		EntityType: "post",
		EntityID:   strconv.FormatInt(postID, 10),
		Summary:    summary,
		HTTPStatus: http.StatusOK,
		Metadata:   map[string]any{"favourited": favourited, "favourite_count": count},
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"favourited":      favourited,
		"favourite_count": count,
	})
}

func RemoveFavourite(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	postID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		jsonError(w, "invalid post id", http.StatusBadRequest)
		return
	}

	userID := getUserID(r)
	if userID == 0 {
		jsonError(w, "authentication required", http.StatusUnauthorized)
		return
	}

	// Verify post exists and is publicly visible (drafts 404)
	if _, ok := visiblePost(w, postID); !ok {
		return
	}

	if err := db.RemoveFavourite(userID, postID); err != nil {
		jsonError(w, "failed to remove favourite", http.StatusInternalServerError)
		return
	}

	count, _ := db.GetFavouriteCount(postID)

	auditRequest(r, AuditEvent{
		Action:     "favourite.remove",
		EntityType: "post",
		EntityID:   strconv.FormatInt(postID, 10),
		Summary:    auditActorName(r) + " removed favourite from post #" + strconv.FormatInt(postID, 10),
		HTTPStatus: http.StatusOK,
		Metadata:   map[string]any{"favourite_count": count},
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"favourited":      false,
		"favourite_count": count,
	})
}

func ListFavourites(w http.ResponseWriter, r *http.Request) {
	userID := getUserID(r)
	if userID == 0 {
		jsonError(w, "authentication required", http.StatusUnauthorized)
		return
	}

	posts, err := db.ListFavourites(userID)
	if err != nil {
		jsonError(w, "failed to load favourites", http.StatusInternalServerError)
		return
	}
	if posts == nil {
		posts = []db.Post{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(posts)
}
