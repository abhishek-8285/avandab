-- PG port of 00246_transport_document_chain.sql
-- +goose Up
-- 00246: Transport document chain (LR, hire slip, loading challan, lorry
-- arrival). Tenant FKs are real REFERENCES here; SQLite uses the 00103
-- trigger convention. Numbering reuses note_sequences.

CREATE TABLE IF NOT EXISTS hire_slips (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL REFERENCES tenants(id),
    hire_slip_number TEXT NOT NULL,
    trip_id          TEXT REFERENCES trips(id) ON DELETE SET NULL,
    vehicle_id       TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    broker_name      TEXT NOT NULL DEFAULT '',
    broker_gstin     TEXT NOT NULL DEFAULT '',
    broker_contact   TEXT NOT NULL DEFAULT '',
    hire_rate        DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (hire_rate >= 0),
    advance_amount   DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (advance_amount >= 0),
    tds_rate         DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (tds_rate >= 0 AND tds_rate <= 100),
    tds_amount       DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (tds_amount >= 0),
    balance_amount   DOUBLE PRECISION NOT NULL DEFAULT 0,
    status           TEXT NOT NULL DEFAULT 'DRAFT'
                     CHECK (status IN ('DRAFT','ISSUED','SETTLED','CANCELLED')),
    remarks          TEXT NOT NULL DEFAULT '',
    created_by       TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, hire_slip_number)
);

CREATE INDEX IF NOT EXISTS idx_hire_slips_tenant_status
    ON hire_slips(tenant_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_hire_slips_trip
    ON hire_slips(tenant_id, trip_id) WHERE trip_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS loading_challans (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL REFERENCES tenants(id),
    challan_number  TEXT NOT NULL,
    trip_id         TEXT REFERENCES trips(id) ON DELETE SET NULL,
    vehicle_id      TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    driver_id       TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    facility_id     TEXT REFERENCES facilities(id) ON DELETE SET NULL,
    loaded_at       TIMESTAMPTZ,
    handed_over_at  TIMESTAMPTZ,
    handed_over_to  TEXT NOT NULL DEFAULT '',
    received_by     TEXT NOT NULL DEFAULT '',
    total_packages  INTEGER NOT NULL DEFAULT 0 CHECK (total_packages >= 0),
    total_weight_kg DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (total_weight_kg >= 0),
    status          TEXT NOT NULL DEFAULT 'DRAFT'
                    CHECK (status IN ('DRAFT','LOADED','HANDED_OVER','CANCELLED')),
    remarks         TEXT NOT NULL DEFAULT '',
    created_by      TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, challan_number)
);

CREATE INDEX IF NOT EXISTS idx_loading_challans_tenant_status
    ON loading_challans(tenant_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_loading_challans_trip
    ON loading_challans(tenant_id, trip_id) WHERE trip_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS lrs (
    id                   TEXT PRIMARY KEY,
    tenant_id            TEXT NOT NULL REFERENCES tenants(id),
    lr_number            TEXT NOT NULL,
    booking_id           TEXT REFERENCES bookings(id) ON DELETE SET NULL,
    loading_challan_id   TEXT REFERENCES loading_challans(id) ON DELETE SET NULL,
    consignor_name       TEXT NOT NULL DEFAULT '',
    consignor_gstin      TEXT NOT NULL DEFAULT '',
    consignor_address    TEXT NOT NULL DEFAULT '',
    consignee_name       TEXT NOT NULL DEFAULT '',
    consignee_gstin      TEXT NOT NULL DEFAULT '',
    consignee_address    TEXT NOT NULL DEFAULT '',
    material_code        TEXT NOT NULL DEFAULT '',
    material_description TEXT NOT NULL DEFAULT '',
    packages             INTEGER NOT NULL DEFAULT 0 CHECK (packages >= 0),
    weight_kg            DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (weight_kg >= 0),
    declared_value       DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (declared_value >= 0),
    freight_amount       DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (freight_amount >= 0),
    freight_paid_by      TEXT NOT NULL DEFAULT 'TO_PAY'
                         CHECK (freight_paid_by IN ('CONSIGNOR','CONSIGNEE','TO_PAY')),
    eway_bill_number     TEXT NOT NULL DEFAULT '',
    invoice_number       TEXT NOT NULL DEFAULT '',
    vehicle_id           TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    driver_id            TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    status               TEXT NOT NULL DEFAULT 'DRAFT'
                         CHECK (status IN ('DRAFT','ISSUED','IN_TRANSIT','DELIVERED','CANCELLED')),
    remarks              TEXT NOT NULL DEFAULT '',
    created_by           TEXT NOT NULL DEFAULT '',
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, lr_number)
);

