package pkgrepo

import (
	"bytes"
	"crypto"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

const (
	defaultRSABits = 4096
)

func signingPacketConfig() *packet.Config {
	return &packet.Config{
		DefaultHash:            crypto.SHA256,
		DefaultCipher:          packet.CipherAES256,
		DefaultCompressionAlgo: packet.CompressionNone,
		RSABits:                defaultRSABits,
	}
}

// GenerateSigningKey creates a fresh RSA-4096 OpenPGP keypair suitable for
// signing APT repositories, RPM packages/metadata, and release checksums across
// both legacy and modern Linux distributions.
func GenerateSigningKey(name, comment, email string) (armoredPriv string, armoredPub string, binaryPub []byte, fingerprint string, err error) {
	if strings.TrimSpace(name) == "" {
		name = "23step Release Signing Key"
	}
	if strings.TrimSpace(email) == "" {
		email = "konradjanica@23step.com"
	}
	cfg := signingPacketConfig()
	entity, err := openpgp.NewEntity(name, comment, email, cfg)
	if err != nil {
		return "", "", nil, "", fmt.Errorf("generate OpenPGP key: %w", err)
	}
	// Self-sign primary identity with SHA-256 and mark primary key usage explicitly.
	for _, id := range entity.Identities {
		id.SelfSignature.PreferredHash = []uint8{
			8,  // SHA-256
			10, // SHA-512
			9,  // SHA-384
		}
		if err := id.SelfSignature.SignUserId(id.UserId.Id, entity.PrimaryKey, entity.PrivateKey, cfg); err != nil {
			return "", "", nil, "", fmt.Errorf("self-sign OpenPGP identity: %w", err)
		}
	}

	var privBuf bytes.Buffer
	armW, err := armor.Encode(&privBuf, openpgp.PrivateKeyType, nil)
	if err != nil {
		return "", "", nil, "", fmt.Errorf("armor private key: %w", err)
	}
	if err := entity.SerializePrivate(armW, cfg); err != nil {
		return "", "", nil, "", fmt.Errorf("serialize private key: %w", err)
	}
	if err := armW.Close(); err != nil {
		return "", "", nil, "", fmt.Errorf("close private key armor: %w", err)
	}

	armoredPub, binaryPub, fingerprint, err = ExportPublicKey(entity)
	if err != nil {
		return "", "", nil, "", err
	}
	return privBuf.String(), armoredPub, binaryPub, fingerprint, nil
}

// LoadSigningKey parses an OpenPGP private key from either ASCII-armored text,
// raw binary keyring bytes, or base64-encoded armored/binary key material.
func LoadSigningKey(raw, passphrase string) (*openpgp.Entity, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("empty OpenPGP private key")
	}

	var keyBytes []byte
	if strings.Contains(trimmed, "-----BEGIN PGP PRIVATE KEY BLOCK-----") {
		keyBytes = []byte(trimmed)
	} else if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil && len(decoded) > 0 {
		keyBytes = decoded
	} else {
		keyBytes = []byte(trimmed)
	}

	var (
		el  openpgp.EntityList
		err error
	)
	if bytes.Contains(keyBytes, []byte("-----BEGIN PGP PRIVATE KEY BLOCK-----")) {
		el, err = openpgp.ReadArmoredKeyRing(bytes.NewReader(keyBytes))
	} else {
		el, err = openpgp.ReadKeyRing(bytes.NewReader(keyBytes))
	}
	if err != nil {
		return nil, fmt.Errorf("parse OpenPGP private key: %w", err)
	}
	if len(el) == 0 {
		return nil, errors.New("OpenPGP keyring contained no entities")
	}
	entity := el[0]
	if entity.PrivateKey == nil {
		return nil, errors.New("OpenPGP entity has no private key")
	}
	if entity.PrivateKey.Encrypted {
		if err := entity.PrivateKey.Decrypt([]byte(passphrase)); err != nil {
			return nil, fmt.Errorf("decrypt OpenPGP primary private key: %w", err)
		}
	}
	for i := range entity.Subkeys {
		if entity.Subkeys[i].PrivateKey != nil && entity.Subkeys[i].PrivateKey.Encrypted {
			if err := entity.Subkeys[i].PrivateKey.Decrypt([]byte(passphrase)); err != nil {
				return nil, fmt.Errorf("decrypt OpenPGP subkey: %w", err)
			}
		}
	}
	return entity, nil
}

