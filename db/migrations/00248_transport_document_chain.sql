-- +goose Up
-- 00246: Transport document chain behind bookings/trips: LR (lorry
-- receipt/consignment note), hire slip (market vehicle), loading challan
-- (physical handover) and lorry arrival report (reporting + detention).
-- LRs attach to bookings and to many trips (lr_trip_links); a loading
-- challan aggregates many LRs; an arrival can link the yard gate pass.
-- Numbering reuses note_sequences (note_type = LR/HIRE_SLIP/LOADING_CHALLAN/
-- ARRIVAL). No new permissions: documents:read/upload.

CREATE TABLE IF NOT EXISTS hire_slips (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL,
    hire_slip_number TEXT NOT NULL,
    trip_id          TEXT REFERENCES trips(id) ON DELETE SET NULL,
    vehicle_id       TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    broker_name      TEXT NOT NULL DEFAULT '',
    broker_gstin     TEXT NOT NULL DEFAULT '',
    broker_contact   TEXT NOT NULL DEFAULT '',
    hire_rate        REAL NOT NULL DEFAULT 0 CHECK (hire_rate >= 0),
    advance_amount   REAL NOT NULL DEFAULT 0 CHECK (advance_amount >= 0),
    tds_rate         REAL NOT NULL DEFAULT 0 CHECK (tds_rate >= 0 AND tds_rate <= 100),
    tds_amount       REAL NOT NULL DEFAULT 0 CHECK (tds_amount >= 0),
    balance_amount   REAL NOT NULL DEFAULT 0,
    status           TEXT NOT NULL DEFAULT 'DRAFT'
                     CHECK (status IN ('DRAFT','ISSUED','SETTLED','CANCELLED')),
    remarks          TEXT NOT NULL DEFAULT '',
    created_by       TEXT NOT NULL DEFAULT '',
    created_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, hire_slip_number)
);

CREATE INDEX IF NOT EXISTS idx_hire_slips_tenant_status
    ON hire_slips(tenant_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_hire_slips_trip
    ON hire_slips(tenant_id, trip_id) WHERE trip_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS loading_challans (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL,
    challan_number  TEXT NOT NULL,
    trip_id         TEXT REFERENCES trips(id) ON DELETE SET NULL,
    vehicle_id      TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    driver_id       TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    facility_id     TEXT REFERENCES facilities(id) ON DELETE SET NULL,
    loaded_at       DATETIME,
    handed_over_at  DATETIME,
    handed_over_to  TEXT NOT NULL DEFAULT '',
    received_by     TEXT NOT NULL DEFAULT '',
    total_packages  INTEGER NOT NULL DEFAULT 0 CHECK (total_packages >= 0),
    total_weight_kg REAL NOT NULL DEFAULT 0 CHECK (total_weight_kg >= 0),
    status          TEXT NOT NULL DEFAULT 'DRAFT'
                    CHECK (status IN ('DRAFT','LOADED','HANDED_OVER','CANCELLED')),
    remarks         TEXT NOT NULL DEFAULT '',
    created_by      TEXT NOT NULL DEFAULT '',
    created_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, challan_number)
);

CREATE INDEX IF NOT EXISTS idx_loading_challans_tenant_status
    ON loading_challans(tenant_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_loading_challans_trip
    ON loading_challans(tenant_id, trip_id) WHERE trip_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS lrs (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL,
    lr_number           TEXT NOT NULL,
    booking_id          TEXT REFERENCES bookings(id) ON DELETE SET NULL,
    loading_challan_id  TEXT REFERENCES loading_challans(id) ON DELETE SET NULL,
    consignor_name      TEXT NOT NULL DEFAULT '',
    consignor_gstin     TEXT NOT NULL DEFAULT '',
    consignor_address   TEXT NOT NULL DEFAULT '',
    consignee_name      TEXT NOT NULL DEFAULT '',
    consignee_gstin     TEXT NOT NULL DEFAULT '',
    consignee_address   TEXT NOT NULL DEFAULT '',
    material_code       TEXT NOT NULL DEFAULT '',
    material_description TEXT NOT NULL DEFAULT '',
    packages            INTEGER NOT NULL DEFAULT 0 CHECK (packages >= 0),
    weight_kg           REAL NOT NULL DEFAULT 0 CHECK (weight_kg >= 0),
    declared_value      REAL NOT NULL DEFAULT 0 CHECK (declared_value >= 0),
    freight_amount      REAL NOT NULL DEFAULT 0 CHECK (freight_amount >= 0),
    freight_paid_by     TEXT NOT NULL DEFAULT 'TO_PAY'
                        CHECK (freight_paid_by IN ('CONSIGNOR','CONSIGNEE','TO_PAY')),
    eway_bill_number    TEXT NOT NULL DEFAULT '',
    invoice_number      TEXT NOT NULL DEFAULT '',
    vehicle_id          TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    driver_id           TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    status              TEXT NOT NULL DEFAULT 'DRAFT'
                        CHECK (status IN ('DRAFT','ISSUED','IN_TRANSIT','DELIVERED','CANCELLED')),
    remarks             TEXT NOT NULL DEFAULT '',
    created_by          TEXT NOT NULL DEFAULT '',
    created_at          DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at          DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, lr_number)
);

