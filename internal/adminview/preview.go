package adminview

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	BroadcastPreviewVersion = 1
	BroadcastPreviewTTL     = 2 * time.Hour
)

// ErrBroadcastPreviewInvalid is returned for malformed, tampered or expired
// preview tokens.
var ErrBroadcastPreviewInvalid = errors.New("broadcast preview token invalid")

// BroadcastPreviewClaims is the signed state produced by the preview step.
// The recipient fingerprint makes a same-count audience swap detectable, while
// the key binds the token to one broadcast form submission.
type BroadcastPreviewClaims struct {
	Version          int    `json:"v"`
	ActivityID       int64  `json:"a"`
	Key              string `json:"k"`
	IncludeSignups   bool   `json:"s"`
	IncludeObservers bool   `json:"o"`
	IncludeSingles   bool   `json:"g"`
	Count            int    `json:"c"`
	Fingerprint      string `json:"f"`
	IssuedAt         int64  `json:"t"`
}

// BroadcastPreviewKey derives the HMAC key for the broadcast preview token.
func BroadcastPreviewKey(secret string) []byte {
	sum := sha256.Sum256([]byte("yixianqian/admin-broadcast-preview/v1:" + secret))
	return sum[:]
}

// SignBroadcastPreview encodes and signs the preview claims.
func SignBroadcastPreview(secret string, claims BroadcastPreviewClaims) (string, error) {
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("httpserver: encode broadcast preview: %w", err)
	}
	body := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, BroadcastPreviewKey(secret))
	_, _ = mac.Write([]byte(body))
	return body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// VerifyBroadcastPreview checks the signature, shape and age of a preview
// token and returns its claims.
func VerifyBroadcastPreview(secret, token string, now time.Time) (BroadcastPreviewClaims, error) {
	token = strings.TrimSpace(token)
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return BroadcastPreviewClaims{}, ErrBroadcastPreviewInvalid
	}
	provided, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return BroadcastPreviewClaims{}, ErrBroadcastPreviewInvalid
	}
	mac := hmac.New(sha256.New, BroadcastPreviewKey(secret))
	_, _ = mac.Write([]byte(parts[0]))
	if !hmac.Equal(mac.Sum(nil), provided) {
		return BroadcastPreviewClaims{}, ErrBroadcastPreviewInvalid
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return BroadcastPreviewClaims{}, ErrBroadcastPreviewInvalid
	}
	var claims BroadcastPreviewClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return BroadcastPreviewClaims{}, ErrBroadcastPreviewInvalid
	}
	if claims.Version != BroadcastPreviewVersion || claims.ActivityID <= 0 ||
		claims.Key == "" || claims.Count < 0 || claims.Fingerprint == "" {
		return BroadcastPreviewClaims{}, ErrBroadcastPreviewInvalid
	}
	issued := time.Unix(claims.IssuedAt, 0)
	if claims.IssuedAt <= 0 || issued.After(now.Add(5*time.Minute)) ||
		now.Sub(issued) > BroadcastPreviewTTL {
		return BroadcastPreviewClaims{}, ErrBroadcastPreviewInvalid
	}
	return claims, nil
}

// BroadcastFingerprint hashes the ordered recipient list. The DB audience
// queries order by user id, so the same set always yields the same string.
func BroadcastFingerprint(recipients []int64) string {
	h := sha256.New()
	for _, userID := range recipients {
		_, _ = fmt.Fprintf(h, "%d,", userID)
	}
	return hex.EncodeToString(h.Sum(nil))
}
