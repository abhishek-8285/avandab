package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/booking/application"
	"transport-app/internal/domain"
	domainbooking "transport-app/internal/domain/booking"
	domaininvoice "transport-app/internal/domain/invoice"
	domainpayment "transport-app/internal/domain/payment"
	domaintrip "transport-app/internal/domain/trip"
	driverapp "transport-app/internal/driver/application"
	"transport-app/internal/ewaybill"
	invoiceapp "transport-app/internal/invoice/application"
	paymentapp "transport-app/internal/payment/application"
	"transport-app/internal/repository"
	"transport-app/internal/service"
	settlementDomain "transport-app/internal/settlement/domain"
	tripapp "transport-app/internal/trip/application"
)

// mockAuthSvc provides a mock AuthorizationService for template testing.
type mockAuthSvc struct {
	allowed map[string]bool
}

func (m *mockAuthSvc) Can(userID, resource, action string) bool {
	if m.allowed == nil {
		return true
	}
	key := userID + ":" + resource + ":" + action
	return m.allowed[key]
}
func (m *mockAuthSvc) Reload() error                            { return nil }
func (m *mockAuthSvc) AddRoleForUser(userID, role string) error { return nil }
func (m *mockAuthSvc) DeleteRolesForUser(userID string) error   { return nil }