CREATE INDEX IF NOT EXISTS idx_lrs_tenant_status
    ON lrs(tenant_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_lrs_booking
    ON lrs(tenant_id, booking_id) WHERE booking_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_lrs_challan
    ON lrs(tenant_id, loading_challan_id) WHERE loading_challan_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS lr_trip_links (
    tenant_id TEXT NOT NULL,
    lr_id     TEXT NOT NULL REFERENCES lrs(id) ON DELETE CASCADE,
    trip_id   TEXT NOT NULL REFERENCES trips(id) ON DELETE CASCADE,
    linked_by TEXT NOT NULL DEFAULT '',
    linked_at DATETIME NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (lr_id, trip_id)
);

CREATE INDEX IF NOT EXISTS idx_lr_trip_links_tenant_trip
    ON lr_trip_links(tenant_id, trip_id);

CREATE TABLE IF NOT EXISTS lorry_arrivals (
    id                TEXT PRIMARY KEY,
    tenant_id         TEXT NOT NULL,
    arrival_number    TEXT NOT NULL,
    trip_id           TEXT REFERENCES trips(id) ON DELETE SET NULL,
    vehicle_id        TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    facility_id       TEXT REFERENCES facilities(id) ON DELETE SET NULL,
    yard_visit_id     TEXT REFERENCES yard_visits(id) ON DELETE SET NULL,
    gate_pass_number  TEXT NOT NULL DEFAULT '',
    reported_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    detention_start_at DATETIME,
    expected_packages INTEGER NOT NULL DEFAULT 0 CHECK (expected_packages >= 0),
    received_packages INTEGER NOT NULL DEFAULT 0 CHECK (received_packages >= 0),
    shortage_packages INTEGER NOT NULL DEFAULT 0 CHECK (shortage_packages >= 0),
    damaged_packages  INTEGER NOT NULL DEFAULT 0 CHECK (damaged_packages >= 0),
    status            TEXT NOT NULL DEFAULT 'REPORTED'
                      CHECK (status IN ('REPORTED','DETAINED','CLOSED','CANCELLED')),
    remarks           TEXT NOT NULL DEFAULT '',
    created_by        TEXT NOT NULL DEFAULT '',
    created_at        DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at        DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, arrival_number)
);

CREATE INDEX IF NOT EXISTS idx_lorry_arrivals_tenant_status
    ON lorry_arrivals(tenant_id, status, reported_at DESC);
CREATE INDEX IF NOT EXISTS idx_lorry_arrivals_trip
    ON lorry_arrivals(tenant_id, trip_id) WHERE trip_id IS NOT NULL;

-- Tenant FK guards (00103 convention: SQLite cannot express a composite
-- tenant FK, so each tenant_id is checked against tenants on write).
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_hire_slips_tenant_fk_insert
BEFORE INSERT ON hire_slips
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for hire_slips.tenant_id') END;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_hire_slips_tenant_fk_update
BEFORE UPDATE OF tenant_id ON hire_slips
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for hire_slips.tenant_id') END;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_loading_challans_tenant_fk_insert
BEFORE INSERT ON loading_challans
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for loading_challans.tenant_id') END;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_loading_challans_tenant_fk_update
BEFORE UPDATE OF tenant_id ON loading_challans
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for loading_challans.tenant_id') END;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_lrs_tenant_fk_insert
BEFORE INSERT ON lrs
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for lrs.tenant_id') END;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_lrs_tenant_fk_update
BEFORE UPDATE OF tenant_id ON lrs
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for lrs.tenant_id') END;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_lr_trip_links_tenant_fk_insert
BEFORE INSERT ON lr_trip_links
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for lr_trip_links.tenant_id') END;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_lr_trip_links_tenant_fk_update
BEFORE UPDATE OF tenant_id ON lr_trip_links
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for lr_trip_links.tenant_id') END;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_lorry_arrivals_tenant_fk_insert
BEFORE INSERT ON lorry_arrivals
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for lorry_arrivals.tenant_id') END;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_lorry_arrivals_tenant_fk_update
BEFORE UPDATE OF tenant_id ON lorry_arrivals
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for lorry_arrivals.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_lorry_arrivals_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_lorry_arrivals_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_lr_trip_links_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_lr_trip_links_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_lrs_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_lrs_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_loading_challans_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_loading_challans_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_hire_slips_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_hire_slips_tenant_fk_insert;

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
