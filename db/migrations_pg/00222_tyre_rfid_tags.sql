-- PG port of 00222_tyre_rfid_tags.sql
-- +goose Up
-- RFID tyre tagging - reader registry, active tag bindings, idempotent reads.
-- One ACTIVE binding per EPC and per tyre; retired rows keep the binding history.
-- A read row is idempotent per (reader, EPC, read_at) so gateway retries collapse.

CREATE TABLE IF NOT EXISTS tyre_rfid_readers (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL REFERENCES tenants(id),
    facility_id   TEXT REFERENCES facilities(id) ON DELETE SET NULL,
    code          TEXT NOT NULL,
    reader_type   TEXT NOT NULL DEFAULT 'fixed'
                  CHECK (reader_type IN ('fixed', 'handheld', 'gate', 'mobile')),
    serial_number TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL DEFAULT 'active'
                  CHECK (status IN ('active', 'inactive', 'maintenance')),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (tenant_id, code)
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_tyre_rfid_readers_serial
    ON tyre_rfid_readers (serial_number) WHERE serial_number != '';
CREATE INDEX IF NOT EXISTS idx_tyre_rfid_readers_facility
    ON tyre_rfid_readers (tenant_id, facility_id, status);

CREATE TABLE IF NOT EXISTS tyre_rfid_tags (
    id         TEXT PRIMARY KEY,
    tenant_id  TEXT NOT NULL REFERENCES tenants(id),
    tyre_id    TEXT NOT NULL REFERENCES tyres(id) ON DELETE CASCADE,
    epc        TEXT NOT NULL,
    tid        TEXT,
    status     TEXT NOT NULL DEFAULT 'active'
               CHECK (status IN ('active', 'retired')),
    bound_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    unbound_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_tyre_rfid_tags_active_epc
    ON tyre_rfid_tags (epc) WHERE status = 'active';
CREATE UNIQUE INDEX IF NOT EXISTS uq_tyre_rfid_tags_active_tyre
    ON tyre_rfid_tags (tyre_id) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS idx_tyre_rfid_tags_tenant_tyre
    ON tyre_rfid_tags (tenant_id, tyre_id);

CREATE TABLE IF NOT EXISTS tyre_rfid_reads (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL REFERENCES tenants(id),
    reader_id       TEXT NOT NULL REFERENCES tyre_rfid_readers(id) ON DELETE CASCADE,
    epc             TEXT NOT NULL,
    tyre_id         TEXT REFERENCES tyres(id) ON DELETE SET NULL,
    vehicle_id      TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    read_at         TIMESTAMPTZ NOT NULL,
    direction       TEXT NOT NULL DEFAULT 'unknown'
                    CHECK (direction IN ('in', 'out', 'unknown')),
    rssi            INTEGER,
    match_status    TEXT NOT NULL DEFAULT 'unmatched'
                    CHECK (match_status IN ('matched', 'unmatched', 'mismatch', 'ignored')),
    mismatch_reason TEXT,
    alert_id        TEXT REFERENCES alerts(id) ON DELETE SET NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (reader_id, epc, read_at)
);

CREATE INDEX IF NOT EXISTS idx_tyre_rfid_reads_tenant_time
    ON tyre_rfid_reads (tenant_id, read_at DESC);
CREATE INDEX IF NOT EXISTS idx_tyre_rfid_reads_tyre
    ON tyre_rfid_reads (tyre_id, read_at DESC);
CREATE INDEX IF NOT EXISTS idx_tyre_rfid_reads_vehicle
    ON tyre_rfid_reads (vehicle_id, read_at DESC);
CREATE INDEX IF NOT EXISTS idx_tyre_rfid_reads_alert
    ON tyre_rfid_reads (alert_id);

-- +goose Down
DROP TABLE IF EXISTS tyre_rfid_reads;
DROP TABLE IF EXISTS tyre_rfid_tags;
DROP TABLE IF EXISTS tyre_rfid_readers;
