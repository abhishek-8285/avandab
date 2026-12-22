# FleetX Parity Audit

Per-feature verification of FleetX (fleetx.ai) capabilities against this repo.
Unlike the marketing comparison, every row here was checked against the
**current code**, not docs: a feature is COMPLETED only when a working
end-to-end software path exists.

Date: 2026-12-21 · branch `feat/low-fuel-alerts` · verified by five independent
read-only audit agents, one per product family.

## Verdict scale

| Verdict | Meaning |
|---|---|
| COMPLETED | Working end-to-end software path (code + tests). |
| PARTIAL | Some working behaviour, key parts absent. |
| SEAM-ONLY | Named in docs, schema, an interface or a stub - no working behaviour. |
| ABSENT | Nothing found. |

## Totals (129 audited rows; some features appear in two families)

| Family | Rows | Completed | Partial | Seam-only | Absent |
|---|---|---|---|---|---|
| Fuel / EV / sensors / cargo | 18 | 12 | 6 | 0 | 0 |
| Fleet visibility / tracking / safety | 29 | 19 | 10 | 0 | 0 |
| ERP / money / accounting | 23 | 6 | 16 | 1 | 0 |
| TMS / operations documents | 29 | 10 | 16 | 1 | 2 |
| Video / coaching / tyres / lockdown | 30 | 9 | 15 | 4 | 2 |
| **Total at audit** | **129** | **56** | **63** | **6** | **4** |

### Progress since the audit (implementation waves)

24 rows moved to COMPLETED: GSTR-1 file, evidence archive, TPMS, auto-coaching,
30-day monitoring, AI ePOD agent, order intake, forged-document detection,
HOS engine, GPS cornering, AI reports, route/truck P&L, driver payroll, TAT
prediction, predictive maintenance, 3PL client hierarchy, LR document chain,
Zoho sync, UPI/RTGS/bulk payouts, fill-rate optimizer, multi-bill collections
with TDS, control-tower decisioning, payment-request messaging and
truck-aware routing.

| Family | Rows | Completed | Partial | Seam-only | Absent |
|---|---|---|---|---|---|
| **Total now** | **129** | **80** | **45** | **3** | **1** |

The remaining rows are hardware/credential-bound (camera detection models and
talkback, live media server, telephony/TTS, IRNSS, certified devices) or deep
product decisions (AI control-tower decisioning, truck routing profile,
multi-network IoT). See `docs/STUB-INVENTORY.md` for the external boundary.

## Backlog: everything not COMPLETED (73 rows)

### ERP / money
- **GSTR-1 ready download** - SEAM-ONLY. Only an external GSTR-1 summary proxy (`internal/integration/gstn`); no return file generated.
- **Order booking FTL/PTL consignment, challan, job, hire slip** - PARTIAL. Generic booking/trip only.
- **AI operations agent (dispatch)** - PARTIAL. Agent can assign behind approval; dispatch planning is deterministic VRP.
- **Collections agent** - PARTIAL. Working rule-based dunning; no AI layer, no TDS/multi-bill.
- **Reconciliation agent** - PARTIAL. Deterministic matcher with human accept; no agent.
- **Settlement agent** - PARTIAL. Settlement generation real; no AI agent.
- **Payment platform (bulk, maker-checker-approver, UPI/RTGS)** - PARTIAL. RazorpayX payouts + batch maker-checker; no bulk API, UPI or RTGS rail.
- **Collections TDS / multi-bill / dispute rejection** - PARTIAL. Partial payments + disputed outcome only.
- **Auto-settlement when payment lands** - PARTIAL. Invoice status/journal post; driver settlement runs on trip delivery.
- **Payment request links via WhatsApp/email/URL** - PARTIAL. Public pay link + share text; WhatsApp sender mock, no automated send.
- **Tally and Zoho sync** - PARTIAL. Tally live; Zoho `ErrNotImplemented`.
- **Per-trip/route/truck P&L** - PARTIAL. Per-trip only.
- **150+ integrations** - PARTIAL. ~12 adapter families, many mock.
- **Accounting module (GST returns)** - PARTIAL. CoA, journals, trial balance, balance sheet; no GST returns.
- **AI onboarding agent (sheets)** - PARTIAL. Deterministic CSV import for 5 masters; no LLM, no XLSX.
- **Driver payroll (attendance, tripsheet, salary, budget master)** - PARTIAL. Settlement + advances only.
- **Forged receipt detection** - PARTIAL. Duplicate/OCR/GPS/outlier checks; no image tamper detection.

