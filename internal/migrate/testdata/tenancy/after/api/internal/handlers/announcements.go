package handlers

import (
	"context"
	"net/http"

	"example.com/old/api/internal/gen"
	"example.com/old/api/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
)

func init() {
	required := []string{
		"title",
	}
	known := []string{
		"title",
	}
	requiredFields["POST /api/announcements"] = required
	knownFields["POST /api/announcements"] = known
	requiredFields["PUT /api/announcements/{id}"] = required
	knownFields["PUT /api/announcements/{id}"] = known
}

// announcementFromStore converts a store row to the API type.
func announcementFromStore(row store.Announcement) gen.Announcement {
	item := gen.Announcement{
		Id:        row.ID,
		Title:     row.Title,
		CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt,
	}
	return item
}

// announcementParams validates an API input and converts it to store values.
func announcementParams(in gen.AnnouncementInput) (string, error) {
	params := in.Title
	return params, nil
}

// ListAnnouncements returns one page of announcements in id order, and the total count.
func (s *Server) ListAnnouncements(ctx context.Context, req gen.ListAnnouncementsRequestObject) (gen.ListAnnouncementsResponseObject, error) {
	_, ok := auth.UserFrom(ctx)
	if !ok {
		detail := "A signed-in user is required."
		return gen.ListAnnouncements401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	limit, offset, err := page(req.Params.Limit, req.Params.Offset)
	if err != nil {
		return nil, err
	}
	rows, err := s.Queries.ListAnnouncements(ctx, store.ListAnnouncementsParams{RowLimit: limit, RowOffset: offset})
	if err != nil {
		return nil, err
	}
	// Each row carries the total. A page past the last row has no row, so
	// it counts the rows itself.
	var total int64
	if len(rows) > 0 {
		total = rows[0].Total
	} else if offset > 0 {
		total, err = s.Queries.CountAnnouncements(ctx)
		if err != nil {
			return nil, err
		}
	}
	items := make([]gen.Announcement, 0, len(rows))
	for _, row := range rows {
		items = append(items, announcementFromStore(row.Announcement))
	}
	return gen.ListAnnouncements200JSONResponse{Items: items, Total: total}, nil
}

// CreateAnnouncement inserts a announcement.
func (s *Server) CreateAnnouncement(ctx context.Context, req gen.CreateAnnouncementRequestObject) (gen.CreateAnnouncementResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok {
		detail := "A signed-in user is required."
		return gen.CreateAnnouncement401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	if !user.Operator {
		detail := "Only an operator can change announcements. Try: ask an operator of this app."
		return gen.CreateAnnouncement403ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusForbidden, Title: http.StatusText(http.StatusForbidden), Detail: &detail}, nil
	}
	params, err := announcementParams(*req.Body)
	if err != nil {
		return nil, err
	}
	var row store.Announcement
	err = audit.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		var err error
		row, err = s.Queries.WithTx(tx).CreateAnnouncement(ctx, params)
		return err
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateAnnouncement201JSONResponse(announcementFromStore(row)), nil
}

// GetAnnouncement returns one announcement.
func (s *Server) GetAnnouncement(ctx context.Context, req gen.GetAnnouncementRequestObject) (gen.GetAnnouncementResponseObject, error) {
	_, ok := auth.UserFrom(ctx)
	if !ok {
		detail := "A signed-in user is required."
		return gen.GetAnnouncement401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	row, err := s.Queries.GetAnnouncement(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	return gen.GetAnnouncement200JSONResponse(announcementFromStore(row)), nil
}

// UpdateAnnouncement replaces every writable field of a announcement.
func (s *Server) UpdateAnnouncement(ctx context.Context, req gen.UpdateAnnouncementRequestObject) (gen.UpdateAnnouncementResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok {
		detail := "A signed-in user is required."
		return gen.UpdateAnnouncement401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	if !user.Operator {
		detail := "Only an operator can change announcements. Try: ask an operator of this app."
		return gen.UpdateAnnouncement403ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusForbidden, Title: http.StatusText(http.StatusForbidden), Detail: &detail}, nil
	}
	params, err := announcementParams(*req.Body)
	if err != nil {
		return nil, err
	}
	var row store.Announcement
	err = audit.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		var err error
		row, err = s.Queries.WithTx(tx).UpdateAnnouncement(ctx, store.UpdateAnnouncementParams{
			ID:    req.Id,
			Title: params,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateAnnouncement200JSONResponse(announcementFromStore(row)), nil
}

// DeleteAnnouncement deletes a announcement.
func (s *Server) DeleteAnnouncement(ctx context.Context, req gen.DeleteAnnouncementRequestObject) (gen.DeleteAnnouncementResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok {
		detail := "A signed-in user is required."
		return gen.DeleteAnnouncement401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	if !user.Operator {
		detail := "Only an operator can change announcements. Try: ask an operator of this app."
		return gen.DeleteAnnouncement403ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusForbidden, Title: http.StatusText(http.StatusForbidden), Detail: &detail}, nil
	}
	var deleted int64
	err := audit.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		var err error
		deleted, err = s.Queries.WithTx(tx).DeleteAnnouncement(ctx, req.Id)
		return err
	})
	if err != nil {
		return nil, err
	}
	if deleted == 0 {
		return nil, errNotFound
	}
	return gen.DeleteAnnouncement204Response{}, nil
}
