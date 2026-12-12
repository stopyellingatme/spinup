package app

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestPublicSignals(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	previous := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() { otel.SetMeterProvider(previous); _ = provider.Shutdown(context.Background()) })
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	t.Setenv("PUBLIC_RATE_LIMIT_UNUSED", "off")
	a := New(WithLogger(logger), fixedPublicClock(), WithPublicTrustedProxies("none"), WithPublicLimit("public", PublicLimit{Burst: 1, Every: time.Second}),
		WithPublicRoute("POST /api/form", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })))
	if n := strings.Count(logs.String(), "PUBLIC_RATE_LIMIT_UNUSED"); n != 1 {
		t.Fatalf("startup warnings=%d: %s", n, logs.String())
	}
	for range 4 {
		limitRequest(t, a, "/api/form", "127.0.0.1:1234", nil)
	}
	var data metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &data); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "app.public_rate_limited" {
				continue
			}
			found = true
			points := m.Data.(metricdata.Sum[int64]).DataPoints
			if len(points) != 1 || points[0].Value != 3 {
				t.Fatalf("points=%v", points)
			}
			class, ok := points[0].Attributes.Value("class")
			if !ok || class.AsString() != "public" || points[0].Attributes.Len() != 1 {
				t.Fatalf("attributes=%v", points[0].Attributes)
			}
		}
	}
	if !found {
		t.Fatal("public refusal counter is absent")
	}
	logs.Reset()
	a.logPublicRejections()
	a.logPublicRejections()
	if n := strings.Count(logs.String(), "public requests refused"); n != 1 || !strings.Contains(logs.String(), `"public":3`) || strings.Contains(logs.String(), "127.0.0.1") {
		t.Fatalf("warning=%s", logs.String())
	}
}
