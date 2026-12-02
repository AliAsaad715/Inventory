package main

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	inventoryv1 "github.com/AliAsaad715/Shop/warehouse/gen/inventory/v1"
	"github.com/AliAsaad715/Shop/warehouse/internal/inventory"
	"github.com/AliAsaad715/Shop/warehouse/internal/observability"
)

const callerID = "ba872bed4e2a4fe7a2fc0684b40f7cdb"

func TestCorrelationMetadataAndLegacyFallback(t *testing.T) {
	addr, hs, logs := startServer(t, &countingInventory{})
	setHealth(hs, healthpb.HealthCheckResponse_SERVING)
	conn := dial(t, addr)
	client := inventoryv1.NewInventoryServiceClient(conn)
	ids := map[string]bool{}
	for index, values := range [][]string{
		{strings.ToUpper(callerID)}, nil, {""}, {strings.Repeat("0", 32)},
		{"password-secret-marker"}, {" " + callerID}, {callerID + "0"},
		{callerID, callerID}, {callerID, "token-secret-marker"},
	} {
		ctx := t.Context()
		for _, value := range values {
			ctx = metadata.AppendToOutgoingContext(ctx, "x-correlation-id", value)
		}
		if _, err := client.Reserve(ctx, &inventoryv1.ReserveRequest{}); err != nil {
			t.Fatal(err)
		}
		entries := logs.entries(t, "InventoryReserved")
		id, _ := entries[index]["correlation_id"].(string)
		if normalized, ok := observability.NormalizeCorrelationID(id); !ok || normalized != id {
			t.Fatalf("invalid fallback %q", id)
		}
		if index == 0 && id != callerID {
			t.Fatalf("caller ID changed to %q", id)
		}
		if ids[id] {
			t.Fatalf("a new call reused %s", id)
		}
		ids[id] = true
	}
	if _, err := healthpb.NewHealthClient(conn).Check(metadata.AppendToOutgoingContext(t.Context(), "x-correlation-id", callerID), &healthpb.HealthCheckRequest{}); err != nil {
		t.Fatal(err)
	}
	if health := logs.entries(t, "WarehouseHealthChecked"); len(health) != 1 || health[0]["correlation_id"] != nil {
		t.Fatalf("health inherited a business ID: %v", health)
	}
	if strings.Contains(logs.text(), "secret-marker") {
		t.Fatal("raw invalid metadata leaked")
	}
}

func TestControlledFailuresKeepTheCallerID(t *testing.T) {
	t.Run("business refusal with OK status", func(t *testing.T) {
		addr, _, logs := startServer(t, correlationInventory{reserve: func(context.Context, *inventoryv1.ReserveRequest) (*inventoryv1.ReserveResponse, error) {
			return &inventoryv1.ReserveResponse{Reserved: false}, nil
		}})
		_, err := inventoryv1.NewInventoryServiceClient(dial(t, addr)).Reserve(
			metadata.AppendToOutgoingContext(t.Context(), "x-correlation-id", callerID), &inventoryv1.ReserveRequest{})
		if err != nil {
			t.Fatal(err)
		}
		entry := logs.entries(t, "InventoryReservationRejected")[0]
		if entry["correlation_id"] != callerID || entry["outcome"] != "failure" || entry["code"] != "OK" || entry["error_code"] != "ReservationRejected" {
			t.Fatalf("wrong refusal: %v", entry)
		}
		if len(logs.entries(t, "InventoryReserved")) != 0 {
			t.Fatal("business rejection logged as success")
		}
	})
	t.Run("validation", func(t *testing.T) {
		addr, _, logs := startServer(t, inventory.NewServer(nil))
		_, err := inventoryv1.NewInventoryServiceClient(dial(t, addr)).Reserve(
			metadata.AppendToOutgoingContext(t.Context(), "x-correlation-id", callerID), &inventoryv1.ReserveRequest{OrderId: "invalid-order-secret-marker"})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatal(err)
		}
		entry := logs.entries(t, "InventoryCallFailed")[0]
		if entry["correlation_id"] != callerID || entry["order_id"] != nil || entry["error_code"] != "InvalidArgument" {
			t.Fatalf("wrong validation: %v", entry)
		}
		if strings.Contains(logs.text(), "secret-marker") {
			t.Fatal("invalid order ID leaked")
		}
	})
	t.Run("cancellation", func(t *testing.T) {
		started := make(chan struct{})
		addr, _, logs := startServer(t, correlationInventory{reserve: func(ctx context.Context, _ *inventoryv1.ReserveRequest) (*inventoryv1.ReserveResponse, error) {
			close(started)
			<-ctx.Done()
			return nil, status.FromContextError(ctx.Err()).Err()
		}})
		ctx, cancel := context.WithCancel(metadata.AppendToOutgoingContext(t.Context(), "x-correlation-id", callerID))
		defer cancel()
		done := make(chan error, 1)
		client := inventoryv1.NewInventoryServiceClient(dial(t, addr))
		go func() { _, err := client.Reserve(ctx, &inventoryv1.ReserveRequest{}); done <- err }()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("handler never started")
		}
		cancel()
		if err := <-done; status.Code(err) != codes.Canceled {
			t.Fatal(err)
		}
		var entries []map[string]any
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			entries = logs.entries(t, "InventoryCallFailed")
			if len(entries) != 0 {
				break
			}
		}
		if len(entries) != 1 || entries[0]["correlation_id"] != callerID || entries[0]["code"] != "Canceled" {
			t.Fatalf("wrong cancellation: %v", entries)
		}
	})
}

func TestOverlappingCallsKeepTheirContextIDs(t *testing.T) {
	var arrivals atomic.Int32
	ready := make(chan struct{})
	addr, _, logs := startServer(t, correlationInventory{reserve: func(ctx context.Context, req *inventoryv1.ReserveRequest) (*inventoryv1.ReserveResponse, error) {
		if arrivals.Add(1) == 20 {
			close(ready)
		}
		select {
		case <-ready:
		case <-ctx.Done():
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		want := strings.ReplaceAll(req.OrderId, "-", "")
		if observability.CorrelationID(ctx) != want {
			return nil, status.Error(codes.Internal, "context mismatch")
		}
		return &inventoryv1.ReserveResponse{Reserved: true}, nil
	}})
	client := inventoryv1.NewInventoryServiceClient(dial(t, addr))
	done := make(chan error, 20)
	for index := 1; index <= 20; index++ {
		order := fmt.Sprintf("%08x-1111-2222-3333-%012x", index, index)
		go func() {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ctx = metadata.AppendToOutgoingContext(ctx, "x-correlation-id", strings.ReplaceAll(order, "-", ""))
			_, err := client.Reserve(ctx, &inventoryv1.ReserveRequest{OrderId: order})
			done <- err
		}()
	}
	for range 20 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	entries := logs.entries(t, "InventoryReserved")
	if len(entries) != 20 {
		t.Fatalf("got %d events", len(entries))
	}
	for _, entry := range entries {
		if entry["correlation_id"] != strings.ReplaceAll(entry["order_id"].(string), "-", "") {
			t.Fatalf("leaked scope: %v", entry)
		}
	}
}

type correlationInventory struct {
	inventoryv1.UnimplementedInventoryServiceServer
	reserve func(context.Context, *inventoryv1.ReserveRequest) (*inventoryv1.ReserveResponse, error)
}

func (s correlationInventory) Reserve(ctx context.Context, req *inventoryv1.ReserveRequest) (*inventoryv1.ReserveResponse, error) {
	return s.reserve(ctx, req)
}
