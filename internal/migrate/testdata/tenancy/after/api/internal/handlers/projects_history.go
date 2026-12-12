package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"example.com/old/api/internal/gen"
	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/logx"
)

// ListProjectHistory returns the events visible to the signed-in user.
func (s *Server) ListProjectHistory(ctx context.Context, req gen.ListProjectHistoryRequestObject) (gen.ListProjectHistoryResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok || user.TenantID == 0 {
		return projectHistoryResponse{status: http.StatusUnauthorized, body: httpx.Problem{Type: "about:blank", Title: http.StatusText(http.StatusUnauthorized), Status: http.StatusUnauthorized, Detail: "A signed-in user with an active tenant is required. Try: sign in."}}, nil
	}
	filter := audit.Filter{Table: "projects", RecordID: strconv.FormatInt(req.Id, 10), Limit: audit.DefaultLimit}
	filter.TenantID = user.TenantID
	if req.Params.Limit != nil {
		filter.Limit = int(*req.Params.Limit)
	}
	if req.Params.Offset != nil {
		filter.Offset = int(*req.Params.Offset)
	}
	if req.Params.BeforeId != nil {
		filter.BeforeID = *req.Params.BeforeId
	}
	err := filter.Validate()
	if err == nil && (filter.Limit < 1 || (req.Params.BeforeId != nil && filter.BeforeID < 1)) {
		err = fmt.Errorf("invalid history page. Try: use a positive limit and cursor.")
	}
	if err != nil {
		return projectHistoryResponse{status: http.StatusUnprocessableEntity, body: httpx.Problem{Type: "about:blank", Title: http.StatusText(http.StatusUnprocessableEntity), Status: http.StatusUnprocessableEntity, Detail: err.Error()}}, nil
	}
	events, err := audit.List(ctx, s.DB, filter)
	if err != nil {
		logx.FromContext(ctx).ErrorContext(ctx, "read resource history", "request_id", httpx.RequestIDFrom(ctx), "error", err)
		return projectHistoryResponse{status: http.StatusInternalServerError, body: httpx.Problem{Type: "about:blank", Title: http.StatusText(http.StatusInternalServerError), Status: http.StatusInternalServerError, Detail: "Cannot read history. Try: check the database schema and retry."}}, nil
	}
	if len(events) == 0 && filter.Offset == 0 && filter.BeforeID == 0 {
		var exists bool
		if err := s.DB.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM projects WHERE id = $1 AND tenant_id = $2)", req.Id, user.TenantID).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			return projectHistoryResponse{status: http.StatusNotFound, body: httpx.Problem{Type: "about:blank", Title: http.StatusText(http.StatusNotFound), Status: http.StatusNotFound, Detail: "The project does not exist. Try: check the id."}}, nil
		}
	}
	if events == nil {
		events = []audit.Event{}
	}
	data, err := json.Marshal(events)
	if err != nil {
		return nil, err
	}
	items := make([]gen.AuditEvent, 0, len(events))
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, err
	}
	return projectHistoryResponse{status: http.StatusOK, body: gen.AuditEventList{Items: items}}, nil
}

// projectHistoryResponse adds the cache policy to every history response.
type projectHistoryResponse struct {
	status int
	body   any
}

// VisitListProjectHistoryResponse writes a history result or a problem.
func (r projectHistoryResponse) VisitListProjectHistoryResponse(w http.ResponseWriter) error {
	w.Header().Set("Cache-Control", "no-store")
	media := "application/json"
	if r.status != http.StatusOK {
		media = "application/problem+json"
	}
	w.Header().Set("Content-Type", media)
	w.WriteHeader(r.status)
	return json.NewEncoder(w).Encode(r.body)
}
