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
	// The advisory lock of remove serializes retries for this tenant. A line is
	// already durable when a previous try passed this step and later failed.
	f, err := os.OpenFile(s.deleteList, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		return errors.New("tenants: cannot open the delete list\nTry: check TENANT_DELETE_LIST and its directory permissions")
	}
	defer f.Close()
	lines, err := readDeletions(f)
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