CREATE INDEX IF NOT EXISTS idx_lrs_tenant_status
    ON lrs(tenant_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_lrs_booking
    ON lrs(tenant_id, booking_id) WHERE booking_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_lrs_challan
    ON lrs(tenant_id, loading_challan_id) WHERE loading_challan_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS lr_trip_links (
    tenant_id TEXT NOT NULL REFERENCES tenants(id),
    lr_id     TEXT NOT NULL REFERENCES lrs(id) ON DELETE CASCADE,
    trip_id   TEXT NOT NULL REFERENCES trips(id) ON DELETE CASCADE,
    linked_by TEXT NOT NULL DEFAULT '',
    linked_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (lr_id, trip_id)
);

CREATE INDEX IF NOT EXISTS idx_lr_trip_links_tenant_trip
    ON lr_trip_links(tenant_id, trip_id);

CREATE TABLE IF NOT EXISTS lorry_arrivals (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL REFERENCES tenants(id),
    arrival_number     TEXT NOT NULL,
    trip_id            TEXT REFERENCES trips(id) ON DELETE SET NULL,
    vehicle_id         TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    facility_id        TEXT REFERENCES facilities(id) ON DELETE SET NULL,
    yard_visit_id      TEXT REFERENCES yard_visits(id) ON DELETE SET NULL,
    gate_pass_number   TEXT NOT NULL DEFAULT '',
    reported_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    detention_start_at TIMESTAMPTZ,
    expected_packages  INTEGER NOT NULL DEFAULT 0 CHECK (expected_packages >= 0),
    received_packages  INTEGER NOT NULL DEFAULT 0 CHECK (received_packages >= 0),
    shortage_packages  INTEGER NOT NULL DEFAULT 0 CHECK (shortage_packages >= 0),
    damaged_packages   INTEGER NOT NULL DEFAULT 0 CHECK (damaged_packages >= 0),
    status             TEXT NOT NULL DEFAULT 'REPORTED'
                       CHECK (status IN ('REPORTED','DETAINED','CLOSED','CANCELLED')),
    remarks            TEXT NOT NULL DEFAULT '',
    created_by         TEXT NOT NULL DEFAULT '',
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, arrival_number)
);

CREATE INDEX IF NOT EXISTS idx_lorry_arrivals_tenant_status
    ON lorry_arrivals(tenant_id, status, reported_at DESC);
CREATE INDEX IF NOT EXISTS idx_lorry_arrivals_trip
    ON lorry_arrivals(tenant_id, trip_id) WHERE trip_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS idx_lorry_arrivals_trip;
DROP INDEX IF EXISTS idx_lorry_arrivals_tenant_status;
DROP INDEX IF EXISTS idx_lr_trip_links_tenant_trip;
DROP INDEX IF EXISTS idx_lrs_challan;
DROP INDEX IF EXISTS idx_lrs_booking;
DROP INDEX IF EXISTS idx_lrs_tenant_status;
DROP INDEX IF EXISTS idx_loading_challans_trip;
DROP INDEX IF EXISTS idx_loading_challans_tenant_status;
DROP INDEX IF EXISTS idx_hire_slips_trip;
DROP INDEX IF EXISTS idx_hire_slips_tenant_status;

DROP TABLE IF EXISTS lorry_arrivals;
DROP TABLE IF EXISTS lr_trip_links;
DROP TABLE IF EXISTS lrs;
DROP TABLE IF EXISTS loading_challans;
DROP TABLE IF EXISTS hire_slips;
