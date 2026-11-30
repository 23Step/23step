# Security Policy

## Reporting a Vulnerability

Please report security issues privately to **security@23step.com** (or via GitHub Security Advisories on this repository) with reproduction steps and affected versions.

- Initial acknowledgement target: **1 business day**
- Critical/high fix & disclosure target: **7 days**

## Verifying Official Release Binaries

Official `23step` binaries are distributed with:
- **Apple Developer ID signing & notarization** on macOS (`codesign --verify --strict`, `spctl --assess`)
- **OpenPGP RSA-4096 signed APT & RPM repositories** and `SHA256SUMS.asc` (`https://api.23step.com/dist/23step.gpg.asc`)
- **Pinned Ed25519 manifest signatures** (`manifest.json.sig`) and **Sigstore Cosign bundles** (`manifest.json.bundle`, `SHA256SUMS.bundle`)
- **SPDX 2.3 SBOM** (`https://api.23step.com/dist/sbom.spdx.json`)

Run `23step doctor` on any machine to verify binary provenance, signature status, key file permissions, capture guardrails (`.23stepignore` / `23step pause`), and outbound endpoints.
