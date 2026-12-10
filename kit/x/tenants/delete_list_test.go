package tenants

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
)

func TestDeleteListRepairsInterruptedAppend(t *testing.T) {
	p, _ := lifecycleDB(t)
	for _, tail := range []string{"complete", "truncated"} {
		t.Run(tail, func(t *testing.T) {
			s := service(t, p)
			first := deletion{1, 41, clockStart}
			second := deletion{1, 42, clockStart}
			writeList(t, s.deleteList, first)
			raw, err := os.ReadFile(s.deleteList)
			if err != nil {
				t.Fatal(err)
			}
			want := []deletion{first, second}
			if tail == "complete" {
				raw = bytes.TrimSuffix(raw, []byte{'\n'})
			} else {
				raw = append(raw, []byte(`{"v":1,"tenant_id":43,"removed_at":`)...)
			}
			if err := os.WriteFile(s.deleteList, raw, 0600); err != nil {
				t.Fatal(err)
			}
			// Retry the first record before another removal appends its record.
			for _, d := range want {
				if err := s.appendDeletion(t.Context(), d); err != nil {
					t.Fatal(err)
				}
			}
			assertDeleteList(t, s.deleteList, want)
		})
	}
}

func TestDeleteListSerializesAppends(t *testing.T) {
	p, _ := lifecycleDB(t)
	s := service(t, p)
	other := service(t, p)
	tx, err := p.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `SELECT pg_advisory_xact_lock(hashtextextended('tenants.delete_list',0))`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	first, second := deletion{1, 41, clockStart}, deletion{1, 42, clockStart}
	go func() { done <- s.appendDeletion(t.Context(), first) }()
	go func() { done <- other.appendDeletion(t.Context(), second) }()
	select {
	case err := <-done:
		t.Fatalf("append bypassed the file access lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("append did not release the file access lock")
		}
	}
	raw, err := os.ReadFile(s.deleteList)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := readDeletions(bytes.NewReader(raw))
	if err != nil || len(lines) != 2 || lines[0].TenantID == lines[1].TenantID {
		t.Fatalf("concurrent records: %s, %v", raw, err)
	}
	assertDeleteList(t, s.deleteList, lines)
}

func assertDeleteList(t *testing.T, path string, want []deletion) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := readDeletions(bytes.NewReader(raw))
	if err != nil || !reflect.DeepEqual(lines, want) || bytes.Count(raw, []byte{'\n'}) != len(want) {
		t.Fatalf("delete list: %s, %v", raw, err)
	}
	for _, line := range bytes.Split(bytes.TrimSuffix(raw, []byte{'\n'}), []byte{'\n'}) {
		if !json.Valid(line) {
			t.Fatalf("invalid JSON line: %s", line)
		}
	}
}
