package main

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	inventoryv1 "github.com/AliAsaad715/Shop/warehouse/gen/inventory/v1"
	"github.com/AliAsaad715/Shop/warehouse/internal/observability"
)

// Request context is immutable and local to this RPC, including logging, recovery and delay.
// Legacy callers get a fresh ID without changing their business result. Health has no business ID.
func correlateCalls() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if !strings.HasPrefix(info.FullMethod, inventoryMethods) {
			return handler(ctx, req)
		}
		md, _ := metadata.FromIncomingContext(ctx)
		values := md.Get("x-correlation-id")
		var id string
		if len(values) == 1 {
			id, _ = observability.NormalizeCorrelationID(values[0])
		}
		if id == "" {
			var err error
			id, err = observability.NewCorrelationID()
			if err != nil {
				return nil, status.Error(codes.Internal, "correlation initialization failed")
			}
		}
		return handler(observability.WithCorrelationID(ctx, id), req)
	}
}

// logCalls writes one JSON line per call with its method, gRPC code and duration, plus
// the order_id or product_id it carries, so a call can be followed from the app's logs
// into the warehouse's. Health checks come every few seconds, so they log at debug level.
func logCalls(log *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		start := time.Now()
		resp, err := handler(ctx, req)
		code := status.Code(err)

		attrs := []slog.Attr{
			slog.String("method", info.FullMethod),
			slog.String("code", code.String()),
			slog.Float64("duration_ms", milliseconds(time.Since(start))),
		}
		// Reserve and Release carry an order_id, GetStock a product_id
		if r, ok := req.(interface{ GetOrderId() string }); ok {
			attrs = append(attrs, slog.String("order_id", r.GetOrderId()))
		}
		if r, ok := req.(interface{ GetProductId() string }); ok {
			attrs = append(attrs, slog.String("product_id", r.GetProductId()))
		}
		if err != nil {
			attrs = append(attrs, slog.String("error_code", code.String()))
		}

		level := levelFor(code)
		event, outcome := "InventoryCallCompleted", "success"
		if err != nil {
			event, outcome = "InventoryCallFailed", "failure"
			if code == codes.InvalidArgument {
				outcome = "client_error"
			}
			if code == codes.Canceled {
				outcome = "aborted"
			}
		} else if info.FullMethod == inventoryv1.InventoryService_Reserve_FullMethodName {
			if reserved, ok := resp.(*inventoryv1.ReserveResponse); ok && reserved.GetReserved() {
				event = "InventoryReserved"
			} else {
				event, outcome = "InventoryReservationRejected", "failure"
				reason := "ReservationRejected" // A released order's tombstone can refuse a late reservation too.
				if reserved != nil && len(reserved.GetShortages()) > 0 {
					reason = "InsufficientStock"
				}
				attrs = append(attrs, slog.String("error_code", reason))
			}
		}
		if info.FullMethod == healthpb.Health_Check_FullMethodName {
			level = slog.LevelDebug
			event = "WarehouseHealthChecked"
		}
		attrs = append(attrs, slog.String("outcome", outcome))
		log.LogAttrs(ctx, level, event, attrs...)
		return resp, err
	}
}

// levelFor follows go-grpc-middleware's defaults: the caller's own mistakes are info,
// timeouts and unavailable dependencies are warnings, and failures of ours are errors.
func levelFor(code codes.Code) slog.Level {
	switch code {
	case codes.OK, codes.Canceled, codes.InvalidArgument, codes.NotFound, codes.AlreadyExists, codes.Unauthenticated:
		return slog.LevelInfo
	case codes.DeadlineExceeded, codes.PermissionDenied, codes.ResourceExhausted, codes.FailedPrecondition,
		codes.Aborted, codes.OutOfRange, codes.Unavailable:
		return slog.LevelWarn
	default: // Unknown, Unimplemented, Internal, DataLoss
		return slog.LevelError
	}
}

// recoverPanics turns a panicking handler into an INTERNAL error for that call alone,
// instead of a crash that drops every call in flight. Panic values and stacks are private. Deferred
// rollbacks run while the panic unwinds, so no transaction is left open.
func recoverPanics(log *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			if p := recover(); p != nil {
				log.ErrorContext(ctx, "InventoryHandlerPanicked", "method", info.FullMethod, "error_code", "HandlerPanic")
				err = status.Error(codes.Internal, "internal error")
			}
		}()
		return handler(ctx, req)
	}
}

// milliseconds keeps microsecond precision; slog would print a time.Duration as nanoseconds.
func milliseconds(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}
