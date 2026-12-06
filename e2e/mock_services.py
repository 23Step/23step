#!/usr/bin/env python3
"""Lightweight mock services for self-hosted Docker E2E tests.

Starts two HTTP servers in a single process (zero external dependencies beyond Python stdlib + openssl):
  1. Mock OpenAI-compatible BYOK LLM API (default port 18080)
     - POST /v1/chat/completions  -> returns structured LastLook review JSON
     - GET  /health               -> 200 OK
     - GET  /test/stats           -> call count, last Authorization header, last model
  2. Mock Generic OIDC Identity Provider with real RS256 JWKS & PKCE S256 (default port 18090)
     - GET  /.well-known/openid-configuration
     - GET  /jwks
     - GET  /authorize            -> captures state/nonce/code_challenge and returns code
     - POST /token                -> validates PKCE code_verifier & signs RS256 id_token
     - GET  /health               -> 200 OK
"""

from __future__ import annotations

import base64
import hashlib
import json
import os
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

LLM_PORT = int(os.environ.get("MOCK_LLM_PORT", "18080"))
OIDC_PORT = int(os.environ.get("MOCK_OIDC_PORT", "18090"))
OIDC_ISSUER = os.environ.get("MOCK_OIDC_ISSUER", f"http://mock-services:{OIDC_PORT}").rstrip("/")
OIDC_CLIENT_ID = os.environ.get("MOCK_OIDC_CLIENT_ID", "23step-e2e")

SAMPLE_LASTLOOK_JSON = json.dumps(
    {
        "score": 94,
        "verdict": "Safe to merge",
        "verdict_reason": "Self-hosted BYOK LastLook verified commands, diff scope, and zero secrets leaked.",
        "tldr": "Implemented self-hosted E2E verification flow with clean test pass.",
        "diff_triage": [
            {
                "tier": "must_read",
                "file": "server/auth.go",
                "action": "modified",
                "summary": "Verified OIDC and local authentication boundaries",
                "rationale": "Core authentication path",
                "lines_added": 24,
                "lines_removed": 3,
            }
        ],
        "what_lastlook_caught": [
            {
                "severity": "verified",
                "category": "Verification",
                "title": "Tests executed cleanly",
                "evidence": "pytest / go test exited 0 before push",
                "step_ref": "",
            }
        ],
        "visual_proof": [],
        "diagram": {
            "title": "Self-hosted flow",
            "caption": "Developer CLI to self-hosted server and badge relay",
            "mermaid": "flowchart LR\n  A[23step CLI] --> B[23step Server]\n  B --> C[Badge Relay]",
            "nodes": [
                {"id": "A", "label": "23step CLI", "kind": "actor"},
                {"id": "B", "label": "23step Server", "kind": "verified"},
                {"id": "C", "label": "Badge Relay", "kind": "verified"},
            ],
            "edges": [
                {"from": "A", "to": "B"},
                {"from": "B", "to": "C"},
            ],
        },
        "code_changes": [
            {
                "file": "server/auth.go",
                "action": "modified",
                "tier": "must_read",
                "summary": "Verified self-host auth",
            }
        ],
        "walkthrough": [
            {
                "phase": "Verify",
                "summary": "Ran self-host onboarding tests",
                "outcome": "passed",
            }
        ],
        "background": "Self-hosted E2E LastLook BYOK verification.",
        "decisions": [
            {
                "decision": "Use Cloud Badge Relay",
                "alternative_considered": "Expose internal server publicly",
                "why_chosen": "Keeps corporate server private while rendering GitHub/GitLab PR badges",
                "evidence": "STEP23_BADGE_RELAY_URL",
            }
        ],
    }
)


def b64url(data: bytes) -> str:
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode("ascii")


