package handler

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/pwagstro/simple_llm_proxy/internal/api/middleware"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

func RegisterMockManagement(r chi.Router, store storage.Storage, admin bool) {
	path := "/v1/mocks"
	if admin {
		path = "/admin/api-keys/{id}/mocks"
	}
	db, _ := store.(storage.MockManagement)
	type action func(http.ResponseWriter, *http.Request, int64)
	authorize := func(serve action) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			var owner int64
			if admin {
				user := middleware.UserFromContext(req.Context())
				if user == nil || !user.IsAdmin {
					model.WriteError(w, model.ErrForbidden("admin required"))
					return
				}
				id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
				if err != nil || id < 1 {
					model.WriteError(w, model.ErrBadRequest("invalid key ID"))
					return
				}
				owner = id
			} else {
				key := middleware.APIKeyFromContext(req.Context())
				if key == nil {
					model.WriteError(w, model.ErrForbidden("mock management requires an application key"))
					return
				}
				owner = key.Key.ID
			}
			if db == nil {
				model.WriteError(w, model.ErrInternal("mock storage unavailable"))
				return
			}
			serve(w, req, owner)
		}
	}
	r.Get(path, authorize(func(w http.ResponseWriter, req *http.Request, owner int64) {
		limit, offset := 25, 0
		q := req.URL.Query()
		var err error
		if q.Has("limit") {
			limit, err = strconv.Atoi(q.Get("limit"))
		}
		if err != nil || limit < 1 || limit > 100 {
			model.WriteError(w, model.ErrBadRequest("limit must be between 1 and 100"))
			return
		}
		if q.Has("offset") {
			offset, err = strconv.Atoi(q.Get("offset"))
		}
		if err != nil || offset < 0 {
			model.WriteError(w, model.ErrBadRequest("offset must be nonnegative"))
			return
		}
		items, err := db.ListMocks(req.Context(), owner, limit+1, offset)
		if err != nil {
			model.WriteError(w, model.ErrInternal("could not list mocks"))
			return
		}
		more := len(items) > limit
		if more {
			items = items[:limit]
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"mocks": items, "has_more": more})
	}))
	detail := path + "/{mockID}"
	r.Get(detail, authorize(func(w http.ResponseWriter, req *http.Request, owner int64) {
		rec, err := db.GetMock(req.Context(), owner, chi.URLParam(req, "mockID"))
		if mockUnavailable(w, rec != nil, err) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(rec)
	}))
	r.Patch(detail, authorize(func(w http.ResponseWriter, req *http.Request, owner int64) {
		var in struct {
			Minutes *int64 `json:"retention_minutes"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4096))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&in) != nil || decoder.Decode(&struct{}{}) != io.EOF || in.Minutes == nil || *in.Minutes == 0 {
			model.WriteError(w, model.ErrBadRequest("supply a nonzero integer retention_minutes"))
			return
		}
		expires, err := storage.MockExpiry(*in.Minutes, time.Now())
		if err != nil {
			model.WriteError(w, model.ErrBadRequest(err.Error()))
			return
		}
		changed, err := db.SetMockExpiry(req.Context(), owner, chi.URLParam(req, "mockID"), expires)
		if !mockUnavailable(w, changed, err) {
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	r.Delete(detail, authorize(func(w http.ResponseWriter, req *http.Request, owner int64) {
		changed, err := db.DeleteMock(req.Context(), owner, chi.URLParam(req, "mockID"))
		if !mockUnavailable(w, changed, err) {
			w.WriteHeader(http.StatusNoContent)
		}
	}))
}
func mockUnavailable(w http.ResponseWriter, found bool, err error) bool {
	if err != nil {
		model.WriteError(w, model.ErrInternal("could not access recording"))
		return true
	}
	if !found {
		model.WriteError(w, model.ErrNotFound("recording expired, deleted or unavailable"))
		return true
	}
	return false
}
