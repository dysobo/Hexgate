package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

var resourceKeyMask = [4]byte{55, 161, 92, 233}

// encodeResourceKey obfuscates "1|<source>|<mediaType>|<id>|<season>" using the 4-byte XOR mask
// followed by unpadded URL-safe base64, matching m.dian115.com's /r/<key> and /s/<key> protocol.
func encodeResourceKey(source, mediaType string, id int64, season int) string {
	raw := []byte(fmt.Sprintf("1|%s|%s|%d|%d", source, mediaType, id, season))
	out := make([]byte, len(raw))
	for i, b := range raw {
		out[i] = b ^ resourceKeyMask[i%len(resourceKeyMask)]
	}
	return base64.RawURLEncoding.EncodeToString(out)
}

func resourcePagePath(mediaType string, tmdbID int, season int) string {
	mt := normalizeMediaType(mediaType)
	if mt != "tv" {
		season = 0
	} else if season <= 0 {
		season = 1
	}
	return "/r/" + encodeResourceKey("tmdb", mt, int64(tmdbID), season)
}

func sharePagePath(shareID int64) string {
	return "/s/" + encodeResourceKey("share", "other", shareID, 0)
}

func normalizeMediaType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tv", "show", "series", "anime":
		return "tv"
	default:
		return "movie"
	}
}

type ecPublicJWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func generateBrowserKeyPair() (*ecdsa.PrivateKey, ecPublicJWK, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, ecPublicJWK{}, err
	}
	jwk := ecPublicJWK{
		Kty: "EC",
		Crv: "P-256",
		X:   base64.RawURLEncoding.EncodeToString(padBigInt32(priv.PublicKey.X)),
		Y:   base64.RawURLEncoding.EncodeToString(padBigInt32(priv.PublicKey.Y)),
	}
	return priv, jwk, nil
}

func padBigInt32(v *big.Int) []byte {
	var buf [32]byte
	if v != nil {
		v.FillBytes(buf[:])
	}
	return buf[:]
}

func randomNonceB64URL(n int) (string, error) {
	if n <= 0 {
		n = 24
	}
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// signPortalRequest computes the IEEE P1363 (r||s 64-byte) ECDSA-P256-SHA256 signature
// required by m.dian115.com's X-Portal-Browser-Sig header.
func signPortalRequest(priv *ecdsa.PrivateKey, method, apiPath string, tsMs int64, nonce string) (string, error) {
	return signPortalRequestWithQuery(priv, method, apiPath, tsMs, nonce, false)
}

func signPortalRequestWithQuery(priv *ecdsa.PrivateKey, method, apiPath string, tsMs int64, nonce string, includeQuery bool) (string, error) {
	if priv == nil {
		return "", fmt.Errorf("browser signing key is nil")
	}
	if !includeQuery {
		if idx := strings.IndexByte(apiPath, '?'); idx >= 0 {
			apiPath = apiPath[:idx]
		}
	}
	payload := strings.Join([]string{
		"portal-browser-request/v1",
		strings.ToUpper(strings.TrimSpace(method)),
		apiPath,
		strconv.FormatInt(tsMs, 10),
		nonce,
	}, "\n")
	digest := sha256.Sum256([]byte(payload))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return base64.RawURLEncoding.EncodeToString(sig), nil
}