class RS256Signer:
    """Generates an ephemeral RSA-2048 key using openssl and signs JWTs with RS256."""

    def __init__(self) -> None:
        self._tmp = tempfile.TemporaryDirectory(prefix="mock-oidc-rsa-")
        self.priv_path = os.path.join(self._tmp.name, "priv.pem")
        subprocess.run(
            ["openssl", "genpkey", "-algorithm", "RSA", "-pkeyopt", "rsa_keygen_bits:2048", "-out", self.priv_path],
            check=True,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        mod_out = subprocess.check_output(
            ["openssl", "rsa", "-in", self.priv_path, "-modulus", "-noout"],
            stderr=subprocess.DEVNULL,
        ).decode("ascii").strip()
        hex_mod = mod_out.split("=", 1)[1].strip()
        mod_bytes = bytes.fromhex(hex_mod)
        exp_bytes = (65537).to_bytes(3, "big")
        self.kid = "e2e-rs256-key-1"
        self.jwk = {
            "kty": "RSA",
            "kid": self.kid,
            "use": "sig",
            "alg": "RS256",
            "n": b64url(mod_bytes),
            "e": b64url(exp_bytes),
        }

    def sign_jwt(self, claims: dict) -> str:
        header = {"alg": "RS256", "typ": "JWT", "kid": self.kid}
        signing_input = f"{b64url(json.dumps(header, separators=(',', ':')).encode())}.{b64url(json.dumps(claims, separators=(',', ':')).encode())}"
        proc = subprocess.run(
            ["openssl", "dgst", "-sha256", "-sign", self.priv_path],
            input=signing_input.encode("ascii"),
            capture_output=True,
            check=True,
        )
        return f"{signing_input}.{b64url(proc.stdout)}"


LLM_STATE_LOCK = threading.Lock()
LLM_STATS = {
    "calls": 0,
    "last_auth": "",
    "last_model": "",
    "last_path": "",
}

OIDC_STATE_LOCK = threading.Lock()
OIDC_CODES: dict[str, dict] = {}
SIGNER = RS256Signer()


class MockLLMHandler(BaseHTTPRequestHandler):
    def log_message(self, fmt: str, *args) -> None:
        sys.stderr.write(f"[mock-llm] {fmt % args}\n")

    def _send_json(self, status: int, obj: dict) -> None:
        raw = json.dumps(obj).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self) -> None:
        if self.path == "/health":
            self._send_json(200, {"ok": True, "service": "mock-llm"})
            return
        if self.path == "/test/stats":
            with LLM_STATE_LOCK:
                self._send_json(200, dict(LLM_STATS))
            return
        self._send_json(404, {"error": "not found"})

    def do_POST(self) -> None:
        length = int(self.headers.get("Content-Length", "0"))
        body = self.rfile.read(length) if length > 0 else b"{}"
        try:
            payload = json.loads(body.decode("utf-8"))
        except Exception:
            payload = {}
        with LLM_STATE_LOCK:
            LLM_STATS["calls"] += 1
            LLM_STATS["last_auth"] = self.headers.get("Authorization", "")
            LLM_STATS["last_model"] = str(payload.get("model", ""))
            LLM_STATS["last_path"] = self.path
        self._send_json(
            200,
            {
                "id": "chatcmpl-e2e-1",
                "object": "chat.completion",
                "model": payload.get("model", "e2e-mock-model"),
                "choices": [
                    {
                        "index": 0,
                        "message": {"role": "assistant", "content": SAMPLE_LASTLOOK_JSON},
                        "finish_reason": "stop",
                    }
                ],
                "usage": {
                    "prompt_tokens": 210,
                    "completion_tokens": 115,
                    "total_tokens": 325,
                },
            },
        )


