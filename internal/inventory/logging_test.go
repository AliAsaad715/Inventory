package inventory

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/AliAsaad715/Shop/warehouse/internal/observability"
)

func TestStorageErrorLogsKeepContextWithoutPrivateErrorText(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(observability.NewHandler(&output, "inventory-test", slog.LevelInfo)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	const id = "ba872bed4e2a4fe7a2fc0684b40f7cdb"
	ctx := observability.WithCorrelationID(t.Context(), id)
	_ = rpcError(ctx, "Reserve", errors.Join(io.ErrUnexpectedEOF, errors.New("password-secret-marker")))
	_ = rpcError(ctx, "Release", errors.New("token-secret-marker"))
	if strings.Contains(output.String(), "secret-marker") {
		t.Fatal("raw database error leaked")
	}
	lines := bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("got %d lines", len(lines))
	}
	for index, line := range lines {
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatal(err)
		}
		if entry["correlation_id"] != id || entry["error_code"] != []string{"Unavailable", "Internal"}[index] {
			t.Fatalf("wrong context/code: %s", line)
		}
	}
}
