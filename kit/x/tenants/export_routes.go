package tenants

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/jobs"
)

const exportTooLargeText = "The export is larger than the limit. Try: ask an operator to export with the app command."

var errExportOpen = errors.New("tenants: the tenant already has an open export\nTry: wait for the export to finish")
var errExportRemoving = errors.New("tenants: cannot export because the tenant is removing or missing\nTry: export before removal starts")

type exportItem struct {
	ID        int64     `json:"id"`
	State     string    `json:"state"`
	Size      *int64    `json:"size"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Error     *string   `json:"error"`
}

func (s *Service) exportRoute(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	ctx := audit.WithActor(r.Context(), audit.Actor{Kind: audit.KindUser, ID: u.ID, Email: u.Email, Role: u.Role, Source: audit.SourceAPI, RequestID: httpx.RequestIDFrom(r.Context())})
	r = r.WithContext(ctx)
	var state string
	if err := s.pool.QueryRow(ctx, `SELECT state FROM public.tenants WHERE id=$1`, u.TenantID).Scan(&state); err != nil || state == "removing" {
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.exportError(w, r, err)
			return
		}
		s.exportError(w, r, errExportRemoving)
		return
	}
	if err := s.reconcileExports(ctx, u.TenantID); err != nil {
		s.exportError(w, r, err)
		return
	}
	if r.PathValue("id") != "" {
		s.downloadExport(w, r, u.TenantID)
		return
	}
	if r.Method == http.MethodPost {
		s.queueExport(w, r, u)
		return
	}
	rows, err := s.pool.Query(ctx, `SELECT id,state,size,created_at,error FROM public.tenant_exports WHERE tenant_id=$1 ORDER BY id DESC`, u.TenantID)
	if err != nil {
		s.exportError(w, r, err)
		return
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (exportItem, error) {
		var item exportItem
		err := row.Scan(&item.ID, &item.State, &item.Size, &item.CreatedAt, &item.Error)
		item.CreatedAt = item.CreatedAt.UTC()
		item.ExpiresAt = item.CreatedAt.Add(time.Duration(s.exportDays) * 24 * time.Hour)
		if item.Error != nil {
			text := "The export failed because archive creation failed.\nTry: request another export."
			if *item.Error == "too_large" {
				text = exportTooLargeText
			}
			item.Error = &text
		}
		return item, err
	})
	if err != nil {
		s.exportError(w, r, err)
		return
	}
	if items == nil {
		items = []exportItem{}
	}
	_ = httpx.WriteJSON(w, 200, items)
}

func (s *Service) queueExport(w http.ResponseWriter, r *http.Request, u auth.User) {
	var id int64
	err := s.inTx(r.Context(), func(tx pgx.Tx) error {
		var state string
		if err := tx.QueryRow(r.Context(), `SELECT state FROM public.tenants WHERE id=$1 FOR SHARE`, u.TenantID).Scan(&state); err != nil {
			return err
		}
		if state == "removing" {
			return errExportRemoving
		}
		err := tx.QueryRow(r.Context(), `INSERT INTO public.tenant_exports(tenant_id,requested_by,created_at) VALUES($1,$2,$3) RETURNING id`, u.TenantID, fmt.Sprintf("user:%d", u.ID), s.now().UTC().Truncate(time.Second)).Scan(&id)
		var pgerr *pgconn.PgError
		if errors.As(err, &pgerr) && pgerr.Code == "23505" {
			return errExportOpen
		}
		if err != nil {
			return err
		}
		if _, err := s.jobs.InsertTx(r.Context(), tx, ExportArgs{TenantID: u.TenantID, ExportID: id}, jobs.MaxAttempts(3)); err != nil {
			return err
		}
		return s.event(r.Context(), tx, u.TenantID, "tenant.export_requested", map[string]any{"export_id": id})
	})
	if err != nil {
		s.exportError(w, r, err)
		return
	}
	_ = httpx.WriteJSON(w, 202, map[string]any{"id": id, "state": "queued"})
}

func (s *Service) downloadExport(w http.ResponseWriter, r *http.Request, tenantID int64) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		problem(w, r, 400, "The export ID is invalid.\nTry: use a positive export ID.")
		return
	}
	started := false
	err = s.inTx(r.Context(), func(tx pgx.Tx) error {
		var size int64
		cut := s.now().UTC().Add(-time.Duration(s.exportDays) * 24 * time.Hour)
		if err := tx.QueryRow(r.Context(), `SELECT size FROM public.tenant_exports WHERE tenant_id=$1 AND id=$2 AND state='ready' AND created_at>$3 FOR SHARE`, tenantID, id, cut).Scan(&size); err != nil {
			return err
		}
		if r.Method != http.MethodHead {
			if err := s.event(r.Context(), tx, tenantID, "tenant.export_downloaded", map[string]any{"export_id": id}); err != nil {
				return err
			}
		}
		rows, err := tx.Query(r.Context(), `SELECT data FROM public.tenant_export_parts WHERE export_id=$1 ORDER BY seq`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="tenant-%d-export-%d.tar.gz"`, tenantID, id))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.WriteHeader(http.StatusOK)
		started = true
		if r.Method == http.MethodHead {
			return nil
		}
		for rows.Next() {
			var data []byte
			if err := rows.Scan(&data); err != nil {
				return err
			}
			if _, err := w.Write(data); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil && !started {
		s.exportError(w, r, err)
	}
}

func (s *Service) exportError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errExportOpen), errors.Is(err, errExportRemoving):
		problem(w, r, 409, err.Error())
	case errors.Is(err, pgx.ErrNoRows):
		problem(w, r, 404, "The export is not ready or does not exist.\nTry: select a ready export of the active tenant.")
	default:
		problem(w, r, 503, publicFailure("process the export", err).Error())
	}
}
