package observability

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestSafeJSONContractAndContext(t *testing.T) {
	const id = "ba872bed4e2a4fe7a2fc0684b40f7cdb"
	var output bytes.Buffer
	log := slog.New(NewHandler(&output, "inventory-1", slog.LevelDebug))
	ctx := WithCorrelationID(t.Context(), strings.ToUpper(id))
	for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
		log.Log(ctx, level, "InventoryCallFailed", "method", "/inventory.v1.InventoryService/Reserve",
			"error_code", "Unavailable", "order_id", "3f8e2a64-9b1c-4c2e-8f7d-5a6b7c8d9e0f",
			"duration_ms", 1.25, "service", "password-secret-marker", "correlation_id", strings.Repeat("1", 32),
			"error", mustNotRender{}, "stack", "token-secret-marker", "body", "body-secret-marker")
	}
	log.With("order_id", "3f8e2a64-9b1c-4c2e-8f7d-5a6b7c8d9e0f").WithGroup("private").
		With("error", mustNotRender{}).InfoContext(ctx, "password-secret-marker", "outcome", "token-secret-marker")
	log.Info("WarehouseStarted")
	if strings.Contains(output.String(), "secret-marker") {
		t.Fatal("private data leaked")
	}
	for index, line := range bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n")) {
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"timestamp", "level", "service", "instance", "event", "correlation_id", "outcome"} {
			if _, ok := entry[key]; !ok {
				t.Fatalf("missing %s: %s", key, line)
			}
		}
		if parsed, err := time.Parse(time.RFC3339Nano, entry["timestamp"].(string)); err != nil || parsed.Location() != time.UTC {
			t.Fatalf("non-UTC time: %s", line)
		}
		if entry["service"] != "inventory" || entry["instance"] != "inventory-1" {
			t.Fatalf("host identity changed: %s", line)
		}
		if index < 5 && entry["correlation_id"] != id {
			t.Fatalf("lost context: %s", line)
		}
		if index == 5 && entry["correlation_id"] != nil {
			t.Fatalf("leaked context: %s", line)
		}
		for key := range entry {
			switch key {
			case "timestamp", "level", "service", "instance", "event", "correlation_id", "outcome", "method", "error_code", "order_id", "duration_ms":
			default:
				t.Fatalf("unexpected %s in %s", key, line)
			}
		}
		if index < 4 && entry["level"] != []string{"Debug", "Information", "Warning", "Error"}[index] {
			t.Fatalf("nonstandard level: %s", line)
		}
		if index == 4 && (entry["event"] != "ApplicationLog" || entry["order_id"] == nil) {
			t.Fatalf("unsafe group handling: %s", line)
		}
	}
}

// Rendering either interface would expose arbitrary private text. The allowlist must not invoke them.
type mustNotRender struct{}

func (mustNotRender) Error() string        { panic("error must not be rendered") }
func (mustNotRender) LogValue() slog.Value { panic("LogValuer must not be resolved") }
