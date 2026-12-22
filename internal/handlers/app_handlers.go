package handlers

// handlerGroups holds App's handler and shared-service fields so app.go stays
// within its line ratchet (handlers-end-state ADR: split at the adapter
// boundary). Fields are promoted, so app.<Handler> keeps working.
type handlerGroups struct {
	// Handler groups
	Auth           *AuthHandlers
	OTP            *OTPHandlers
	Dashboard      *DashboardHandlers
	Users          *UserHandlers
	Drivers        *DriverHandlers
	Vehicles       *VehicleHandlers
	Customers      *CustomerHandlers
	VendorPortal   *VendorPortalHandlers
	Routes         *RouteHandlers
	Bookings       *BookingHandlers
	Trips          *TripHandlers
	Invoices       *InvoiceHandlers
	Payments       *PaymentHandlers
	Reconciliation *ReconciliationHandlers
	Reports        *ReportHandlers
	SettingsH      *SettingsHandlers
	AuditLogs      *AuditLogHandlers
	Contact        *ContactHandlers
	Kharcha        *KharchaHandlers
	Collections    *CollectionHandlers
	EPODExceptions *EPODExceptionHandlers
	Assistant      *AssistantHandlers
	AgentAdmin     *AgentAdminHandlers
	// OpsErrors powers the /ops/errors triage page + /api/v1/errors API (Spec 16 §4, §5.5).
	OpsErrors *OpsErrorsHandler
	// TelemetryDevices powers the device registry / provisioning / quarantine UI.
	TelemetryDevices *TelemetryDeviceHandlers
	// Geofences powers the geofence CRUD + drawing UI (Spec 02 §8).
	Geofences *GeofenceHandlers
	// FuelAudit powers the fuel claim audit queue + review (Spec 03 §6.1).
	FuelAudit *FuelAuditHandlers
	// Scorecard powers the driver scorecard leaderboard + settlement bonus
	// (Spec 03 §6.1, §7).
	Scorecard *ScorecardHandlers
	// Tracking powers the live fleet map page (Spec 04 §1.3).
	Tracking *TrackingHandlers
	// Share powers trip share link generation, public viewing & admin management (Spec 04 §4).
	Share *ShareHandlers
	// MQTTCredentials provisions per-driver broker credentials for the
	// hardened MQTT broker (docs/13 §5.2).
	MQTTCredentials *MQTTCredentialsHandlers
	// Maintenance powers preventive maintenance schedules, DTCs, and records (Spec 04 §6).
	Maintenance *MaintenanceHandlers
	Inspections *InspectionHandlers
	Alerts      *AlertHandlers
	// Compliance handler (Spec 05 §5).
	Compliance *ComplianceHandlers
	// E-Way Bill handler (Spec 07 §2).
	EWayBill *EWayBillHandlers
	// FASTag handler (Spec 07 §5).
	FASTag *FASTagHandlers
	// Accounting sync & reconcile handler (Spec 08 §2.2).
	Accounting *AccountingHandlers
	SAP        *SAPHandlers
	// Settlements handler (Spec 08 §2.1).
	Settlements *SettlementHandlers
	// Payroll powers attendance, tripsheet, salary runs/payslips and budgets
	// (reuses settlements RBAC; payout goes through the settlement rail).
	Payroll *PayrollHandlers
	// Document vault handler (Spec 08 §2.3).
	Documents *DocumentHandlers
	// FilesAPI powers the Fleetbase-style generic file/image upload API.
	FilesAPI *FilesAPIHandlers
	// PNL daily snapshot handler (Spec 16 §2).
	PNL *PNLHandlers
	// Operational alerts handler (Spec 16 §4).
	OpsAlerts *OpsAlertHandlers
	// ABExperiments powers the A/B experiment framework + feature flag API (Spec 16 §5).
	ABExperiments *ExperimentHandlers
	// Founder powers the founder signals + audit visibility layer (Spec 16 §6, §7).
	Founder *FounderHandlers
	// SOS powers the driver panic/emergency SOS endpoint (Phase 8 §P3A).
	SOS *SOSHandlers
	// Facilities powers the facility master catalog (ZFID sync, TMS SOP pp.1-2, B6).
	Facilities *FacilityHandlers
	Yard       *YardHandlers
	// Backhaul powers the return-corridor matching engine and dispatch offers (B7).
	Backhaul *BackhaulHandlers
	// LRDocs powers the transport document chain (LR, hire slip, loading
	// challan, lorry arrival) over the documents RBAC.
	LRDocs *LRDocHandlers
	// AddressBook is the reusable pickup/drop/contact directory (customers RBAC).
	AddressBook *AddressBookHandlers
	// CallJobs is the AI dispatch caller queue (dispatch RBAC).
	CallJobs *CallJobsHandlers
	// CargoLocks is the cargo e-lock registry, ledger and geofence unlock rules
	// (vehicle RBAC, migration 00206).
	CargoLocks *CargoLockHandlers
	// Lockdowns is the approval-gated vehicle lockdown command lifecycle
	// (vehicle RBAC, migration 00223).
	Lockdowns *LockdownHandlers
	// FOTA powers firmware releases, rollout campaigns and device update jobs
	// (telemetry RBAC).
	FOTA *FOTAHandlers
	// VoiceAlerts powers in-cab TTS templates and the playback queue
	// (alerts RBAC).
	VoiceAlerts *VoiceAlertHandlers
	// LowFuel powers the latched low-fuel state console (alerts RBAC).
	LowFuel *LowFuelHandlers
	// VoiceEscalation powers the multilingual escalation ladder (alerts RBAC).
	VoiceEscalation *VoiceEscalationHandlers
	// PTT powers push-to-talk message logging and cab delivery (trips RBAC).
	PTT *PTTHandlers
	// LoadPlan builds and sequences vehicle loads (trips RBAC).
	LoadPlan *LoadPlanHandlers
	// STO powers Stock Transfer Orders and Load Board syndication (B8).
	STO *STOHandlers
	// FuelCards powers commercial fuel cards and accounting sync (B10).
	FuelCards *FuelCardHandlers
	// ESG powers Scope 3 carbon emission snapshots and BRSR reporting (B11).
	ESG *ESGHandlers
	// Tyres powers tyre management, axle tracking, retreading, and CPKM (P3 3.1).
	Tyres *TyreHandlers
	// Inventory powers parts catalog, multi-store stock, purchase bills, and movements (P3 3.2).
	Inventory *InventoryHandlers
	// FreightAudit powers freight audit, rate cards, GPS/weight variance, and deductions (P3 3.3).
	FreightAudit *FreightAuditHandlers
	// DocVerify powers forged/tampered freight document detection (00238).
	DocVerify *DocVerifyHandlers
	// MasterImport powers CSV master imports with mapping templates and
	// per-row validation for vehicles/drivers/customers/routes/freight rates.
	MasterImport *MasterImportHandlers
	// OrderIntake powers multi-source order intake (API, CSV, email webhook)
	// with a per-tenant staging inbox and conversion through the booking service.
	OrderIntake *OrderIntakeHandlers
	// ReportBuilder powers custom fleet report builder and scheduled delivery (P3 3.4).
	ReportBuilder *ReportBuilderHandlers
	// RFQ powers Request For Quotation lane bidding and multi-round counter-offers (P3 3.5).
	RFQ *RFQHandlers
	// ControlTower powers the operations cockpit and multi-stop tracking (P3 3.9).
	ControlTower *ControlTowerHandlers
	// EV powers EV fleet telematics, battery SoC/SoH tracking, and charging sessions (P3 3.10).
	EV *EVHandlers
	// ColdChain powers reefer telematics, thermal excursions, door sensors, and HACCP/GDP compliance (P3 3.11).
	ColdChain *ColdChainHandlers
	// Video powers AI dashcam DMS/ADAS, live stream session brokering, and driver safety coaching (P3 3.12).
	Video *VideoTelematicsHandlers
	// CoachingReports powers weekly auto-generated driver coaching reports (00198).
	CoachingReports *CoachingReportHandlers
	// HOS powers the hours-of-service board, duty records and violations.
	HOS *HOSHandlers
}

// initWaveHandlers wires the handler slices added by the FleetX-parity waves.
// Kept here so app.go stays under its line ratchet.
func (a *App) initWaveHandlers() {
	a.AddressBook = NewAddressBookHandlers(a)
	a.CallJobs = NewCallJobsHandlers(a)
	a.CargoLocks = NewCargoLockHandlers(a)
	a.Lockdowns = NewLockdownHandlers(a)
	a.FOTA = NewFOTAHandlers(a)
	a.VoiceAlerts = NewVoiceAlertHandlers(a)
	a.LowFuel = NewLowFuelHandlers(a)
	a.VoiceEscalation = NewVoiceEscalationHandlers(a)
	a.PTT = NewPTTHandlers(a)
	a.LoadPlan = NewLoadPlanHandlers(a)
	a.HOS = NewHOSHandlers(a)
	a.CoachingReports = NewCoachingReportHandlers(a)
	a.LRDocs = NewLRDocHandlers(a)
}
