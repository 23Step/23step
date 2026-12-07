# Commercial & Enterprise Licensing

23step follows an **open-core** licensing model in a single repository:

| Component | Path / Image | License | Price |
|---|---|---|---|
| **23step CLI, local `23step serve`, Desktop Overlay & agent hooks** | `cli/`, `desktop/`, `integrations/` | **GNU AGPL-3.0** ([`LICENSE`](LICENSE)) | Free |
| **23step Self-Hosted Core Server** (replay, search, unlimited local users, OAuth 2.1 MCP, direct CodeStamp PR badges, BYOK LastLook) | `server/internal/` · `ghcr.io/23step/23step` (default build) | **GNU AGPL-3.0** ([`LICENSE`](LICENSE)) | Free |
| **23step Enterprise Edition (`ee`)** (Generic OIDC, Trusted Auth Proxy, Microsoft Entra ID SSO, Cloud Badge Relay, Shared Team Brain, Attest SOC 2 / GDPR / ISO 27001 governance, commercial AI Marketplace plugins) | `server/ee/**`, `**/*_ee.go` · `ghcr.io/23step/23step-ee` (`-tags ee`) | **23step Enterprise License** ([`server/ee/LICENSE`](server/ee/LICENSE)) | Paid (`STEP23_LICENSE_KEY`) |

## When you need a commercial license

1. **Enterprise features (`server/ee/`):** Running Enterprise SSO (Okta / Keycloak / Authentik / Generic OIDC, Trusted Auth Proxy, Microsoft Entra ID), Cloud Badge Relay for firewalled GitHub/GitLab PR badges (requires an active Enterprise plan on `api.23step.com` plus `-tags ee`), Shared Team Brain, Attest governance, or the commercial AI Marketplace plugin suite in production on your own infrastructure requires a signed offline `STEP23_LICENSE_KEY` (zero phone-home required — works in air-gapped VPCs).
2. **AGPL-3.0 waiver:** If your organization's legal or compliance policy prohibits running GNU AGPL-3.0 software, or you wish to distribute modified versions of 23step without sharing source code under AGPL-3.0, you can purchase a commercial license exception covering the entire codebase.

## Offline license keys (`STEP23_LICENSE_KEY`)

Enterprise licenses are signed offline with Ed25519 (`st23lic_v1.<payload>.<sig>`):

- Pass via `STEP23_LICENSE_KEY` or mount as a secret file via `STEP23_LICENSE_KEY_FILE`.
- Zero external telemetry or license-server phone-home required.
- Includes a 30-day renewal grace period by default (logged as a warning) so deployments never break mid-renewal.
- If a license is missing or expires past its grace period, core AGPL-3.0 replay, unlimited local email/password users, MCP, CodeStamp, and BYOK LastLook remain accessible — your session data is never locked out.

## Contact

- Plans & pricing: [https://23step.com/pricing](https://23step.com/pricing)
- Enterprise licensing & AGPL waivers: [support@23step.com](mailto:support@23step.com)
