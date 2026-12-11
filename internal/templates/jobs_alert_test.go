package templates_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

const jobsAlertPath = "monitoring/prometheus/rules/jobs.yml"

func renderJobsAlerts(t *testing.T, profile string) fs.FS {
	t.Helper()
	return testutil.RenderPack(t, []string{"base", "api", "jobs", "deploy", "monitoring"}, map[string]any{
		"app_name": "sample", "module": "example.com/sample", "modules": "jobs,deploy,monitoring", "monitoring_profile": profile,
	})
}

func TestJobsAlertRender(t *testing.T) {
	t.Parallel()
	for _, profile := range []string{"lite", "full", "none"} {
		t.Run(profile, func(t *testing.T) {
			t.Parallel()
			data, err := fs.ReadFile(renderJobsAlerts(t, profile), jobsAlertPath)
			if profile == "none" {
				if !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("profile none: %v, want no alert file", err)
				}
				return
			}
			if err != nil || len(data) == 0 {
				t.Fatalf("profile %s: alert file is missing: %v", profile, err)
			}
		})
	}
}

func TestJobsAlertWithoutMonitoring(t *testing.T) {
	t.Parallel()
	tree := testutil.RenderPack(t, []string{"base", "api", "jobs"}, map[string]any{
		"app_name": "sample", "module": "example.com/sample", "modules": "jobs",
	})
	if _, err := fs.Stat(tree, "api/cmd/worker/main.go"); err != nil {
		t.Fatalf("worker file is missing: %v", err)
	}
	if _, err := fs.Stat(tree, jobsAlertPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("without monitoring: %v, want no alert file", err)
	}
}

func TestJobsAlertWithoutJobs(t *testing.T) {
	t.Parallel()
	for _, profile := range []string{"lite", "full", "none"} {
		t.Run(profile, func(t *testing.T) {
			t.Parallel()
			tree := testutil.RenderPack(t, []string{"base", "api", "deploy", "monitoring"}, map[string]any{
				"app_name": "sample", "module": "example.com/sample", "modules": "deploy,monitoring", "monitoring_profile": profile,
			})
			if _, err := fs.Stat(tree, jobsAlertPath); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("without jobs: %v, want no alert file", err)
			}
		})
	}
}

func TestJobsAlertRules(t *testing.T) {
	t.Parallel()
	for _, profile := range []string{"lite", "full"} {
		t.Run(profile, func(t *testing.T) {
			t.Parallel()
			data, err := fs.ReadFile(renderJobsAlerts(t, profile), jobsAlertPath)
			if err != nil {
				t.Fatal(err)
			}
			dir := writeMonitoringTree(t, fstest.MapFS{jobsAlertPath: &fstest.MapFile{Data: data}})
			if err := os.WriteFile(filepath.Join(dir, "jobs_test.yml"), []byte(jobsAlertCases), 0o600); err != nil {
				t.Fatal(err)
			}
			promtool(t, dir, "check", "rules", jobsAlertPath)
			promtool(t, dir, "test", "rules", "jobs_test.yml")
		})
	}
}

const jobsAlertCases = `rule_files:
  - monitoring/prometheus/rules/jobs.yml
evaluation_interval: 1m
tests:
  - name: idle
    interval: 1m
    input_series:
      - series: 'jobs_queue_oldest_age_seconds{job="sample-worker",queue="default"}'
        values: '0+0x30'
    promql_expr_test:
      - expr: 'ALERTS{alertname=~"JobsQueueStalled|JobsQueueMetricsMissing",alertstate="firing"}'
        eval_time: 30m
        exp_samples: []
  - name: waiting
    interval: 1m
    input_series:
      - series: 'jobs_queue_oldest_age_seconds{job="sample-worker",queue="default"}'
        values: '0+0x4 900+0x25'
    promql_expr_test:
      - expr: 'ALERTS{alertname="JobsQueueStalled",alertstate="firing"}'
        eval_time: 14m
        exp_samples: []
      - expr: 'ALERTS{alertname="JobsQueueStalled",alertstate="firing"}'
        eval_time: 16m
        exp_samples:
          - labels: 'ALERTS{alertname="JobsQueueStalled",alertstate="firing",queue="default",severity="warning"}'
            value: 1
  - name: two workers
    interval: 1m
    input_series:
      - series: 'jobs_queue_oldest_age_seconds{job="sample-worker",instance="first",queue="default"}'
        values: '0+0x30'
      - series: 'jobs_queue_oldest_age_seconds{job="sample-worker",instance="second",queue="default"}'
        values: '900+0x30'
    promql_expr_test:
      - expr: 'ALERTS{alertname="JobsQueueStalled",alertstate="firing"}'
        eval_time: 16m
        exp_samples:
          - labels: 'ALERTS{alertname="JobsQueueStalled",alertstate="firing",queue="default",severity="warning"}'
            value: 1
  - name: no samples
    interval: 1m
    promql_expr_test:
      - expr: 'ALERTS{alertname="JobsQueueMetricsMissing",alertstate="firing"}'
        eval_time: 1m
        exp_samples:
          - labels: 'ALERTS{alertname="JobsQueueMetricsMissing",alertstate="firing",severity="warning"}'
            value: 1
      - expr: 'ALERTS{alertname="JobsQueueStalled",alertstate="firing"}'
        eval_time: 16m
        exp_samples: []
  - name: stopped worker
    interval: 1m
    input_series:
      - series: 'jobs_queue_oldest_age_seconds{job="sample-worker",queue="default"}'
        values: '0+0x5 stale _x24'
    promql_expr_test:
      - expr: 'ALERTS{alertname="JobsQueueMetricsMissing",alertstate="firing"}'
        eval_time: 14m
        exp_samples: []
      - expr: 'ALERTS{alertname="JobsQueueMetricsMissing",alertstate="firing"}'
        eval_time: 16m
        exp_samples:
          - labels: 'ALERTS{alertname="JobsQueueMetricsMissing",alertstate="firing",severity="warning"}'
            value: 1
      - expr: 'ALERTS{alertname="JobsQueueStalled",alertstate="firing"}'
        eval_time: 16m
        exp_samples: []
`