### TMS / operations documents
- **Data standardization into one execution format** - ABSENT.
- **AI ePOD agent** - ABSENT.
- **Forged/tampered document detection** - SEAM-ONLY. GSTIN checksum only; Vahan mock.
- **Order capture from ERP/WMS/email** - PARTIAL. Booking API + SAP accounting sync only.
- **Resource mapping from contracts/RFQs/spot auctions** - PARTIAL. RFQ award does not spawn a trip.
- **AI auto-assignment** - PARTIAL. VRP + manual agent assignment.
- **Fill-rate / empty-return / per-tonne optimizer** - PARTIAL. Backhaul matching, utilization, per-ton billing.
- **Evidence validation** - PARTIAL. POD/OTP, weighbridge math, inspections; no cross-validation.
- **Strict POD payment / ePOD dispute resolution** - PARTIAL. POD gates stop completion; no payment hold or ePOD dispute flow.
- **Route optimization by weight and volume** - PARTIAL. One capacity dimension.
- **Automated dispute follow-ups** - PARTIAL. Dunning + voice escalation; no dispute chain.
- **3PL multi-client** - PARTIAL. Building blocks; no client hierarchy/contracts.
- **AI extraction into LR/job/POD drafts** - PARTIAL. Chat booking + receipt OCR only.
- **Exception-to-task routing** - PARTIAL. IVR call jobs + work orders; no generic router.
- **LR/consignment chain** - PARTIAL. Trip/booking + gate pass; no LR, hire slip, challan, lorry arrival.
- **E-way bill GSTN sync** - PARTIAL. Full lifecycle; NIC client mock by default, no crypto.
- **Rate-chart pricing used for quotes** - PARTIAL. Rate cards serve audit only.
- **Inbound logistics analytics** - PARTIAL. Spot auction real; no trip risk/transporter analytics.
- **Order management indenting** - PARTIAL. Vendor collab, dispatch, load plans; no indenting.

### Tracking / fleet visibility
- **AI control tower** - PARTIAL. Real cockpit; no AI decisioning.
- **Multi-network IoT / remote control** - PARTIAL. MQTT + commands; no eSIM/multi-network.
- **Hardware support** - PARTIAL. AIS-140, OBD/CAN, EV, reefer, e-lock software; no IRNSS/certified hardware.
- **Truckable routes** - PARTIAL. OSRM/VRP; mock provider default, no truck profile.
- **Predictive maintenance** - PARTIAL. Work orders/DTCs real; no prediction model.
- **TAT prediction** - PARTIAL. Deviation alerts + actual yard TAT; no prediction.
- **AI-generated reports** - PARTIAL. Report builder + schedules real; no LLM generation.
- **GPS cornering detection** - PARTIAL. Speeding/braking/acceleration; no cornering.
- **HOS / fatigue detection** - PARTIAL. DMS event classes only; no HOS engine.
- **Multilingual AI voice escalation** - PARTIAL. Ladder + templates; TTS/telephony stub, manual trigger.

### Video / coaching / tyres
- **Two-way driver communication via camera** - ABSENT. PTT is separate.
- **TPMS continuous pressure** - ABSENT. Manual inspection pressure only.
- **Lane departure warning** - SEAM-ONLY. Event constant only.
- **In-cabin smoking detection** - SEAM-ONLY. Event name only.
- **Face-match accountability** - SEAM-ONLY. Event name mapped to a module.
- **Court-admissible archive + AIS-140** - SEAM-ONLY. Clip URL + 90-day purge; no hash/legal hold/custody.
- **AI dashcam dual/cargo CCTV** - PARTIAL. Cargo channel is a constant.
- **DMS/ADAS events** - PARTIAL. Taxonomy + ingest/review; detection is edge hardware.
- **Gaze/head-pose detection** - PARTIAL. Metadata validated + scored; detection camera-side.
- **Cargo tampering (rear cam + door sensor)** - PARTIAL. Door/tamper ledger; no camera evidence.
- **Live HD streaming** - PARTIAL. Session broker only; media server unconfigured.
- **Incident severity ranking** - PARTIAL. Severity assigned; list time-ordered.
- **Auto-assign coaching from event pattern** - PARTIAL. Manual assignment only.
- **30-day post-coaching monitoring** - PARTIAL. Works but 14-day window.
- **Leaderboards/streaks/incentives** - PARTIAL. Leaderboard + bonus; no streaks.
- **Contextual safety score** - PARTIAL. Night only.
- **Tyre lifecycle (branch stock, brand analytics)** - PARTIAL.
- **Battery inventory** - PARTIAL. Generic parts inventory.
- **IVR on cargo-lock tamper** - PARTIAL. Tamper alert raises lockdown; no automatic IVR.

### Fuel / EV / sensors
- **Fuel theft location** - PARTIAL. Volume/driver/fast drops; no lat/lng in fuel events.
- **Machinery engine on/off** - PARTIAL. Manual session open/close, not ignition-driven.
- **Universal sensor compatibility** - PARTIAL. Units/tank capacity; no sensor type/calibration.
- **Reefer loss-claim report** - PARTIAL. Monitoring/certificate; no claim report.
- **OBD/CAN DEF/AdBlue** - PARTIAL. DTCs only.
- **Battery-health prediction** - PARTIAL. SoH + device battery alerts; no degradation model.

## External blockers (see docs/STUB-INVENTORY.md)

Hardware/partner items that cannot become COMPLETED in this repo: dashcam
detection models, camera talkback, TPMS sensors, live video media server,
telephony/TTS provider, IRNSS/e-locks/immobilizer transport, SAP/Vahan/GSTN/
WhatsApp credentials.

## Next steps

1. Implement the software-completable backlog in priority order (GSTR-1 file, court-admissible archive, TPMS ingest, face-match logic, auto voice escalation, 30-day monitoring, auto coaching assignment).
2. Re-audit each family after the wave and update this table.
