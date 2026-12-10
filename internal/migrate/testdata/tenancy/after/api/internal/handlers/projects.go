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
		"name",
	}
	known := []string{
		"name",
	}
	requiredFields["POST /api/projects"] = required
	knownFields["POST /api/projects"] = known
	requiredFields["PUT /api/projects/{id}"] = required
	knownFields["PUT /api/projects/{id}"] = known
}

// projectFromStore converts a store row to the API type.
func projectFromStore(row store.Project) gen.Project {
	item := gen.Project{
		Id:        row.ID,
		TenantId:  &row.TenantID,
		Name:      row.Name,
		CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt,
	}
	return item
}

// projectParams validates an API input and converts it to store values.
func projectParams(in gen.ProjectInput) (store.CreateProjectParams, error) {
	params := store.CreateProjectParams{
		Name: in.Name,
	}
	return params, nil
}

// ListProjects returns one page of projects in id order, and the total count.
func (s *Server) ListProjects(ctx context.Context, req gen.ListProjectsRequestObject) (gen.ListProjectsResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok || user.TenantID == 0 {
		detail := "A signed-in user with an active tenant is required."
		return gen.ListProjects401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	limit, offset, err := page(req.Params.Limit, req.Params.Offset)
	if err != nil {
		return nil, err
	}
	rows, err := s.Queries.ListProjects(ctx, store.ListProjectsParams{TenantID: user.TenantID, RowLimit: limit, RowOffset: offset})
	if err != nil {
		return nil, err
	}
	// Each row carries the total. A page past the last row has no row, so
	// it counts the rows itself.
	var total int64
	if len(rows) > 0 {
		total = rows[0].Total
	} else if offset > 0 {
		total, err = s.Queries.CountProjects(ctx, user.TenantID)
		if err != nil {
			return nil, err
		}
	}
	items := make([]gen.Project, 0, len(rows))
	for _, row := range rows {
		items = append(items, projectFromStore(row.Project))
	}
	return gen.ListProjects200JSONResponse{Items: items, Total: total}, nil
}

// CreateProject inserts a project.
func (s *Server) CreateProject(ctx context.Context, req gen.CreateProjectRequestObject) (gen.CreateProjectResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok || user.TenantID == 0 {
		detail := "A signed-in user with an active tenant is required."
		return gen.CreateProject401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	params, err := projectParams(*req.Body)
	if err != nil {
		return nil, err
	}
	params.TenantID = user.TenantID
	params.UserID = user.ID
	var row store.Project
	err = audit.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		var err error
		row, err = s.Queries.WithTx(tx).CreateProject(ctx, params)
		return err
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateProject201JSONResponse(projectFromStore(row)), nil
}

// GetProject returns one project.
func (s *Server) GetProject(ctx context.Context, req gen.GetProjectRequestObject) (gen.GetProjectResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok || user.TenantID == 0 {
		detail := "A signed-in user with an active tenant is required."
		return gen.GetProject401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	row, err := s.Queries.GetProject(ctx, store.GetProjectParams{ID: req.Id, TenantID: user.TenantID})
	if err != nil {
		return nil, err
	}
	return gen.GetProject200JSONResponse(projectFromStore(row)), nil
}

// UpdateProject replaces every writable field of a project.
func (s *Server) UpdateProject(ctx context.Context, req gen.UpdateProjectRequestObject) (gen.UpdateProjectResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok || user.TenantID == 0 {
		detail := "A signed-in user with an active tenant is required."
		return gen.UpdateProject401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	params, err := projectParams(*req.Body)
	if err != nil {
		return nil, err
	}
	var row store.Project
	err = audit.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		var err error
		row, err = s.Queries.WithTx(tx).UpdateProject(ctx, store.UpdateProjectParams{
			ID:       req.Id,
			TenantID: user.TenantID,
			Name:     params.Name,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateProject200JSONResponse(projectFromStore(row)), nil
}

// DeleteProject deletes a project.
func (s *Server) DeleteProject(ctx context.Context, req gen.DeleteProjectRequestObject) (gen.DeleteProjectResponseObject, error) {
	user, ok := auth.UserFrom(ctx)
	if !ok || user.TenantID == 0 {
		detail := "A signed-in user with an active tenant is required."
		return gen.DeleteProject401ApplicationProblemPlusJSONResponse{Type: "about:blank", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil
	}
	var deleted int64
	err := audit.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		var err error
		deleted, err = s.Queries.WithTx(tx).DeleteProject(ctx, store.DeleteProjectParams{ID: req.Id, TenantID: user.TenantID})
		return err
	})
	if err != nil {
		return nil, err
	}
	if deleted == 0 {
		return nil, errNotFound
	}
	return gen.DeleteProject204Response{}, nil
}
