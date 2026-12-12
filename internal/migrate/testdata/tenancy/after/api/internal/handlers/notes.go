package handlers

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"example.com/old/api/internal/gen"
	"example.com/old/api/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/x/live"
)

func init() {
	required := []string{
		"body",
		"project_id",
		"title",
	}
	known := []string{
		"body",
		"project_id",
		"title",
	}
	requiredFields["POST /api/notes"] = required
	knownFields["POST /api/notes"] = known
	requiredFields["PUT /api/notes/{id}"] = required
	knownFields["PUT /api/notes/{id}"] = known
}

// noteFromStore converts a store row to the API type.
func noteFromStore(row store.Note) gen.Note {
	item := gen.Note{
		Id:        row.ID,
		TenantId:  &row.TenantID,
		Title:     row.Title,
		Body:      row.Body,
		ProjectId: row.ProjectID,
		CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt,
	}
	return item
}

// noteParams validates an API input and converts it to store values.
func noteParams(in gen.NoteInput) (store.CreateNoteParams, error) {
	params := store.CreateNoteParams{
		Title:     in.Title,
		Body:      in.Body,
		ProjectID: in.ProjectId,
	}
	return params, nil
}

// ListNotes returns one page of notes in id order, and the total count.
func (s *Server) ListNotes(ctx context.Context, req gen.ListNotesRequestObject) (gen.ListNotesResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok || user.TenantID == 0 {
		detail := "A signed-in user with an active tenant is required."
		return gen.ListNotes401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	limit, offset, err := page(req.Params.Limit, req.Params.Offset)
	if err != nil {
		return nil, err
	}
	rows, err := s.Queries.ListNotes(ctx, store.ListNotesParams{TenantID: user.TenantID, RowLimit: limit, RowOffset: offset})
	if err != nil {
		return nil, err
	}
	// Each row carries the total. A page past the last row has no row, so
	// it counts the rows itself.
	var total int64
	if len(rows) > 0 {
		total = rows[0].Total
	} else if offset > 0 {
		total, err = s.Queries.CountNotes(ctx, user.TenantID)
		if err != nil {
			return nil, err
		}
	}
	items := make([]gen.Note, 0, len(rows))
	for _, row := range rows {
		items = append(items, noteFromStore(row.Note))
	}
	return gen.ListNotes200JSONResponse{Items: items, Total: total}, nil
}

// CreateNote inserts a note.
func (s *Server) CreateNote(ctx context.Context, req gen.CreateNoteRequestObject) (gen.CreateNoteResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok || user.TenantID == 0 {
		detail := "A signed-in user with an active tenant is required."
		return gen.CreateNote401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	params, err := noteParams(*req.Body)
	if err != nil {
		return nil, err
	}
	params.TenantID = user.TenantID
	params.UserID = user.ID
	var item gen.Note
	var row store.Note
	err = audit.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		var err error
		row, err = s.Queries.WithTx(tx).CreateNote(ctx, params)
		if err != nil {
			return err
		}
		item = noteFromStore(row)
		return live.Publish(ctx, tx, live.TenantKey("notes", user.TenantID), live.Upsert(strconv.FormatInt(row.ID, 10), item))
	})
	if err != nil {
		return nil, noteRefError(err)
	}
	return gen.CreateNote201JSONResponse(item), nil
}

// GetNote returns one note.
func (s *Server) GetNote(ctx context.Context, req gen.GetNoteRequestObject) (gen.GetNoteResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok || user.TenantID == 0 {
		detail := "A signed-in user with an active tenant is required."
		return gen.GetNote401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	row, err := s.Queries.GetNote(ctx, store.GetNoteParams{ID: req.Id, TenantID: user.TenantID})
	if err != nil {
		return nil, err
	}
	return gen.GetNote200JSONResponse(noteFromStore(row)), nil
}

// UpdateNote replaces every writable field of a note.
func (s *Server) UpdateNote(ctx context.Context, req gen.UpdateNoteRequestObject) (gen.UpdateNoteResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok || user.TenantID == 0 {
		detail := "A signed-in user with an active tenant is required."
		return gen.UpdateNote401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	params, err := noteParams(*req.Body)
	if err != nil {
		return nil, err
	}
	var item gen.Note
	var row store.Note
	err = audit.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		var err error
		row, err = s.Queries.WithTx(tx).UpdateNote(ctx, store.UpdateNoteParams{
			ID:        req.Id,
			TenantID:  user.TenantID,
			Title:     params.Title,
			Body:      params.Body,
			ProjectID: params.ProjectID,
		})
		if err != nil {
			return err
		}
		item = noteFromStore(row)
		return live.Publish(ctx, tx, live.TenantKey("notes", user.TenantID), live.Upsert(strconv.FormatInt(row.ID, 10), item))
	})
	if err != nil {
		return nil, noteRefError(err)
	}
	return gen.UpdateNote200JSONResponse(item), nil
}

// DeleteNote deletes a note.
func (s *Server) DeleteNote(ctx context.Context, req gen.DeleteNoteRequestObject) (gen.DeleteNoteResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok || user.TenantID == 0 {
		detail := "A signed-in user with an active tenant is required."
		return gen.DeleteNote401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	var deleted int64
	err := audit.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		var err error
		deleted, err = s.Queries.WithTx(tx).DeleteNote(ctx, store.DeleteNoteParams{ID: req.Id, TenantID: user.TenantID})
		if err != nil {
			return err
		}
		if deleted > 0 {
			return live.Publish(ctx, tx, live.TenantKey("notes", user.TenantID), live.Delete(strconv.FormatInt(req.Id, 10)))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if deleted == 0 {
		return nil, errNotFound
	}
	return gen.DeleteNote204Response{}, nil
}

// noteRefError gives the field error of a reference to a row that does not
// exist or that belongs to another tenant. Both break the same foreign key,
// so the answer does not show that the row of another tenant exists.
func noteRefError(err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" { // foreign_key_violation
		return err
	}
	switch pgErr.ConstraintName {
	case "notes_project_id_fkey":
		return invalid([]httpx.FieldError{{Field: "project_id", Message: "must refer to an existing record"}})
	}
	return err
}