func TestAllTemplatesRenderCleanly(t *testing.T) {
	// Change working directory to project root if running from internal/handlers
	cwd, _ := os.Getwd()
	if filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}

	tmpl, err := parseTemplates(&mockAuthSvc{})
	if err != nil {
		t.Fatalf("Failed to parse templates: %v", err)
	}

	sampleReg := "MH12AB1234"
	sampleTripDTO := tripapp.TripResponseDTO{
		ID:                        "trip-1",
		TripNumber:                "TRIP-001",
		VehicleRegistrationNumber: "KA-01-HH-1234",
		VehicleNumber:             "V1",
		DriverFirstName:           "John",
		DriverLastName:            "Doe",
		RouteSource:               "Source City",
		RouteDestination:          "Dest City",
		DepartureTime:             time.Now(),
		Status:                    "scheduled",
	}

	sampleBookingDTO := application.BookingResponseDTO{
		ID:               "book-1",
		BookingNumber:    "BK-001",
		CustomerName:     "ACME Corp",
		RouteSource:      "Source",
		RouteDestination: "Destination",
		PickupDate:       time.Now(),
		Price:            1000.00,
		Status:           "confirmed",
	}

	sampleInvoiceDTO := invoiceapp.InvoiceResponseDTO{
		ID:            "inv-1",
		InvoiceNumber: "INV-001",
		BookingID:     "book-1",
		CustomerID:    "cust-1",
		Subtotal:      1000.00,
		Tax:           180.00,
		Total:         1180.00,
		PaymentStatus: "pending",
		CGST:          90.00,
		SGST:          90.00,
		IGST:          0.00,
		IRN:           "abcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890",
		IRNAckNo:      "ACK-1001",
		IRNAckDate:    "2026-08-19",
		SignedQR:      "data:image/png;base64,sample",
		CreatedAt:     time.Now(),
	}

	samplePaymentDTO := paymentapp.PaymentResponseDTO{
		ID:          "pay-1",
		InvoiceID:   "inv-1",
		PaymentDate: time.Now(),
		Amount:      500.00,
		Method:      "cash",
		CreatedAt:   time.Now(),
	}

	sampleDriverDTO := driverapp.DriverResponseDTO{
		ID:              "drv-1",
		DriverDisplayID: "D1",
		FirstName:       "John",
		LastName:        "Doe",
		Phone:           "555-1234",
		LicenseNumber:   "LIC-001",
		Status:          "available",
	}

	// Dashboard fixtures mirror production wiring: Index passes
	// service.DashboardData holding repository join structs (nullable
	// *string joins, int64 counts) — not application DTOs.
	sampleDashboardTrip := repository.TripWithJoins{
		Trip: domaintrip.Trip{
			ID: "trip-1", TripNumber: "TRIP-001",
			DepartureTime: time.Now(), Status: domaintrip.TripScheduled,
		},
		DriverFirstName:     strPtr("John"),
		DriverLastName:      strPtr("Doe"),
		VehicleRegistration: strPtr("KA-01-HH-1234"),
		RouteSource:         "Source City",
		RouteDestination:    "Dest City",
	}
	sampleDashboardBooking := repository.BookingWithJoins{
		Booking:      domainbooking.Booking{BookingNumber: "BK-001", PickupDate: time.Now(), Price: 1000.00},
		CustomerName: "ACME Corp",
	}
	sampleDashboardPayment := repository.PaymentWithInvoice{
		Payment:       domainpayment.Payment{Amount: 500.00, Method: domainpayment.PaymentMethodCash, PaymentDate: time.Now()},
		InvoiceNumber: "INV-001",
	}
	sampleDashboardInvoice := repository.InvoiceWithJoins{
		Invoice: domaininvoice.Invoice{
			ID: "inv-1", InvoiceNumber: "INV-001", Total: 1180.00,
			PaymentStatus: domaininvoice.PaymentStatusPending, CreatedAt: time.Now(),
		},
		CustomerName: "ACME Corp",
	}

	dummyPagination := PaginationData{
		Page:       1,
		PerPage:    10,
		Total:      1,
		TotalPages: 1,
		HasPrev:    false,
		HasNext:    false,
		BasePath:   "/test",
	}

	testCases := []struct {
		name string
		data interface{}
	}{
		{"trip_list.html", map[string]interface{}{
			"Trips":        []tripapp.TripResponseDTO{sampleTripDTO},
			"Pagination":   dummyPagination,
			"Query":        "",
			"StatusFilter": "",
			"DateFrom":     "2026-08-01",
			"DateTo":       "2026-08-31",
			"KPIs": []KPI{
				{Label: "Total Trips", Value: "8", Sub: "2 created this month"},
				{Label: "Draft", Value: "4", Accent: "text-status-warning"},
				{Label: "Active", Value: "1", Accent: "text-status-info"},
				{Label: "Completed", Value: "2", Accent: "text-status-success"},
			},
		}},
		{"trip_list_table.html", map[string]interface{}{
			"Trips":      []tripapp.TripResponseDTO{sampleTripDTO},
			"Pagination": dummyPagination,
		}},
		{"booking_list.html", map[string]interface{}{
			"Bookings":     []application.BookingResponseDTO{sampleBookingDTO},
			"Pagination":   dummyPagination,
			"Query":        "",
			"StatusFilter": "",
			"DateFrom":     "2026-08-01",
			"DateTo":       "2026-08-31",
		}},
		{"booking_list_table.html", map[string]interface{}{
			"Bookings":   []application.BookingResponseDTO{sampleBookingDTO},
			"Pagination": dummyPagination,
		}},
		{"vehicle_list.html", map[string]interface{}{
			"Vehicles":     []domain.Vehicle{{ID: "veh-1", RegistrationNumber: "KA-01-1234", VehicleNumber: "V1", VehicleType: domain.VehicleTypeTruck, Capacity: 5000, FuelType: domain.FuelTypeDiesel, Status: domain.VehicleAvailable}},
			"Pagination":   dummyPagination,
			"Query":        "",
			"StatusFilter": "",
		}},
		{"vehicle_list_table.html", map[string]interface{}{
			"Vehicles":   []domain.Vehicle{{ID: "veh-1", RegistrationNumber: "KA-01-1234", VehicleNumber: "V1", VehicleType: domain.VehicleTypeTruck, Capacity: 5000, FuelType: domain.FuelTypeDiesel, Status: domain.VehicleAvailable}},
			"Pagination": dummyPagination,
		}},
		{"customer_list.html", map[string]interface{}{
			"Customers":  []domain.Customer{{ID: "c-1", Name: "Customer 1", Phone: "9999999999"}},
			"Pagination": dummyPagination,
			"Query":      "",
		}},
		{"customer_list_table.html", map[string]interface{}{
			"Customers":  []domain.Customer{{ID: "c-1", Name: "Customer 1", Phone: "9999999999"}},
			"Pagination": dummyPagination,
		}},
		{"invoice_list.html", map[string]interface{}{
			"Invoices":     []invoiceapp.InvoiceResponseDTO{sampleInvoiceDTO},
			"Pagination":   dummyPagination,
			"Query":        "",
			"StatusFilter": "",
		}},
		{"invoice_list_table.html", map[string]interface{}{
			"Invoices":   []invoiceapp.InvoiceResponseDTO{sampleInvoiceDTO},
			"Pagination": dummyPagination,
		}},
		{"payment_list.html", map[string]interface{}{
			"Payments":   []paymentapp.PaymentResponseDTO{samplePaymentDTO},
			"Pagination": dummyPagination,
			"Method":     "",
		}},
		{"payment_list_table.html", map[string]interface{}{
			"Payments":   []paymentapp.PaymentResponseDTO{samplePaymentDTO},
			"Pagination": dummyPagination,
		}},
		{"driver_list.html", map[string]interface{}{
			"Drivers":      []driverapp.DriverResponseDTO{sampleDriverDTO},
			"Pagination":   dummyPagination,
			"Query":        "",
			"StatusFilter": "",
		}},
		{"driver_list_table.html", map[string]interface{}{
			"Drivers":    []driverapp.DriverResponseDTO{sampleDriverDTO},
			"Pagination": dummyPagination,
		}},
		{"user_list.html", map[string]interface{}{
			"Users":        []repository.UserWithRole{{ID: domain.UserID("u-1"), Name: "User 1", Email: "u1@example.com", RoleName: string(domain.RoleAdmin), Status: string(domain.UserStatusActive)}},
			"Pagination":   dummyPagination,
			"Query":        "",
			"StatusFilter": "",
		}},
		{"user_list_table.html", map[string]interface{}{
			"Users":      []repository.UserWithRole{{ID: domain.UserID("u-1"), Name: "User 1", Email: "u1@example.com", RoleName: string(domain.RoleAdmin), Status: string(domain.UserStatusActive)}},
			"Pagination": dummyPagination,
		}},
		{"route_list.html", map[string]interface{}{
			"Routes":     []domain.Route{{ID: "r-1", Source: "Mumbai", Destination: "Pune", Distance: 150, EstimatedHours: 3.5, StandardFare: 4500}},
			"Pagination": dummyPagination,
			"Query":      "",
		}},
		{"route_list_table.html", map[string]interface{}{
			"Routes":     []domain.Route{{ID: "r-1", Source: "Mumbai", Destination: "Pune", Distance: 150, EstimatedHours: 3.5, StandardFare: 4500}},
			"Pagination": dummyPagination,
		}},
		{"audit_logs_list.html", map[string]interface{}{
			"AuditLogs":  []map[string]interface{}{{"CreatedAt": time.Now(), "UserName": "Admin", "Action": "create", "TableName": "vehicles", "RecordID": "veh-1"}},
			"Pagination": dummyPagination,
			"Query":      "",
		}},
		{"audit_logs_list_table.html", map[string]interface{}{
			"AuditLogs":  []map[string]interface{}{{"CreatedAt": time.Now(), "UserName": "Admin", "Action": "create", "TableName": "vehicles", "RecordID": "veh-1"}},
			"Pagination": dummyPagination,
		}},
		{"driver_view.html", buildTemplateData(PageData{
			Title: "View Driver",
			Extra: map[string]interface{}{"Driver": sampleDriverDTO},
		})},
		{"trip_view.html", buildTemplateData(PageData{
			Title: "View Trip",
			Extra: map[string]interface{}{"Trip": sampleTripDTO, "PODFiles": []podFileItem{}},
		})},
		{"invoice_view.html", buildTemplateData(PageData{
			Title: "View Invoice",
			Extra: map[string]interface{}{"Invoice": sampleInvoiceDTO},
		})},
		{"payment_view.html", buildTemplateData(PageData{
			Title: "View Payment",
			Extra: map[string]interface{}{"Payment": samplePaymentDTO},
		})},
		{"booking_view.html", buildTemplateData(PageData{
			Title: "View Booking",
			Extra: map[string]interface{}{"Booking": sampleBookingDTO},
		})},
		{"report_trips.html", buildTemplateData(PageData{
			Title: "Trip Report",
			Extra: map[string]interface{}{
				"Trips":        []tripapp.TripResponseDTO{sampleTripDTO},
				"TotalTrips":   int64(1),
				"StatusCounts": map[string]int64{"scheduled": 1, "started": 0, "completed": 0},
				"Pagination":   dummyPagination,
			},
		})},
		{"report_drivers.html", buildTemplateData(PageData{
			Title: "Driver Report",
			Extra: map[string]interface{}{"Drivers": []driverapp.DriverResponseDTO{sampleDriverDTO}, "Pagination": dummyPagination},
		})},
		{"report_vehicles.html", buildTemplateData(PageData{
			Title: "Vehicle Report",
			Extra: map[string]interface{}{"Vehicles": []map[string]interface{}{{"RegistrationNumber": "KA-01-HH-1234", "VehicleNumber": "V1", "VehicleType": "truck", "Capacity": "10 ton", "Status": "available"}}, "Pagination": dummyPagination},
		})},
		{"report_customers.html", buildTemplateData(PageData{
			Title: "Customer Report",
			Extra: map[string]interface{}{"Customers": []map[string]interface{}{{"Name": "ACME Corp", "Company": strPtr("ACME Ltd"), "Email": "acme@example.com", "Phone": "555-0100"}}, "Pagination": dummyPagination},
		})},
		{"report_pending_payments.html", buildTemplateData(PageData{
			Title: "Pending Payments",
			Extra: map[string]interface{}{"Invoices": []invoiceapp.InvoiceResponseDTO{sampleInvoiceDTO}},
		})},
		{"dashboard.html", buildTemplateData(PageData{
			Title: "Dashboard",
			Extra: map[string]interface{}{
				// Production types (service.DashboardData + repository joins),
				// not application DTOs — the template dereferences *string
				// joins and runs int64 arithmetic on the counts.
				"Stats": service.DashboardData{
					TodaysTripsCount:       1,
					ActiveTripsCount:       1,
					CompletedTripsCount:    0,
					CancelledTripsCount:    0,
					AvailableVehiclesCount: 5,
					AvailableDriversCount:  3,
					PendingPaymentsCount:   2,
					MonthlyRevenue:         15000.0,
					DeltaYesterday:         0,
					UpcomingTrips:          []repository.TripWithJoins{sampleDashboardTrip},
					RecentBookings:         []repository.BookingWithJoins{sampleDashboardBooking},
					RecentPayments:         []repository.PaymentWithInvoice{sampleDashboardPayment},
					PendingInvoices:        []repository.InvoiceWithJoins{sampleDashboardInvoice},
				},
			},
		})},
		{"dashboard.html", buildTemplateData(PageData{
			Title: "Dashboard",
			Extra: map[string]interface{}{
				"DashboardVariant": "B",
				"FeatureEwaybill":  true,
				"FeatureFastag":    true,
				"ChartData": map[string]interface{}{
					"variant":       "B",
					"statusCounts":  map[string]int64{"scheduled": 3, "completed": 1},
					"revenueByDay":  []map[string]interface{}{{"Day": "2026-08-18", "Total": 1200.0}},
					"bookingsByDay": []map[string]interface{}{{"Day": "2026-08-18", "Count": 4}},
				},
				"Stats": service.DashboardData{
					TodaysTripsCount:       4,
					ActiveTripsCount:       3,
					CompletedTripsCount:    1,
					CancelledTripsCount:    0,
					AvailableVehiclesCount: 5,
					AvailableDriversCount:  3,
					PendingPaymentsCount:   2,
					MonthlyRevenue:         15000.0,
					DeltaYesterday:         1,
					OverdueTrips:           []repository.TripWithJoins{sampleDashboardTrip},
					IdleVehicles:           []domain.Vehicle{{RegistrationNumber: "KA-01-HH-1234", VehicleType: "truck", UpdatedAt: time.Now()}},
					UpcomingTrips:          []repository.TripWithJoins{sampleDashboardTrip},
					RecentBookings:         []repository.BookingWithJoins{sampleDashboardBooking},
					RecentPayments:         []repository.PaymentWithInvoice{sampleDashboardPayment},
					PendingInvoices:        []repository.InvoiceWithJoins{sampleDashboardInvoice},
					Attention: service.AttentionCounts{
						UnassignedBookings: 2,
						MaintenanceDue:     1,
						OpenAlerts:         3,
					},
				},
			},
		})},
		{"invoice_line_items.html", buildTemplateData(PageData{
			Title: "Invoice Line Items",
			Extra: map[string]interface{}{
				"Invoice":      sampleInvoiceDTO,
				"Customer":     map[string]string{"Name": "ACME", "GST": "27AAACP0000M1Z9", "State": "27"},
				"IsIntraState": true,
				"LineItems": []LineItemRecord{{
					ID:           "li-1",
					InvoiceID:    "inv-1",
					HSNSACCode:   "996511",
					Description:  "Freight",
					Unit:         "NOS",
					Quantity:     1,
					Rate:         1000,
					TaxableValue: 1000,
					CGSTRate:     9,
					SGSTRate:     9,
					CGSTAmount:   90,
					SGSTAmount:   90,
					Total:        1180,
				}},
				"HSNCodes": []HSNSACRecord{{Code: "996511", Description: "Freight", Type: "SAC", Rate: 18}},
				"TaxSplit": TaxSplitSummary{TaxableTotal: 1000, IsIntraState: true, Cgst: 90, Sgst: 90, Total: 1180},
			},
		})},
		{"ewaybill_index.html", buildTemplateData(PageData{
			Title: "E-Way Bills",
			Extra: map[string]interface{}{
				"Stats": EWBStats{Total: 1, Active: 1},
				"EWayBills": []EWBListItem{{
					ID:             "ewb-1",
					TripID:         "trip-1",
					TripNumber:     "TRP-001",
					EwbNumber:      "EWB-12345",
					VehicleNumber:  "MH12AB1234",
					FromPlace:      "Mumbai",
					ToPlace:        "Pune",
					GoodsValue:     60000,
					Status:         "active",
					ValidUntil:     time.Now().Add(24 * time.Hour),
					ExtensionCount: 0,
					CreatedAt:      time.Now(),
				}},
				"Trips": []TripOption{{ID: "trip-1", TripNumber: "TRP-001", Source: "Mumbai", Destination: "Pune"}},
			},
		})},
		{"ewaybill_detail.html", buildTemplateData(PageData{
			Title: "EWB Detail",
			Extra: map[string]interface{}{
				"EWayBill": &ewaybill.EWayBillRecord{
					ID:             "ewb-1",
					TripID:         "trip-1",
					EwbNumber:      "EWB-12345",
					FromPlace:      "Mumbai",
					FromStateCode:  "27",
					ToPlace:        "Pune",
					ToStateCode:    "27",
					GoodsValue:     60000,
					Distance:       150,
					DocType:        "INV",
					DocNo:          "INV-001",
					DocDate:        "2026-08-19",
					Status:         "active",
					GenMode:        "MANUAL",
					ValidUntil:     time.Now().Add(24 * time.Hour),
					ExtensionCount: 0,
					CreatedAt:      time.Now(),
				},
				"Events": []EWBEventRecord{{
					ID:        "ev-1",
					EwbNumber: "EWB-12345",
					TripID:    "trip-1",
					EventType: "PART_A_GENERATED",
					Payload:   "{}",
					CreatedBy: "system",
					CreatedAt: time.Now(),
				}},
			},
		})},
		{"settlement_list.html", buildTemplateData(PageData{
			Title: "Driver Settlements",
			Extra: map[string]interface{}{
				"Settlements": []service.DriverSettlementRecord{{
					ID:               "stl-1",
					TripID:           "trip-1",
					DriverID:         "drv-1",
					GrossFare:        10000,
					CommissionAmount: 1000,
					AdvancesKharcha:  500,
					Deductions:       200,
					TDSRate:          1.0,
					TDSAmount:        100,
					NetPayout:        8200,
					RateModel:        "FIXED_PER_TRIP",
					Status:           "pending",
					CreatedAt:        time.Now(),
				}},
				"TotalPending": 8200.0,
				"TotalPaid":    0.0,
				"AvgPayout":    8200.0,
				"TotalCount":   1,
				"StatusFilter": "",
			},
		})},
		{"settlement_view.html", buildTemplateData(PageData{
			Title: "Settlement Details",
			Extra: map[string]interface{}{
				"Settlement": &service.DriverSettlementRecord{
					ID:               "stl-1",
					TripID:           "trip-1",
					DriverID:         "drv-1",
					GrossFare:        10000,
					CommissionAmount: 1000,
					AdvancesKharcha:  500,
					Deductions:       200,
					TDSRate:          1.0,
					TDSAmount:        100,
					NetPayout:        8200,
					RateModel:        "FIXED_PER_TRIP",
					Status:           "pending",
					CreatedAt:        time.Now(),
				},
				"Lines": []service.SettlementLine{{
					ID:           "line-1",
					SettlementID: "stl-1",
					TripID:       "trip-1",
					LineType:     "gross_fare",
					Label:        "Trip Gross Fare",
					Amount:       10000,
					CreatedAt:    time.Now(),
				}},
			},
		})},
		{"settlement_batches.html", buildTemplateData(PageData{
			Title: "Settlement Batches",
			User:  &auth.SessionData{UserID: "u-1", Role: "admin"},
			Extra: map[string]interface{}{
				"Batches": []settlementDomain.SettlementBatch{{
					ID:          "sbat-1",
					BatchNumber: "SB|drv-1|20260101|20260131",
					PayeeID:     "drv-1",
					PeriodFrom:  time.Now(),
					PeriodTo:    time.Now().Add(30 * 24 * time.Hour),
					Status:      settlementDomain.BatchPendingApproval,
					TotalMinor:  12345,
					LineCount:   2,
					CreatedBy:   "u-maker",
					CreatedAt:   time.Now(),
				}},
				"StatusFilter": "",
			},
		})},
		{"settlement_batch_view.html", buildTemplateData(PageData{
			Title: "Settlement Batch",
			User:  &auth.SessionData{UserID: "u-1", Role: "admin"},
			Extra: map[string]interface{}{
				"Batch": &settlementDomain.SettlementBatch{
					ID:          "sbat-1",
					BatchNumber: "SB|drv-1|20260101|20260131",
					PayeeID:     "drv-1",
					PeriodFrom:  time.Now(),
					PeriodTo:    time.Now().Add(30 * 24 * time.Hour),
					Status:      settlementDomain.BatchPendingApproval,
					TotalMinor:  12345,
					LineCount:   1,
					CreatedBy:   "u-maker",
					CreatedAt:   time.Now(),
				},
				"Lines": []settlementDomain.SettlementBatchLine{{
					ID:          "sbl-1",
					BatchID:     "sbat-1",
					SourceType:  "other",
					SourceRef:   "driver_settlement:stl-1",
					Description: "Settlement stl-1",
					AmountMinor: 12345,
					Currency:    "INR",
					CreatedAt:   time.Now(),
				}},
			},
		})},
		{"ewaybill_card.html", map[string]interface{}{
			"User":   &auth.SessionData{UserID: "u-1", Role: "admin"},
			"Trip":   map[string]string{"ID": "trip-1"},
			"TripID": "trip-1",
			"EWayBill": &ewaybill.EWayBillRecord{
				ID:             "ewb-1",
				TripID:         "trip-1",
				EwbNumber:      "EWB-12345",
				FromPlace:      "Mumbai",
				ToPlace:        "Pune",
				Status:         "active",
				ValidUntil:     time.Now().Add(24 * time.Hour),
				VehicleNumber:  &sampleReg,
				ExtensionCount: 0,
			},
		}},
		{"scorecard_leaderboard.html", buildTemplateData(PageData{
			Title: "Driver Scorecard",
			Extra: map[string]interface{}{
				"Leaderboard": []service.LeaderboardRow{{
					DriverID:   "d1",
					DriverCode: "DRV-001",
					DriverName: "John Doe",
					Score:      88.5,
					Tier:       "A",
					EventCount: 10,
					Sparkline:  "<svg></svg>",
				}},
				"Stats": service.ScorecardStats{
					TotalDrivers: 1,
					TierA:        1,
					TierB:        0,
					TierC:        0,
					AvgScore:     88.5,
				},
			},
		})},
		{"scorecard_table.html", map[string]interface{}{
			"Leaderboard": []service.LeaderboardRow{{
				DriverID:   "d1",
				DriverCode: "DRV-001",
				DriverName: "John Doe",
				Score:      88.5,
				Tier:       "A",
				EventCount: 10,
				Sparkline:  "<svg></svg>",
			}},
			"Stats": service.ScorecardStats{TotalDrivers: 1, AvgScore: 88.5},
		}},
		{"scorecard_driver.html", buildTemplateData(PageData{
			Title: "Driver Scorecard",
			Extra: map[string]interface{}{
				"Detail": &service.DriverDetail{
					DriverID:   "d1",
					DriverCode: "DRV-001",
					DriverName: "John Doe",
					Score:      88.5,
					Tier:       "A",
					EventCount: 10,
					History: []service.ScorePoint{{
						Score:     88.5,
						PeriodEnd: time.Now(),
						Tier:      "A",
					}},
				},
			},
		})},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tTmpl := tmpl.Lookup(tc.name)
			if tTmpl == nil {
				t.Fatalf("Template %s not found", tc.name)
			}
			var buf bytes.Buffer
			if err := tTmpl.Execute(&buf, tc.data); err != nil {
				t.Fatalf("Failed to execute template %s: %v", tc.name, err)
			}
		})
	}
}

