# Inventory

The warehouse serves `inventory.v1.InventoryService` over gRPC and stores stock
and reservations in PostgreSQL.

## Run locally with Docker

Start Docker Desktop with the Linux container engine, then run these commands
from the folder containing `compose.yaml`:

```powershell
docker compose up --build -d --wait
docker compose ps
```

The gRPC endpoint is `localhost:50051`. Use a gRPC client to call it.
PostgreSQL is available to the warehouse at `inventory-db:5432` inside Compose.
The database runs `db/001_schema.sql` and `db/002_seed.sql` on its first startup
and keeps its data in the `inventory-data` volume across restarts.

Optional settings can be placed in a local `.env` file before starting:

```dotenv
INVENTORY_DB_PASSWORD=inventory_local
INVENTORY_GRPC_PORT=50051
INVENTORY_LOG_LEVEL=info
```

The defaults are for local development. Once the database volume is initialized,
changing the password setting also requires updating the database role's password.

View logs or stop the services:

```powershell
docker compose logs --tail 100 warehouse inventory-db
docker compose down
```

`docker compose down` keeps the database volume. A volume created before the move to PostgreSQL 18 holds
PostgreSQL 17 data, which 18 can't start on: remove it once with `docker compose down -v`, and the next start
runs the schema and seed again.

## Correlation and JSON logs (R6-05)

Send `x-correlation-id` as gRPC metadata to follow GetStock, Reserve and Release across Shop and Inventory.
Exactly one nonzero 32-character hex ID is accepted and normalized to lowercase. Missing, invalid or repeated
metadata produces a fresh ID for that RPC without rejecting legacy callers. Health checks carry no business ID.

The unary interceptor puts the ID in the request context before logging, recovery and demo delay run. JSON
events contain UTC `timestamp`, `level`, `service: inventory`, the hostname as `instance`, `event`, `outcome`
and `correlation_id`. Startup/health/shutdown logs outside business calls have a null ID.
`InventoryReserved` means the reservation succeeded; `InventoryReservationRejected` means `reserved=false`
even when the gRPC code is `OK`; `InventoryCallFailed` records RPC errors, including deadlines and cancellation.

The output handler permits only known RPC methods/codes, valid UUID order/product IDs and safe numeric timings.
It does not render arbitrary messages, raw errors, metadata, panic values, stacks or groups. Storage-error logs
keep the request ID. `INVENTORY_LOG_LEVEL` retains its existing filtering behavior.

Run `go test ./cmd/warehouse ./internal/observability` for real TCP metadata, fallback, cancellation, panic,
20 overlapping calls and JSON privacy tests. Run `go test ./...`, `go test -race -count=1 ./...` and `go vet ./...`
for the complete suite; PostgreSQL cases require Docker. Shop's R6-05 Compose proof additionally exercises the
actual .NET-to-Go path for HTTP 201, 409 and 504.

## Warehouse tests (R2-05)

With Docker running, Go 1.27.3 and a C compiler available for the race detector,
run from the repository root:

```powershell
go test -race -count=1 -timeout=5m ./...
```

`TestStorePostgres` starts a disposable PostgreSQL 18 container, the image Shop's compose runs, using
[Testcontainers for Go](https://golang.testcontainers.org/modules/postgres/).
It loads the same `db/001_schema.sql` and `db/002_seed.sql` used by Compose and
resets the test tables before each case. It never connects to the application's
database. Docker is required; unavailable Docker fails the integration tests.

The tests cover 20 simultaneous reservations for the last unit (one accepted,
19 rejected), repeat reservations for the same order, stock restored exactly
once by Release, and reservations refused after Release. They also check early
Release tombstones, complete rollback on a shortage, duplicate product lines,
and concurrent retries and releases.

To see just the PostgreSQL cases and the last-unit race result:

```powershell
go test -race -count=1 -timeout=5m -v -run '^TestStorePostgres$' ./internal/inventory
```