class MockOIDCHandler(BaseHTTPRequestHandler):
    def log_message(self, fmt: str, *args) -> None:
        sys.stderr.write(f"[mock-oidc] {fmt % args}\n")

    def _send_json(self, status: int, obj: dict) -> None:
        raw = json.dumps(obj).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self) -> None:
        parsed = urllib.parse.urlparse(self.path)
        if parsed.path == "/health":
            self._send_json(200, {"ok": True, "service": "mock-oidc", "issuer": OIDC_ISSUER})
            return
        if parsed.path == "/.well-known/openid-configuration":
            self._send_json(
                200,
                {
                    "issuer": OIDC_ISSUER,
                    "authorization_endpoint": f"{OIDC_ISSUER}/authorize",
                    "token_endpoint": f"{OIDC_ISSUER}/token",
                    "jwks_uri": f"{OIDC_ISSUER}/jwks",
                    "response_types_supported": ["code"],
                    "subject_types_supported": ["public"],
                    "id_token_signing_alg_values_supported": ["RS256"],
                    "code_challenge_methods_supported": ["S256"],
                },
            )
            return
        if parsed.path == "/jwks":
            self._send_json(200, {"keys": [SIGNER.jwk]})
            return
        if parsed.path == "/authorize":
            qs = urllib.parse.parse_qs(parsed.query)
            state = (qs.get("state") or [""])[0]
            nonce = (qs.get("nonce") or [""])[0]
            challenge = (qs.get("code_challenge") or [""])[0]
            challenge_method = (qs.get("code_challenge_method") or [""])[0]
            redirect_uri = (qs.get("redirect_uri") or [""])[0]
            client_id = (qs.get("client_id") or [OIDC_CLIENT_ID])[0]
            # Test helper query param `e2e_user` lets test select allowed vs disallowed user.
            user_email = (qs.get("e2e_email") or ["dev@corp.example"])[0]
            user_name = (qs.get("e2e_name") or ["OIDC Engineer"])[0]
            code = f"code-{int(time.time() * 1000)}-{len(OIDC_CODES) + 1}"
            with OIDC_STATE_LOCK:
                OIDC_CODES[code] = {
                    "nonce": nonce,
                    "code_challenge": challenge,
                    "code_challenge_method": challenge_method,
                    "client_id": client_id,
                    "email": user_email,
                    "name": user_name,
                }
            sep = "&" if "?" in redirect_uri else "?"
            target = f"{redirect_uri}{sep}code={urllib.parse.quote(code)}&state={urllib.parse.quote(state)}"
            self.send_response(302)
            self.send_header("Location", target)
            self.end_headers()
            return
        self._send_json(404, {"error": "not found"})

    def do_POST(self) -> None:
        parsed = urllib.parse.urlparse(self.path)
        if parsed.path != "/token":
            self._send_json(404, {"error": "not found"})
            return
        length = int(self.headers.get("Content-Length", "0"))
        body = self.rfile.read(length).decode("utf-8", errors="replace")
        form = urllib.parse.parse_qs(body)
        code = (form.get("code") or [""])[0]
        verifier = (form.get("code_verifier") or [""])[0]
        with OIDC_STATE_LOCK:
            entry = OIDC_CODES.pop(code, None)
        if entry is None:
            self._send_json(400, {"error": "invalid_grant", "error_description": "unknown code"})
            return
        if entry["code_challenge"]:
            if entry["code_challenge_method"] != "S256" or not verifier:
                self._send_json(400, {"error": "invalid_grant", "error_description": "missing PKCE verifier"})
                return
            expected = b64url(hashlib.sha256(verifier.encode("ascii")).digest())
            if expected != entry["code_challenge"]:
                self._send_json(400, {"error": "invalid_grant", "error_description": "PKCE challenge mismatch"})
                return
        now = int(time.time())
        claims = {
            "iss": OIDC_ISSUER,
            "sub": f"oidc-{entry['email']}",
            "aud": entry["client_id"] or OIDC_CLIENT_ID,
            "exp": now + 600,
            "iat": now,
            "nonce": entry["nonce"],
            "email": entry["email"],
            "email_verified": True,
            "name": entry["name"],
        }
        id_token = SIGNER.sign_jwt(claims)
        self._send_json(
            200,
            {
                "access_token": "mock-oidc-access-token",
                "token_type": "Bearer",
                "expires_in": 600,
                "id_token": id_token,
            },
        )


def main() -> int:
    llm_srv = ThreadingHTTPServer(("0.0.0.0", LLM_PORT), MockLLMHandler)
    oidc_srv = ThreadingHTTPServer(("0.0.0.0", OIDC_PORT), MockOIDCHandler)
    t1 = threading.Thread(target=llm_srv.serve_forever, daemon=True)
    t2 = threading.Thread(target=oidc_srv.serve_forever, daemon=True)
    t1.start()
    t2.start()
    print(f"mock-services ready: llm=:{LLM_PORT} oidc=:{OIDC_PORT} issuer={OIDC_ISSUER}", flush=True)
    try:
        while True:
            time.sleep(1)
    except KeyboardInterrupt:
        pass
    finally:
        llm_srv.shutdown()
        oidc_srv.shutdown()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
