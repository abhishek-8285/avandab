# Mobile E2E (Playwright)

Browser E2E specs that drive the real Expo web export against a fully mocked Go
backend (`page.route()`), so every feature is verified from UI to network
contract:

| Spec | Covers |
| --- | --- |
| `driver-lifecycle.e2e.ts` | launch → injected login → dispatch → trip card → open trip → expense contract |
| `support.e2e.ts` | Profile → Help & Support → create ticket (subject/category/message) → POST body → list refresh |
| `dispatch-offers.e2e.ts` | offer card from GET /offers → Accept → POST /commands with ACCEPT_OFFER + offer id |
| `document-vault.e2e.ts` | Profile → Document Vault → 11 category cards → upload via file input → multipart POST → UPLOADED |
| `button-sweep.e2e.ts` | every button on every reachable screen (auth, main tabs, profile, vault, support, expense, voice kharcha, e-POD, active nav, manager cockpit): pressed once with mocked APIs, asserting no crash/ErrorBoundary and an observable effect where one exists |
| `auth.e2e.ts` | invalid login → server error shown, no session persisted |

Shared session injection and API/websocket mocking live in `helpers.ts`.
`fixtures/sample-doc.png` is the small (12 KB) valid PNG used to drive the
document file input.

## Prerequisites

1. Dependencies installed in `mobile/` (`npm ci`) and a Chromium browser for
   Playwright: `npx playwright install chromium`.
2. A static web export must exist: `cd mobile && npm run build:web`
   (= `expo export --platform web --output-dir dist-web`). The export uses
   `web-shims/` (aliased in `metro.config.js` for web only) so browser builds
   work: localStorage-backed `expo-secure-store` and a serialized `expo-sqlite`.

## Run

```bash
npm run e2e        # = playwright test --config=e2e/playwright.config.ts
```

The config serves `dist-web/` on http://localhost:8099 via
`e2e/static-server.cjs` (`reuseExistingServer: true`, with the COOP/COEP headers
expo-sqlite needs). Auth is injected into localStorage before app boot, so the
authenticated driver navigator renders directly. Without a web export the specs
skip green. Websockets are mocked too: the real MQTT broker connection leaks
sockets across repeated runs in one browser and causes
`net::ERR_INSUFFICIENT_RESOURCES`.

## Known web gaps

- None for document upload: the browser file input is driven through
  Playwright's `filechooser` event, and `documentUploadApi` resolves the
  browser URI to a real Blob before building the multipart body (the
  `expo-file-system` `File` part only works on native).

## Status

Runs locally (`--repeat-each=3` green). Not wired into CI.
