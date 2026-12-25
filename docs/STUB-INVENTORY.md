# Integration Stub Inventory

Every external dependency in this repo, what happens when it is unconfigured,
and what it takes to make it real. Unconfigured paths fail closed - none of
them fake a success result.

Last reviewed: 2026-12-21 (after the FleetX parity program).

## How to read this

- **Gate** - the config/env that switches the integration on.
- **Unconfigured behaviour** - what the product does today without it.
- **To complete** - what must be supplied (credentials, hardware, partner docs).

## Payments

| Area | Gate | Unconfigured behaviour | To complete |
|---|---|---|---|
| Razorpay orders/verify | `RAZORPAY_KEY_ID`, `RAZORPAY_KEY_SECRET` | Public payment page returns 503 "razorpay not configured"; no order is created | Merchant credentials + webhook secret |
| Payouts (RazorpayX) | `RAZORPAYX_KEY_ID`, `RAZORPAYX_KEY_SECRET`, `PAYOUT_WEBHOOK_SECRET` | Settlement batches stay approved; no payout is sent | Payout account credentials |

## Messaging and voice

| Area | Gate | Unconfigured behaviour | To complete |
|---|---|---|---|
| WhatsApp | `WHATSAPP_PROVIDER` (default `mock`), provider keys | Messages are recorded in `comm_outbox` as mock-sent; nothing leaves the server | BSP account (Gupshup/Meta/Evolution) |
| SMS | `SMS_PROVIDER=avandab` (`https://sms.avandab.com/v1/sms`, `SMS_GATEWAY_API_KEY`, optional `SMS_GATEWAY_SIM_SLOT`) or `msg91`/`twilio`/`fast2sms`/`webhook` | Rows queue in `comm_outbox` (`channel = 'sms'`); fails closed until `SMS_GATEWAY_API_KEY` (or another provider's creds) is set | Set `SMS_PROVIDER=avandab` + `SMS_GATEWAY_API_KEY` in env (and verify SIM balance) |
| Email | SMTP settings | Email rows queue/fail with a logged error; in-app notifications still work | SMTP credentials |
| AI voice calls / IVR | Telephony provider credentials | `calljobs` provider stub returns `ErrProviderNotConfigured`; no call is placed | Twilio-compatible account + number + TTS voice |
| In-cab voice / push-to-talk | Device firmware | Queue and delivery ledger work; no device plays audio | Devices with speaker/mic firmware |

## Telematics and hardware

| Area | Gate | Unconfigured behaviour | To complete |
|---|---|---|---|
| GPS ingest (GT06/AIS-140/Teltonika) | Device TCP/MQTT ports | Works with real devices; no hardware in CI | Devices on the field network |
| FOTA | Device protocol | Campaign/job state machine works; no firmware is delivered | Devices with an OTA protocol and firmware binaries |
| Cargo e-locks | Lock hardware protocol | Registry, rules and events work; no lock is commanded | E-lock vendor protocol and devices |
| Vehicle lockdown / immobilizer | Device command transport | Command lifecycle and approvals work; nothing is sent to a vehicle | Telematics unit supporting engine cut with a safe-stop procedure |
| Dashcam live streaming | `VIDEO_MEDIA_SERVER_URL` | `StartLivestream` reports "livestream media server is not configured" | Media server (HLS/RTSP/WebRTC) |

## AI and detection

| Area | Gate | Unconfigured behaviour | To complete |
|---|---|---|---|
| Dashcam DMS/ADAS detection (fatigue, phone, lane, face-match) | Edge AI on the camera | Events can be ingested, scored, reviewed and coached; no detection runs in this repo | AI-enabled camera hardware |
| Gaze/head-pose | Camera firmware | Columns and validation exist; values only arrive from a device | Firmware that emits them |
| OCR | `OCR_PROVIDER` (default `mock`; `http` and `alibaba` supported) | Mock returns deterministic demo data | A real OCR endpoint or Alibaba credentials |
| AI assistant | LLM provider settings | Router falls back to keyword routing; agent still works with rules | LLM API key |

## Compliance and ERP

| Area | Gate | Unconfigured behaviour | To complete |
|---|---|---|---|
| Vahan | Partner credentials | Client is a mock; no real lookup | Vahan API access |
| GSTN (tax verify, GSTR-1 summary, e-invoice) | GSTN credentials / NIC crypto | Provider is mock by default; no live filing | GSTN API credentials and certificates |
| E-way bill | GSTN credentials | Generation/monitoring logic runs against the mock provider | NIC e-way bill API access |
| FASTag | NPCI/issuer access | Mock provider; no live toll data | FASTag issuer integration |
| SAP | `INTEGRATION_SAP_ENDPOINT`, `INTEGRATION_SAP_API_KEY`, `INTEGRATION_SAP_ENABLED` | Sync UI works; every push/pull fails with "not configured" | SAP endpoint and credentials |
| Tally | Configured XML endpoint | Live client; without an endpoint it errors cleanly | Reachable Tally endpoint |

## Maps, auth and platform

| Area | Gate | Unconfigured behaviour | To complete |
|---|---|---|---|
| Map tiles | `MAP_TILE_PROVIDER` (default `google`) | Falls back to OSM tiles | Google Maps key for Google tiles |
| Turnstile | `TURNSTILE_SECRET_KEY`, site key | Verifier reports "not configured"; login/register proceed without CAPTCHA in development | Cloudflare Turnstile keys |
| Google sign-in | `GOOGLE_CLIENT_ID/SECRET/REDIRECT_URL` | Button redirects with "Google sign-in is not configured" | Google OAuth client |
| Push notifications | `FCM_SERVICE_ACCOUNT` | Push rows are logged as unsent; in-app notifications still work | Firebase service account |

## What this means

The platform's operations, money, compliance, tenancy and reporting software is
real and tested on SQLite plus a Postgres migration mirror. The rows above are
the honest boundary: they need devices, partner accounts or credentials that
cannot be created in code.