func TestRenderFragment_ListTables(t *testing.T) {
	tmpl, err := parseTemplates(&mockAuthSvc{})
	require.NoError(t, err)

	app := &App{Templates: tmpl}
	tables := []string{
		"vehicle_list_table.html",
		"customer_list_table.html",
		"invoice_list_table.html",
		"driver_list_table.html",
		"user_list_table.html",
		"route_list_table.html",
		"payment_list_table.html",
		"trip_list_table.html",
		"audit_logs_list_table.html",
		"booking_list_table.html",
		"tenants_list_table.html",
	}

	for _, tbl := range tables {
		t.Run(tbl, func(t *testing.T) {
			w := httptest.NewRecorder()
			app.renderFragment(w, nil, tbl, map[string]interface{}{})
			assert.Equal(t, 200, w.Code)
			assert.NotEmpty(t, w.Body.String())
		})
	}
}

func TestCanTemplateFunc(t *testing.T) {
	mockAuth := &mockAuthSvc{
		allowed: map[string]bool{
			"admin-1:users:read":       true,
			"dispatcher-1:trips:write": true,
		},
	}

	canFunc := func(user interface{}, resource string, action string) bool {
		if user == nil {
			return false
		}
		var uid string
		switch u := user.(type) {
		case *auth.SessionData:
			if u == nil {
				return false
			}
			uid = u.UserID
		case auth.SessionData:
			uid = u.UserID
		case string:
			uid = u
		default:
			return false
		}
		return mockAuth.Can(uid, resource, action)
	}

	funcMap := template.FuncMap{"can": canFunc}

	// Case 1: SessionData with allowed perm
	var buf1 bytes.Buffer
	t1, err := template.New("test1").Funcs(funcMap).Parse(`{{if can .User "users" "read"}}ALLOWED{{else}}DENIED{{end}}`)
	require.NoError(t, err)
	err = t1.Execute(&buf1, map[string]interface{}{
		"User": &auth.SessionData{UserID: "admin-1", Role: "admin"},
	})
	require.NoError(t, err)
	assert.Equal(t, "ALLOWED", buf1.String())

	// Case 2: SessionData with denied perm
	var buf2 bytes.Buffer
	t2, err := template.New("test2").Funcs(funcMap).Parse(`{{if can .User "users" "write"}}ALLOWED{{else}}DENIED{{end}}`)
	require.NoError(t, err)
	err = t2.Execute(&buf2, map[string]interface{}{
		"User": &auth.SessionData{UserID: "admin-1", Role: "admin"},
	})
	require.NoError(t, err)
	assert.Equal(t, "DENIED", buf2.String())

	// Case 3: string UserID with allowed perm
	var buf3 bytes.Buffer
	t3, err := template.New("test3").Funcs(funcMap).Parse(`{{if can .User "trips" "write"}}ALLOWED{{else}}DENIED{{end}}`)
	require.NoError(t, err)
	err = t3.Execute(&buf3, map[string]interface{}{
		"User": "dispatcher-1",
	})
	require.NoError(t, err)
	assert.Equal(t, "ALLOWED", buf3.String())
}

