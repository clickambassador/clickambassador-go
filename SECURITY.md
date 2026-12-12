# Security

Report a vulnerability in this SDK or in the Click Ambassador API to **security@clickambassador.com**.
Please do not open a public issue for it.

Include what you found, how to reproduce it and the version of the package (`clickambassador.Version`).
We acknowledge reports within two business days and tell you when a fix is released.

Never put an API token (`ca_org_...`, `ca_cre_...`), a conversion secret (`cas_...`) or a device code in an
issue, a pull request or a log. If one leaked, revoke it in the dashboard under Developers, or with
`client.Tokens.Revoke`.

Releases are built by GitHub Actions and carry a build-provenance attestation; verify one with
`gh attestation verify <archive> --repo clickambassador/clickambassador-go`.
