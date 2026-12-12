# Changelog

All notable changes to this package. Versions follow [semantic versioning](https://semver.org).

## 0.1.0

First release. Generated from version 1.0.0 of the API document (206 operations).

- One client for both audiences: organization tokens (`ca_org_...`) and personal creator tokens (`ca_cre_...`),
  plus the public marketplace reads that need no token.
- A typed method for every operation, grouped as the operation ids are (`client.Campaigns.Program.Check`),
  generated from `openapi/openapi.json`; `client.Request` runs any operation by id.
- Automatic `Idempotency-Key` on every mutating call; retries with exponential backoff and jitter on 429, 5xx
  and network failures, honouring `Retry-After`.
- Typed errors (`*clickambassador.Error`, `errors.Is(err, clickambassador.ErrNotFound)`).
- Iterators over every page of a list (`ListAll`), `WithDryRun`, `WithResponse`, CSV reports.
- Device login (`StartDeviceLogin`, `WaitForDeviceToken`).