func TestLayoutNoHardcodedAdminRole(t *testing.T) {
	content, err := os.ReadFile("internal/templates/layout.html")
	if err != nil {
		content, err = os.ReadFile("../templates/layout.html")
	}
	require.NoError(t, err)

	assert.NotContains(t, string(content), `eq .User.Role "admin"`, "layout.html should not contain hardcoded role check")
}

func TestRenderError_LayoutVersion(t *testing.T) {
	if cwd, _ := os.Getwd(); filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}
	tmpl, err := parseTemplates(&mockAuthSvc{})
	require.NoError(t, err)

	app := &App{Templates: tmpl}
	w := httptest.NewRecorder()

	user := &auth.SessionData{UserID: "u-1", Role: "admin", Name: "Admin User"}
	app.renderError(w, http.StatusInternalServerError, "Test Error Title", "Detailed error message here", user)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "Test Error Title")
	assert.Contains(t, body, "Detailed error message here")
	assert.NotContains(t, body, "can't evaluate field Version", "renderError should not produce template Version evaluation error")
}

func TestNotFoundHandler_HTML(t *testing.T) {
	if cwd, _ := os.Getwd(); filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}
	tmpl, err := parseTemplates(&mockAuthSvc{})
	require.NoError(t, err)

	app := &App{Templates: tmpl}
	req := httptest.NewRequest(http.MethodGet, "/some-non-existent-page", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	ctx := context.WithValue(req.Context(), auth.ContextReqID, "req-test-404")
	req = req.WithContext(ctx)

	w := httptest.NewRecorder()
	app.NotFoundHandler(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "404")
	assert.Contains(t, body, "Page Not Found")
	assert.Contains(t, body, "ERR_PAGE_NOT_FOUND")
	assert.Contains(t, body, "req-test-404")
	assert.Contains(t, body, "/some-non-existent-page")
	assert.NotContains(t, body, "sidebar-shell")
	assert.NotContains(t, body, "Logout")
}

