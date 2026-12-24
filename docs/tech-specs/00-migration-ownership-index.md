# Migration Ownership Index

Single source of truth for `db/migrations/` version numbers. Repo head is
`00255_driver_self_service_permissions.sql`; next free slot is `00256`.
(`00039_experiments.sql` remains TAKEN — never edit.) Every new migration
appends the next free number. **This table is authoritative; spec §3 numbers
MUST match it.**
Scope note: rows `00001`–`00038` predate this index and are intentionally
untracked here — they exist on disk and can never collide with new numbers,
which always allocate head-ward from the maximum above.

## Rules
- ONE feature owns ONE migration number. Never reuse, never renumber an
  existing `db/migrations/0000x_*.sql`.
- `company_config` / `company_settings`: created ONCE. Spec 02 creates it at
  `00042`. Every other spec only seeds rows or adds columns — never a second
  `CREATE TABLE`.
- Every new migration has correct `-- +goose Up` / `-- +goose Down`.
- **Permission backfill rule (from 00150):** any migration inserting rows
  into `permissions` MUST also insert the matching `role_permissions` rows
  for every role the UI promises that capability to — in practice always
  org_admin (6) unless the exclusion list in `00150_org_admin_rbac_backfill.sql`
  says otherwise (founder:*, experiments:*, features:update, tenants:manage,
  users:manage, customer_portal:*, driver:*-self, rag:write). 00064's
  "grant all" only covered permissions existing at its date; every later
  migration that forgot role 6 shipped a 403. `TestRouteGuardPermissions_ExistInDB`
  + `TestOrgAdmin_RBACGrants` enforce this at `go test` time.
- **No new startup permission seeders.** `cmd/server/main.go` still carries
  three legacy self-heal seeders (scorecard:update, dashboard:read,
  ewaybill:write) as idempotent backstops only. All new permissions ship via
  migration (see 00150 pattern covering sqlite + `migrations_pg/` ports).
- `tenant_id` is `TEXT` referencing `tenants(id)` via triggers (since 00102/00103).
  Before 00102 `tenants` did not exist — free-form `TEXT` with no FK was required.
  Since 00102 `tenants` exists and all rows backfilled to default tenant via 00065,
  **trigger-based FK enforcement is allowed and required from 00103 onwards**:
  `CREATE TRIGGER ... BEFORE INSERT/UPDATE OF tenant_id ... SELECT RAISE(ABORT, ...)`
  checking `tenants(id)`. Do NOT use `FOREIGN KEY (tenant_id) REFERENCES tenants(id)`
  via `ALTER TABLE ADD COLUMN` — SQLite cannot add FK that way; use triggers, not table rebuild.
  Updates to this rule: 2026-08-27 (00103) supersedes the original "no FK" note; 00104 tightens to fail-closed on empty string (`WHEN IS NOT NULL` only).

## Canonical allocation (verified non-overlapping)

