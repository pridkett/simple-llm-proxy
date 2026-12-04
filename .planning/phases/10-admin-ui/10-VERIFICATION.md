---
phase: 10-admin-ui
status: passed
---

# Admin UI browser acceptance

On December 4, 2026, headless Chrome exercised the built Vue frontend and a running proxy with local admin enabled, a disposable SQLite database, and three configured pools. Local upstream fixtures generated HTTP 429 and 503 responses. The event table was seeded with 60 records to exercise both pages.

| Scenario | Browser result |
| --- | --- |
| Layout and navigation | The desktop admin navigation reached all three views. The Pools table rendered green Healthy, red Cooldown, and amber Backoff badges. Mobile navigation worked at 390 px. A separate browser check supplied a non-admin identity fixture and verified the three admin links were hidden. |
| Pool refresh | Two consecutive status responses were 15.003 seconds apart. The displayed age advanced, Pause suppressed the next refresh, and Resume fetched immediately and displayed zero seconds. |
| Webhook management | Created a disabled webhook with an event and secret, edited its URL, reloaded to verify persistence, and confirmed deletion. The YAML entry offered no management actions. |
| Event filtering and pagination | Previous was disabled on page one. Next and Previous updated the range. Filtering returned only Provider Failover rows and clearing the filter restored the full result. |
| Event details | A row expanded to show the formatted Pool Name field and collapsed on the second click. |

The first run exposed two forms after clicking Add Webhook. The create-form sentinel matched the first YAML webhook ID. The corrected view renders one form. [Before](webhook-duplicate.png) · [After](webhook-fixed.png) · [Pool status colors](pools.png)
