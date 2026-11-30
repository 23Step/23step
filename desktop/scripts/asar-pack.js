#!/usr/bin/env node
"use strict";

/**
 * Zero-dependency Electron ASAR packer and integrity verifier.
 *
 * Implements Electron's Chromium-Pickle ASAR binary layout and SHA-256
 * block-level + header-level integrity metadata required by Electron's
 * `ElectronAsarIntegrity` Info.plist validation and `OnlyLoadAppFromAsar` fuse.
 */

const crypto = require("crypto");
const fs = require("fs");
const path = require("path");

const ASAR_INTEGRITY_BLOCK_SIZE = 4 * 1024 * 1024; // 4 MiB (matches @electron/asar)

function align4(n) {
  return (n + 3) & ~3;
}

function sha256Hex(buf) {
  return crypto.createHash("sha256").update(buf).digest("hex");
}

function computeFileIntegrity(buf) {
  const blocks = [];
  if (buf.length === 0) {
    blocks.push(sha256Hex(Buffer.alloc(0)));
  } else {
    for (let off = 0; off < buf.length; off += ASAR_INTEGRITY_BLOCK_SIZE) {
      const end = Math.min(off + ASAR_INTEGRITY_BLOCK_SIZE, buf.length);
      blocks.push(sha256Hex(buf.subarray(off, end)));
    }
  }
  return {
    algorithm: "SHA256",
    hash: sha256Hex(buf),
    blockSize: ASAR_INTEGRITY_BLOCK_SIZE,
    blocks,
  };
}

function createHeaderPickle(headerString) {
  const strBuf = Buffer.from(headerString, "utf8");
  const paddedStrLen = align4(strBuf.length);
  const payloadSize = 4 + paddedStrLen;
  const headerPickle = Buffer.alloc(4 + payloadSize, 0);
  headerPickle.writeUInt32LE(payloadSize, 0);
  headerPickle.writeUInt32LE(strBuf.length, 4);
  strBuf.copy(headerPickle, 8);

  const sizePickle = Buffer.alloc(8, 0);
  sizePickle.writeUInt32LE(4, 0);
  sizePickle.writeUInt32LE(headerPickle.length, 4);

  return Buffer.concat([sizePickle, headerPickle]);
}

function createAsarFromDir(srcDir, destAsarPath) {
  const filesData = [];
  let offset = 0;
  let fileCount = 0;

  function walk(dirPath) {
    const node = { files: {} };
    const entries = fs
      .readdirSync(dirPath, { withFileTypes: true })
      .sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));

    for (const entry of entries) {
      const fullPath = path.join(dirPath, entry.name);
      if (entry.isDirectory()) {
        node.files[entry.name] = walk(fullPath);
      } else if (entry.isFile()) {
        const buf = fs.readFileSync(fullPath);
        const st = fs.statSync(fullPath);
        const meta = {
          size: buf.length,
          offset: String(offset),
          integrity: computeFileIntegrity(buf),
        };
        if (st.mode & 0o111) {
          meta.executable = true;
        }
        node.files[entry.name] = meta;
        filesData.push(buf);
        offset += buf.length;
        fileCount += 1;
      }
    }
    return node;
  }

  const headerObj = walk(srcDir);
  const headerString = JSON.stringify(headerObj);
  const headerHash = sha256Hex(Buffer.from(headerString, "utf8"));
  const prefix = createHeaderPickle(headerString);

  fs.mkdirSync(path.dirname(destAsarPath), { recursive: true });
  const fd = fs.openSync(destAsarPath, "w", 0o644);
  try {
    fs.writeSync(fd, prefix);
    for (const buf of filesData) {
      if (buf.length > 0) {
        fs.writeSync(fd, buf);
      }
    }
  } finally {
    fs.closeSync(fd);
  }

  return {
    headerHash,
    headerSize: prefix.length,
    fileCount,
    totalBytes: prefix.length + offset,
  };
}

function readAsarHeader(asarPath) {
  const buf = fs.readFileSync(asarPath);
  if (buf.length < 16) {
    throw new Error("ASAR archive is truncated");
  }
  const sizePicklePayload = buf.readUInt32LE(0);
  if (sizePicklePayload !== 4) {
    throw new Error(`Unexpected ASAR size pickle payload: ${sizePicklePayload}`);
  }
  const headerPickleLen = buf.readUInt32LE(4);
  if (8 + headerPickleLen > buf.length) {
    throw new Error("ASAR header length exceeds file size");
  }
  const headerStringLen = buf.readUInt32LE(12);
  if (16 + headerStringLen > 8 + headerPickleLen) {
    throw new Error("ASAR header string length exceeds header pickle size");
  }
  const headerString = buf.subarray(16, 16 + headerStringLen).toString("utf8");
  const header = JSON.parse(headerString);
  return {
    header,
    headerString,
    headerHash: sha256Hex(Buffer.from(headerString, "utf8")),
    dataOffset: 8 + headerPickleLen,
  };
}

function readAsarFile(asarPath, relPath) {
  const { header, dataOffset } = readAsarHeader(asarPath);
  const parts = String(relPath || "")
    .replace(/^\/+/, "")
    .split("/")
    .filter(Boolean);
  let cur = header;
  for (const part of parts) {
    if (!cur || !cur.files || !Object.prototype.hasOwnProperty.call(cur.files, part)) {
      throw new Error(`Path not found in ASAR: ${relPath}`);
    }
    cur = cur.files[part];
  }
  if (typeof cur.offset === "undefined" || typeof cur.size !== "number") {
    throw new Error(`Path is not a file in ASAR: ${relPath}`);
  }
  const fileOffset = dataOffset + Number(cur.offset);
  const fd = fs.openSync(asarPath, "r");
  const out = Buffer.alloc(cur.size);
  try {
    if (cur.size > 0) {
      fs.readSync(fd, out, 0, cur.size, fileOffset);
    }
  } finally {
    fs.closeSync(fd);
  }
  if (cur.integrity && cur.integrity.algorithm === "SHA256" && cur.integrity.hash) {
    const actual = sha256Hex(out);
    if (actual !== cur.integrity.hash) {
      throw new Error(`ASAR integrity mismatch for ${relPath}`);
    }
  }
  return out;
}

module.exports = {
  ASAR_INTEGRITY_BLOCK_SIZE,
  createAsarFromDir,
  readAsarHeader,
  readAsarFile,
};