| # | Owner | Spec |
|---|-------|------|
| 00039 | experiments (TAKEN — do not touch) | existing |
| 00040 | telemetry devices / raw_events / provider_poll_state / quarantine | 01 |
| 00041 | telemetry_positions / vehicle_latest_position / snapshots enrichment | 01 |
| 00042 | geofence engine + **canonical `company_config` create** | 02 |
| 00043 | fuel audit + driver scorecard (seeds `company_config` only) | 03 |
| 00044 | live map + share links + maintenance | 04 |
| 00045 | alerting pipeline (alert_rules, alert_events→`alerts`, notification_prefs→`notifications_preferences`; `alert_routes` never existed — phantom spec name) | 05 |
| 00046 | compliance reporting + files | 05 |
| 00047 | e-way bill lifecycle (eway_bills, eway_bill_events) | 07 |
| 00048 | GST e-invoice (line items, invoice_sequences, CGST/SGST/IGST, hsn_sac_master, company state code) | 07 |
| 00049 | FASTag (tags + transactions) | 07 |
| 00050 | Accounting sync log + mapping + gl rules | 08 |
| 00051 | Driver settlement engine (INSERT fix + settlement_lines + TDS) | 08 |
| 00052 | Document vault (driver_documents, vehicle_documents + expiry cols) | 08 |
| 00053 | Event bus / outbox correction (status/attempts/last_error) | 09 |
| 00054 | Booking hardening (reverse_fare, status history, tenant FK) | 09 |
| 00055 | Trip POD hardening (pod_otp_hash, converter/aggregate fields) | 09 |
| 00056 | Auth hardening (api_tokens, sessions tenant, drivers.user_id, enc token) | 10 |
| 00057 | Payment Razorpay fields (order_id, payment_id, signature, event_id) | 11 |
| 00058 | PNL / ops / experiments / founder (pnl_snapshots, notification_log, error_reports, incidents, experiment_assignments, login_audit, founder channels) | 16 |
| 00059 | telemetry_alerts rebuild (widened CHECK, 13 types) | 05 |
| 00060 | experiments RBAC permissions & role assignments | 16 |
| 00061 | founder RBAC permissions & role assignments | 16 |
| 00062 | user theme preferences (users.theme_preference) | 12 |
| 00063 | RAG multi-tenant vectors + provider registry | 10 |
| 00064 | org_admin role & RBAC permissions (tenant-scoped organization admin) | 10 |
| 00065 | Tenant backfill (normalize NULL/'' → '1' for 15 tables, idempotent) | 10 |
| 00066 | Route optimization jobs + constraints (Spec 18) | 18 |
| 00067 | ETA history + monthly aggregation (Spec 18) | 18 |
| 00068 | Backhaul matching (no DB — uses existing routes/trips) | 19 |
| 00069 | STO portal + load board listings (Spec 19) | 19 |
| 00070 | CX: customer tracking timeline (no DB — uses 00044 share) | 20 |
| 00071 | Fuel cards + accounting sync extension (Spec 20) | 20 |
| 00072 | ESG snapshots (Spec 20) | 20 |

