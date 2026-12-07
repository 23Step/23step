package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/23Step/23step/cli/pkg/selfupdate"
)

func main() {
	keygen := flag.Bool("keygen", false, "generate a new Ed25519 manifest signing keypair")
	verify := flag.Bool("verify", false, "verify -sig against -in using -pubkey")
	inPath := flag.String("in", "", "input manifest file path")
	outPath := flag.String("out", "", "output signature file path")
	sigPath := flag.String("sig", "", "signature file path for -verify")
	keyArg := flag.String("key", "", "Ed25519 private key/seed (hex or base64; defaults to STEP23_MANIFEST_SIGNING_KEY[_FILE])")
	pubArg := flag.String("pubkey", "", "Ed25519 public key (hex or base64; defaults to STEP23_MANIFEST_PUBKEY)")
	flag.Parse()

	if *keygen {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("STEP23_MANIFEST_SIGNING_KEY=%s\n", hex.EncodeToString(priv.Seed()))
		fmt.Printf("STEP23_MANIFEST_PUBKEY=%s\n", hex.EncodeToString(pub))
		return
	}

	if *verify {
		if *inPath == "" || *sigPath == "" {
			fatal(errors.New("-verify requires -in and -sig"))
		}
		pubRaw := strings.TrimSpace(*pubArg)
		if pubRaw == "" {
			pubRaw = strings.TrimSpace(os.Getenv("STEP23_MANIFEST_PUBKEY"))
		}
		data, err := os.ReadFile(*inPath)
		if err != nil {
			fatal(err)
		}
		sigBytes, err := os.ReadFile(*sigPath)
		if err != nil {
			fatal(err)
		}
		if err := selfupdate.VerifyManifestSignature(data, string(sigBytes), pubRaw); err != nil {
			fatal(err)
		}
		return
	}

	if *inPath == "" || *outPath == "" {
		fatal(errors.New("signing requires -in and -out (or pass -keygen / -verify)"))
	}
	priv, err := loadPrivateKey(*keyArg)
	if err != nil {
		fatal(err)
	}
	data, err := os.ReadFile(*inPath)
	if err != nil {
		fatal(err)
	}
	sig := ed25519.Sign(priv, data)
	if err := os.WriteFile(*outPath, []byte(hex.EncodeToString(sig)+"\n"), 0o644); err != nil {
		fatal(err)
	}
}

func loadPrivateKey(flagVal string) (ed25519.PrivateKey, error) {
	raw := strings.TrimSpace(flagVal)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("STEP23_MANIFEST_SIGNING_KEY"))
	}
	if raw == "" {
		if p := strings.TrimSpace(os.Getenv("STEP23_MANIFEST_SIGNING_KEY_FILE")); p != "" {
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, fmt.Errorf("read STEP23_MANIFEST_SIGNING_KEY_FILE: %w", err)
			}
			raw = strings.TrimSpace(string(b))
		}
	}
	if raw == "" {
		return nil, errors.New("manifest signing private key not set (set STEP23_MANIFEST_SIGNING_KEY or STEP23_MANIFEST_SIGNING_KEY_FILE)")
	}
	var keyBytes []byte
	if b, err := hex.DecodeString(raw); err == nil && (len(b) == ed25519.SeedSize || len(b) == ed25519.PrivateKeySize) {
		keyBytes = b
	} else if b, err := base64.StdEncoding.DecodeString(raw); err == nil && (len(b) == ed25519.SeedSize || len(b) == ed25519.PrivateKeySize) {
		keyBytes = b
	} else {
		return nil, errors.New("invalid Ed25519 private key: expected 32-byte seed or 64-byte private key in hex or base64")
	}
	if len(keyBytes) == ed25519.SeedSize {
		return ed25519.NewKeyFromSeed(keyBytes), nil
	}
	return ed25519.PrivateKey(keyBytes), nil
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "sign-manifest: %v\n", err)
	os.Exit(1)
}
