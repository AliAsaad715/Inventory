package observability

import (
	"context"
	"io"
	"log/slog"
	"math"
	"strings"
	"time"
)

// Handler never renders messages, errors, arbitrary values or groups. Host identity and
// request correlation cannot be overridden by attributes. Copies share JSONHandler's lock.
type Handler struct {
	output   *slog.JSONHandler
	instance string
	attrs    []slog.Attr
	grouped  bool
}

func NewHandler(w io.Writer, instance string, level slog.Level) *Handler {
	return &Handler{
		instance: instance,
		output: slog.NewJSONHandler(w, &slog.HandlerOptions{
			Level: level,
			ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
				if attr.Key == slog.TimeKey || attr.Key == slog.MessageKey {
					return slog.Attr{}
				}
				if attr.Key == slog.LevelKey {
					level := attr.Value.Any().(slog.Level)
					name := "Information"
					switch {
					case level >= slog.LevelError:
						name = "Error"
					case level >= slog.LevelWarn:
						name = "Warning"
					case level < slog.LevelInfo:
						name = "Debug"
					}
					return slog.String("level", name)
				}
				return attr
			},
		}),
	}
}

func (h *Handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.output.Enabled(ctx, level)
}

func (h *Handler) Handle(ctx context.Context, record slog.Record) error {
	event := record.Message
	if !events[event] {
		event = "ApplicationLog"
	}
	outcome := "info"
	switch {
	case record.Level >= slog.LevelError:
		outcome = "failure"
	case record.Level >= slog.LevelWarn:
		outcome = "warning"
	}
	var correlation any
	if id := CorrelationID(ctx); id != "" {
		correlation = id
	}
	fields := map[string]any{
		"timestamp": record.Time.UTC().Format(time.RFC3339Nano),
		"service":   "inventory", "instance": h.instance, "event": event,
		"correlation_id": correlation, "outcome": outcome,
	}
	for _, attr := range h.attrs {
		allow(fields, attr)
	}
	if !h.grouped {
		record.Attrs(func(attr slog.Attr) bool { allow(fields, attr); return true })
	}
	clean := slog.NewRecord(time.Time{}, record.Level, "", 0)
	for key, value := range fields {
		clean.AddAttrs(slog.Any(key, value))
	}
	return h.output.Handle(ctx, clean)
}

func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	copy := *h
	if !h.grouped {
		copy.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	}
	return &copy
}

func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	copy := *h
	copy.grouped = true // Nested values are outside the contract's flat allowlist.
	return &copy
}

var events = map[string]bool{
	"ApplicationLog": true, "WarehouseStarted": true, "WarehouseStopping": true,
	"WarehouseStopped": true, "WarehouseConfigurationInvalid": true, "WarehouseFailed": true,
	"WarehouseDelayEnabled": true, "WarehouseDatabaseUnavailable": true, "WarehouseDatabaseReady": true,
	"WarehouseHealthChecked": true, "InventoryDatabaseUnavailable": true, "InventoryOperationFailed": true,
	"InventoryCallCompleted": true, "InventoryCallFailed": true, "InventoryReserved": true,
	"InventoryReservationRejected": true, "InventoryHandlerPanicked": true,
}

var methods = map[string]bool{
	"/inventory.v1.InventoryService/GetStock": true, "/inventory.v1.InventoryService/Reserve": true,
	"/inventory.v1.InventoryService/Release": true, "/grpc.health.v1.Health/Check": true,
	"/grpc.health.v1.Health/List": true,
}

var codes = map[string]bool{
	"OK": true, "Canceled": true, "Unknown": true, "InvalidArgument": true, "DeadlineExceeded": true,
	"NotFound": true, "AlreadyExists": true, "PermissionDenied": true, "ResourceExhausted": true,
	"FailedPrecondition": true, "Aborted": true, "OutOfRange": true, "Unimplemented": true,
	"Internal": true, "Unavailable": true, "DataLoss": true, "Unauthenticated": true,
	"InsufficientStock": true, "ReservationRejected": true, "HandlerPanic": true, "InvalidConfiguration": true, "StartupFailed": true,
}

func allow(fields map[string]any, attr slog.Attr) {
	// Do not Resolve arbitrary LogValuers or call an error's String method.
	switch attr.Key {
	case "outcome":
		if attr.Value.Kind() == slog.KindString {
			value := attr.Value.String()
			if value == "success" || value == "failure" || value == "client_error" || value == "aborted" || value == "info" || value == "warning" {
				fields[attr.Key] = value
			}
		}
	case "method":
		if attr.Value.Kind() == slog.KindString && methods[attr.Value.String()] {
			fields[attr.Key] = attr.Value.String()
		}
	case "code", "error_code":
		if attr.Value.Kind() == slog.KindString && codes[attr.Value.String()] {
			fields[attr.Key] = attr.Value.String()
		}
	case "order_id", "product_id":
		if attr.Value.Kind() == slog.KindString {
			value := attr.Value.String()
			if len(value) == 36 && value[8] == '-' && value[13] == '-' && value[18] == '-' && value[23] == '-' {
				if _, ok := NormalizeCorrelationID(strings.ReplaceAll(value, "-", "")); ok {
					fields[attr.Key] = strings.ToLower(value)
				}
			}
		}
	case "duration_ms":
		if attr.Value.Kind() == slog.KindFloat64 {
			value := attr.Value.Float64()
			if value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0) {
				fields[attr.Key] = value
			}
		}
	case "delay_ms", "grace_ms":
		if attr.Value.Kind() == slog.KindInt64 && attr.Value.Int64() >= 0 {
			fields[attr.Key] = attr.Value.Int64()
		}
	}
}
