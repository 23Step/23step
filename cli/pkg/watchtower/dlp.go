package watchtower

import (
	"encoding/base64"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
)

var (
	reTokenCandidate = regexp.MustCompile(`[A-Za-z0-9_+/=-]{20,256}`)
	reBase64Blob     = regexp.MustCompile(`[A-Za-z0-9+/_-]{32,}={0,2}`)
	reHexOnly        = regexp.MustCompile(`^[0-9a-fA-F]+$`)
	reUUIDLike       = regexp.MustCompile(`^[0-9a-fA-F-]{32,40}$`)
	reURLOrPathSafe  = regexp.MustCompile(`(?i)(?:^https?_|^sha256|^application_|^text_|^[a-z]+_[a-z]+_[a-z]+$)`)
)

// ShannonEntropy returns the Shannon entropy (bits per byte) of s.
func ShannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	var counts [256]int
	for i := 0; i < len(s); i++ {
		counts[s[i]]++
	}
	n := float64(len(s))
	var ent float64
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		ent -= p * math.Log2(p)
	}
	return ent
}

// FindHighEntropyToken locates the first plausible high-entropy secret candidate
// (skipping hex hashes, UUIDs, and pure snake_case identifiers).
func FindHighEntropyToken(text string, threshold float64, minLen int) (string, float64, bool) {
	if threshold <= 0 {
		threshold = 4.6
	}
	if minLen <= 0 {
		minLen = 24
	}
	if len(text) > 128*1024 {
		text = text[:128*1024]
	}
	matches := reTokenCandidate.FindAllString(text, 256)
	for _, tok := range matches {
		if len(tok) < minLen {
			continue
		}
		if reHexOnly.MatchString(tok) && (len(tok) == 32 || len(tok) == 40 || len(tok) == 64 || len(tok) == 128) {
			continue
		}
		if reUUIDLike.MatchString(tok) || reURLOrPathSafe.MatchString(tok) {
			continue
		}
		// Require at least 3 character classes to sharply curb false positives on prose/identifiers.
		if charClasses(tok) < 3 {
			continue
		}
		ent := ShannonEntropy(tok)
		if ent >= threshold {
			return maskPreview(tok), ent, true
		}
	}
	return "", 0, false
}

func charClasses(s string) int {
	var lo, up, dig, sym int
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z':
			lo = 1
		case c >= 'A' && c <= 'Z':
			up = 1
		case c >= '0' && c <= '9':
			dig = 1
		default:
			sym = 1
		}
	}
	return lo + up + dig + sym
}

// DecodeBase64Snippets returns printable UTF-8 strings decoded from base64 blobs
// inside text (bounded to keep inline proxy inspection fast).
func DecodeBase64Snippets(text string, maxBlobs int) []string {
	if maxBlobs <= 0 {
		maxBlobs = 16
	}
	if len(text) > 128*1024 {
		text = text[:128*1024]
	}
	found := reBase64Blob.FindAllString(text, maxBlobs)
	if len(found) == 0 {
		return nil
	}
	out := make([]string, 0, len(found))
	for _, blob := range found {
		if len(blob) > 4096 {
			continue
		}
		var raw []byte
		var err error
		if strings.ContainsAny(blob, "-_") {
			raw, err = base64.RawURLEncoding.DecodeString(strings.TrimRight(blob, "="))
		} else if len(blob)%4 == 0 {
			raw, err = base64.StdEncoding.DecodeString(blob)
		} else {
			raw, err = base64.RawStdEncoding.DecodeString(blob)
		}
		if err != nil || len(raw) < 12 || !utf8.Valid(raw) {
			continue
		}
		if printableRatio(raw) < 0.85 {
			continue
		}
		out = append(out, string(raw))
	}
	return out
}

func printableRatio(b []byte) float64 {
	if len(b) == 0 {
		return 0
	}
	ok := 0
	for _, c := range b {
		if (c >= 0x20 && c <= 0x7e) || c == '\n' || c == '\r' || c == '\t' {
			ok++
		}
	}
	return float64(ok) / float64(len(b))
}

// SafeMatchPreview scrubs secrets via contract.RedactTracePII and truncates to maxLen.
func SafeMatchPreview(s string, maxLen int) string {
	if maxLen <= 0 {
		maxLen = 180
	}
	clean, _, _ := contract.RedactTracePII(strings.TrimSpace(s), false)
	clean = strings.Join(strings.Fields(clean), " ")
	if len(clean) > maxLen {
		return clean[:maxLen-1] + "…"
	}
	return clean
}

func maskPreview(tok string) string {
	if len(tok) <= 8 {
		return "[redacted-token]"
	}
	return tok[:4] + "…" + tok[len(tok)-4:]
}
