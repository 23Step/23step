#!/usr/bin/env python3
"""Print PNG width, height, and the center pixel. Stdlib only."""

import struct
import sys
import zlib


def paeth(a, b, c):
    p = a + b - c
    pa, pb, pc = abs(p - a), abs(p - b), abs(p - c)
    if pa <= pb and pa <= pc:
        return a
    if pb <= pc:
        return b
    return c


def main(path):
    data = open(path, "rb").read()
    if data[:8] != b"\x89PNG\r\n\x1a\n":
        raise SystemExit("not a png")
    off = 8
    w = h = depth = ctype = 0
    idat = b""
    while off + 8 <= len(data):
        ln, typ = struct.unpack(">I4s", data[off : off + 8])
        chunk = data[off + 8 : off + 8 + ln]
        if typ == b"IHDR":
            w, h, depth, ctype = struct.unpack(">IIBB", chunk[:10])
        elif typ == b"IDAT":
            idat += chunk
        elif typ == b"IEND":
            break
        off += 12 + ln
    if depth != 8 or ctype not in (2, 6):
        raise SystemExit("unsupported png color type %s depth %s" % (ctype, depth))
    bpp = 3 if ctype == 2 else 4
    raw = zlib.decompress(idat)
    stride = w * bpp
    i = 0
    prev = bytearray(stride)
    center = None
    cx, cy = w // 2, h // 2
    for y in range(h):
        filt = raw[i]
        i += 1
        row = bytearray(raw[i : i + stride])
        i += stride
        for x in range(stride):
            left = row[x - bpp] if x >= bpp else 0
            up = prev[x]
            ul = prev[x - bpp] if x >= bpp else 0
            if filt == 0:
                val = row[x]
            elif filt == 1:
                val = (row[x] + left) & 255
            elif filt == 2:
                val = (row[x] + up) & 255
            elif filt == 3:
                val = (row[x] + ((left + up) // 2)) & 255
            elif filt == 4:
                val = (row[x] + paeth(left, up, ul)) & 255
            else:
                raise SystemExit("bad filter %s" % filt)
            row[x] = val
        if y == cy:
            o = cx * bpp
            center = (row[o], row[o + 1], row[o + 2])
        prev = row
    print("%d %d %d %d %d" % (w, h, center[0], center[1], center[2]))


if __name__ == "__main__":
    main(sys.argv[1])
