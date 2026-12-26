package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	"github.com/vldskj/fjord-cloud/backend/internal/imageprobe"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

// createImage handles an image registration request for either scope: it validates the body, reads the
// image's virtual size when a prober is configured, and stores the image through create.
// cache asks for the image to be imported into the cluster before use.
func createImage(w http.ResponseWriter, r *http.Request, prober ImageProber, cache bool, create func(context.Context, domain.CreateImageInput) (domain.Image, error)) {
	var request struct {
		Name      string `json:"name"`
		OSType    string `json:"osType"`
		SourceURL string `json:"sourceUrl"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
		return
	}
	input := domain.CreateImageInput{Name: request.Name, OSType: request.OSType, SourceURL: request.SourceURL, Cache: cache}
	if strings.TrimSpace(input.Name) == "" || strings.TrimSpace(input.SourceURL) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_IMAGE_REQUEST", "name and sourceUrl are required")
		return
	}
	if input.OSType == "" {
		input.OSType = "linux"
	}
	input, err := storepkg.ValidateImageInput(input)
	switch {
	case errors.Is(err, storepkg.ErrImageSourceURLInvalid):
		writeError(w, http.StatusBadRequest, "IMAGE_SOURCE_URL_INVALID", "sourceUrl must be an http or https url")
		return
	case errors.Is(err, storepkg.ErrImageOSTypeInvalid):
		writeError(w, http.StatusBadRequest, "IMAGE_OS_TYPE_INVALID", "osType must be linux or windows")
		return
	}
	if prober != nil {
		// An image that is not qcow2 still registers with an unknown size (no disk size check, no cache). A URL
		// that cannot be fetched is refused now rather than failing every VM later.
		size, err := prober.VirtualSize(r.Context(), input.SourceURL)
		switch {
		case err == nil:
			input.VirtualSizeBytes = &size
		case errors.Is(err, imageprobe.ErrBlocked):
			// Without the address, which would tell what a name inside resolves to.
			log.Printf("image %q: %v", input.Name, err)
			writeError(w, http.StatusBadRequest, "IMAGE_SOURCE_BLOCKED", "the image url leads to an internal address")
			return
		case errors.Is(err, imageprobe.ErrUnreachable):
			writeError(w, http.StatusBadRequest, "IMAGE_SOURCE_UNREACHABLE", "the image url cannot be fetched: "+err.Error())
			return
		default:
			log.Printf("image %q: virtual size unknown: %v", input.Name, err)
		}
	}
	image, err := create(r.Context(), input)
	if err != nil {
		if errors.Is(err, storepkg.ErrImageNameTaken) {
			writeError(w, http.StatusConflict, "IMAGE_NAME_TAKEN", "an image with this name already exists")
			return
		}
		log.Printf("create image %q: %v", input.Name, err)
		writeError(w, http.StatusInternalServerError, "IMAGE_CREATE_FAILED", "failed to create image")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": image})
}

// writeImageDeleteResult maps the result of deleting an image of either scope to a response.
func writeImageDeleteResult(w http.ResponseWriter, imageID string, err error) {
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, storepkg.ErrImageNotFound):
		writeError(w, http.StatusNotFound, "IMAGE_NOT_FOUND", "image was not found")
	case errors.Is(err, storepkg.ErrImageInUse):
		writeError(w, http.StatusConflict, "IMAGE_IN_USE", "delete the virtual machines using this image first")
	default:
		log.Printf("delete image %s: %v", imageID, err)
		writeError(w, http.StatusInternalServerError, "IMAGE_DELETE_FAILED", "failed to delete image")
	}
}

// deleteImageCache removes a deleted image's cache. A failure is logged: the image record is already gone,
// and the cache volume only takes space.
func deleteImageCache(ctx context.Context, cache ImageCache, imageID string, deleteErr error) {
	if deleteErr != nil || cache == nil {
		return
	}
	// Not tied to the request: a client hanging up must not leave the cache behind. The reconciler also
	// sweeps caches whose image is gone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := cache.Delete(ctx, imageID); err != nil {
		log.Printf("delete cache of image %s: %v", imageID, err)
	}
}
