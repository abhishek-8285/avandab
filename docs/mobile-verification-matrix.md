# Mobile verification matrix

Working checklist for "is every page and button actually working?".
Source of truth for counts: generated from `mobile/App.tsx` + `mobile/src` on 2026-12-23.

## Inventory

- **119 source files** (`App.tsx` + `src/**/*.ts(x)`, tests excluded)
- **227 interactive elements**: 177 `TouchableOpacity`, 42 `TextInput`, 8 `Modal`
- **26 pages** (screens/routes)
- **40 distinct API calls** from the app

## Page matrix

Legend: unit = Jest suite, e2e = Playwright in `mobile/e2e`, device = verified on the attached Realme RMX3151.

| Page | Unit | E2E | Device |
|---|---|---|---|
| Splash | yes | - | - |
| Get Started | yes | - | - |
| Onboarding intro | yes | - | - |
| Booking schedule | yes | - | - |
| Login | yes | yes | yes |
| Register | yes | - | - |
| Forgot password | yes | - | - |
| QR demo | yes | - | - |
| Main shell + tabs | yes | yes | yes |
| Trips list / Trip history | indirect | yes | yes |
| Dispatch tab + offers feed | yes | yes | yes |
| Khata / wallet | yes | - | yes |
| Expense | yes | yes | yes |
| Profile | yes | yes | yes |
| Document Vault | yes | yes (upload skipped: web FS gap) | yes (2 uploads persisted) |
| Support | yes | yes | yes (ticket created) |
| Active Navigation | indirect | - | yes (pickup→transit→arrive) |
| Delivery / e-POD | yes | - | yes (photo POD → delivered) |
| Voice Kharcha sheet | yes | - | yes |
| Issues | yes | - | - |
| Manager dashboard | yes | - | yes |
| Manager fleet | yes | - | yes |
| Manager live trips | yes | - | yes |
| Manager approvals | yes | - | yes |
| Manager shell + tabs | yes | - | yes |
| Driver onboarding (wizard + 7 steps + hook) | yes | - | - |

## Button verification method

1. Static sweep: every `TouchableOpacity`/`Pressable`/`Button`/`TextInput` extracted from all 119 files; handlers classified (empty / Alert-only placeholder / real).
   - Result 2026-12-23: 0 empty handlers; 1 Alert-only handler left, which is a legitimate confirmation ("Remove receipt?").
2. Unit tests press the buttons per screen (95 suites / 664 tests).
3. Browser e2e plays real flows plus a button sweep (`e2e/button-sweep.e2e.ts`): **143+ presses across 16 screens, 0 crashes, 0 ErrorBoundary hits**, and `e2e/intro-flow.e2e.ts` drives the intro pages that were previously unreachable. Full suite: **17 passed, 0 skipped**.
4. Device checks for screens the browser can't prove (camera, background GPS, MQTT, SQLite, push).
5. Device session-expiry check (2026-12-23, Realme RMX3151): suspend driver mid-session → next bearer call got 401 → one "Session expired" notice over MainScreen, transition to Login, TripPoller stopped, zero server requests in the next 75 s, offline SQLite retained (539 GPS rows, 28 unsynced), restored status → same-account login resumed with row counts intact.

Button-sweep findings, all addressed: voice sheet overflowed with no scroll (now scrollable, max 92% height); icon-only modal close buttons had no accessibility labels (labelled); GetStarted/Onboarding/BookingSchedule/QR demo unreachable (now reachable from Login via ABOUT AVANDAB, QR entry enabled in dev builds).

## Server capability check

Every mobile API call is checked against `openapi.yaml` and the running router.

| Mobile call | Server |
|---|---|
| `/api/v1/drivers/me/trips/{id}/share` | exists (`main.go`), was undocumented → documented |
| `/api/v1/manager/dashboard` | exists (`main.go:1500`), was undocumented → documented |
| `/api/v1/telemetry/mqtt-credentials` (+`/rotate`) | exists (`main.go:1397`), was undocumented → documented |
| `/api/v1/vehicles/{id}` | exists (vehicle API) |
| E-Way Bill (driver) | **added**: `GET /api/v1/trips/{id}/ewaybill` (driver self-scoped, 404 when none) |
| Driver chat | **missing** (support tickets exist and are driver-facing) |

## Open items

- Branded notice system is used across all live screens (only dead legacy files still contain `Alert`).
- Active Navigation now has a unit suite (14 tests) plus device verification.
- Dead duplicates removed: `TripTimeline`, `BottomTabs`, `VoiceExpenseButton`, `system/Button|Input|Header`, `screens/TripsScreen`, `screens/DispatchScreen` and their tests (the inline App shell is the live implementation).
- OTP and signature e-POD variants not exercised on hardware.
- Push needs an FCM project / `projectId`; receipt OCR needs provider credentials.
- Phone USB link drops intermittently, which blocks long on-device flows.