// ExportPublicKey serializes entity's public key in both ASCII-armored (.asc)
// and binary (.gpg keyring) formats, returning its uppercase hex fingerprint.
func ExportPublicKey(entity *openpgp.Entity) (armored string, binary []byte, fingerprint string, err error) {
	if entity == nil || entity.PrimaryKey == nil {
		return "", nil, "", errors.New("nil OpenPGP entity")
	}
	var binBuf bytes.Buffer
	if err := entity.Serialize(&binBuf); err != nil {
		return "", nil, "", fmt.Errorf("serialize public key: %w", err)
	}
	binary = binBuf.Bytes()

	var ascBuf bytes.Buffer
	armW, err := armor.Encode(&ascBuf, openpgp.PublicKeyType, nil)
	if err != nil {
		return "", nil, "", fmt.Errorf("armor public key: %w", err)
	}
	if _, err := armW.Write(binary); err != nil {
		return "", nil, "", fmt.Errorf("write armored public key: %w", err)
	}
	if err := armW.Close(); err != nil {
		return "", nil, "", fmt.Errorf("close public key armor: %w", err)
	}
	fp := strings.ToUpper(hex.EncodeToString(entity.PrimaryKey.Fingerprint[:]))
	return ascBuf.String(), binary, fp, nil
}

// Clearsign wraps plaintext in an RFC 4880 clearsigned message (used for APT InRelease).
func Clearsign(entity *openpgp.Entity, data []byte) ([]byte, error) {
	if entity == nil || entity.PrivateKey == nil {
		return nil, errors.New("nil OpenPGP signing entity")
	}
	var out bytes.Buffer
	w, err := clearsign.Encode(&out, entity.PrivateKey, signingPacketConfig())
	if err != nil {
		return nil, fmt.Errorf("clearsign encode: %w", err)
	}
	if _, err := w.Write(data); err != nil {
		return nil, fmt.Errorf("clearsign write: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("clearsign close: %w", err)
	}
	return out.Bytes(), nil
}

// ArmoredDetachSign creates an ASCII-armored detached OpenPGP signature
// (used for Release.gpg, repomd.xml.asc, and SHA256SUMS.asc).
func ArmoredDetachSign(entity *openpgp.Entity, data []byte) ([]byte, error) {
	if entity == nil || entity.PrivateKey == nil {
		return nil, errors.New("nil OpenPGP signing entity")
	}
	var out bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&out, entity, bytes.NewReader(data), signingPacketConfig()); err != nil {
		return nil, fmt.Errorf("armored detach sign: %w", err)
	}
	return out.Bytes(), nil
}

// BinaryDetachSign creates a binary OpenPGP signature packet (used for RPM headers/payloads).
func BinaryDetachSign(entity *openpgp.Entity, data []byte) ([]byte, error) {
	if entity == nil || entity.PrivateKey == nil {
		return nil, errors.New("nil OpenPGP signing entity")
	}
	var out bytes.Buffer
	if err := openpgp.DetachSign(&out, entity, bytes.NewReader(data), signingPacketConfig()); err != nil {
		return nil, fmt.Errorf("binary detach sign: %w", err)
	}
	return out.Bytes(), nil
}

// VerifyArmoredDetached verifies an ASCII-armored detached signature against data.
func VerifyArmoredDetached(entity *openpgp.Entity, data, sig []byte) error {
	if entity == nil {
		return errors.New("nil OpenPGP entity")
	}
	keyring := openpgp.EntityList{entity}
	if _, err := openpgp.CheckArmoredDetachedSignature(keyring, bytes.NewReader(data), bytes.NewReader(sig), nil); err != nil {
		return fmt.Errorf("verify armored detached signature: %w", err)
	}
	return nil
}

// VerifyClearsigned verifies a clearsigned message and returns its decoded plaintext.
func VerifyClearsigned(entity *openpgp.Entity, signed []byte) ([]byte, error) {
	if entity == nil {
		return nil, errors.New("nil OpenPGP entity")
	}
	block, _ := clearsign.Decode(signed)
	if block == nil {
		return nil, errors.New("not a valid clearsigned OpenPGP message")
	}
	keyring := openpgp.EntityList{entity}
	if _, err := openpgp.CheckDetachedSignature(keyring, bytes.NewReader(block.Bytes), block.ArmoredSignature.Body, nil); err != nil {
		return nil, fmt.Errorf("verify clearsigned signature: %w", err)
	}
	return block.Plaintext, nil
}

// hashBytesAll computes MD5, SHA-1, SHA-256, and SHA-512 hex digests in one pass.
func hashBytesAll(data []byte) (md5Hex, sha1Hex, sha256Hex, sha512Hex string) {
	hMD5 := md5.New()
	hSHA1 := sha1.New()
	hSHA256 := sha256.New()
	hSHA512 := sha512.New()
	mw := io.MultiWriter(hMD5, hSHA1, hSHA256, hSHA512)
	_, _ = mw.Write(data)
	return hex.EncodeToString(hMD5.Sum(nil)),
		hex.EncodeToString(hSHA1.Sum(nil)),
		hex.EncodeToString(hSHA256.Sum(nil)),
		hex.EncodeToString(hSHA512.Sum(nil))
}
