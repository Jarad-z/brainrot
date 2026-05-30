package handler_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zhangtema/brainrot/internal/handler"
)

// TestProjectMarketplaceHandler_BadUUIDs is a pure unit test (no DB, -short
// runnable). It routes requests with malformed path params straight through the
// handlers and asserts each rejects with 400 BEFORE reaching the service or
// MustUserID. This both compile-checks every handler's http.HandlerFunc shape
// and locks in the bad-input contract. A nil Svc is safe because the uuid parse
// fails first on every one of these routes.
func TestProjectMarketplaceHandler_BadUUIDs(t *testing.T) {
	h := &handler.ProjectMarketplaceHandler{} // Svc nil — never reached on bad uuid.

	r := chi.NewRouter()
	r.Post("/projects/{project_id}/publish", h.Publish)
	r.Post("/templates/{template_id}/versions", h.PushVersion)
	r.Patch("/templates/{template_id}/visibility", h.SetVisibility)
	r.Get("/workspaces/{ws_id}/templates", h.ListByWorkspace)
	r.Get("/marketplace/projects/{template_id}", h.Get)
	r.Post("/workspaces/{ws_id}/project-forks", h.Fork)

	cases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"publish bad project_id", "POST", "/projects/not-a-uuid/publish", `{"name":"x"}`},
		{"pushversion bad template_id", "POST", "/templates/not-a-uuid/versions", `{"version":"1"}`},
		{"setvisibility bad template_id", "PATCH", "/templates/not-a-uuid/visibility", `{"public":true}`},
		{"list bad ws_id", "GET", "/workspaces/not-a-uuid/templates", ""},
		{"get bad template_id", "GET", "/marketplace/projects/not-a-uuid", ""},
		{"fork bad ws_id", "POST", "/workspaces/not-a-uuid/project-forks", `{"template_id":"x"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: got status %d, want 400", tc.name, rec.Code)
			}
		})
	}
}

// TestProjectMarketplaceHandler_ForkBadTemplateID covers the body-level uuid
// parse: a valid ws_id but a malformed template_id in the body must 400 before
// the service is touched (Svc nil is safe here too).
func TestProjectMarketplaceHandler_ForkBadTemplateID(t *testing.T) {
	h := &handler.ProjectMarketplaceHandler{}
	r := chi.NewRouter()
	r.Post("/workspaces/{ws_id}/project-forks", h.Fork)

	// Valid ws_id, malformed template_id in the body.
	body := `{"template_id":"not-a-uuid"}`
	req := httptest.NewRequest("POST",
		"/workspaces/00000000-0000-0000-0000-000000000001/project-forks",
		strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("fork with bad template_id: got status %d, want 400", rec.Code)
	}
}
