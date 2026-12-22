package handlers

import (
	"bytes"
	"html/template"
	"os"
	"path/filepath"
	"testing"
	"time"
	dispatchapp "transport-app/internal/dispatch/application"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/agent/rl"
	alertsdomain "transport-app/internal/alerts/domain"
	"transport-app/internal/auth"
	bookingapp "transport-app/internal/booking/application"
	"transport-app/internal/coaching"
	"transport-app/internal/coldchain"
	"transport-app/internal/collection"
	ctdomain "transport-app/internal/controltower/domain"
	"transport-app/internal/domain"
	domaindaudit "transport-app/internal/domain/audit"
	domainbooking "transport-app/internal/domain/booking"
	domaininvoice "transport-app/internal/domain/invoice"
	domainpayment "transport-app/internal/domain/payment"
	domaintrip "transport-app/internal/domain/trip"
	driverapp "transport-app/internal/driver/application"
	"transport-app/internal/epod"
	"transport-app/internal/ev"
	"transport-app/internal/facility"
	"transport-app/internal/fastag"
	"transport-app/internal/features"
	"transport-app/internal/freightaudit"
	"transport-app/internal/fuel"
	geofencedomain "transport-app/internal/geofence/domain"
	"transport-app/internal/integration/sap"
	"transport-app/internal/inventory"
	invoiceapp "transport-app/internal/invoice/application"
	"transport-app/internal/loadplan"
	"transport-app/internal/lrdoc"
	maintenancedomain "transport-app/internal/maintenance/domain"
	opserrors "transport-app/internal/operations/errors"
	"transport-app/internal/orderintake"
	"transport-app/internal/payrequest"
	"transport-app/internal/pnl"
	"transport-app/internal/reconciliation"
	"transport-app/internal/reportbuilder"
	"transport-app/internal/repository"
	"transport-app/internal/rfq"
	"transport-app/internal/service"
	"transport-app/internal/shared"
	"transport-app/internal/simtracking"
	"transport-app/internal/sto"
	"transport-app/internal/sustainability"
	"transport-app/internal/telemetry"
	tripapp "transport-app/internal/trip/application"
	tripdomain "transport-app/internal/trip/domain"
	"transport-app/internal/tyre"
	vehicleapp "transport-app/internal/vehicle/application"
	"transport-app/internal/vendorportal"
	"transport-app/internal/videotelematics"
	"transport-app/internal/yard"
)

