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

// ListAnnouncementHistory returns the events visible to the signed-in user.
func (s *Server) ListAnnouncementHistory(ctx context.Context, req gen.ListAnnouncementHistoryRequestObject) (gen.ListAnnouncementHistoryResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok {
		return announcementHistoryResponse{status: http.StatusUnauthorized, body: httpx.Problem{Type: "about:blank", Title: http.StatusText(http.StatusUnauthorized), Status: http.StatusUnauthorized, Detail: "A signed-in user is required. Try: sign in."}}, nil
	}
	if !user.Operator {
		return announcementHistoryResponse{status: http.StatusForbidden, body: httpx.Problem{Type: "about:blank", Title: http.StatusText(http.StatusForbidden), Status: http.StatusForbidden, Detail: "Only an operator can read the history of announcements. Try: ask an operator of this app."}}, nil
	}
	filter := audit.Filter{Table: "announcements", RecordID: strconv.FormatInt(req.Id, 10), Limit: audit.DefaultLimit}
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
		return announcementHistoryResponse{status: http.StatusUnprocessableEntity, body: httpx.Problem{Type: "about:blank", Title: http.StatusText(http.StatusUnprocessableEntity), Status: http.StatusUnprocessableEntity, Detail: err.Error()}}, nil
	}
	events, err := audit.List(ctx, s.DB, filter)
	if err != nil {
		logx.FromContext(ctx).ErrorContext(ctx, "read resource history", "request_id", httpx.RequestIDFrom(ctx), "error", err)
		return announcementHistoryResponse{status: http.StatusInternalServerError, body: httpx.Problem{Type: "about:blank", Title: http.StatusText(http.StatusInternalServerError), Status: http.StatusInternalServerError, Detail: "Cannot read history. Try: check the database schema and retry."}}, nil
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
	return announcementHistoryResponse{status: http.StatusOK, body: gen.AuditEventList{Items: items}}, nil
}

// announcementHistoryResponse adds the cache policy to every history response.
type announcementHistoryResponse struct {
	status int
	body   any
}

// VisitListAnnouncementHistoryResponse writes a history result or a problem.
func (r announcementHistoryResponse) VisitListAnnouncementHistoryResponse(w http.ResponseWriter) error {
	w.Header().Set("Cache-Control", "no-store")
	media := "application/json"
	if r.status != http.StatusOK {
		media = "application/problem+json"
	}
	w.Header().Set("Content-Type", media)
	w.WriteHeader(r.status)
	return json.NewEncoder(w).Encode(r.body)
}