func TestNotFoundHandler_API(t *testing.T) {
	if cwd, _ := os.Getwd(); filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}
	tmpl, err := parseTemplates(&mockAuthSvc{})
	require.NoError(t, err)

	app := &App{Templates: tmpl}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/unknown-endpoint", nil)
	ctx := context.WithValue(req.Context(), auth.ContextReqID, "req-api-404")
	req = req.WithContext(ctx)

	w := httptest.NewRecorder()
	app.NotFoundHandler(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var res map[string]map[string]interface{}
	err = json.Unmarshal(w.Body.Bytes(), &res)
	require.NoError(t, err)

	errObj := res["error"]
	require.NotNil(t, errObj)
	assert.Equal(t, "ERR_PAGE_NOT_FOUND", errObj["code"])
	assert.Equal(t, "req-api-404", errObj["request_id"])
	assert.Equal(t, "/api/v1/unknown-endpoint", errObj["path"])
}

func TestMethodNotAllowedHandler_HTML(t *testing.T) {
	if cwd, _ := os.Getwd(); filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}
	tmpl, err := parseTemplates(&mockAuthSvc{})
	require.NoError(t, err)

	app := &App{Templates: tmpl}
	req := httptest.NewRequest(http.MethodPatch, "/dashboard", nil)
	req.Header.Set("Accept", "text/html")
	ctx := context.WithValue(req.Context(), auth.ContextReqID, "req-405")
	req = req.WithContext(ctx)

	w := httptest.NewRecorder()
	app.MethodNotAllowedHandler(w, req)

	assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "405")
	assert.Contains(t, body, "Method Not Allowed")
	assert.Contains(t, body, "ERR_METHOD_NOT_ALLOWED")
}