// TestAllTemplatesRender executes every registered template with representative
// data and fails on any render error (type mismatches, missing fields, nil
// pointer traversal, syntax errors). Covers the edit forms, auth flows,
// fuel/telemetry/maintenance/geofence UIs, dashboards and partials that the
// list/view template tests did not exercise.
func TestAllTemplatesRender(t *testing.T) {
	cwd, _ := os.Getwd()
	if filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}

	tmpl, err := parseTemplates(&mockAuthSvc{})
	require.NoError(t, err)

	now := time.Now()
	sPtr := func(s string) *string { return &s }
	fPtr := func(f float64) *float64 { return &f }

	user := &auth.SessionData{UserID: "u-1", Role: "admin", Name: "Admin User"}

	// Shared fixtures for the dashboard row partials (production types —
	// GET /dashboard/tables renders these with service.DashboardData).
	dashSampleTrip := repository.TripWithJoins{
		Trip: domaintrip.Trip{
			ID: "trip-1", TripNumber: "TRIP-001",
			DepartureTime: now, Status: domaintrip.TripScheduled,
		},
		DriverFirstName:     sPtr("John"),
		DriverLastName:      sPtr("Doe"),
		VehicleRegistration: sPtr("KA-01-HH-1234"),
		RouteSource:         "Source City",
		RouteDestination:    "Dest City",
	}
	dashSampleInvoice := repository.InvoiceWithJoins{
		Invoice: domaininvoice.Invoice{
			ID: "inv-1", InvoiceNumber: "INV-001", Total: 1180.00,
			PaymentStatus: domaininvoice.PaymentStatusPending, CreatedAt: now,
		},
		CustomerName: "ACME Corp",
	}

	sampleClaim := service.FuelAuditClaim{
		ExpenseID:       "exp-1",
		TripID:          "trip-1",
		TripNumber:      "TRP-001",
		DriverID:        "drv-1",
		DriverName:      "John Doe",
		VehicleID:       "veh-1",
		VehicleReg:      "MH12AB1234",
		Category:        "fuel",
		Amount:          5000,
		FuelLitres:      fPtr(40.0),
		Status:          "pending",
		AuditStatus:     "pending",
		ClaimedLitres:   40,
		ExpectedLevel:   fPtr(38.5),
		ExpectedOdo:     fPtr(45200),
		ExpectedBest:    38.5,
		VarianceLitres:  1.5,
		VariancePct:     3.9,
		Result:          "passed",
		KmplUsed:        4.2,
		OdometerDeltaKm: 180,
		TankCapacity:    200,
		LevelDeltaPct:   2.1,
		CreatedAt:       now,
	}

	sampleExpense := service.KharchaExpense{
		ID:          "exp-1",
		TripID:      "trip-1",
		TripNumber:  "TRP-001",
		DriverID:    "drv-1",
		DriverName:  "John Doe",
		Category:    "fuel",
		Amount:      5000,
		Description: "Diesel refill",
		ReceiptURL:  sPtr("/files/1"),
		Status:      "pending",
		AuditStatus: "pending",
		FuelLitres:  fPtr(40.0),
		CreatedAt:   now,
	}

	sampleDevice := telemetry.Device{
		ID:         "dev-1",
		TenantID:   string(shared.DefaultTenant),
		IMEI:       "123456789012345",
		DeviceType: telemetry.DeviceTypeHardware,
		Status:     telemetry.DeviceStatusAssigned,
		VehicleID:  sPtr("veh-1"),
		CreatedAt:  now,
		UpdatedAt:  now,
	}

	sampleQuarantine := telemetry.QuarantineEntry{
		ID:         "q-1",
		TenantID:   string(shared.DefaultTenant),
		IMEI:       "123456789012345",
		Source:     "http_ingest",
		RawPayload: `{"imei":"123456789012345"}`,
		Reason:     telemetry.QuarantineReasonUnknownDevice,
		Status:     telemetry.QuarantineStatusOpen,
		CreatedAt:  now,
	}

	sampleZone := geofencedomain.Geofence{
		ID:        "geo-1",
		TenantID:  string(shared.DefaultTenant),
		Name:      "Warehouse A",
		Kind:      geofencedomain.KindDepot,
		Shape:     geofencedomain.ShapeCircle,
		CenterLat: 19.076,
		CenterLng: 72.8777,
		RadiusM:   500,
		RouteName: "MUM-PUN",
		Priority:  1,
		IsActive:  true,
		CreatedAt: now,
		UpdatedAt: now,
	}

	mapConfig := map[string]interface{}{
		"Provider":    "auto",
		"GoogleStyle": "m",
		"GL":          "IN",
		"OSMUrl":      "https://{s}.tile.openstreetmap.org/{z}/{x}/{y}.png",
		"PollSec":     10,
	}

	sampleVehicleDTO := vehicleapp.VehicleResponseDTO{
		ID:                 "veh-1",
		RegistrationNumber: "MH12AB1234",
		VehicleNumber:      "V1",
		VehicleType:        "truck",
		Capacity:           5000,
		FuelType:           "diesel",
		InsuranceExpiry:    now,
		FitnessExpiry:      now,
		PermitExpiry:       now,
		Status:             "available",
		CreatedAt:          now,
		UpdatedAt:          now,
	}

	feature, _ := GetFeature("dashboard")

	tests := []struct {
		name     string
		template string
		data     interface{}
	}{
		{"order_intake_inbox", "order_intake.html", map[string]interface{}{
			"Title": "Order Intake", "User": user,
			"Orders": []*orderintake.StagingOrder{{
				ID: "oi-1", TenantID: "tenant-1", Channel: orderintake.ChannelAPI,
				ExternalReference: "PO-1", Status: orderintake.StatusValidated, ReceivedAt: now,
				Normalized: &orderintake.Envelope{
					Customer: "Acme", PickupAddress: "Mumbai", DropAddress: "Pune", CargoDescription: "Steel",
				},
			}},
			"Counts":   map[string]int{orderintake.StatusValidated: 1},
			"Statuses": orderintake.Statuses,
			"Status":   "",
			"Channels": orderintake.Channels,
		}},
		// ---- Auth flows ----
		{"login_form", "login_form.html", map[string]interface{}{
			"Email": "", "Error": "", "FlashSuccess": "", "Redirect": "",
		}},
		{"register_form", "register_form.html", map[string]interface{}{
			"Name": "", "Email": "", "Phone": "", "Error": "",
		}},
		{"forgot_password", "forgot_password.html", map[string]interface{}{
			"Error": "", "SuccessMsg": "",
		}},
		{"reset_password", "reset_password.html", map[string]interface{}{
			"Token": "reset-tok-123", "Error": "",
		}},
		{"change_password", "change_password.html", map[string]interface{}{
			"Error": "",
		}},
		{"consent_notice", "consent_notice.html", map[string]interface{}{
			"Purpose": "platform_use", "NoticeVersion": "v1",
		}},
		{"consent_notice_error", "consent_notice.html", map[string]interface{}{
			"Purpose": "platform_use", "NoticeVersion": "v1",
			"Error":   "Please tick the checkbox to confirm you have read the notice.",
			"Granted": true, "Withdrawn": true, "SuccessMsg": "Consent withdrawn.",
		}},

		// ---- Fuel audit ----
		{"fuel_audit_dashboard", "fuel_audit_dashboard.html", map[string]interface{}{
			"AuditClaims": []service.FuelAuditClaim{sampleClaim},
			"AuditStats":  service.FuelAuditStats{PendingCount: 1, PassedCount: 1, AvgVariancePct: 3.9, EnforceMode: true},
		}},
		{"fuel_audit_detail", "fuel_audit_detail.html", map[string]interface{}{
			"Claim": sampleClaim,
		}},
		{"fuel_audit_queue", "fuel_audit_queue.html", map[string]interface{}{
			"AuditClaims": []service.FuelAuditClaim{sampleClaim},
		}},
		{"fuel_kmpl_report", "fuel_kmpl_report.html", map[string]interface{}{
			"KmplRows": []service.KmplRow{{
				VehicleID: "veh-1", RegistrationNo: "MH12AB1234",
				OdometerDeltaKm: 180, RefillLitres: 40, ComputedKmpl: 4.5,
				ConfiguredKmpl: 4.0, VariancePct: 12.5, TripCount: 3,
			}},
			"From": "2026-07-20", "To": "2026-08-20",
		}},

		// ---- Telemetry devices ----
		{"telemetry_devices", "telemetry_devices.html", map[string]interface{}{
			"Devices":      []telemetry.Device{sampleDevice},
			"Pagination":   PaginationData{Page: 1, PerPage: 20, Total: 1, TotalPages: 1, BasePath: "/telemetry/devices"},
			"Query":        "",
			"StatusFilter": "",
			"User":         user,
		}},
		{"telemetry_device_row", "telemetry_device_row.html", map[string]interface{}{
			"Devices":      []telemetry.Device{sampleDevice},
			"Pagination":   PaginationData{Page: 1, PerPage: 20, Total: 1, TotalPages: 1, BasePath: "/telemetry/devices"},
			"Query":        "",
			"StatusFilter": "",
			"User":         user,
		}},
		{"telemetry_devices_register", "telemetry_devices_register.html", map[string]interface{}{}},
		{"telemetry_register_result", "telemetry_register_result.html", map[string]interface{}{
			"Results": []telemetry.BulkRegisterResult{
				{IMEI: "123456789012345", Success: true, DeviceID: "dev-1"},
				{IMEI: "999999999999999", Success: false, Error: "duplicate"},
			},
			"Success": 1, "Total": 2,
		}},
		{"telemetry_device_secret", "telemetry_device_secret.html", map[string]interface{}{
			"Device":    &sampleDevice,
			"RawSecret": "SECRET-RAW-123",
		}},
		{"telemetry_quarantine_queue", "telemetry_quarantine_queue.html", map[string]interface{}{
			"Entries": []telemetry.QuarantineEntry{sampleQuarantine},
			"User":    user,
		}},
		{"telemetry_quarantine_row", "telemetry_quarantine_row.html", map[string]interface{}{
			"Entries": []telemetry.QuarantineEntry{sampleQuarantine},
			"User":    user,
		}},

		// ---- Kharcha ----
		{"kharcha_dashboard", "kharcha_dashboard.html", map[string]interface{}{
			"PendingExpenses": []service.KharchaExpense{sampleExpense},
			"LedgerEntries":   []service.KharchaExpense{sampleExpense},
			"Stats":           service.KharchaStats{PendingCount: 1, ApprovedToday: 2, MonthTotal: 15000, UnsettledTotal: 3000},
			"ActiveTrips":     []tripapp.TripResponseDTO{{ID: "trip-1", TripNumber: "TRP-001", Status: "in_transit", DepartureTime: now}},
			"Drivers":         []driverapp.DriverResponseDTO{{ID: "drv-1", FirstName: "John", LastName: "Doe"}},
		}},
		{"kharcha_queue", "kharcha_queue.html", map[string]interface{}{
			"PendingExpenses": []service.KharchaExpense{sampleExpense},
		}},
		{"kharcha_ledger_rows", "kharcha_ledger_rows.html", map[string]interface{}{
			"LedgerEntries": []service.KharchaExpense{sampleExpense},
		}},

		// ---- Collections ----
		{"collection_desk", "collection_desk.html", map[string]interface{}{
			"Cases": []collection.Case{{
				ID: "case-1", TenantID: "tenant-1", InvoiceID: "inv-1", InvoiceNumber: "INV-001",
				CustomerID: "cust-1", CustomerName: "Acme Logistics", Status: "escalated",
				Priority: "urgent", OutstandingMinor: 120000, OutstandingINR: "1200.00",
				OpenedAt: now, UpdatedAt: now,
			}},
			"Filter": collection.CaseFilter{Status: "escalated"},
			"Stats":  CollectionStats{Cases: 1, Escalated: 1, OutstandingMinor: 120000, OutstandingINR: "1200.00"},
			"User":   user,
		}},
		{"collection_case", "collection_case.html", map[string]interface{}{
			"Detail": collection.CaseDetail{
				Case: collection.Case{
					ID: "case-1", TenantID: "tenant-1", InvoiceID: "inv-1", InvoiceNumber: "INV-001",
					CustomerName: "Acme Logistics", Status: "promised", Priority: "high",
					OutstandingMinor: 120000, OutstandingINR: "1200.00", PromisedINR: "500.00",
					PromiseDueAt: &now, NextActionAt: &now, OpenedAt: now, UpdatedAt: now,
				},
				Messages: []collection.Message{{
					ID: "msg-1", Direction: "outbound", Channel: "email", Status: "queued",
					Subject: "Payment reminder", Body: "Please pay invoice INV-001.", CreatedAt: now,
				}},
				Outcomes: []collection.Outcome{{
					ID: "out-1", CaseID: "case-1", Outcome: "promise_to_pay", AmountMinor: 50000,
					AmountINR: "500.00", Reward: 0.5, Notes: "caller promised", RecordedAt: now,
				}},
			},
			"User": user,
		}},
		{"collection_link_new", "collection_link_new.html", map[string]interface{}{
			"Customers": []collection.DueCustomer{{ID: "cust-1", Name: "Acme Logistics",
				InvoiceCount: 2, OutstandingMinor: 150000, OutstandingINR: "1500.00"}},
			"SelectedCustomer": "cust-1",
			"Invoices": []collection.UnpaidInvoice{{ID: "inv-1", InvoiceNumber: "INV-001",
				TotalMinor: 100000, OutstandingMinor: 100000, OutstandingINR: "1000.00",
				PaymentStatus: "pending", DueDate: &now}},
			"User": user,
		}},
		{"collection_link_view", "collection_link_view.html", map[string]interface{}{
			"Link": &collection.PaymentLink{
				ID: "link-1", TenantID: "tenant-1", CustomerID: "cust-1", CustomerName: "Acme Logistics",
				LinkCode: "PL-ABC12345", Status: "partially_paid", AllocationMode: "fifo",
				TotalMinor: 150000, TotalINR: "1500.00", PaidMinor: 110000, PaidINR: "1100.00",
				TDSMinor: 10000, TDSINR: "100.00", OpenBalanceMinor: 30000, OpenBalanceINR: "300.00",
				CreatedAt: now, UpdatedAt: now,
				Bills: []collection.PaymentLinkBill{{ID: "bill-1", InvoiceID: "inv-1",
					InvoiceNumber: "INV-001", AmountDueMinor: 100000, AmountDueINR: "1000.00",
					AllocatedMinor: 100000, AllocatedINR: "1000.00", OpenINR: "0.00",
					Position: 0, DueDate: &now}},
				Allocations: []collection.PaymentLinkAllocation{{ID: "alloc-1", BillID: "bill-1",
					InvoiceID: "inv-1", InvoiceNumber: "INV-001", AmountMinor: 100000, AmountINR: "1000.00",
					TDSMinor: 10000, TDSINR: "100.00", CashMinor: 90000, CashINR: "900.00",
					Mode: "fifo", CreatedAt: now}},
				TDSReceivables: []collection.TDSReceivable{{ID: "tds-1", CustomerID: "cust-1",
					LinkID: "link-1", Section: "194C", AmountMinor: 10000, AmountINR: "100.00",
					Status: "receivable", CreatedAt: now}},
			},
			"User": user,
		}},
		{"epod_exception_queue", "epod_exception_queue.html", map[string]interface{}{
			"Exceptions": []epod.Exception{{
				ID: "ex-1", TenantID: "tenant-1", TripID: "trip-1", StopID: "stop-1",
				Type: epod.TypeMissingSignature, Severity: epod.SeverityMedium,
				Status: epod.StatusOpen, AssignedTo: epod.ResponsibleConsignee,
				DueAt: &now, CreatedAt: now, UpdatedAt: now,
			}},
			"Filter": epod.Filter{Status: "open"},
			"Stats":  epodStats{Total: 1, Open: 1, Critical: 0},
			"User":   user,
		}},
		{"epod_exception_detail", "epod_exception_detail.html", map[string]interface{}{
			"Exception": epod.Exception{
				ID: "ex-1", TenantID: "tenant-1", TripID: "trip-1", StopID: "stop-1",
				Type: epod.TypeGPSMismatch, Severity: epod.SeverityHigh,
				Status: epod.StatusAcknowledged, AssignedTo: epod.ResponsibleDriver,
				EvidenceJSON: `{"distance_m":900}`, DedupeKey: "stop-1:gps_mismatch",
				PODSHA256: "abc123", SLAHours: 12, DueAt: &now, CreatedAt: now, UpdatedAt: now,
			},
			"Actions": []epod.Action{{
				ID: "act-1", ExceptionID: "ex-1", Action: epod.ActionDetected,
				Actor: "system", CreatedAt: now,
			}},
			"Evidence":  map[string]any{"distance_m": 900.0, "pod_url": "/uploads/pod/x.jpg"},
			"AIEnabled": true,
			"User":      user,
		}},

		// ---- Maintenance ----
		{"maintenance_index", "maintenance_index.html", map[string]interface{}{
			"DueVehicles": []map[string]interface{}{{
				"ID": "veh-1", "VehicleNumber": "V1", "Registration": "MH12AB1234",
				"VehicleType": "truck", "DueDate": "2026-08-25", "IsOverridden": false,
			}},
			"Schedules": []maintenancedomain.Schedule{{
				ID: "s-1", VehicleID: "veh-1", ServiceType: "oil_change", Active: true,
				IntervalKM: fPtr(10000), IntervalDays: nil, LastDoneAt: nil, LastDoneKM: fPtr(25000),
				CreatedAt: now, UpdatedAt: now,
			}},
			"DTCs": []maintenancedomain.DtcEvent{{
				ID: "d-1", VehicleID: "veh-1", DtcCode: "P0420", Severity: "warning",
				Description: sPtr("Catalyst efficiency"), OccurredAt: now, CreatedAt: now,
			}},
			"WorkOrders": []maintenancedomain.WorkOrder{{
				ID: "wo-1", TenantID: "tenant-1", VehicleID: "veh-1",
				Title: "Brake pad replacement", Status: maintenancedomain.WorkOrderOpen,
				CreatedAt: now,
			}},
			"VehicleLabels": map[string]string{"veh-1": "MH12AB1234"},
			"RiskScores": []maintenancedomain.RiskScore{{
				ID: "risk-1", TenantID: "tenant-1", VehicleID: "veh-1", Score: 72,
				Band: maintenancedomain.RiskBandHigh,
				Factors: []maintenancedomain.RiskFactor{{
					Key: "dtc_pressure", Label: "Diagnostic trouble codes",
					Weight: 0.25, Normalized: 0.5, Contribution: 12.5, Detail: "3 recent DTC(s)",
				}},
				RecommendedAction: "Inspect within 7 days.", ComputedAt: now,
			}},
			"User": user,
		}},
		{"maintenance_schedule_form", "maintenance_schedule_form.html", map[string]interface{}{
			"VehicleID":    "veh-1",
			"ServiceTypes": maintenancedomain.ServiceTypes,
		}},
		{"maintenance_record_form", "maintenance_record_form.html", map[string]interface{}{
			"VehicleID":    "veh-1",
			"ServiceTypes": maintenancedomain.ServiceTypes,
		}},
		{"maintenance_work_order", "maintenance_work_order.html", map[string]interface{}{
			"WorkOrder": &maintenancedomain.WorkOrder{
				ID: "wo-1", TenantID: "tenant-1", VehicleID: "veh-1",
				Title: "Brake pad replacement", Assignee: "Ramesh", Vendor: "City Garage",
				Status: maintenancedomain.WorkOrderAssigned, CreatedAt: now,
			},
			"User": user,
		}},
		{"maintenance_work_order_form", "maintenance_work_order_form.html", map[string]interface{}{
			"VehicleID": "veh-1",
		}},

		{"loadplan_list", "loadplan_list.html", map[string]interface{}{
			"Plans": []loadplan.Plan{{ID: "lp-1", PlanNumber: "LP-20261221-ABC123", Status: loadplan.StatusDraft,
				TripID: "trip-1", VehicleID: "veh-1", UtilizationPct: 42.5, PayloadWeightKG: 1200, CreatedAt: now}},
			"Trips": []loadplan.TripOption{{ID: "trip-1", TripNumber: "TRIP-001", Status: "draft", VehicleID: "veh-1"}},
		}},
		{"loadplan_view", "loadplan_view.html", map[string]interface{}{
			"Plan": &loadplan.Plan{ID: "lp-1", PlanNumber: "LP-20261221-ABC123", Status: loadplan.StatusDraft,
				BayCode: "BAY-1", BayLengthMM: ptrFloat(6000), BayWidthMM: ptrFloat(2400), BayHeightMM: ptrFloat(2600),
				MaxPayloadKG: ptrFloat(5000), TripID: "trip-1", VehicleID: "veh-1"},
			"Items": []loadPlanItemView{{
				Item: loadplan.Item{ID: "it-1", HandlingUnitCode: "HU-1", SourceType: loadplan.SourceManual,
					LengthMM: 1000, WidthMM: 800, HeightMM: 600, WeightKG: 100},
				Style: "left:0%;top:0%;width:10%;height:10%;", Label: "HU-1",
			}},
			"Util": loadPlanUtilView{VolumeM3: 1, WeightKG: 100, VolumePct: 10, WeightPct: 5,
				RawPct: 10, VolumeBar: 10, WeightBar: 5},
			"Groups": []loadplan.SequenceGroup{{StopSequence: 2, StopName: "Drop A", StopType: "drop",
				Items: []loadplan.Item{{ID: "it-1", HandlingUnitCode: "HU-1", UnloadSequence: 2001}}}},
			"NextStatuses": loadplan.NextStatuses(loadplan.StatusDraft),
			"HasBay":       true,
			"BayLabel":     "6000 × 2400 mm",
			"OptimizerVehicles": []loadplan.VehicleOption{{ID: "veh-1", BayCode: "MH12-AB-1234",
				BayLengthMM: 6000, BayWidthMM: 2400, BayHeightMM: 2600, MaxPayloadKG: 5000}},
			"SelectedItemIDs":    map[string]bool{"it-1": true},
			"SelectedVehicleIDs": map[string]bool{"veh-1": true},
			"Optimize": &loadplan.OptimizeResult{
				Algorithm: "deterministic best-fit greedy + bounded backtracking",
				Vehicles: []loadplan.VehicleSuggestion{{VehicleID: "veh-1", BayCode: "MH12-AB-1234",
					Items: []loadplan.SuggestedItem{{Reference: "it-1", HandlingUnitCode: "HU-1",
						LengthMM: 1000, WidthMM: 800, HeightMM: 600, WeightKG: 100,
						PositionXMM: 0, PositionYMM: 0, PositionZMM: 0, RotationDeg: 0, StackLevel: 0}},
					WeightKG: 100, VolumeM3: 0.48, VolumePct: 10, WeightPct: 2, FillPct: 10,
					EmptyVolumeM3: 36.96}},
				Unassigned:    []loadplan.UnassignedCandidate{{Reference: "it-2", Reason: "no free space left"}},
				TotalVolumeM3: 0.48, TotalWeightKG: 100, VehiclesUsed: 1, VolumeFillPct: 10, WeightFillPct: 2,
			},
		}},

		// ---- Dashboard row partials (also served by GET /dashboard/tables) ----
		{"dash_overdue_rows", "dash_overdue_rows.html", map[string]interface{}{
			"Stats": service.DashboardData{OverdueTrips: []repository.TripWithJoins{dashSampleTrip}},
		}},
		{"dash_idle_rows", "dash_idle_rows.html", map[string]interface{}{
			"Stats": service.DashboardData{IdleVehicles: []domain.Vehicle{{
				RegistrationNumber: "KA-01-HH-1234", VehicleType: "truck", UpdatedAt: now,
			}}},
		}},
		{"dash_pending_rows", "dash_pending_rows.html", map[string]interface{}{
			"Stats": service.DashboardData{PendingInvoices: []repository.InvoiceWithJoins{dashSampleInvoice}},
		}},
		{"dash_upcoming_cards", "dash_upcoming_cards.html", map[string]interface{}{
			"Stats": service.DashboardData{UpcomingTrips: []repository.TripWithJoins{dashSampleTrip}},
		}},
		{"dash_upcoming_rows", "dash_upcoming_rows.html", map[string]interface{}{
			"Stats": service.DashboardData{UpcomingTrips: []repository.TripWithJoins{dashSampleTrip}},
		}},
		{"dash_booking_rows", "dash_booking_rows.html", map[string]interface{}{
			"Stats": service.DashboardData{RecentBookings: []repository.BookingWithJoins{{
				Booking:      domainbooking.Booking{BookingNumber: "BK-001", PickupDate: now, Price: 1000.00},
				CustomerName: "ACME Corp",
			}}},
		}},
		{"dash_payment_rows", "dash_payment_rows.html", map[string]interface{}{
			"Stats": service.DashboardData{RecentPayments: []repository.PaymentWithInvoice{{
				Payment:       domainpayment.Payment{Amount: 500.00, Method: domainpayment.PaymentMethodCash, PaymentDate: now},
				InvoiceNumber: "INV-001",
			}}},
		}},
		{"dash_activity_items", "dash_activity_items.html", map[string]interface{}{
			"Stats": service.DashboardData{RecentActivity: []repository.AuditLogWithUser{{
				AuditLog: domaindaudit.AuditLog{Action: "created trip TRIP-001", TableName: "trips", CreatedAt: now},
				UserName: sPtr("Admin User"),
			}}},
		}},

		// ---- Geofences ----
		{"geofence_list", "geofence_list.html", map[string]interface{}{
			"Zones":        []geofencedomain.Geofence{sampleZone},
			"User":         user,
			"FlashError":   "",
			"FlashSuccess": "",
		}},
		{"geofence_row", "geofence_row.html", map[string]interface{}{
			"Zones": []geofencedomain.Geofence{sampleZone},
			"User":  user,
		}},
		{"geofence_edit", "geofence_edit.html", map[string]interface{}{
			"Zone":        &sampleZone,
			"PolygonJSON": "",
			"FlashError":  "",
		}},

		// ---- Shares and tracking ----
		{"shares_list", "shares_list.html", map[string]interface{}{
			"Shares": []ShareLinkItem{{
				ID: "s-1", TripID: "trip-1", TripNumber: "TRP-001", HasPIN: true,
				CreatorName: "Admin", CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour),
				ViewCount: 3, Status: "active",
			}},
		}},
		{"share_pin_form", "share_pin_form.html", map[string]interface{}{
			"Token": "tok-1", "TripNumber": "TRP-001", "IsLocked": false,
			"LockSeconds": 0, "Error": "", "Version": AppVersion,
		}},
		{"share_public", "share_public.html", map[string]interface{}{
			"Token": "tok-1", "TripNumber": "TRP-001", "TripStatus": "in_transit",
			"DataEndpoint": "/share/tok-1/data", "MapConfig": mapConfig, "Version": AppVersion,
		}},

		// ---- Coaching delivery ----
		{"coaching_assignments", "coaching_assignments.html", map[string]interface{}{
			"Assignments": []coaching.AssignmentView{{
				Assignment: coaching.Assignment{
					ID: "a-1", TenantID: "tenant-A", DriverID: "d-1", ModuleID: "m-1",
					Source: "MANUAL", ContentHash: "hash", Status: "ASSIGNED",
					CreatedAt: now, UpdatedAt: now,
				},
				DriverName: "Ravi Kumar", DriverPhone: "+919800000011",
				ModuleTitle: "Safe driving", ModuleCode: "SAFE-1",
			}},
			"Drivers": []coaching.Driver{{
				ID: "d-1", TenantID: "tenant-A", Code: "DRV-1", Name: "Ravi Kumar",
				Phone: "+919800000011", PreferredLocale: "en", CoachingOptIn: true,
			}},
			"Modules": []coaching.Module{{
				ID: "m-1", TenantID: "tenant-A", Code: "SAFE-1", Title: "Safe driving",
				Status: "PUBLISHED", QuizPassPercent: 80,
			}},
			"Status": "ASSIGNED", "User": user,
		}},
		{"coaching_assignment_detail", "coaching_assignment_detail.html", map[string]interface{}{
			"Assignment": &coaching.AssignmentView{
				Assignment: coaching.Assignment{
					ID: "a-1", TenantID: "tenant-A", DriverID: "d-1", ModuleID: "m-1",
					ContentJSON: `{"module_id":"m-1","title":"Safe driving","quiz_pass_percent":80,"steps":[{"type":"policy","title":"Policy","body":"Keep distance."}]}`,
					ContentHash: "hash", Status: "ASSIGNED", CreatedAt: now, UpdatedAt: now,
				},
				DriverName: "Ravi Kumar", DriverPhone: "+919800000011",
				ModuleTitle: "Safe driving", ModuleCode: "SAFE-1",
			},
			"Invitations": []coaching.Invitation{{
				ID: "i-1", TenantID: "tenant-A", AssignmentID: "a-1", DriverID: "d-1",
				Channel: "WHATSAPP", ExpiresAt: now.Add(24 * time.Hour), DeliveryStatus: "SENT",
				SentAt: &now, CreatedAt: now,
			}},
			"Snapshot": &coaching.Snapshot{
				ModuleID: "m-1", Title: "Safe driving", Locale: "en", QuizPassPercent: 80,
				Steps: []coaching.ContentStep{{Type: "policy", Title: "Policy", Body: "Keep distance."}},
			},
			"Progress": coaching.Progress{AssignmentID: "a-1", Status: "ASSIGNED", LastActivityAt: now},
			"User":     user,
		}},
		{"coaching_library", "coaching_library.html", map[string]interface{}{
			"Modules": []coaching.Module{{
				ID: "m-1", TenantID: "tenant-A", Code: "SAFE-1", Title: "Safe driving",
				Description: "desc", Category: "SAFETY", Source: "LIBRARY", DefaultLocale: "en",
				DurationSeconds: 120, QuizPassPercent: 80, Status: "PUBLISHED",
			}},
			"Status": "", "Category": "", "Source": "", "Search": "", "Count": 1,
			"Statuses": coaching.ModuleStatuses(), "Categories": coaching.ModuleCategories(),
			"Sources": coaching.ModuleSources(), "User": user,
		}},
		{"coaching_module_editor", "coaching_module_editor.html", map[string]interface{}{
			"Module": &coaching.Module{
				ID: "m-1", TenantID: "tenant-A", Code: "SAFE-1", Title: "Safe driving",
				Description: "desc", Category: "SAFETY", Source: "CUSTOM", DefaultLocale: "en",
				DurationSeconds: 120, QuizPassPercent: 80, Status: "DRAFT",
			},
			"Steps": []coaching.ContentStep{
				{Type: "policy", Title: "Policy", Body: "Keep distance."},
				{Type: "quiz", Title: "Check", Question: "Safe gap?", Options: []string{"One", "Three"}, CorrectIndex: 1},
			},
			"Localizations": []coaching.Localization{{ModuleID: "m-1", Locale: "hi", Title: "सुरक्षित", ContentJSON: "[]"}},
			"RiskEvents":    []coaching.ModuleRiskEvent{{ID: "re-1", TenantID: "tenant-A", ModuleID: "m-1", EventSource: "VIDEO", EventType: "DROWSINESS"}},
			"Assets":        []coaching.ModuleAsset{{ID: "as-1", TenantID: "tenant-A", ModuleID: "m-1", AssetType: "VIDEO", StorageKey: "coaching/m-1/clip.mp4", Locale: "en"}},
			"Categories":    coaching.ModuleCategories(), "Statuses": coaching.ModuleStatuses(),
			"AssetTypes": coaching.AssetTypes(), "RiskEventSources": coaching.RiskEventSources(),
			"RiskEventTypes": coaching.RiskEventTypes(), "FormError": "", "User": user,
		}},
		{"coaching_module_localizations", "coaching_module_localizations.html", map[string]interface{}{
			"Module": &coaching.Module{
				ID: "m-1", TenantID: "tenant-A", Code: "SAFE-1", Title: "Safe driving", DefaultLocale: "en",
			},
			"Localizations": []coaching.Localization{
				{ModuleID: "m-1", Locale: "en", Title: "Safe driving", ContentJSON: "[]"},
				{ModuleID: "m-1", Locale: "hi", Title: "सुरक्षित ड्राइविंग", ContentJSON: `[{"type":"policy","title":"नीति","body":"दूरी"}]`},
			},
			"Editing":    &coaching.Localization{ModuleID: "m-1", Locale: "hi", Title: "सुरक्षित ड्राइविंग", ContentJSON: "[]"},
			"EditLocale": "hi", "User": user,
		}},
		{"coaching_public", "coaching_public.html", newCoachingPublicPage("tok-1", &coaching.Landing{
			Token: "tok-1",
			Invitation: &coaching.Invitation{
				ID: "i-1", Channel: "WHATSAPP", ExpiresAt: now.Add(24 * time.Hour), DeliveryStatus: "SENT",
			},
			Assignment: &coaching.AssignmentView{
				Assignment: coaching.Assignment{
					ID: "a-1", TenantID: "tenant-A", DriverID: "d-1", ModuleID: "m-1",
					Status: "IN_PROGRESS", CreatedAt: now, UpdatedAt: now,
				},
				DriverName: "Ravi Kumar", ModuleTitle: "Safe driving", ModuleCode: "SAFE-1",
			},
			Driver: &coaching.Driver{ID: "d-1", Name: "Ravi Kumar", PreferredLocale: "en", CoachingOptIn: true},
			Snapshot: &coaching.Snapshot{
				ModuleID: "m-1", Title: "Safe driving", Description: "Short safety module",
				Locale: "en", DurationSeconds: 120, QuizPassPercent: 80,
				Steps: []coaching.ContentStep{
					{Type: "video", Title: "Watch", Body: "Hazard clip", MediaURL: "https://cdn.example/v.mp4"},
					{Type: "policy", Title: "Policy", Body: "Keep distance."},
					{Type: "quiz", Title: "Check", Question: "Safe gap?", Options: []string{"One second", "Three seconds"}, CorrectIndex: 1},
				},
			},
			Progress: coaching.Progress{AssignmentID: "a-1", Status: "IN_PROGRESS", Viewed: true, Started: true, LastActivityAt: now},
		})},
		{"tracking", "tracking.html", map[string]interface{}{
			"MapAssets":    true,
			"MapConfig":    mapConfig,
			"LiveEndpoint": "/api/v1/telemetry/live",
		}},
		{"sim_tracking", "sim_tracking.html", map[string]interface{}{
			"Devices": []simtracking.Device{{
				ID: "sd-1", Kind: simtracking.KindSIM, MSISDN: sPtr("+919800000001"),
				Carrier: "Airtel", VehicleID: sPtr("v-1"), Status: simtracking.StatusActive,
				CreatedAt: now, UpdatedAt: now,
			}},
			"Latest": []simtracking.MapPosition{{
				VehicleID: "v-1", VehicleNumber: "KA01AB1234",
				Source: simtracking.SourceCellTower, Latitude: 12.97, Longitude: 77.59,
				AccuracyM: 850, LowAccuracy: true, ObservedAt: now, AgeSeconds: 60,
			}},
			"Stale": []simtracking.MapPosition{{
				VehicleID: "v-1", VehicleNumber: "KA01AB1234",
				Source: simtracking.SourceCellTower, ObservedAt: now.Add(-time.Hour),
				AgeSeconds: 3600, Stale: true,
			}},
			"Vehicles": []simtracking.BindOption{{ID: "v-1", Label: "KA01AB1234"}},
			"Drivers":  []simtracking.BindOption{},
			"User":     user,
		}},
		{"trip_playback", "trip_playback.html", map[string]interface{}{
			"Trip": tripapp.TripResponseDTO{
				ID: "trip-1", TripNumber: "TRP-001", RouteSource: "Mumbai",
				RouteDestination: "Pune", DepartureTime: now, Status: "in_transit",
				VehicleRegistrationNumber: "MH12AB1234", DriverDisplayID: "DRV-1",
			},
			"MapConfig": mapConfig,
			"PlaybackConfig": map[string]interface{}{
				"TripID": "trip-1", "VehicleID": "veh-1", "HistoryAPI": "/api/v1/telemetry/history",
			},
		}},

		// ---- Settings and profile ----
		{"settings", "settings.html", map[string]interface{}{
			"Settings": domain.CompanySettings{
				CompanyName: "Avandab", Currency: "INR", Timezone: "Asia/Kolkata",
				GSTEnabled: true, GSTRate: 18, BookingPrefix: "BK", TripPrefix: "TRP",
				InvoicePrefix: "INV", GSTNumber: sPtr("27AAACP0000M1Z9"),
			},
			"User": user,
		}},
		{"company_onboard", "company_onboard.html", map[string]interface{}{
			"Settings": domain.CompanySettings{CompanyName: "Avandab"},
			"User":     user,
		}},
		{"profile_page", "profile_page.html", map[string]interface{}{
			"User": user,
			"UserDetail": domain.User{
				ID: "u-1", Name: "Admin User", Email: "admin@example.com",
				Role: domain.Role{Name: domain.RoleAdmin}, Status: domain.UserStatusActive,
				LastLoginAt: &now, CreatedAt: now, UpdatedAt: now,
			},
			"Roles": []domain.Role{{Name: domain.RoleAdmin}},
		}},

		// ---- Reports ----
		{"reports_index", "reports_index.html", map[string]interface{}{}},
		{"report_revenue", "report_revenue.html", map[string]interface{}{
			"MonthlyRevenue": []map[string]interface{}{{"Month": "2026-07", "Total": 150000.0}},
			"TotalRevenue":   150000.0,
			"Total":          1,
			"QueryString":    "",
			"ShowPDFExport":  true,
			"User":           user,
		}},

		// ---- FASTag ----
		{"fastag_index", "fastag_index.html", map[string]interface{}{
			"Tags": []fastag.TagRecord{{
				ID: "t-1", TagID: "FASTAG-001", VehicleNumber: "MH12AB1234",
				Issuer: "ICICI", TagClass: "truck", Balance: 1200, Status: "active",
				LastSync: now, LastSyncStr: "2026-08-20 10:00",
			}},
			"Transactions": []fastag.TransactionRecord{{
				ID: "tx-1", TagID: "FASTAG-001", VehicleNumber: "MH12AB1234",
				TripID: sPtr("trip-1"), PlazaID: "P-1", PlazaName: "Vashi Toll",
				Amount: 450, TxnTimestamp: now, TxnTimeStr: "2026-08-20 09:00", Reconciled: true,
			}},
			"TotalTags":        1,
			"TotalBalance":     1200.0,
			"PendingReconcile": 0,
			"User":             user,
		}},
		{"fastag_transactions", "fastag_transactions.html", []fastag.TransactionRecord{{
			ID: "tx-1", TagID: "FASTAG-001", VehicleNumber: "MH12AB1234",
			TripID: sPtr("trip-1"), PlazaID: "P-1", PlazaName: "Vashi Toll",
			Amount: 450, TxnTimestamp: now, TxnTimeStr: "2026-08-20 09:00", Reconciled: false,
		}}},

		// ---- E-POD / documents / onboarding ----
		{"epod_success", "epod_success.html", map[string]interface{}{
			"TripNumber": "TRP-001",
		}},
		{"documents_upload", "documents_upload.html", map[string]interface{}{}},
		{"user_onboarding", "user_onboarding.html", map[string]interface{}{
			"User":       user,
			"UserDetail": domain.User{Name: "Admin User"},
			"FlashError": "",
		}},

		// ---- Static / public pages ----
		{"home", "home.html", map[string]interface{}{"Version": AppVersion}},
		{"privacy", "privacy.html", map[string]interface{}{"Version": AppVersion}},
		{"terms", "terms.html", map[string]interface{}{"Version": AppVersion}},
		{"refunds", "refunds.html", map[string]interface{}{"Version": AppVersion}},
		{"consumer_compliance", "consumer_compliance.html", map[string]interface{}{"Version": AppVersion}},
		{"faq", "faq.html", map[string]interface{}{"Version": AppVersion}},
		{"pricing", "pricing.html", map[string]interface{}{"Version": AppVersion, "Title": "Pricing & SLA"}},
		{"status", "status.html", map[string]interface{}{
			"Version": AppVersion, "Title": "System Status & SLA", "OverallStatus": "Operational",
			"UptimePercentage": 99.98, "SLATarget": "99.9%", "RPO": "< 1 Hour", "RTO": "< 30 Minutes",
			"P95LatencyMs": int64(12), "LastUpdated": "12:00:00 UTC",
			"Subsystems": []SubsystemStatus{
				{Name: "API", Category: "Edge", Status: "operational", Availability: "99.99%", Description: "API Gateway"},
			},
			"HistoricalDays": []int{1, 2, 3},
		}},
		{"feature", "feature.html", map[string]interface{}{
			"Feature": feature, "RelatedFeatures": []FeatureContent{}, "Version": AppVersion,
		}},
		{"contact", "contact.html", map[string]interface{}{
			"User": user, "Ticket": nil, "SearchErr": "", "SearchQuery": "",
			"SearchEmail": "", "SubmittedNum": "", "SubmittedEmail": "",
		}},
		{"error", "error.html", map[string]interface{}{
			"StatusCode": 500, "Title": "Test Error", "Message": "boom",
		}},

		// ---- Alerts / agent / compliance ----
		{"alerts_list", "alerts_list.html", map[string]interface{}{
			"Alerts": []alertsdomain.Alert{{
				ID: "a-1", Source: "fuel_engine", AlertType: "fuel_fraud", Severity: "high",
				Status: "open", Title: "Fuel variance", Message: "Claim exceeds tolerance",
				Occurrences: 3, LastSeenAt: now, FirstSeenAt: now,
			}},
			"CurrentStatus": "",
			"User":          user,
		}},
		{"agent_actions", "agent_actions.html", map[string]interface{}{
			"Actions": []rl.Action{{
				ID: "act-1", EpisodeID: "ep-1", ToolName: "create_booking",
				ArgsJSON: `{"customer_id":"c-1"}`, Summary: "Create booking for ACME",
				Status: "pending", RequestedBy: "agent", CreatedAt: now.Format(time.RFC3339),
			}},
			"User": user,
		}},
		{"assistant", "assistant.html", map[string]interface{}{
			"User": user,
		}},
		{"compliance_dashboard", "compliance_dashboard.html", map[string]interface{}{
			"Data": ComplianceDashboardData{
				Drivers:          ComplianceEntityMetrics{Total: 10, Blocked: 1, ExpiringSoon: 2},
				Vehicles:         ComplianceEntityMetrics{Total: 5, Blocked: 0, ExpiringSoon: 1},
				BlockedDrivers:   []BlockedEntity{{ID: "drv-1", Reason: "license_expired"}},
				BlockedVehicles:  []BlockedEntity{{ID: "veh-1", Reason: "insurance_expired"}},
				DocumentsPending: 3,
			},
			"User": user,
		}},

		// ---- View pages ----
		{"customer_view", "customer_view.html", map[string]interface{}{
			"Customer": domain.Customer{
				ID: "c-1", Name: "ACME Corp", Phone: "9999999999",
				Company: sPtr("ACME Ltd"), Email: sPtr("acme@example.com"),
				GST: sPtr("27AAACP0000M1Z9"), Address: sPtr("Mumbai"),
				Status: "active", CreatedAt: now, UpdatedAt: now,
			},
		}},
		{"customer_statement", "customer_statement.html", map[string]interface{}{
			"Customer": domain.Customer{
				ID: "c-1", Name: "ACME Corp", Phone: "9999999999",
				Company: sPtr("ACME Ltd"), Email: sPtr("acme@example.com"),
				GST: sPtr("27AAACP0000M1Z9"), Address: sPtr("Mumbai"),
				Status: "active", CreatedAt: now, UpdatedAt: now,
			},
			"Statement": &CustomerStatementData{
				Customer: domain.Customer{
					ID: "c-1", Name: "ACME Corp", Phone: "9999999999",
					Company: sPtr("ACME Ltd"), Email: sPtr("acme@example.com"),
					GST: sPtr("27AAACP0000M1Z9"), Address: sPtr("Mumbai"),
					Status: "active", CreatedAt: now, UpdatedAt: now,
				},
				StatementDate:       now,
				TotalInvoiced:       50000,
				TotalPaid:           20000,
				OutstandingInvoices: 30000,
				TotalUnbilledAmount: 15000,
				NetBalanceDue:       45000,
				Aging: CreditAgingSummary{
					CurrentOr15:      10000,
					Days16To30:       10000,
					Days31To60:       10000,
					Days60Plus:       0,
					TotalOverdue:     20000,
					TotalOutstanding: 30000,
				},
				UnbilledTrips: []UnbilledTripDTO{
					{
						ID:               "trp-1",
						TripNumber:       "TRP-001",
						BookingNumber:    "BK-001",
						RouteSource:      "Mumbai",
						RouteDestination: "Pune",
						Freight:          10000,
						Tolls:            500,
						Detention:        0,
						Total:            10500,
						DepartureTime:    now,
					},
				},
				Invoices: []StatementInvoiceRow{
					{
						ID:            "inv-1",
						InvoiceNumber: "INV-001",
						CreatedAt:     now,
						Subtotal:      20000,
						Tax:           3600,
						Total:         23600,
						PaidAmount:    10000,
						Balance:       13600,
						PaymentStatus: "partially_paid",
						Status:        "outstanding",
					},
				},
				Transactions: []StatementTransaction{
					{
						Date:        now,
						Type:        "Invoice",
						Reference:   "INV-001",
						Description: "Tax Invoice #INV-001",
						Debit:       23600,
						Credit:      0,
						Balance:     23600,
					},
				},
				WhatsAppShareURL: "https://wa.me/919876543210",
			},
		}},
		{"vehicle_view", "vehicle_view.html", map[string]interface{}{
			"Vehicle":                   sampleVehicleDTO,
			"MaintenanceDue":            "",
			"MaintenanceOverrideBy":     "",
			"MaintenanceOverrideReason": "",
			"IsMaintenanceDue":          false,
			"IsMaintenanceOverridden":   false,
			"User":                      user,
		}},

		// ---- Edit forms ----
		{"booking_edit", "booking_edit.html", map[string]interface{}{
			"Booking": bookingapp.BookingResponseDTO{
				ID: "b-1", BookingNumber: "BK-001", CustomerID: "c-1",
				RouteID: "r-1", PickupDate: now, VehicleType: "truck",
				Passengers: 1, Price: 10000, Notes: "", Status: "draft",
			},
			"Customers": []domain.Customer{{ID: "c-1", Name: "ACME Corp", Phone: "9999999999"}},
			"Routes":    []domain.Route{{ID: "r-1", Source: "Mumbai", Destination: "Pune"}},
		}},
		{"customer_edit", "customer_edit.html", map[string]interface{}{
			"Customer": domain.Customer{ID: "c-1", Name: "ACME Corp", Phone: "9999999999"},
		}},
		{"driver_edit", "driver_edit.html", map[string]interface{}{
			"Driver": driverapp.DriverResponseDTO{
				ID: "drv-1", FirstName: "John", LastName: "Doe", Phone: "555-1234",
				LicenseNumber: "LIC-001", LicenseExpiry: now, ExperienceYears: 5,
				Status: "available", CreatedAt: now, UpdatedAt: now,
			},
		}},
		{"vehicle_edit", "vehicle_edit.html", map[string]interface{}{
			"Vehicle":                   sampleVehicleDTO,
			"MaintenanceDue":            "",
			"MaintenanceOverrideBy":     "",
			"MaintenanceOverrideReason": "",
			"IsMaintenanceDue":          false,
			"IsMaintenanceOverridden":   false,
		}},
		{"trip_edit", "trip_edit.html", map[string]interface{}{
			"Trip": tripapp.TripResponseDTO{
				ID: "trip-1", TripNumber: "TRP-001", RouteSource: "Mumbai",
				RouteDestination: "Pune", DepartureTime: now, Status: "scheduled",
			},
			"Drivers":           []driverapp.DriverResponseDTO{{ID: "drv-1", FirstName: "John", LastName: "Doe"}},
			"Vehicles":          []vehicleapp.VehicleResponseDTO{sampleVehicleDTO},
			"Routes":            []domain.Route{{ID: "r-1", Source: "Mumbai", Destination: "Pune"}},
			"SelectedBookingID": "",
			"SelectedDriverID":  "",
			"SelectedVehicleID": "",
		}},
		{"route_edit", "route_edit.html", map[string]interface{}{
			"Route": domain.Route{
				ID: "r-1", Source: "Mumbai", Destination: "Pune",
				Distance: 150, EstimatedHours: 3.5, StandardFare: 4500,
				Direction: "bidirectional", IsActive: true,
			},
		}},
		{"user_edit", "user_edit.html", map[string]interface{}{
			"User":       user,
			"UserDetail": domain.User{ID: "u-1", Name: "Admin", Email: "a@b.com"},
			"Roles":      []domain.Role{{Name: domain.RoleAdmin}},
		}},
		{"payment_edit", "payment_edit.html", map[string]interface{}{
			"Invoice":       invoiceapp.InvoiceResponseDTO{ID: "inv-1", InvoiceNumber: "INV-001", Total: 1180},
			"Balance":       180.0,
			"Now":           now,
			"InvoiceID":     "inv-1",
			"InvoiceNumber": "INV-001",
		}},
		{"epod_receipt", "epod_receipt.html", EPODReceiptView{
			TripID:            "trip-1",
			TripNumber:        "TRIP-001",
			Status:            "delivered",
			CompanyName:       "FlyFleet Logistics",
			VehicleReg:        "KA-01-EQ-5555",
			DriverName:        "Rajesh Kumar",
			DriverPhone:       "+91 9876543210",
			DepartureTime:     "01 Sep 2026, 08:00",
			DeliveredAt:       "01 Sep 2026, 14:30 UTC",
			StopSequence:      1,
			StopType:          "drop",
			LocationName:      "Bengaluru Terminal",
			Address:           "Hosur Road, Bengaluru",
			ConsigneeName:     "Amit Patel",
			ConsigneePhone:    "+91 9123456780",
			ConsigneeEmail:    "amit@example.com",
			OTPRequired:       true,
			OTPVerified:       true,
			OTPVerifiedAt:     "01 Sep 2026, 14:25 UTC",
			PODRequired:       true,
			PODVerified:       true,
			PODURL:            "/uploads/pod/photo.jpg",
			SignatureURL:      "/uploads/pod/sig.png",
			Notes:             "Delivered in good condition",
			VerificationHash:  "A1B2C3D4E5F6",
			CertificateNumber: "EPOD-TRIP-001",
			GeneratedAt:       "01 Sep 2026, 15:00 UTC",
			Stops: []EPODReceiptStopView{
				{
					ID:            "s-1",
					StopSequence:  1,
					StopType:      "drop",
					LocationName:  "Bengaluru Terminal",
					ConsigneeName: "Amit Patel",
					PODVerified:   true,
					IsSelected:    true,
				},
			},
		}},

		// ---- Dispatch planner (D2) ----
		{"dispatch_runs", "dispatch_runs.html", PageData{
			Title: "Dispatch Planner", User: user,
			Extra: map[string]interface{}{"Runs": []dispatchapp.RunSummary{
				{ID: "run-1", Status: "planned", Source: "orders", CreatedAt: now.Format(time.RFC3339),
					KPI: dispatchapp.PlanKPI{TotalKM: 42.5, TotalMin: 90, TotalCost: 132.5, VehiclesUsed: 2}},
			}},
		}},
		{"dispatch_run_new", "dispatch_run_new.html", PageData{
			Title: "New Planner Run", User: user, Extra: map[string]interface{}{},
		}},
		{"dispatch_run_detail", "dispatch_run_detail.html", PageData{
			Title: "Planner Run run-1", User: user,
			Extra: map[string]interface{}{"Run": dispatchapp.RunDetail{
				ID: "run-1", Status: "planned", Source: "orders",
				KPI:   dispatchapp.PlanKPI{TotalKM: 42.5, TotalMin: 90, TotalCost: 132.5, VehiclesUsed: 2, UnassignedCount: 1},
				Stops: []dispatchapp.StopView{{ID: "st-1", Type: "dropoff", Address: "Andheri", Lat: 19.1, Lng: 72.8, Status: "unassigned", Seq: 1}},
				Routes: []dispatchapp.RouteView{{ID: "pr-1", VehicleID: "veh-1", Seq: 1, Stops: []dispatchapp.StopView{
					{ID: "st-2", Type: "pickup", Address: "Depot", Lat: 18.5, Lng: 73.8, Status: "pending", Seq: 1, PlannedETA: &now},
				}}},
			}},
		}},

		// ---- Layouts ----
		{"layout", "layout.html", map[string]interface{}{
			"Title": "Test", "Content": template.HTML("<p>content</p>"),
			"User": user, "Query": "", "Notifications": nil, "UnreadCount": 0,
			"HasUnread": false, "FlashError": "", "FlashSuccess": "",
			"Version": AppVersion, "PWAEnabled": false,
			"Extra": map[string]interface{}{},
		}},
		{"auth_layout", "auth_layout.html", map[string]interface{}{
			"Title": "Test", "Content": template.HTML("<p>content</p>"),
			"User": user, "FlashError": "", "FlashSuccess": "", "Version": AppVersion,
		}},

		// ---- Partials ----
		{"partial_alert", "alert.html", map[string]interface{}{"Tone": "error", "Title": "Oops", "Message": "boom"}},
		{"partial_badge", "badge.html", map[string]interface{}{"Label": "New", "Tone": "info"}},
		{"partial_btn", "btn.html", map[string]interface{}{"Label": "Save", "Type": "submit", "Icon": "save", "Href": "/", "Variant": "primary", "Size": "md", "Class": ""}},
		{"partial_cookie_consent", "cookie-consent", map[string]interface{}{}},
		{"partial_empty_state", "empty_state.html", map[string]interface{}{"Icon": "inbox", "Title": "Nothing here", "Message": "", "ActionHref": "", "ActionLabel": ""}},
		{"partial_ewaybill_card", "ewaybill_card.html", map[string]interface{}{"User": user, "Trip": map[string]string{"ID": "trip-1"}, "TripID": "trip-1", "EWayBill": nil}},
		{"partial_ewaybill_row", "ewaybill_row.html", map[string]interface{}{"EwbNumber": "EWB-1", "TripID": "trip-1", "TripNumber": "TRP-001"}},
		{"partial_field", "field.html", map[string]interface{}{"Label": "Name", "Required": "true", "Type": "text", "Name": "name", "Value": "x"}},
		{"partial_footer", "footer.html", map[string]interface{}{}},
		{"partial_irn_qr", "irn_qr.html", map[string]interface{}{"Invoice": invoiceapp.InvoiceResponseDTO{IRN: "irn", IRNAckNo: "ack", IRNAckDate: "2026-08-20", SignedQR: "data:image/png;base64,x"}}},
		{"partial_page_header", "page_header.html", map[string]interface{}{"Title": "Page", "Subtitle": "sub", "ActionHref": "/", "ActionIcon": "add"}},
		{"partial_customer_brand", "customer_brand.html", map[string]interface{}{"BrandName": "Acme Freight", "BrandLogo": "/uploads/acme-logo.png"}},
		{"partial_note_form", "note_form.html", map[string]interface{}{"Action": "/invoices/inv-1/credit-note", "Label": "Issue Credit Note", "Icon": "cancel"}},
		{"partial_timezone_options", "timezone_options.html", "Asia/Tokyo"},
		{"partial_filter_bar", "filter_bar.html", map[string]interface{}{
			"Action": "/trips", "Query": "x", "StatusFilter": "draft", "Label": "Filters:",
			"Chips": []map[string]interface{}{
				{"Label": "All", "Value": ""},
				{"Label": "Draft", "Value": "draft"},
			},
			"ShowDates": true, "DateFrom": "2026-08-01", "DateTo": "2026-08-31",
			"ShowSearch": true, "SearchPlaceholder": "Search…",
			"Primary": map[string]interface{}{"Variant": "primary", "Size": "sm", "Href": "/trips/new", "Icon": "add", "Label": "New Trip"},
			"Hidden":  []map[string]interface{}{{"Name": "driver", "Value": "drv-1"}},
		}},
		{"partial_pagination", "pagination.html", map[string]interface{}{"Pagination": PaginationData{Page: 1, PerPage: 20, Total: 5, TotalPages: 1, HasPrev: false, HasNext: false, BasePath: "/items"}}},
		{"partial_public_header", "public_header.html", map[string]interface{}{}},
		{"partial_seo_head", "seo_head.html", map[string]interface{}{
			"Title": "Test", "SEODescription": "Test description", "CanonicalPath": "/test",
			"NoIndex": false, "OGImage": "", "OGType": "website", "Version": AppVersion,
		}},
		{"partial_stat_card", "stat_card.html", map[string]interface{}{"Label": "Trips", "Value": "12", "Accent": "success", "Icon": "route"}},
		{"partial_status_dot", "status_dot.html", map[string]interface{}{"Tone": "success", "Label": "Active"}},
		{"partial_tax_split", "tax_split.html", map[string]interface{}{"TaxableTotal": 1000.0, "IsIntraState": true, "Cgst": 90.0, "Sgst": 90.0, "Igst": 0.0, "Total": 1180.0}},
		{"partial_theme_head", "theme_head.html", map[string]interface{}{}},

		// Shared layout blocks defined by page templates
		// ---- Phase-12 pages ----
		{"founder_dashboard", "founder_dashboard.html", map[string]interface{}{
			"UnacknowledgedSignals": 2,
			"ActiveExperiments":     3,
			"OpenOpsAlerts":         1,
			"LatestPNL": map[string]interface{}{
				"SnapshotDate": "2026-08-19", "Revenue": 120000.0, "Expenses": 95000.0,
				"NetProfit": 25000.0, "TripCount": 42,
			},
			"RecentSignals": []map[string]interface{}{{
				"ID": "sig-1", "SignalType": "fuel_spend", "SignalValue": 123.45,
				"ThresholdValue": 100.0, "Direction": "above",
			}},
			"User": user,
		}},
		{"pnl_dashboard", "pnl_dashboard.html", map[string]interface{}{
			"Snapshots": []map[string]interface{}{{
				"SnapshotDate": "2026-08-19", "Revenue": 120000.0, "Expenses": 95000.0,
				"DriverPayouts": 30000.0, "FuelCosts": 20000.0, "NetProfit": 25000.0, "TripCount": 42,
			}},
			"From": "2026-07-20", "To": "2026-08-20", "User": user,
			"Summary": pnl.DimensionPnL{Revenue: 120000, DirectCost: 95000, Margin: 25000, TripCount: 42},
			"Tab":     "route", "RouteRollups": []pnl.DimensionPnL{}, "VehicleRollups": []pnl.DimensionPnL{},
		}},
		{"ops_alerts_list", "ops_alerts_list.html", map[string]interface{}{
			"Alerts": []map[string]interface{}{{
				"ID": "a-1", "AlertType": "fuel_variance", "Severity": "high",
				"Title": "Fuel variance detected", "Status": "open", "CreatedAt": now,
			}},
			"User": user,
		}},
		{"errors", "errors.html", map[string]interface{}{
			"Errors": []opserrors.ErrorReport{{
				ID: "err-1", Fingerprint: "fp1234567890abcdef", Timestamp: now, RequestID: "req-abc",
				URL: "/api/v1/bookings", Method: "POST", StatusCode: 500,
				Message: "insert failed\nat db.go:1", Severity: opserrors.SeverityHigh,
				Occurrences: 3, FirstSeen: now,
			}},
			"Incidents": []opserrors.Incident{{
				ID: "inc-1", ErrorID: "err-1", Status: "OPEN",
				Severity: opserrors.SeverityCritical, Created: now,
			}},
			"Total": 1, "OpenIncidents": 1, "Severity": "", "Fingerprint": "",
			"From": "", "To": "",
			"Pagination": PaginationData{
				Page: 1, PerPage: 20, Total: 40, TotalPages: 2,
				HasPrev: false, HasNext: true, BasePath: "/ops/errors",
			},
			"User": user,
		}},
		{"kpi_grid", "kpi_grid.html", map[string]interface{}{
			"KPIs": []KPI{
				{Label: "Total Bookings", Value: "42", Sub: "12 new this month · ₹3.4 L"},
				{Label: "Pending", Value: "7", Accent: "text-status-warning"},
				{Label: "Confirmed", Value: "11", Accent: "text-status-info"},
				{Label: "Completed", Value: "24", Accent: "text-status-success"},
			},
		}},
		{"features_admin", "features_admin.html", map[string]interface{}{
			"Categories": map[string][]features.SnapshotEntry{
				"Operations": {
					{Feature: features.Feature{Key: "telemetry", Name: "GPS Telemetry & Live Tracking", Category: "Operations", Tier: features.TierAddon, EnvFlag: "TELEMETRY_ENABLED"}, Enabled: true},
					{Feature: features.Feature{Key: "share_links", Name: "Public Trip Share Links", Category: "Operations", Tier: features.TierCore}, Enabled: true},
				},
			},
			"Order": []string{"Operations"},
			"User":  user,
		}},
		{"tenants_list", "tenants_list.html", map[string]interface{}{
			"Tenants": []service.TenantSummary{
				{ID: "acme", Name: "Acme Corp", Slug: "acme", Status: "active", CreatedAt: now, UserCount: 3, PlanID: "GROWTH", SubStatus: "ACTIVE", MonthlyPrice: 4999.0, TripsUsed: 25, TripsMax: 250, QuotaUsagePct: 10.0},
				{ID: "beta", Name: "Beta Ltd", Slug: "beta", Status: "suspended", CreatedAt: now, UserCount: 0, PlanID: "STARTER", SubStatus: "TRIAL", MonthlyPrice: 0.0, TripsUsed: 8, TripsMax: 10, QuotaUsagePct: 80.0, IsNearQuota: true},
			},
			"Total": 2, "Active": int64(1), "Suspended": int64(1), "Trials": int64(1), "Paid": int64(1), "TotalMRR": 4999.0, "PastDue": int64(0), "NearQuotaCount": int64(1), "CommercialAlerts": int64(1),
			"User": user,
		}},
		{"tenants_edit", "tenants_edit.html", map[string]interface{}{
			"Form":          TenantForm{Name: "Acme Corp", Slug: "acme-corp", Email: "admin@acme.test", AdminName: "Ada Admin"},
			"MultiTenantOn": true,
			"FlashError":    "",
			"User":          user,
		}},
		{"search_results", "search_results.html", map[string]interface{}{
			"Query": "MH01",
			"Sections": []SearchSection{{
				Key: "vehicles", Label: "Vehicles", Total: 2,
				Rows: []SearchRow{
					{ID: "v-1", Title: "MH01AB1234", Sub: "Tata Ace", Href: "/vehicles/v-1"},
					{ID: "v-2", Title: "MH01CD5678", Sub: "Eicher Pro", Href: "/vehicles/v-2"},
				},
			}},
			"User": user,
		}},
		{"experiments_list", "experiments_list.html", map[string]interface{}{
			"Experiments": []map[string]interface{}{{
				"ID": "exp-1", "Name": "Booking flow v2", "Status": "running",
				"MetricName": "conversion", "TrafficSplit": 0.5, "CreatedAt": now,
			}},
			"User": user,
		}},
		{"kharcha_row_approved", "kharcha_row_approved.html", service.KharchaExpense{
			ID: "exp-1", DriverName: "John Doe", Amount: 500.0, Category: "fuel",
			Status: "approved", CreatedAt: now,
		}},
		{"kharcha_row_rejected", "kharcha_row_rejected.html", service.KharchaExpense{
			ID: "exp-1", DriverName: "John Doe", Amount: 500.0, Category: "fuel",
			Status: "rejected", CreatedAt: now,
		}},
		{"cookie_consent", "cookie-consent", map[string]interface{}{}},
		{"invoice_pay", "invoice_pay.html", PublicPayData{
			Title: "Pay Invoice INV-2026-001 · Avandab Logistics",
			Invoice: PublicInvoiceView{
				ID:                 "inv-101",
				InvoiceNumber:      "INV-2026-001",
				CustomerName:       "Rajesh Logistics",
				Total:              11800.0,
				Subtotal:           10000.0,
				Tax:                1800.0,
				OutstandingBalance: 11800.0,
				CreatedAt:          "02 Sep 2026",
			},
			Company: PublicCompanyView{
				Name:  "Avandab Logistics Network",
				GSTIN: "27AAACA1234A1Z5",
			},
			LineItems: []PublicInvoiceLineItemView{
				{
					Description:  "Primary Freight Transportation JNPT to Bhosari",
					Quantity:     1,
					UnitPrice:    10000.0,
					TaxableValue: 10000.0,
					Total:        11800.0,
				},
			},
			RazorpayKeyID: "rzp_test_123",
		}},
		{"yard_board", "yard_board.html", map[string]interface{}{
			"Title":      "Yard Board",
			"User":       user,
			"FacilityID": "fac-1",
			"Error":      "",
			"Success":    "",
			"Board": &yard.Board{
				FacilityID: "fac-1",
				Facilities: []yard.Lookup{{ID: "fac-1", Code: "FAC-001", Name: "Central Yard"}},
				Vehicles:   []yard.Lookup{{ID: "veh-1", Code: "MH12AA0001", Name: "V1"}},
				Drivers:    []yard.Lookup{{ID: "drv-1", Code: "D1", Name: "Ravi Kumar"}},
				Visits: []yard.VisitRow{{
					Visit: yard.Visit{
						ID: "visit-1", TenantID: "tenant-1", FacilityID: "fac-1", VehicleID: "veh-1",
						Purpose: "LOADING", Status: "OPEN", EnteredAt: now, CreatedAt: now, UpdatedAt: now,
					},
					VehicleNumber: "MH12AA0001", FacilityName: "Central Yard", SlotCode: "P-01",
				}},
				Slots: []yard.SlotRow{{
					Slot: yard.Slot{
						ID: "slot-1", TenantID: "tenant-1", FacilityID: "fac-1", SlotCode: "P-01",
						SlotType: "PARKING", Status: "AVAILABLE", CreatedAt: now, UpdatedAt: now,
					},
				}},
				Events: []yard.GateEventRow{{
					GateEvent: yard.GateEvent{
						ID: "evt-1", TenantID: "tenant-1", FacilityID: "fac-1",
						EventType: "ENTRY", OccurredAt: now, CreatedAt: now,
					},
					VehicleNumber: "MH12AA0001",
				}},
				WeighTickets: []yard.WeighTicket{{
					ID: "wt-1", TenantID: "tenant-1", TicketNumber: "WT-1",
					GrossWeightKg: 1000, TareWeightKg: 200, NetWeightKg: 800,
					UOM: "KG", WeighedAt: now, CreatedAt: now,
				}},
				Stats: yard.BoardStats{OpenVisits: 1, SlotsAvailable: 1, GateEntriesToday: 1},
			},
		}},
		{"facilities_list", "facilities_list.html", map[string]interface{}{
			"Title": "Facilities",
			"User":  user,
			"Facilities": []facility.Facility{
				{
					ID:           "fac-1",
					TenantID:     "tenant-1",
					FacilityCode: "FAC-001",
					Name:         "Central Warehouse",
					FacilityType: "warehouse",
					Address:      "Plot 42, Sector 18",
					City:         "Gurugram",
					State:        "Haryana",
					Pincode:      "122015",
					Latitude:     fPtr(28.4595),
					Longitude:    fPtr(77.0266),
					CreatedAt:    now,
					UpdatedAt:    now,
				},
			},
			"Total":      1,
			"Query":      "",
			"TypeFilter": "",
		}},
		{"transport_documents", "transport_documents.html", map[string]interface{}{
			"Title":         "Lorry Receipts",
			"User":          user,
			"KindStr":       "LR",
			"KindSlug":      "lr",
			"TypeLabel":     "Lorry Receipt / Consignment Note",
			"StatusFilter":  "",
			"BookingFilter": "",
			"TripFilter":    "",
			"Total":         1,
			"Rows": []docRow{{
				ID: "lr-1", Number: "LR/2026-27/0001", Status: "ISSUED",
				Date: "01 Nov 2026", Party: "Acme Receiver", Detail: "Steel coils", Amount: "Rs. 1000.00",
			}},
			"IssuedLRs": []lrdoc.LR{{
				ID: "lr-1", LRNumber: "LR/2026-27/0001", MaterialDescription: "Steel coils", Packages: 2, WeightKg: 100,
			}},
		}},
		{"transport_document_view", "transport_document_view.html", map[string]interface{}{
			"Title":       "LR/2026-27/0001",
			"User":        user,
			"KindStr":     "LR",
			"KindSlug":    "lr",
			"TypeLabel":   "Lorry Receipt / Consignment Note",
			"Doc":         lrdoc.LR{ID: "lr-1", LRNumber: "LR/2026-27/0001", Status: "ISSUED"},
			"Number":      "LR/2026-27/0001",
			"Status":      "ISSUED",
			"Fields":      []transportDocField{{Label: "Consignor", Value: "Acme Shipper"}},
			"Next":        []string{"IN_TRANSIT"},
			"CanLinkTrip": true, "CanHandover": false,
		}},
		{"transport_document_print", "transport_document_print.html", map[string]interface{}{
			"Title":     "Print LR/2026-27/0001",
			"User":      user,
			"KindStr":   "LR",
			"KindSlug":  "lr",
			"TypeLabel": "Lorry Receipt / Consignment Note",
			"Doc":       lrdoc.LR{ID: "lr-1", LRNumber: "LR/2026-27/0001", Status: "ISSUED"},
			"Number":    "LR/2026-27/0001",
			"Status":    "ISSUED",
			"Date":      "01 Nov 2026",
			"Fields":    []transportDocField{{Label: "Consignor", Value: "Acme Shipper"}},
		}},
		{"sto_list", "sto_list.html", map[string]interface{}{
			"Title": "Stock Transfer Orders",
			"User":  user,
			"STOs": []sto.StockTransferOrder{
				{
					ID:                    "sto-1",
					TenantID:              "tenant-1",
					STONumber:             "STO-2026-001",
					OriginFacilityID:      "fac-1",
					OriginFacilityName:    "Central Hub",
					DestinationFacilityID: "fac-2",
					DestFacilityName:      "Regional Hub",
					MaterialCode:          "MAT-001",
					MaterialDescription:   "Automotive Spare Parts",
					Quantity:              500,
					UOM:                   "EA",
					Status:                sto.StatusDRAFT,
					RequiredDeliveryDate:  "2026-11-05",
					CreatedAt:             now,
					UpdatedAt:             now,
				},
			},
			"Total":        1,
			"StatusFilter": "",
		}},
		{"loadboard_list", "loadboard_list.html", map[string]interface{}{
			"Title": "Load Board",
			"User":  user,
			"Listings": []sto.LoadBoardListing{
				{
					ID:                  "lb-1",
					TenantID:            "tenant-1",
					OriginCity:          "Delhi",
					DestinationCity:     "Mumbai",
					VehicleTypeRequired: "32ft Container",
					TargetRate:          35000.0,
					MaxRate:             40000.0,
					Status:              sto.LBStatusOPEN,
					ExpiresAt:           now.Add(24 * time.Hour),
					CreatedAt:           now,
					UpdatedAt:           now,
					BidsCount:           2,
				},
			},
			"StatusFilter": "",
		}},
		{"esg_dashboard", "esg_dashboard.html", map[string]interface{}{
			"Title":           "ESG Sustainability",
			"User":            user,
			"TotalCO2eMT":     32.16,
			"AvgIntensity":    0.71,
			"CleanDistanceKM": 5000.0,
			"TotalDistanceKM": 45000.0,
			"Snapshots": []sustainability.ESGEmissionSnapshot{
				{
					ID:              "esg-1",
					TenantID:        "tenant-1",
					PeriodStart:     "2026-10-01",
					PeriodEnd:       "2026-10-31",
					TotalTrips:      15,
					TotalDistanceKM: 45000.0,
					TotalCargoTKM:   65000.0,
					TotalFuelLitres: 12000.0,
					TotalCO2eKG:     32160.0,
					AvgCO2ePerTKM:   0.71,
					EVDistanceKM:    5000.0,
					BS6DistanceKM:   40000.0,
					BS4DistanceKM:   0.0,
					CreatedBy:       "system",
					CreatedAt:       now,
				},
			},
		}},
		{"fuel_cards_list", "fuel_cards_list.html", map[string]interface{}{
			"Title": "Fuel Cards",
			"User":  user,
			"Cards": []fuel.FuelCard{
				{
					ID:                "fc-1",
					TenantID:          "tenant-1",
					CardNumberMasked:  "6070-XXXX-XXXX-1234",
					Provider:          fuel.ProviderIOCL,
					AssignedVehicleID: sPtr("KA-01-HH-1234"),
					AssignedDriverID:  sPtr("John Doe"),
					DailySpendLimit:   10000.0,
					Status:            fuel.CardStatusActive,
					SpendToday:        2500.0,
					CreatedAt:         now,
					UpdatedAt:         now,
				},
			},
			"ActiveCount":     1,
			"TotalSpendToday": 2500.0,
		}},
		{"backhaul_matches", "backhaul_matches.html", map[string]interface{}{
			"Title": "Backhaul Matching",
			"User":  user,
			"Trips": []BackhaulTripOption{
				{
					ID:         "trip-1",
					TripNumber: "TRIP-001",
					Status:     "started",
				},
			},
			"SelectedTripID": "trip-1",
			"RadiusKm":       50.0,
			"Matches": []service.BackhaulMatchDTO{
				{
					BookingID:          "bk-1",
					BookingNumber:      "BK-001",
					CustomerName:       "Test Customer",
					PickupAddress:      "Pune Hub",
					DeliveryAddress:    "Mumbai Port",
					CargoWeight:        15.0,
					VehicleType:        "32ft MXL",
					Price:              25000.0,
					FreightMargin:      5000.0,
					DeadheadKm:         15.0,
					PickupDistanceKm:   15.0,
					CorridorSavingsPct: 35.0,
				},
			},
			"BestMargin":  5000.0,
			"MinDeadhead": 15.0,
			"Offered":     false,
		}},
		{"control_tower", "control_tower.html", map[string]interface{}{
			"Title": "Control Tower",
			"User":  user,
			"Trips": []ctdomain.ControlTowerTrip{
				{
					TripID:      "trip-1",
					TripNumber:  "TRIP-001",
					TenantID:    "tenant-1",
					Status:      "started",
					Origin:      "Delhi Hub",
					Destination: "Jaipur Depot",
					Driver: ctdomain.DriverInfo{
						ID:    "d-1",
						Name:  "Ramesh Kumar",
						Phone: "9876543210",
					},
					Vehicle: ctdomain.VehicleInfo{
						ID:            "v-1",
						VehicleNumber: "DL01AB1234",
					},
					Progression: ctdomain.ControlTowerProgression{
						TotalStops:      4,
						CompletedStops:  2,
						ProgressPercent: 50.0,
					},
					Telemetry: ctdomain.ControlTowerTelemetry{
						Speed:        fPtr(62.5),
						RemainingKM:  fPtr(120.0),
						MarkerStatus: "running",
					},
					Safety: ctdomain.ControlTowerSafety{
						HasActiveSOS: false,
						IsDeviated:   false,
					},
					SyncState: ctdomain.ControlTowerSyncState{
						IsStale: false,
					},
				},
			},
			"ActiveCount":  1,
			"DelayedCount": 0,
			"SOSCount":     0,
			"StaleCount":   0,
			"StatusFilter": "",
		}},
		{"ev_dashboard", "ev_dashboard.html", map[string]interface{}{
			"Title": "EV Telematics",
			"User":  user,
			"Metrics": &ev.EVFleetMetrics{
				TotalEVs:             2,
				ActiveChargingCount:  1,
				FleetAvgSoC:          65.5,
				FleetAvgSoH:          98.0,
				LowBatteryAlerts:     0,
				TotalGreenDistanceKM: 1250.0,
				TotalEnergyKWh:       250.0,
				TotalCO2AvoidedKG:    687.5,
				AvgEfficiencyWhKM:    200.0,
			},
			"Vehicles": []ev.EVVehicleStatus{
				{
					VehicleID:          "v-1",
					RegistrationNumber: "KA-01-EV-1001",
					VehicleNumber:      "EV-001",
					VehicleType:        "truck",
					FuelType:           "electric",
					Status:             "available",
					Profile: &ev.EVProfile{
						VehicleID:             "v-1",
						TenantID:              "tenant-1",
						BatteryCapacityKWh:    80.0,
						MaxRangeKM:            300.0,
						ChargingStandard:      "CCS2",
						MinSafeSoC:            15.0,
						NominalEfficiencyWhKM: 200.0,
						CreatedAt:             now,
						UpdatedAt:             now,
					},
					Telemetry: &ev.EVTelemetry{
						VehicleID:        "v-1",
						TenantID:         "tenant-1",
						SoCPercent:       65.5,
						SoHPercent:       98.0,
						BatteryTempC:     fPtr(31.2),
						RemainingRangeKM: 196.5,
						ChargingStatus:   "CHARGING",
						ChargingPowerKW:  30.0,
						CurrentDrawA:     75.0,
						VoltageV:         400.0,
						LastSyncAt:       now,
					},
					IsLowBattery: false,
				},
			},
			"Sessions": []ev.ChargingSession{
				{
					ID:             "sess-1",
					TenantID:       "tenant-1",
					VehicleID:      "v-1",
					StartTime:      now.Add(-2 * time.Hour),
					EndTime:        &now,
					StartSoC:       20.0,
					EndSoC:         fPtr(65.5),
					EnergyAddedKWh: 36.4,
					PeakPowerKW:    50.0,
					ChargerType:    "DC_FAST",
					EstimatedCost:  527.8,
					Status:         "COMPLETED",
					CreatedAt:      now,
					UpdatedAt:      now,
				},
			},
			"Summaries": []ev.EVEnergySummary{
				{
					ID:                "summ-1",
					TenantID:          "tenant-1",
					VehicleID:         "v-1",
					DistanceKM:        100.0,
					EnergyConsumedKWh: 20.0,
					EfficiencyWhKM:    200.0,
					CO2AvoidedKG:      55.0,
					RecordedAt:        now,
				},
			},
			"AllVehicles": []map[string]string{
				{"ID": "v-1", "VehicleNumber": "EV-001", "RegistrationNumber": "KA-01-EV-1001"},
			},
		}},
		{"cold_chain_dashboard", "cold_chain_dashboard.html", map[string]interface{}{
			"Title": "Cold Chain Telematics",
			"User":  user,
			"Metrics": &coldchain.ColdChainFleetMetrics{
				TotalReefers:           2,
				ActiveCoolingCount:     1,
				InExcursionCount:       0,
				OpenExcursionsCount:    0,
				DoorOpenAlerts:         0,
				FleetComplianceRatePct: 100.0,
				AvgZone1TempC:          4.2,
			},
			"Vehicles": []coldchain.ColdChainVehicleStatus{
				{
					VehicleID:          "veh-1",
					RegistrationNumber: "KA-01-CC-1001",
					VehicleNumber:      "REF-001",
					VehicleType:        "reefer",
					Status:             "available",
					Profile: &coldchain.ReeferProfile{
						VehicleID:        "veh-1",
						TenantID:         "tenant-1",
						ReeferMakeModel:  "Carrier Transicold Supra",
						NumZones:         1,
						Zone1Type:        coldchain.ZoneTypeChilled,
						Zone1TargetTempC: 4.0,
						Zone1MinTempC:    2.0,
						Zone1MaxTempC:    8.0,
						DefrostMode:      "AUTO",
						CreatedAt:        now,
						UpdatedAt:        now,
					},
					Telemetry: &coldchain.ReeferTelemetry{
						VehicleID:          "veh-1",
						TenantID:           "tenant-1",
						ReeferPowerStatus:  coldchain.PowerStatusOn,
						ReeferMode:         coldchain.ModeCooling,
						Zone1TempC:         4.2,
						Zone1SetpointC:     4.0,
						DoorStatus:         coldchain.DoorClosed,
						ReeferFuelLevelPct: 85.0,
						ReeferBatteryV:     12.8,
						LastSyncAt:         now,
					},
					ActiveExcursionsCount: 0,
					IsInExcursion:         false,
					IsDoorOpen:            false,
				},
			},
			"Excursions": []coldchain.TemperatureExcursion{
				{
					ID:              "exc-1",
					TenantID:        "tenant-1",
					VehicleID:       "veh-1",
					VehicleNumber:   sPtr("REF-001"),
					ZoneNumber:      1,
					ExcursionType:   coldchain.ExcursionOverTemp,
					Severity:        coldchain.SeverityWarning,
					StartTime:       now.Add(-1 * time.Hour),
					DurationSeconds: 600,
					PeakTempC:       9.2,
					ThresholdTempC:  8.0,
					SetpointC:       4.0,
					Status:          coldchain.ExcursionOpen,
					CreatedAt:       now,
					UpdatedAt:       now,
				},
			},
			"Summaries": []coldchain.ReeferTripSummary{
				{
					ID:                        "sum-1",
					TenantID:                  "tenant-1",
					TripID:                    "TRIP-101",
					VehicleID:                 "veh-1",
					StartTime:                 now.Add(-4 * time.Hour),
					EndTime:                   now,
					Zone1MinTempC:             3.1,
					Zone1MaxTempC:             5.8,
					Zone1MeanKineticTempC:     4.45,
					TotalExcursionDurationSec: 0,
					DoorOpenCount:             2,
					ComplianceStatus:          coldchain.ComplianceCompliant,
					CertifiedAt:               &now,
					CertifiedBy:               "Dr. Quality",
					CreatedAt:                 now,
				},
			},
			"AllVehicles": []map[string]string{
				{"ID": "veh-1", "VehicleNumber": "REF-001", "RegistrationNumber": "KA-01-CC-1001"},
			},
		}},
		{"video_dashboard", "video_dashboard.html", map[string]interface{}{
			"Title": "Video Telematics & AI Safety",
			"User":  user,
			"Metrics": &videotelematics.VideoFleetMetrics{
				TotalCameras:         2,
				OnlineCameras:        1,
				TodayEventsCount:     3,
				CriticalEventsToday:  1,
				PendingCoachingCount: 1,
				FleetAvgSafetyScore:  88.5,
			},
			"Vehicles": []videotelematics.VideoVehicleStatus{
				{
					VehicleID:          "veh-cam-1",
					RegistrationNumber: "DL-01-CAM-1001",
					VehicleNumber:      "CAM-001",
					VehicleType:        "truck",
					Status:             "available",
					Profile: &videotelematics.DashcamProfile{
						VehicleID:           "veh-cam-1",
						TenantID:            "tenant-1",
						CameraMakeModel:     "FleetX AI Pro Dual-200",
						CameraSerial:        "FX-CAM-99018",
						DualFacing:          true,
						ADASEnabled:         true,
						DMSEnabled:          true,
						LiveStreamSupported: true,
						FirmwareVersion:     "v3.1.2-edge",
						Status:              videotelematics.DashcamOnline,
						CreatedAt:           now,
						UpdatedAt:           now,
					},
					PendingReviewsCount: 1,
					TodayEventsCount:    2,
					CriticalEventsCount: 1,
					ActiveLivestream: &videotelematics.LivestreamSession{
						ID:             "stream-1",
						TenantID:       "tenant-1",
						VehicleID:      "veh-cam-1",
						Channel:        videotelematics.ChannelRoadFacing,
						StreamProtocol: videotelematics.ProtocolWebRTC,
						StreamURL:      "https://media.internal.example/streams/tenant-1/veh-cam-1/road",
						SessionToken:   "tok-123",
						Status:         videotelematics.StreamActive,
						StartedAt:      now,
					},
				},
			},
			"Events": []videotelematics.VideoSafetyEvent{
				{
					ID:              "evt-1",
					TenantID:        "tenant-1",
					VehicleID:       "veh-cam-1",
					Category:        videotelematics.CategoryDMS,
					EventType:       videotelematics.EventTypeDrowsiness,
					Severity:        videotelematics.SeverityCritical,
					EventTime:       now,
					SpeedKMH:        65.0,
					DurationSeconds: 15,
					ReviewStatus:    videotelematics.ReviewPending,
					MediaClipURL:    "/media/clips/veh-cam-1_123.mp4",
					ThumbnailURL:    "/media/thumbnails/veh-cam-1_123.jpg",
					CreatedAt:       now,
					UpdatedAt:       now,
				},
			},
			"Scorecards": []videotelematics.DriverSafetyScorecard{
				{
					ID:                 "sc-1",
					TenantID:           "tenant-1",
					DriverID:           "drv-1",
					PeriodStart:        now.AddDate(0, 0, -30),
					PeriodEnd:          now,
					DistanceKM:         1500.0,
					SafetyScore:        92.0,
					ADASEventCount:     2,
					DMSEventCount:      1,
					CriticalEventCount: 0,
					CoachedEventCount:  1,
					RiskTier:           videotelematics.RiskLow,
					CreatedAt:          now,
					UpdatedAt:          now,
				},
			},
			"AllVehicles": []map[string]string{
				{"ID": "veh-cam-1", "VehicleNumber": "CAM-001", "RegistrationNumber": "DL-01-CAM-1001"},
			},
		}},
		{"tyres_dashboard", "tyres_dashboard.html", map[string]interface{}{
			"TPMSReadings": []tyre.TPMSReading{{}},
			"Title":        "Tyre Management",
			"User":         user,
			"Extra": map[string]interface{}{
				"Summary": &tyre.FleetTyreSummary{
					TotalTyres:         10,
					MountedCount:       6,
					InStockCount:       4,
					UnderRetreadCount:  0,
					ScrappedCount:      0,
					LowTreadCount:      1,
					CriticalTreadCount: 0,
					FleetAverageCPKM:   0.28,
				},
				"Tyres": []tyre.Tyre{
					{
						ID:                  "tyre-1",
						TenantID:            "tenant-1",
						SerialNumber:        "MRF-9901",
						Brand:               "MRF",
						Model:               "Steel Muscle S3C8",
						Size:                "295/80 R22.5",
						TyreType:            tyre.TyreTypeRadial,
						Status:              tyre.TyreStatusMounted,
						CurrentTreadDepthMM: 11.2,
						TotalKMRun:          45000.0,
						Metrics: &tyre.TyreMetrics{
							CPKM: 0.25,
						},
						CreatedAt: now,
						UpdatedAt: now,
					},
				},
				"AllVehicles": []map[string]string{
					{"ID": "veh-1", "VehicleNumber": "KA-01-AB-1234", "RegistrationNumber": "KA-01-AB-1234"},
				},
				"Status": "",
			},
		}},
		{"inventory_dashboard", "inventory_dashboard.html", map[string]interface{}{
			"Title": "Parts & Spares Inventory",
			"User":  user,
			"Extra": map[string]interface{}{
				"Summary": &inventory.InventorySummary{
					TotalParts:          15,
					TotalValuation:      125000.0,
					LowStockCount:       2,
					TotalStockedUnits:   320,
					ActiveFacilityCount: 3,
				},
				"Parts": []inventory.Part{
					{
						ID:            "part-1",
						TenantID:      "tenant-1",
						PartNumber:    "BRK-001",
						Name:          "Heavy Duty Brake Pad Set",
						Category:      inventory.CategoryBrakes,
						UOM:           inventory.UOMPieces,
						CostPrice:     4500.0,
						MinStockLevel: 5.0,
						IsActive:      true,
						CreatedAt:     now,
					},
				},
				"Stocks": []inventory.PartStock{
					{
						ID:             "stock-1",
						TenantID:       "tenant-1",
						PartID:         "part-1",
						FacilityID:     "fac-1",
						PartNumber:     "BRK-001",
						PartName:       "Heavy Duty Brake Pad Set",
						FacilityName:   "North Hub Warehouse",
						QuantityOnHand: 18.0,
						UOM:            inventory.UOMPieces,
						IsLowStock:     false,
					},
				},
				"Transactions": []inventory.PartTransaction{
					{
						ID:              "tx-1",
						TenantID:        "tenant-1",
						PartID:          "part-1",
						PartNumber:      "BRK-001",
						PartName:        "Heavy Duty Brake Pad Set",
						TransactionType: inventory.TxWorkOrderIssue,
						Quantity:        2,
						BalanceAfter:    18,
						VehicleID:       func() *string { v := "veh-1"; return &v }(),
						RecordedAt:      now,
					},
				},
				"Facilities": []map[string]string{
					{"ID": "fac-1", "Name": "North Hub Warehouse", "Code": "NH-WH1"},
				},
				"Vehicles": []map[string]string{
					{"ID": "veh-1", "VehicleNumber": "KA-01-AB-1234", "RegistrationNumber": "KA-01-AB-1234"},
				},
				"CategoryFilter": "",
			},
		}},
		{"freight_audit_dashboard", "freight_audit_dashboard.html", map[string]interface{}{
			"Title": "Freight Audit & Overbilling",
			"User":  user,
			"Extra": map[string]interface{}{
				"Summary": &freightaudit.AuditSummary{
					TotalAudits:            12,
					TotalBilledAmount:      450000.0,
					TotalAuditedAmount:     390000.0,
					TotalOverbillingAmount: 60000.0,
					TotalDeductionsAmount:  55000.0,
					DiscrepancyCount:       3,
					SettledCount:           8,
				},
				"Audits": []freightaudit.FreightAudit{
					{
						ID:                 "fa-1",
						TenantID:           "tenant-1",
						VendorName:         "Super Roadways",
						VehicleNumber:      "MH-12-CD-9988",
						BilledDistanceKM:   520.0,
						GPSDistanceKM:      440.0,
						DistanceVarianceKM: 80.0,
						BilledTotal:        31200.0,
						AuditedTotal:       26400.0,
						OverbillingAmount:  4800.0,
						VariancePct:        18.1,
						Status:             freightaudit.AuditStatusDiscrepancyFlagged,
						CreatedAt:          now,
					},
				},
				"RateCards": []freightaudit.RateCard{
					{
						ID:                   "rc-1",
						TenantID:             "tenant-1",
						ContractNumber:       "RC-2026-001",
						Name:                 "Long Haul North Corridor",
						BillingBasis:         freightaudit.BillingBasisPerKM,
						Rate:                 42.50,
						MinCharge:            5000.0,
						FreeDetentionHours:   24,
						DetentionRatePerHour: 150.0,
						IsActive:             true,
					},
				},
				"StatusFilter": "",
			},
		}},
		{"report_builder_dashboard", "report_builder_dashboard.html", map[string]interface{}{
			"Title": "Custom Report Builder",
			"User":  user,
			"Extra": map[string]interface{}{
				"Reports": []reportbuilder.CustomReport{
					{
						ID:          "rep-1",
						TenantID:    "tenant-1",
						Name:        "Monthly Vehicle Telemetry Rollup",
						Description: "Aggregated fuel, mileage, and idling summary per vehicle",
						Dataset:     reportbuilder.DatasetVehicles,
						ChartType:   "TABLE",
						UpdatedAt:   now,
					},
				},
				"Schedules": []reportbuilder.ReportSchedule{
					{
						ID:             "sch-1",
						TenantID:       "tenant-1",
						Name:           "Daily Morning Ops Dispatch",
						Frequency:      "DAILY",
						CronExpression: "0 8 * * *",
						Format:         "CSV",
						Channel:        "EMAIL",
						IsActive:       true,
					},
				},
				"Executions": []reportbuilder.ReportExecution{
					{
						ID:                  "exec-1",
						TenantID:            "tenant-1",
						ReportID:            "rep-1",
						TriggeredBy:         "SCHEDULED",
						RowCount:            142,
						ExecutionDurationMs: 48,
						Status:              "COMPLETED",
						CreatedAt:           now,
					},
				},
			},
		}},
		{"rfq_dashboard", "rfq_dashboard.html", map[string]interface{}{
			"Title": "RFQ Lane Bidding",
			"User":  user,
			"Extra": map[string]interface{}{
				"OpenCount":    3,
				"AwardedCount": 5,
				"TotalBids":    14,
				"StatusParam":  "",
				"RFQs": []rfq.RFQ{
					{
						ID:                  "rfq-1",
						TenantID:            "tenant-1",
						RFQNumber:           "RFQ-2026-001",
						Title:               "Delhi NCR to Mumbai Dedicated Lane",
						OriginCity:          "Delhi NCR",
						DestinationCity:     "Mumbai Port",
						VehicleTypeRequired: "32ft MXL",
						CargoWeightTons:     18.0,
						TargetRate:          52000.0,
						MaxAcceptableRate:   58000.0,
						Status:              rfq.StatusOpen,
						BidsCount:           3,
					},
				},
				"SelectedRFQ": &rfq.RFQ{
					ID:                  "rfq-1",
					TenantID:            "tenant-1",
					RFQNumber:           "RFQ-2026-001",
					Title:               "Delhi NCR to Mumbai Dedicated Lane",
					OriginCity:          "Delhi NCR",
					DestinationCity:     "Mumbai Port",
					VehicleTypeRequired: "32ft MXL",
					CargoWeightTons:     18.0,
					TargetRate:          52000.0,
					MaxAcceptableRate:   58000.0,
					Status:              rfq.StatusOpen,
				},
				"SelectedBids": []rfq.RFQBid{
					{
						ID:                "bid-1",
						TenantID:          "tenant-1",
						RFQID:             "rfq-1",
						CarrierName:       "All-India Transporters",
						BidAmount:         51000.0,
						TransitDays:       2,
						VehiclesAvailable: 3,
						Status:            rfq.BidStatusSubmitted,
						SubmittedAt:       now,
					},
				},
			},
		}},
		{"integration_sync", "integration_sync.html", map[string]interface{}{
			"Title":             "SAP Integration Sync",
			"User":              user,
			"AdapterConfigured": true,
			"RequestError":      "",
			"States": []sap.State{{
				ID: "st-1", TenantID: "tenant-1", Adapter: sap.AdapterName,
				Entity: sap.EntityInvoice, Direction: sap.DirectionOut,
				Status: sap.StatusError, ErrorCount: 2, LastError: "sap_unavailable: boom",
			}},
			"Messages": []sap.Message{{
				ID: "msg-1", TenantID: "tenant-1", IdempotencyKey: "invoice:inv-1",
				Direction: sap.DirectionOut, EntityType: sap.EntityInvoice, EntityID: "inv-1",
				Adapter: sap.AdapterName, PayloadJSON: `{"amount":100}`, Status: "failed",
				Attempts: 2, LastError: "sap_unavailable: boom", ErrorCode: "sap_unavailable",
				CreatedAt: now,
			}},
		}},
		{"integration_sync_message", "integration_sync_message.html", map[string]interface{}{
			"Title": "SAP Sync Message",
			"User":  user,
			"Message": sap.Message{
				ID: "msg-1", TenantID: "tenant-1", IdempotencyKey: "invoice:inv-1",
				Direction: sap.DirectionOut, EntityType: sap.EntityInvoice, EntityID: "inv-1",
				Adapter: sap.AdapterName, PayloadJSON: `{"amount":100}`, Status: "failed",
				Attempts: 2, LastError: "sap_unavailable: boom", ErrorCode: "sap_unavailable",
				CreatedAt: now,
			},
		}},
		{"reconciliation_queue", "reconciliation_queue.html", map[string]interface{}{
			"Title": "Reconciliation", "User": user, "Total": 1, "Status": "open", "Page": 1,
			"Items": []reconciliation.Item{{
				ID: "item-1", TenantID: "tenant-1", Source: "bank_statement", SourceRef: "UTR-1",
				Direction: "credit", AmountMinor: 118000, Currency: "INR", OccurredAt: now,
				Status: "open", RawJSON: `{"utr":"UTR-1"}`, CreatedAt: now, UpdatedAt: now,
			}},
		}},
		{"reconciliation_item", "reconciliation_item.html", map[string]interface{}{
			"Title": "Reconciliation Item", "User": user,
			"Item": reconciliation.Item{
				ID: "item-1", TenantID: "tenant-1", Source: "bank_statement", SourceRef: "UTR-1",
				Direction: "credit", AmountMinor: 118000, Currency: "INR", OccurredAt: now,
				Status: "proposed", RawJSON: `{"utr":"UTR-1"}`, CreatedAt: now, UpdatedAt: now,
			},
			"Proposals": []reconciliation.Proposal{{
				ID: "prop-1", TenantID: "tenant-1", ItemID: "item-1", Confidence: 0.92,
				MatchType: "amount_ref", Status: "proposed", TargetTable: "invoices", TargetID: "inv-1",
				ScoreDetails: `{"reason":"amount matches"}`, CreatedAt: now,
			}},
		}},
		{"vendor_list", "vendor_list.html", map[string]interface{}{
			"Title": "Vendors", "User": user, "Query": "", "StatusFilter": "",
			"Vendors":    []vendorportal.Vendor{{ID: "v-1", Name: "Carrier One", VendorCode: "VND-1", VendorType: "CARRIER", Status: "ACTIVE", ContactPerson: "Ravi", ContactEmail: "r@x.test", ContactPhone: "999", CreatedAt: now}},
			"Pagination": PaginationData{Page: 1, PerPage: 10, Total: 1, TotalPages: 1, BasePath: "/vendors"},
		}},
		{"vendor_edit", "vendor_edit.html", map[string]interface{}{
			"Title": "New Vendor", "User": user,
			"Vendor": vendorportal.VendorInput{VendorCode: "VND-1", Name: "Carrier One", VendorType: "CARRIER", GSTIN: "29ABCDE1234F1Z5"},
		}},
		{"vendor_view", "vendor_view.html", map[string]interface{}{
			"Title": "Carrier One", "User": user, "InviteEmail": "new@x.test", "InviteLink": "/vendor-invite?token=abc",
			"Vendor":      vendorportal.Vendor{ID: "v-1", Name: "Carrier One", VendorCode: "VND-1", VendorType: "CARRIER", Status: "ACTIVE", GSTIN: "29ABCDE1234F1Z5", ContactPerson: "Ravi", ContactEmail: "r@x.test", City: "Pune", State: "MH"},
			"Documents":   []vendorportal.VendorDocument{{ID: "d-1", DocumentType: "INSURANCE", DocumentNumber: "INS-1", ExpiresAt: &now, VerificationStatus: "PENDING"}},
			"Members":     []vendorportal.VendorUser{{ID: "vu-1", UserID: "u-1", Email: "u@x.test", Name: "User One", PortalRole: "OWNER", Status: "ACTIVE"}},
			"PortalRoles": []string{"OWNER", "VIEWER"},
		}},
		{"vendor_portal_dashboard", "vendor_portal_dashboard.html", map[string]interface{}{
			"Title": "Vendor Dashboard", "User": user, "BrandName": "Avandab",
			"Dashboard":  vendorportal.Dashboard{Vendor: &vendorportal.Vendor{ID: "v-1", Name: "Carrier One"}, Membership: &vendorportal.Membership{VendorID: "v-1", PortalRole: "OWNER"}, BidCount: 2, OpenBidCount: 1, WonBidCount: 1, TripCount: 1, PaymentTotal: 2500, ExpiringDocs: 1},
			"Membership": &vendorportal.Membership{VendorID: "v-1", PortalRole: "OWNER"},
		}},
		{"vendor_portal_bids", "vendor_portal_bids.html", map[string]interface{}{
			"Title": "My Bids", "User": user, "BrandName": "Avandab", "CanBid": true,
			"Membership":    &vendorportal.Membership{VendorID: "v-1", PortalRole: "DISPATCHER"},
			"Bids":          []vendorportal.Bid{{ID: "b-1", EntityType: "RFQ", EntityTitle: "RFQ-1 · Pune", BidAmount: 1200, Status: "SUBMITTED", SubmittedAt: now, VendorID: "v-1"}},
			"Opportunities": []vendorportal.Opportunity{{EntityType: "RFQ", ID: "rfq-1", Title: "RFQ-1 · Pune"}},
		}},
		{"vendor_portal_documents", "vendor_portal_documents.html", map[string]interface{}{
			"Title": "My Documents", "User": user, "BrandName": "Avandab", "CanUpload": true,
			"Membership":    &vendorportal.Membership{VendorID: "v-1", PortalRole: "OWNER"},
			"Documents":     []vendorportal.VendorDocument{{ID: "d-1", DocumentType: "PAN_CARD", DocumentNumber: "PAN-1", ExpiresAt: &now, VerificationStatus: "VERIFIED"}},
			"DocumentTypes": []string{"PAN_CARD", "INSURANCE"},
		}},
		{"vendor_portal_profile", "vendor_portal_profile.html", map[string]interface{}{
			"Title": "Vendor Profile", "User": user, "BrandName": "Avandab", "CanEdit": true,
			"Vendor":     &vendorportal.Vendor{ID: "v-1", Name: "Carrier One", ContactPerson: "Ravi", ContactEmail: "r@x.test", ContactPhone: "999", Address: "A", City: "Pune", State: "MH", Pincode: "411001", Status: "ACTIVE", GSTIN: "29ABCDE1234F1Z5"},
			"Membership": &vendorportal.Membership{VendorID: "v-1", PortalRole: "OWNER"},
			"Members":    []vendorportal.VendorUser{{ID: "vu-1", Name: "User One", PortalRole: "OWNER"}},
		}},
		{"vendor_invite", "vendor_invite.html", map[string]interface{}{
			"Title": "Accept Vendor Invite", "Token": "abc123",
		}},
		{"coaching_report_dashboard", "coaching_report_dashboard.html", map[string]interface{}{
			"Title": "Coaching Reports", "User": user,
			"Runs": []coaching.ReportRun{{
				ID: "run-1", TenantID: "tenant-1", WeekStart: now, WeekEnd: now.AddDate(0, 0, 7),
				Status: coaching.RunCompleted, DriversTotal: 2, DriversProcessed: 2,
				ReportsGenerated: 2, DeliveriesSent: 1, TriggeredBy: "MANUAL",
				StartedAt: &now, FinishedAt: &now, CreatedAt: now, UpdatedAt: now,
			}},
			"RunTotal": 1,
			"Reports": []coaching.ReportView{{
				Report: coaching.Report{
					ID: "rep-1", TenantID: "tenant-1", RunID: "run-1", DriverID: "drv-1",
					WeekStart: now, WeekEnd: now.AddDate(0, 0, 7), ContentHash: "hash-1",
					DeliveryChannel: coaching.ChannelEmail, DeliveryStatus: coaching.DeliveryPending,
					CreatedAt: now, UpdatedAt: now,
				},
				Snapshot: coaching.ReportSnapshot{
					SchemaVersion: 1, DriverID: "drv-1", DriverCode: "DRV-1", DriverName: "John Doe",
					WeekStart: now, WeekEnd: now.AddDate(0, 0, 7), Timezone: "Asia/Kolkata",
					SafetyScore: 88.5, RiskTier: "LOW_RISK", EventsTotal: 3,
					VideoEvents: 2, BehaviourEvents: 1,
					VideoBySeverity: map[string]int{"HIGH": 1, "CRITICAL": 1},
					ModulesAssigned: 2, ModulesCompleted: 1, CompletionPct: 50,
					GeneratedAt: now,
				},
			}},
			"WeekStart": now, "WeekDisplay": now.Format("02 Jan 2006"), "WeekInput": now.Format("2006-01-02"),
			"ReportTotal": 1, "WeekLabel": "", "Loc": time.UTC,
		}},
		{"coaching_report_view", "coaching_report_view.html", map[string]interface{}{
			"Title": "Coaching Report", "User": user,
			"Report": coaching.ReportView{
				Report: coaching.Report{
					ID: "rep-1", TenantID: "tenant-1", RunID: "run-1", DriverID: "drv-1",
					WeekStart: now, WeekEnd: now.AddDate(0, 0, 7), ContentHash: "hash-1",
					DeliveryChannel: coaching.ChannelEmail, DeliveryStatus: coaching.DeliveryFailed,
					DeliveryError: "smtp bounce", CreatedAt: now, UpdatedAt: now,
				},
				Snapshot: coaching.ReportSnapshot{
					SchemaVersion: 1, DriverID: "drv-1", DriverCode: "DRV-1", DriverName: "John Doe",
					WeekStart: now, WeekEnd: now.AddDate(0, 0, 7), Timezone: "Asia/Kolkata",
					SafetyScore: 88.5, RiskTier: "LOW_RISK", EventsTotal: 3,
					VideoEvents: 2, BehaviourEvents: 1,
					VideoBySeverity:     map[string]int{"HIGH": 1},
					BehaviourBySeverity: map[string]int{"high": 1},
					ModulesAssigned:     2, ModulesCompleted: 1, CompletionPct: 50,
					GeneratedAt: now,
				},
			},
		}},
		{"trip_legs_list", "trip_legs_list.html", map[string]interface{}{
			"ParentID": "trip-1",
			"Legs": []tripdomain.LegReadModel{{
				ID: "leg-1", TripNumber: "TR-LEG-1", Status: "assigned", LegType: "feeder", LegSequence: 1,
				RouteSource: "Hub", RouteDestination: "Spoke", DepartureTime: now,
			}},
		}},
		{"secondary_job_analytics", "secondary_job_analytics.html", map[string]interface{}{
			"Title": "Secondary Job Analytics", "User": user, "From": "2026-01-01", "To": "2026-01-31",
			"Rollups": []rollupRowView{newRollupRowView(tripdomain.DailyRollup{
				TenantID: "tenant-1", RollupDate: "2026-01-15", LegType: "feeder",
				JobCount: 2, CompletedCount: 1, DistanceKM: 120.5,
				ExpenseMinor: 150000, TollMinor: 25000, SettlementMinor: 90000, MarginMinor: 40000,
			})},
			"Totals": newRollupTotalsView(tripapp.RollupTotals{
				JobCount: 2, CompletedCount: 1, DistanceKM: 120.5,
				ExpenseMinor: 150000, TollMinor: 25000, SettlementMinor: 90000, MarginMinor: 40000,
			}),
		}},
		{"payment_requests_panel", "payment_requests_panel.html", map[string]interface{}{
			"InvoiceID": "inv-1",
			"Requests": []payrequest.Request{{
				ID: "pr-1", InvoiceID: "inv-1", Channel: "email", Trigger: "manual",
				Recipient: "billing@acme.test", Status: "sent", ProviderState: "sent",
				AmountMinor: 100000, CreatedAt: now,
			}},
			"Settings":       payrequest.DefaultSettings(),
			"ChannelOptions": payRequestChannelOptions(payrequest.DefaultSettings()),
		}},
	}

	covered := map[string]bool{}
	for _, tt := range tests {
		covered[tt.template] = true
		t.Run(tt.name, func(t *testing.T) {
			tpl := tmpl.Lookup(tt.template)
			require.NotNilf(t, tpl, "template %s not found", tt.template)
			var buf bytes.Buffer
			require.NoErrorf(t, tpl.Execute(&buf, tt.data), "template %s failed to render", tt.template)
			assert.NotEmpty(t, buf.String(), "template %s rendered empty output", tt.template)
		})
	}

	// Every registered template must be covered so newly added templates
	// fail this test until they get a representative data case. Templates
	// exercised by TestAllTemplatesRenderCleanly are exempted.
	for _, n := range []string{
		"audit_logs_list.html", "audit_logs_list_table.html", "cookie-consent.html",
		"booking_list.html", "booking_list_table.html", "booking_view.html",
		"customer_list.html", "customer_list_table.html", "customer_bookings.html", "customer_invoices.html", "customer_tracking.html", "trip_feedback.html", "dashboard.html",
		"driver_list.html", "driver_list_table.html", "driver_view.html",
		"ewaybill_detail.html", "ewaybill_index.html", "invoice_line_items.html",
		"invoice_list.html", "invoice_list_table.html", "invoice_view.html",
		"payment_list.html", "payment_list_table.html", "payment_view.html",
		"report_customers.html", "report_drivers.html", "report_pending_payments.html",
		"report_trips.html", "report_vehicles.html", "route_list.html",
		"route_list_table.html", "route_view.html", "route_optimize.html", "route_optimize_jobs.html", "scorecard_driver.html",
		"scorecard_leaderboard.html", "scorecard_table.html", "settlement_list.html",
		"settlement_view.html", "settlement_batches.html", "settlement_batch_view.html", "trip_list.html", "trip_list_table.html", "trip_view.html",
		"user_list.html", "user_list_table.html", "vehicle_list.html", "vehicle_list_table.html",
		"tenants_list_table.html",
		"console.html", "alert_inbox.html", "money_strip.html",
		"fleet_strip.html", "context_panel.html", "bookings_board.html",
		"multistop_timeline.html",
		"import_index.html", "import_job.html",
		"accounting_coa.html", "accounting_account_ledger.html", "accounting_trial_balance.html", "accounting_balance_sheet.html",
		"acc_money", "acc_node", "acc_bs_section", "gear_dashboard.html", "address_book.html", "address_book_form.html", "address_book_analytics.html", "call_jobs.html", "call_job_detail.html", "voice_escalation.html", "low_fuel_alerts.html", "coaching_monitoring.html", "doc_verify_queue.html", "doc_verify_detail.html", "payroll.html", "payroll_run_view.html", "hos_board.html", "client_list.html", "client_detail.html", "cargo_locks.html", "cargo_lock_detail.html", "vehicle_lockdowns.html", "fota.html", "voice_alerts.html", "ptt.html",
		"inspection_list.html", "inspection_review.html", "inspection_start.html", "inspection_template_edit.html", "inspection_templates.html", "inspection_view.html", "workflow_definition_editor.html", "workflow_definitions.html", "workflow_inbox.html", "workflow_instance.html", "workflow_step_row",
	} {
		covered[n] = true
	}
	for _, tpl := range tmpl.Templates() {
		name := tpl.Name()
		if name == "" || covered[name] {
			continue
		}
		t.Errorf("template %s is not covered by TestAllTemplatesRender", name)
	}
}