> NOTE (2026-08-24): rows 00068–00072 are RESERVED-UNBUILT — specs 19/20
> own these numbers but no `.sql` files ship yet. Verified absent from
> `db/migrations/` on 2026-08-24 (spec 22 §11.5). Do NOT treat the gaps
> as free slots and do NOT renumber; they activate with their owning
> specs.| 00073 | Churn: compliance shipper portal (customer_users, dispatch_overrides, trip_feedback, POD columns) | 21 |
| 00074 | Churn: driver offline sync log | 21 |
| 00075 | Churn: vernacular i18n keys | 21 |
| 00076 | Churn: expense idempotency (idempotency_key unique partial index) | 21.1 |
| 00077 | Files: generic polymorphic upload types (trip_pod, expense_receipt, logo, general) + entity index | Fleetbase-style files API |
| 00078 | RBAC: rag:read / rag:write permissions for /api/rag/* gating | Security audit fix M2 |
| 00079 | Worker leader-election lease table (worker_leases) | Multi-instance safety |
| 00080 | Backfill: legacy POD photos company_logo → trip_pod (uploadable_id ∈ trips) | POD privacy fix |
| 00081 | Rebuild `trips` — status CHECK gains reached_pickup/in_transit/delivered (Spec 09 lifecycle) | Spec 13 mobile e-POD E2E fix |
| 00082 | driver_expenses geo capture (latitude/longitude) | Spec 13 mobile kharcha flow |
| 00083 | error_reports + incidents DDL (carried over from 00058 gap) — renumbered from duplicate 00081 | Spec 16 §3 |
| 00084 | error_reports correlation: request_id + metadata (JSON breadcrumbs) columns | Spec 16 §5.5 |
| 00096 | notification_log — alert delivery audit trail | Alerting follow-up |
| 00097 | money_ledger — append-only txn ledger (payment_recorded hook live) | Invoice/txn system wave 1 |
| 00098 | credit_debit_notes + note_sequences — GST post-issuance corrections | Invoice/txn system wave 2 |
| 00099 | invoices.irn_cancelled_at — IRN 24h cancel window | Spec 07 continuation |
| 00100 | customers Fleetbase parity (customer_code, title, contact_person, internal_id, photo_url, place_uuid, meta, billing_address, type, status, payment_terms_days, tenant_id) | Fleetbase Contacts/Customers gap |
| 00101 | customers state_code from GSTIN (e-invoice place_of_supply) + index | GST state split |
| 00102 | tenants registry + users.tenant_id + tenants:manage permission (multi-tenant onboarding) | Spec 24 |
| 00103 | tenant FK hardening — 51-table trigger enforcement + 21 missing tenant indexes | Spec 24 §9 (hardening) |
| 00104 | tenant FK strict + prod cleanup — reject empty tenant_id, delete 29 test-only tenants | Spec 24 §9 (hardening fix) |
| 00105 | tenant strict + prod cleanup — strict empty + keep 1,2,tenant-1,tenant-a,tenant-b | Spec 24 §9 (hardening fix) |
| 00106 | revoked_refresh_tokens — auth hardening (renamed from duplicate 00054) | 10 |
| 00107 | prod cleanup — delete 29 test-only tenants (00103 seeds) | Spec 24 §9 (hardening fix) |
| 00108 | driver lifecycle refactor (driver_kyc_verifications, driver_payout_accounts, etc.) | Spec 13 / Phase 1 |
| 00109 | dispatch offers & driver command idempotency (dispatch_offers, driver_commands) | Spec 09 / Phase 6 |
| 00110 | customer quotes & booking pipeline (customer_quotes, customer_booking_details) | Phase 7 |
| 00111 | driver settlement ledger & payout orchestration (driver_ledger_entries, payout_instructions, provider_events) | Phase 8 |
| 00112 | `trip_stops` multi-leg execution (stop sequence, OTP/POD per stop) | Phase 8 Priority 5A |
| 00113 | `driver_settlements.tenant_id` — Multi-tenant driver settlements & multi-stop EWB stage tracking | Priority 5B |
| 00114 | `commercial_entitlements_and_subscriptions` — Plan catalog, tenant subscriptions, quotas, meters & usage events | Spec 25 Commercialization |
| 00115 | `subscription_webhook_events` — Razorpay subscription webhooks idempotency & out-of-order protection | Spec 25A Lifecycle |
| 00116 | `driver_push_tokens` — Mobile FCM push token registry & system notification delivery | Spec 05 / Mobile Push |
| 00117 | telemetry provider-parity columns: `telemetry_positions` + `vehicle_latest_position` gain satellites/battery_level/external_voltage/gsm_signal/motion/valid (+fix_time on positions) — Traccar/Teltonika/Samsara ingest parity, invalid-fix guard | Spec 17 §5 / Telemetry Parity |
| 00118 | `comm_outbox` durable outbound queue (email/WhatsApp outbox pattern, jitter-based rate limiting) + `users.auth_provider`/`google_sub`/`phone_verified_at` external identity columns | Spec 06 Auth / Zero-cost identity & comms |
| 00119 | `company_settings.pan_number` — 3-Tier Tax & Legal Operator Classification (GST Enterprise / Non-GST PAN / Micro Transporter) | Compliance / Freight Taxation |
| 00120 | `email_providers` + `email_send_log` + `email_provider_counters` + `comm_outbox.provider` — dynamic email provider pool with quota-aware failover (Brevo 9k + Resend 3k) | Zero-cost relay optimization |
| 00121 | booking/trip list + lookup composite indexes (tenant,status,date / booking/driver/vehicle) — P6 scale hardening | Multi-tenant perf |
| 00122 | `bookings.idempotency_key` + `trips.idempotency_key` (tenant-scoped unique partial indexes) — P6 retry safety | Multi-tenant perf |
| 00123 | `work_orders` job cards + indexes — maintenance feature layer | Fleet maintenance |
| 00124 | `work_orders` tenant FK triggers (00103 convention, late-applied; no new indexes) | Fleet maintenance |
| 00125 | `tenant_company_profiles` — per-tenant company profiles (multi-tenant settings isolation) | Company settings isolation |
| 00126 | fleet registry SOP parity — 35 SOP columns + `blocked` status CHECK rebuild + `vehicle_measuring_points`/`vehicle_measurements` | Fleet registry SOP parity spec |
| 00127 | `eway_bill_events` CHECK gains `DELIVERED` (TripDeliveredEvent handler inserts it on every delivery) | E-Way Bill lifecycle |
| 00128 | `eway_bills.status` CHECK gains `part_a` + `delivered` (autogenerate transitions active→part_a→delivered; old CHECK silently failed the delivery UPDATE) | E-Way Bill lifecycle |
| 00129 | `trips.close_odometer` — TMS SOP trip close reading (close dialog writes reading; CompletedAt is close date/time; breakdown reuses ops_alerts.vehicle_breakdown, no DDL) | Fleet registry SOP parity spec §1 follow-up (ZMOTM_MMS pp.6-8) |
| 00130 | `tenant_company_profiles.gstin_verify_status` + `gstin_verified_at` — GSTIN live-verification seam (UNVERIFIED default; provider worker flips PENDING→VERIFIED/FAILED later; checksum stays the entry gate) | Onboarding tax verification |
| 00131 | `drivers.license_number` + `license_expiry` go nullable (rebuild per 00126; `DL-PENDING` backfilled to NULL/NULL) — unknown license is NULL, never a fabricated placeholder | Driver onboarding |
| 00132 | `vehicles.insurance_expiry` + `fitness_expiry` + `permit_expiry` go nullable (rebuild per 00126; NO backfill — fabricated +1y indistinguishable from real) — unknown doc date is NULL | Driver onboarding |
| 00133 | `users.email_verified_at` (NULL = unverified) — email verification badge; set on link consume or Google OAuth | User onboarding |
| 00134 | `telemetry_snapshots.ts_unix` (epoch seconds, NULL when unparseable) — machine-readable clock; pipeline writes on insert, backfill covers strftime-parseable rows only (Go-String rows stay NULL, never silently wrong) | GPS tracking timestamp-seam hardening |
| 00135 | `vehicles.registration_number` UNIQUE → UNIQUE(`tenant_id`, `registration_number`) (rebuild per 00131; DDL generated from 00134 state) + `vehicle_latest_position` UNIQUE(`tenant_id`, `vehicle_id`) index — plates are per-tenant, live-map cache tenant-scoped | Telemetry findings H3+L10 |
| 00136 | `telemetry_positions.vehicle_id` `''` → NULL backfill (new rows NULL since ingest fix; idempotent; down is a documented no-op) | Telemetry findings L9 |
| 00137 | `vehicle_commands` table + `av_operator` role (autonomous teleoperation) | Spec 25 |
| 00138 | `outbox_events.published_at` + `alerts(ack_status, snoozed_until)` + `driver_expenses(tenant_id, category, audit_status, status)` partial scale indexes | Scaling & Optimization |
| 00139 | `sessions(token_hash, expires_at)` + `vehicles/drivers(tenant_id, status)` + `invoices(tenant_id, payment_status)` + `payments(tenant_id, payment_date)` + `audit_logs` scale indexes | Scaling & Optimization |
| 00140 | `files.tenant_id` + idx_files_tenant_uploadable + trg_files_tenant_fk_insert/update (backfill to '1'; closes cross-tenant file-read hole, 00077 follow-up) | Files tenant scoping |
| 00141 | files uploadable_type CHECK widening (+`driver_issue` — table rebuild, carries 00140 tenant_id/index/triggers) + files.tenant_id data backfill from owner entity (`driver_issue`→drivers.tenant_id; `trip_pod`/`expense_receipt`→trips.tenant_id; dangling refs stay '1'; down = documented no-op, 00136 convention) | 00140 follow-up — fixes always-failing driver-issue photo uploads + restores non-bootstrap orgs' historical upload access |
| 00142 | `fuel_issues` table (fuel station OP/CL readings, litres issued, pump measuring points, receiving vehicle) + tenant FK triggers | Fleet SOP Parity B2 (p.9) |
| 00143 | `maintenance_plans` table (IP41 single cycle plans, annual estimate KM projection, call horizon) | Fleet SOP Parity B3 (pp.10-15) |
| 00144 | trips `start_odometer` and `gate_facility_id` (ZMOTM_MR Gate Register depot in/out log) | Fleet SOP Parity B5 (pp.16-20) |
| 00145 | `facilities` table (ZFID facility master, plant/circle/cost_center, operational offices) | Fleet SOP Parity B6 (pp.1-2) |
| 00146 | `stock_transfer_orders`, `load_board_listings`, `load_board_bids` (STO portal + load board syndication) | Spec 19 B8 |
| 00147 | `fuel_cards`, `fuel_card_transactions` (commercial fuel cards + accounting sync) | Spec 20 B10 |
| 00148 | `trip_esg_metrics`, `esg_emission_snapshots` (ESG emission snapshots & Scope 3 carbon accounting) | Spec 20 B11 |
| 00149 | PG identity-sequence resync + `customer` backfill (repairs 00027/00064 explicit-id desync that broke 00137 on fresh chains; sqlite side is a no-op marker keeping 1:1 sets) + `PreGooseCutVersion=72` two-phase startup in `cmd/server/main.go` | Phase A A7 |
| 00150 | RBAC registry backfill: seeds 15 guard-referenced permission rows (ewaybill:read/create/update/write, dashboard:read, fastag:read/update, trips:cancel, fuel:create, scorecard:update, accounting:read/sync, integrations:accounting/gstn, users:manage) + grants operational set to org_admin (6), ops set to dispatcher (2); PG port in `migrations_pg/` | UI failure fix (live crawl 2026-09-11) |
| 00151 | files:read/create → dispatcher (2) for trip ePOD viewing/uploading; PG port in `migrations_pg/` | Trip ePOD section (2026-09-11) |
| 00152 | `vehicles.standard_kmpl` NULL (CHECK > 0 when set) — per-vehicle KMPL norm for variance flagging in KMPL summary report; PG port in `migrations_pg/` | KMPL SOP report set B13 (p.19 follow-up) |
| 00153 | `user_consents` DPDP consent ledger (grant/withdraw per tenant+user+purpose); PG port in `migrations_pg/` | DPDP consent + withdrawal |
| 00154 | `breach_incidents` DPDP §8(6) breach-notice ledger + `privacy:manage` (roles 1, 6); PG port in `migrations_pg/` | DPDP breach notice |
| 00155 | `access_reviews` periodic access re-certification ledger (UN-style 6/12-month reviews; reuses `privacy:manage`, no new permission); PG port in `migrations_pg/` | Access recertification |
| 00156 | `contact_submissions.acknowledged_at` NULL (first admin touch) for E-Commerce Amendment 2026 48h-ack SLA; reuses `users:manage` admin gate, no new permission; PG port in `migrations_pg/` | Consumer grievance ack |
| 00157 | Dispatcher workflow: `planner_runs` → `planned_routes` → `planned_stops` + `dispatch_exceptions` (tenant-scope FK triggers via 00103 rule; sqlite + `migrations_pg/` ports; docs/design/dispatcher-route-planner) | Dispatcher Workflow + Best Route Planner (D2) |
| 00158 | Remove orphaned `engine_state` rows before strict tenant-scoped geofence state persistence (sqlite + `migrations_pg/` ports) | Operational Workflow Architecture |
| 00159 | `bookings.pickup_facility_id` / `drop_facility_id` → facilities(00145) so the dispatch planner resolves stop coords (trigger-based FK per 00103 rule; sqlite + `migrations_pg/` ports) | Dispatcher Workflow (D2) §2 |
| 00160 | `planned_stops.run_id` direct run linkage (00157 linked stops to runs only via planned_routes; unassigned stops had no owner — draft runs cross-contaminated; trigger-based FK per 00103 rule) | Dispatcher Workflow (D2) §2 |
| 00161 | `tenant_accounting_settings` — per-tenant accounting provider choice (none/tally/zoho/busy_excel/excel) + endpoint, tenant-isolated, env fallback | Accounting user-choice |
| 00162 | Drop 8 dead tables (i18n_keys, notifications_preferences, revoked_refresh_tokens, provider_poll_state, route_constraints, offline_sync_log, audit_events, telemetry_events) + write-call removal; alert_sources KEPT (live alert_rules FK parent); Down recreates empty shells (roundtrip-safe) | Dead-table cleanup |
| 00163 | Delete 4 dead company_config accounting seeds (never read; env + 00161 are the live paths); Down restores seeds | Dead-seed cleanup |
| 00166 | `driver_preferred_vehicles` preferred Driver↔Vehicle (one active per driver+vehicle, history via `unassigned_at`, `is_primary`) + tenant FK triggers + 4 indexes — new table to avoid colliding with 00108 `driver_vehicle_assignments` | Driver↔Vehicle preferred assignment |
| 00167 | `audit_logs.tenant_id` — per-org scoping for dashboard RecentActivity + /audit-logs (admin sees all, org roles own tenant only; tenants-table rows platform-only) + backfill + tenant FK triggers + index (sqlite + `migrations_pg/` ports) | Audit tenant isolation |
| 00168 | `driver_mqtt_credentials` table + per-driver MQTT broker credentials (docs/13 §5.2) + tenant FK triggers + index (sqlite + `migrations_pg/` ports) | Driver MQTT credentials |
| 00169 | `provider_mode` ('LIVE', 'MOCK') provenance column on `eway_bills`, `fastag_transactions`, `driver_expenses` (FleetX Parity P0.2) | FleetX Parity P0.2 provenance |
| 00170 | `telemetry_scale_indexes` — indexes on `device_time`, `timestamp`, `outbox_events`, `vlp(trip_id)`, drop duplicate snapshot index, and backfill VLP (FleetX Parity P1.2, P1.5) | FleetX Parity P1.2, P1.5 scale |
| 00171 | Tyre management: tyres master, tyre_activities ledger, tyre_inspections, CPKM tracking, and RBAC grants (FleetX Parity P3.1) | FleetX Parity P3.1 tyre management |
| 00172 | Parts & Spares inventory: parts master, part_stocks multi-store, part_purchase_bills, part_purchase_items, part_transactions stock ledger, and inventory RBAC grants (FleetX Parity P3.2) | FleetX Parity P3.2 parts inventory |
| 00173 | Freight Audit & Pay: freight_rate_cards tariff master, freight_audits variance engine, freight_audit_deductions line items, debit notes, and RBAC grants (FleetX Parity P3.3) | FleetX Parity P3.3 freight audit |
| 00174 | Report Builder & Scheduled Delivery: custom_reports, report_schedules, report_executions, and reports:write RBAC (FleetX Parity P3.4) | FleetX Parity P3.4 report builder |
| 00175 | RFQ & Counter-Offer: rfqs, rfq_bids, counter_offers, and rfq RBAC grants (FleetX Parity P3.5) | FleetX Parity P3.5 RFQ & counter-offer |
| 00176 | Electric Vehicle (EV) Telematics: vehicle_battery_profiles, ev_charging_sessions, battery degradation SOH tracking, SOC alerts, and RBAC grants (FleetX Parity P3.10) | FleetX Parity P3.10 EV telematics |
| 00177 | Cold Chain & Reefer Monitoring: reefer_profiles, reefer_telemetry_logs, temperature_excursions, multi-zone probes, defrost cycles, MKT math, and RBAC grants (FleetX Parity P3.11) | FleetX Parity P3.11 cold chain |
| 00178 | Video Telematics & AI Dashcam: vehicle_dashcam_profiles, video_safety_events, video_livestream_sessions, driver_safety_scorecards, DMS & ADAS coaching, and video RBAC grants (FleetX Parity P3.12) | FleetX Parity P3.12 video telematics |
| 00179 | DPDP Data Subject Access Request (DSAR) & Erasure: privacy_dsar_requests ledger, DSAR export bundle, right-to-be-forgotten PII anonymization, and statutory tax retention preservation (FleetX Parity P5.6) | FleetX Parity P5.6 DSAR & privacy rights |
| 00180 | Uptime availability samples: availability_samples table for the public /status page (measured 30-day uptime, replaces the previously fabricated percentages) | Trust surface / P5.2 follow-up |
| 00181 | Alert escalation schedules: severity-tiered default `escalation_schedule` backfill for the 16 shipped alert rules (critical/blocker 3 steps, warning 2, info 1) so the escalator actually fires | Ops readiness / Spec 05 §4 |
| 00182 | Availability SLA alert: `availability` alert source + `rule_sla_breach` (critical, 6h cooldown, 3-step in-app escalation) so measured 30-day uptime below 99.9% becomes an operational alert | Ops readiness / Spec 05 §4 |
| 00183 | Retention purge indexes: event_time/created_at/detected_at indexes on video_safety_events, video_livestream_sessions, breach_incidents, user_consents, privacy_dsar_requests so the business-retention worker deletes by range scan instead of table scan | Ops / published DPDP retention schedule |
| 00184 | Stuck-payout alert rule: `settlement` alert source + `rule_payout_stuck` (critical, 1h cooldown, 3-step escalation) so payouts parked in initiated/processing past PAYOUT_STUCK_AFTER raise a real alert | Money movement safety / Spec 05 §4 |
| 00185 | Driver KYC post-tenure retention: `drivers.deactivated_at`/`kyc_purged_at` + index; retention worker clears KYC fields/documents `KYC_POST_TENURE_RETENTION` (default 3y) after deactivation, per published DPDP schedule | Privacy / published retention schedule |
| 00186 | kharcha:approve seeded + granted to admin (1) and org_admin (6); dispatcher (2) and driver (5) denied by the RBAC ratchet; approve/reject routes moved off trips:update | Money-authorization fix |
| 00187 | auth_one_time_tokens — persistent password-reset / email-verify tokens; HMAC hash of the token value only, email stored as the lookup key (PII) | Audit M1 |
| 00188 | login_throttle — per-account failed-login lockout keyed by sha256(email) | Audit M3 |
| 00189 | kharcha:read seeded + granted to admin (1), dispatcher (2), accountant (3), viewer (4), org_admin (6); driver (5) denied; kharcha dashboard/queue/ledger/API read routes moved off trips:read | Audit follow-up (H1 read surface) |
| 00190 | razorpay_order_binding — order→invoice binding table (`razorpay_orders`) for webhook idempotency and tenant-scoped order lookup | Payment integrity |
| 00191 | accounting_sync_tenant — add `tenant_id` to `accounting_sync_log` | Multi-tenancy |
| 00192 | invoice_number_per_tenant — make invoice numbers unique per tenant instead of globally | Multi-tenancy |
| 00193 | backfill_accounting_sync_tenant — data backfill of the pre-00191 accounting sync queue (tenant from referenced invoice/payment/settlement); unresolvable rows stay `''` and are reported by the sync consumer | Audit H3 follow-up |
| 00194 | work_order_open_dedupe — partial unique index enforcing one open job card per (tenant, vehicle, schedule); the worker treats a conflict as "someone else won" | Audit M95 |
| 00195 | planned_stops.run_id tenant guard — PG trigger mirroring the SQLite guard from 00160 (referenced planner run must belong to the stop's tenant); SQLite side is a no-op | Multi-tenancy |
| 00196 | low_fuel_alerts — latched per-vehicle hysteresis state + immutable transition ledger; extends alert_rules/rule_overrides with rearm/debounce/tenant scope; seeds rule_low_fuel | FleetX gap: low-fuel threshold alerts |
| 00197 | coaching_modules — tenant-owned coaching modules, localized variants, risk-event mapping; drivers.preferred_language | FleetX gap: coaching module library |
| 00198 | Weekly coaching reports | FleetX parity gap |
| 00199 | Coaching module assets | FleetX parity gap |
| 00200 | Coaching delivery | FleetX parity gap |
| 00201 | Post-coaching monitoring | FleetX parity gap |
| 00202 | FOTA firmware updates | FleetX parity gap |
| 00203 | In-cab voice alerts | FleetX parity gap |
| 00204 | Driver push-to-talk messages | FleetX parity gap |
| 00205 | Voice escalation ladder | FleetX parity gap |
| 00206 | Cargo e-locks | FleetX parity gap |
| 00207 | Collections agent | FleetX parity gap |
| 00208 | Reconciliation agent | FleetX parity gap |
| 00209 | Settlement batches | FleetX parity gap |
| 00210 | SAP integration sync | FleetX parity gap |
| 00211 | AI master import | FleetX parity gap |
| 00212 | Load building: one plan per loading operation, one row per placed | FleetX parity gap |
| 00213 | Branch workflows with maker-checker approvals | FleetX parity gap |
| 00214 | Yard management: slot master, gate visits, an append-only gate | FleetX parity gap |
| 00215 | Vendor / carrier portal. Vendors are tenant-owned and soft-deleted | FleetX parity gap |
| 00216 | SIM-based tracking | FleetX parity gap |
| 00217 | Trailer asset class | FleetX parity gap |
| 00218 | Machinery asset class | FleetX parity gap |
| 00219 | Paperless inspections | FleetX parity gap |
| 00220 | Gear-usage coaching | FleetX parity gap |
| 00221 | Gaze / head-pose metadata on video safety events (DMS distraction scoring) | FleetX parity gap |
| 00222 | RFID tyre tagging - reader registry, active tag bindings, idempotent reads | FleetX parity gap |
| 00223 | Vehicle lockdown state machine + immutable command transition audit | FleetX parity gap |
| 00224 | Real-time balance sheet - chart of accounts, periods, vouchers and | FleetX parity gap |
| 00225 | AI dispatch caller - outbound call jobs (dispatch confirmation or | FleetX parity gap |
| 00226 | Secondary jobs - a trip can be a leg of a parent job. parent_trip_id | FleetX parity gap |
| 00227 | Address book - reusable pickup/drop/contact locations per party, | FleetX parity gap |
| 00228 | Accounting: one live journal voucher per source document (partial unique index) | Accounting hardening |
| 00229+ | future specs | reserved |

## Implementation rule
Pick the number from this table for your feature and update the spec's §3 to
match exactly. If two specs appear to need the same number, the FIRST spec in
the table wins and the other moves to the next free slot (update this index).

## Width rule (enforced by `db/schema_column_ratchet_test.go`)
Do not append columns to a wide table. When a feature needs more fields, put
them in a satellite table keyed by the parent id — the `vehicle_ev_profiles`,
`customer_booking_details` and `trip_stops` pattern. The ratchet test fails
when `vehicles` (62), `trips` (52), `freight_audits` (44) or any table >= 20
columns grows past its recorded cap, and no table may exceed 62 columns.
Raise a cap in that test only with a comment saying why the new field belongs
in that aggregate. After any migration, regenerate the schema
(`./scripts/dump-schema.sh`) and the sqlc models, or the ratchet reads stale
data.
