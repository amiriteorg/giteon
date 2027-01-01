package web

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/amiriteorg/giteon/internal/forge"
)

// drawingPolicy is for a drawing that somebody opens by itself. It can contain a program.
const drawingPolicy = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; sandbox"

// A page can have many pictures, and a browser asks for all of them at once. They have their own line, so they don't keep anybody from the next
// page.
const picturesAtOnce, picturesOne = 8, 4

func isDrawing(name string) bool { return strings.EqualFold(path.Ext(name), ".svg") }

func isPicture(name string) bool {
	return isDrawing(name) || slices.Contains([]string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".ico"}, strings.ToLower(path.Ext(name)))
}

// kindOfPicture looks at the picture itself, whatever its name says. Nothing is for anything else, such as a page.
func kindOfPicture(name string, content []byte) string {
	switch kind := http.DetectContentType(content); {
	case kind == "image/png" || kind == "image/jpeg" || kind == "image/gif" || kind == "image/webp" || kind == "image/x-icon":
		return kind
	case len(content) > 12 && (string(content[4:12]) == "ftypavif" || string(content[4:12]) == "ftypavis"):
		return "image/avif"
	case isDrawing(name) && bytes.HasPrefix(bytes.TrimSpace(bytes.TrimPrefix(content, []byte("\ufeff"))), []byte("<")):
		return "image/svg+xml"
	}
	return ""
}

// picture sends one that is in a commit, for a page about that. Nobody has to sign in for it, because then the page would have asked already.
func (s *site) picture(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	name, at := r.PathValue("path"), r.FormValue("at")
	if err != nil || !objectID.MatchString(at) || !isPicture(name) || len(name) > longestPath || !proper(name) {
		http.Error(w, "There is no such picture.", http.StatusNotFound)
		return
	}
	var content []byte
	var person int64
	err = s.wait(r, s.pictures, 2*LongestLook, func(ctx context.Context, access string, user forge.User) error {
		person = user.ID
		repository, err := s.forge.Repository(ctx, access, id)
		if err != nil {
			return err
		} else if !repository.Permissions.Pull {
			return forge.ErrNotFound
		}
		quick, cancel := context.WithTimeout(ctx, LongestLook)
		defer cancel()
		content, err = s.forge.Itself(quick, access, repository, at, name, longestImage)
		return err
	})
	if err == nil {
		read, full := s.unread.add(-person, cap(content)) // as if somebody else read them, so that there is room for the next page
		if full != "" {
			err = errBusy
		} else {
			defer read()
		}
	}
	kind := kindOfPicture(name, content)
	switch {
	case errors.Is(err, forge.ErrSignedOut):
		http.Error(w, "You are not signed in.", http.StatusUnauthorized)
	case errors.Is(err, errBusy):
		w.Header().Set("Retry-After", "5")
		http.Error(w, "Too many pictures at once.", http.StatusTooManyRequests)
	case errors.Is(err, forge.ErrNotFound) || errors.Is(err, forge.ErrTooLarge) || err == nil && kind == "":
		http.Error(w, "There is no such picture.", http.StatusNotFound)
	case err != nil:
		http.Error(w, "The forge doesn't answer.", http.StatusServiceUnavailable)
	default:
		w.Header().Set("Content-Type", kind)
		w.Header().Set("Content-Security-Policy", drawingPolicy)
		if kind == "image/svg+xml" { // opened by itself, it could look like a page of Giteon
			w.Header().Set("Content-Disposition", "attachment")
		}
		_, _ = w.Write(content)
	}
}
