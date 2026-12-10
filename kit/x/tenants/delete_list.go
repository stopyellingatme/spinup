package tenants

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

type deletion struct {
	V         int       `json:"v"`
	TenantID  int64     `json:"tenant_id"`
	RemovedAt time.Time `json:"removed_at"`
}

func readDeletions(r io.Reader) ([]deletion, error) {
	var lines []deletion
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 4096), 1024*1024)
	line := 0
	for scan.Scan() {
		line++
		var d deletion
		dec := json.NewDecoder(bytes.NewReader(scan.Bytes()))
		dec.DisallowUnknownFields()
		err := dec.Decode(&d)
		if err == nil {
			var extra any
			if e := dec.Decode(&extra); !errors.Is(e, io.EOF) {
				err = errors.New("extra JSON")
			}
		}
		if err != nil || d.V != 1 || d.TenantID <= 0 || d.RemovedAt.IsZero() {
			return nil, fmt.Errorf("tenants: the delete list has an invalid line %d\nTry: correct that line before the replay", line)
		}
		d.RemovedAt = d.RemovedAt.UTC()
		lines = append(lines, d)
	}
	if err := scan.Err(); err != nil {
		return nil, fmt.Errorf("tenants: cannot read delete list line %d\nTry: check the file and its line length", line+1)
	}
	return lines, nil
}

func (s *Service) appendDeletion(ctx context.Context, d deletion) error {
	if s.deleteList == "" {
		if s.env == "dev" {
			s.logger.WarnContext(ctx, "tenants: the delete list has no path", "tenant_id", d.TenantID)
			return nil
		}
		return errors.New("tenants: the delete list has no path\nTry: set TENANT_DELETE_LIST, or run spinup upgrade to get the deploy pack that sets it")
	}
	return s.withDeleteListLock(ctx, func() error { return s.appendDeletionLocked(d) })
}

// withDeleteListLock coordinates file access across workers and the replay command.
func (s *Service) withDeleteListLock(ctx context.Context, fn func() error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return publicFailure("lock the delete list", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('tenants.delete_list',0))`); err != nil {
		return publicFailure("lock the delete list", err)
	}
	if err := fn(); err != nil {
		return err
	}
	return publicFailure("release the delete list lock", tx.Commit(ctx))
}

func (s *Service) appendDeletionLocked(d deletion) error {
	f, err := os.OpenFile(s.deleteList, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		return errors.New("tenants: cannot open the delete list\nTry: check TENANT_DELETE_LIST and its directory permissions")
	}
	defer f.Close()
	lines, err := recoverDeletions(f)
	if err != nil {
		return err
	}
	for _, old := range lines {
		if old.TenantID == d.TenantID {
			return syncDeleteList(f, s.deleteList)
		}
	}
	raw, _ := json.Marshal(d)
	if _, err := f.Write(append(raw, '\n')); err != nil {
		return errors.New("tenants: cannot append the delete list\nTry: check the disk space and file permissions")
	}
	return syncDeleteList(f, s.deleteList)
}

// recoverDeletions repairs only an unfinished final write. Complete lines remain unchanged.
func recoverDeletions(f *os.File) ([]deletion, error) {
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, errors.New("tenants: cannot read the delete list because the file read failed\nTry: check the disk and file permissions")
	}
	lines, parseErr := readDeletions(bytes.NewReader(raw))
	if len(raw) == 0 || raw[len(raw)-1] == '\n' {
		return lines, parseErr
	}
	if parseErr == nil {
		_, err = f.Write([]byte{'\n'})
	} else {
		end := bytes.LastIndexByte(raw, '\n') + 1
		var partial any
		err = json.NewDecoder(bytes.NewReader(raw[end:])).Decode(&partial)
		if !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
			return nil, parseErr
		}
		lines, err = readDeletions(bytes.NewReader(raw[:end]))
		if err != nil {
			return nil, err
		}
		err = f.Truncate(int64(end))
	}
	if err != nil {
		return nil, errors.New("tenants: cannot repair the delete list because the file write failed\nTry: check the disk space and file permissions")
	}
	return lines, nil
}

func syncDeleteList(f *os.File, path string) error {
	if err := f.Sync(); err != nil {
		return errors.New("tenants: cannot sync the delete list\nTry: check the disk and retry the removal")
	}
	if err := syncDirectory(filepath.Dir(path)); err != nil {
		return errors.New("tenants: cannot sync the delete list directory\nTry: check the disk and directory permissions")
	}
	return nil
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