func TestRenderErrorInfo_WithModelAndCode(t *testing.T) {
	if cwd, _ := os.Getwd(); filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}
	tmpl, err := parseTemplates(&mockAuthSvc{})
	require.NoError(t, err)

	app := &App{Templates: tmpl}
	req := httptest.NewRequest(http.MethodGet, "/trips/invalid-id", nil)
	req.Header.Set("Accept", "text/html")
	ctx := context.WithValue(req.Context(), auth.ContextReqID, "req-trip-err")
	req = req.WithContext(ctx)

	w := httptest.NewRecorder()
	app.renderErrorInfo(w, req, ErrorInfo{
		StatusCode: http.StatusNotFound,
		Title:      "Trip Not Found",
		Message:    "The requested trip TRIP-999 was not found in the system.",
		Model:      "Trip",
		ErrorCode:  "ERR_TRIP_NOT_FOUND",
	})

	assert.Equal(t, http.StatusNotFound, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "Trip Not Found")
	assert.Contains(t, body, "ERR_TRIP_NOT_FOUND")
	assert.Contains(t, body, "Trip")
	assert.Contains(t, body, "req-trip-err")
}

func TestHandleShareIndex_PublicVsAuth(t *testing.T) {
	if cwd, _ := os.Getwd(); filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}
	tmpl, err := parseTemplates(&mockAuthSvc{})
	require.NoError(t, err)

	app := &App{Templates: tmpl}
	shareH := NewShareHandlers(app, nil)

	// Public visitor visiting /share without token
	reqGuest := httptest.NewRequest(http.MethodGet, "/share", nil)
	reqGuest.Header.Set("Accept", "text/html")
	wGuest := httptest.NewRecorder()
	shareH.HandleShareIndex(wGuest, reqGuest)

	assert.Equal(t, http.StatusNotFound, wGuest.Code)
	assert.Contains(t, wGuest.Body.String(), "Share Link Required")
	assert.Contains(t, wGuest.Body.String(), "ERR_SHARE_TOKEN_MISSING")

	// Authenticated user visiting /share -> redirect to /shares
	reqAuth := httptest.NewRequest(http.MethodGet, "/share", nil)
	ctxAuth := context.WithValue(reqAuth.Context(), auth.ContextUser, &auth.SessionData{
		UserID: "usr-123",
		Role:   "operator",
	})
	reqAuth = reqAuth.WithContext(ctxAuth)
	wAuth := httptest.NewRecorder()
	shareH.HandleShareIndex(wAuth, reqAuth)

	assert.Equal(t, http.StatusSeeOther, wAuth.Code)
	assert.Equal(t, "/shares", wAuth.Header().Get("Location"))
}
