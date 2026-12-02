"""Pure-Python Ed25519 signature verification for signed release manifests."""

import base64
import hashlib
import os
import re

DEFAULT_MANIFEST_PUBKEY = "a3ff676d73313294947e54ed817646c167c30f47af9cfa1be88dcd8391a09444"
DEFAULT_APPLE_TEAM_ID = "2879R39WBH"

_ED25519_P = (1 << 255) - 19
_ED25519_L = (1 << 252) + 27742317777372353535851937790883648493
_ED25519_D = (-121665 * pow(121666, _ED25519_P - 2, _ED25519_P)) % _ED25519_P
_ED25519_I = pow(2, (_ED25519_P - 1) // 4, _ED25519_P)
_ED25519_BY = (4 * pow(5, _ED25519_P - 2, _ED25519_P)) % _ED25519_P
_ED25519_BX = 15112221349535400772501151409588531511454012693041857206046113283949847762202
_ED25519_G = (
    _ED25519_BX % _ED25519_P,
    _ED25519_BY % _ED25519_P,
    1,
    (_ED25519_BX * _ED25519_BY) % _ED25519_P,
)


def _ed25519_point_add(p1: tuple, p2: tuple) -> tuple:
    x1, y1, z1, t1 = p1
    x2, y2, z2, t2 = p2
    a = ((y1 - x1) * (y2 - x2)) % _ED25519_P
    b = ((y1 + x1) * (y2 + x2)) % _ED25519_P
    c = (2 * t1 * t2 * _ED25519_D) % _ED25519_P
    d = (2 * z1 * z2) % _ED25519_P
    e, f, g, h = (
        (b - a) % _ED25519_P,
        (d - c) % _ED25519_P,
        (d + c) % _ED25519_P,
        (b + a) % _ED25519_P,
    )
    return (
        (e * f) % _ED25519_P,
        (g * h) % _ED25519_P,
        (f * g) % _ED25519_P,
        (e * h) % _ED25519_P,
    )


def _ed25519_point_mul(scalar: int, pt: tuple) -> tuple:
    q = (0, 1, 1, 0)
    while scalar > 0:
        if scalar & 1:
            q = _ed25519_point_add(q, pt)
        pt = _ed25519_point_add(pt, pt)
        scalar >>= 1
    return q


def _ed25519_point_decode(raw: bytes):
    if len(raw) != 32:
        return None
    y = int.from_bytes(raw, "little")
    sign = (y >> 255) & 1
    y &= (1 << 255) - 1
    if y >= _ED25519_P:
        return None
    y2 = (y * y) % _ED25519_P
    u = (y2 - 1) % _ED25519_P
    v = (_ED25519_D * y2 + 1) % _ED25519_P
    v3 = (v * v * v) % _ED25519_P
    v7 = (v3 * v3 * v) % _ED25519_P
    x = (u * v3 * pow((u * v7) % _ED25519_P, (_ED25519_P - 5) // 8, _ED25519_P)) % _ED25519_P
    if (v * x * x) % _ED25519_P != u:
        x = (x * _ED25519_I) % _ED25519_P
        if (v * x * x) % _ED25519_P != u:
            return None
    if x == 0 and sign:
        return None
    if (x & 1) != sign:
        x = _ED25519_P - x
    return (x, y, 1, (x * y) % _ED25519_P)


def _ed25519_verify(pub_bytes: bytes, msg: bytes, sig_bytes: bytes) -> bool:
    if len(pub_bytes) != 32 or len(sig_bytes) != 64:
        return False
    a_pt = _ed25519_point_decode(pub_bytes)
    r_pt = _ed25519_point_decode(sig_bytes[:32])
    s = int.from_bytes(sig_bytes[32:], "little")
    if a_pt is None or r_pt is None or s >= _ED25519_L:
        return False
    h = int.from_bytes(hashlib.sha512(sig_bytes[:32] + pub_bytes + msg).digest(), "little") % _ED25519_L
    lhs = _ed25519_point_mul(s, _ED25519_G)
    rhs = _ed25519_point_add(r_pt, _ed25519_point_mul(h, a_pt))
    return (lhs[0] * rhs[2] - rhs[0] * lhs[2]) % _ED25519_P == 0 and (
        lhs[1] * rhs[2] - rhs[1] * lhs[2]
    ) % _ED25519_P == 0


def _decode_fixed_tokens(raw_text: str, want_len: int) -> list:
    out = []
    for tok in re.split(r"[\s,;]+", str(raw_text or "").strip()):
        if not tok:
            continue
        if len(tok) == want_len * 2 and re.fullmatch(r"[0-9a-fA-F]+", tok):
            out.append(bytes.fromhex(tok))
            continue
        try:
            b = base64.b64decode(tok, validate=True)
            if len(b) == want_len:
                out.append(b)
        except Exception:
            continue
    return out


def verify_manifest_signature(manifest_bytes: bytes, sig_text: str, pubkey_raw: str = "") -> bool:
    """Verify an Ed25519 manifest signature against one or more pinned public keys."""
    raw_keys = str(pubkey_raw or os.environ.get("STEP23_MANIFEST_PUBKEY") or DEFAULT_MANIFEST_PUBKEY).strip()
    pub_keys = _decode_fixed_tokens(raw_keys, 32)
    sigs = _decode_fixed_tokens(sig_text, 64)
    if not pub_keys or not sigs:
        return False
    for pk in pub_keys:
        for sig in sigs:
            if _ed25519_verify(pk, manifest_bytes, sig):
                return True
    return False
