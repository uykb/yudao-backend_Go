package surveillance

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func isAllowedMediaPath(rawPath string) error {
	if strings.Contains(rawPath, "..") {
		return errors.New("media url path must not contain traversal sequence")
	}
	if unescaped, err := url.PathUnescape(rawPath); err == nil && strings.Contains(unescaped, "..") {
		return errors.New("media url path must not contain traversal sequence")
	}
	lower := strings.ToLower(rawPath)
	if strings.Contains(rawPath, "/openUrl/") ||
		strings.Contains(rawPath, "/media/") ||
		strings.Contains(rawPath, "/sms/") ||
		strings.HasSuffix(lower, ".m3u8") ||
		strings.HasSuffix(lower, ".flv") {
		return nil
	}
	return errors.New("media url path must contain /openUrl/, /media/, /sms/ or end with .m3u8/.flv")
}

// RewriteMediaWSSURL validates a Hikvision iSC websocket media URL (ws/wss + allowed media path)
// and optionally rewrites only its Scheme and Host to publicWSS while preserving Path and RawQuery.
func RewriteMediaWSSURL(rawURL, publicWSS string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", errors.New("media url is empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid media url: %w", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "ws" && scheme != "wss" {
		return "", fmt.Errorf("media url scheme %q must be ws or wss", u.Scheme)
	}
	if strings.TrimSpace(u.Host) == "" {
		return "", errors.New("media url missing host")
	}
	if err := isAllowedMediaPath(u.Path); err != nil {
		return "", err
	}

	u.Scheme = scheme
	origHost := u.Host
	pub := strings.TrimSpace(publicWSS)
	if pub != "" {
		pu, err := url.Parse(pub)
		if err != nil {
			return "", fmt.Errorf("invalid publicWssUrl: %w", err)
		}
		pubScheme := strings.ToLower(strings.TrimSpace(pu.Scheme))
		if pubScheme != "ws" && pubScheme != "wss" {
			return "", fmt.Errorf("publicWssUrl scheme %q must be ws or wss", pu.Scheme)
		}
		if strings.TrimSpace(pu.Host) == "" {
			return "", errors.New("publicWssUrl missing host")
		}
		if pubScheme == "wss" && origHost != "" && !strings.HasPrefix(u.Path, "/proxy/") {
			if strings.HasPrefix(u.Path, "/") {
				u.Path = "/proxy/" + origHost + u.Path
			} else {
				u.Path = "/proxy/" + origHost + "/" + u.Path
			}
		}
		u.Scheme = pubScheme
		u.Host = pu.Host
	}
	return u.String(), nil
}

// RewriteMediaStreamURL validates a media stream URL (ws/wss or http/https HLS/FLV)
// and optionally rewrites only its Scheme and Host to publicBase while preserving Path and RawQuery.
func RewriteMediaStreamURL(rawURL, publicBase, protocol string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", errors.New("media url is empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid media url: %w", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	proto := strings.ToLower(strings.TrimSpace(protocol))

	if proto == "ws" || proto == "wss" || (proto == "" && (scheme == "ws" || scheme == "wss")) {
		return RewriteMediaWSSURL(rawURL, publicBase)
	}
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("media url scheme %q must be http or https", u.Scheme)
	}
	if strings.TrimSpace(u.Host) == "" {
		return "", errors.New("media url missing host")
	}
	if err := isAllowedMediaPath(u.Path); err != nil {
		return "", err
	}

	u.Scheme = scheme
	pub := strings.TrimSpace(publicBase)
	if pub != "" {
		pu, err := url.Parse(pub)
		if err != nil {
			return "", fmt.Errorf("invalid publicBase: %w", err)
		}
		pubScheme := strings.ToLower(strings.TrimSpace(pu.Scheme))
		if pubScheme != "http" && pubScheme != "https" {
			return "", fmt.Errorf("publicBase scheme %q must be http or https", pu.Scheme)
		}
		if strings.TrimSpace(pu.Host) == "" {
			return "", errors.New("publicBase missing host")
		}
		u.Scheme = pubScheme
		u.Host = pu.Host
	}
	return u.String(), nil
}

// VerifyEdgeWebhookSignature verifies X-YW-Timestamp, X-YW-Nonce, and X-YW-Signature ("v1=<hex>")
// using constant-time HMAC-SHA256 over "<ts>.<nonce>.<rawBody>" within a +/-300s clock window.
func VerifyEdgeWebhookSignature(secret, tsStr, nonce string, rawBody []byte, sigHeader string, now time.Time) error {
	sec := strings.TrimSpace(secret)
	if sec == "" {
		return errors.New("webhook secret is not configured")
	}
	tsTrim := strings.TrimSpace(tsStr)
	if tsTrim == "" {
		return errors.New("missing timestamp header")
	}
	ts, err := strconv.ParseInt(tsTrim, 10, 64)
	if err != nil {
		return errors.New("invalid timestamp header")
	}
	diff := now.Unix() - ts
	if diff < 0 {
		diff = -diff
	}
	if diff > 300 {
		return errors.New("webhook timestamp outside +/-300s window")
	}

	nonceTrim := strings.TrimSpace(nonce)
	if nonceTrim == "" {
		return errors.New("missing nonce header")
	}

	sigTrim := strings.TrimSpace(sigHeader)
	if !strings.HasPrefix(sigTrim, "v1=") {
		return errors.New("invalid signature header format")
	}
	providedHex := strings.TrimPrefix(sigTrim, "v1=")
	providedMAC, err := hex.DecodeString(providedHex)
	if err != nil || len(providedMAC) != sha256.Size {
		return errors.New("invalid signature hex digest")
	}

	mac := hmac.New(sha256.New, []byte(sec))
	mac.Write([]byte(tsTrim))
	mac.Write([]byte("."))
	mac.Write([]byte(nonceTrim))
	mac.Write([]byte("."))
	mac.Write(rawBody)
	expectedMAC := mac.Sum(nil)

	if !hmac.Equal(expectedMAC, providedMAC) {
		return errors.New("signature mismatch")
	}
	return nil
}

// SignEdgeWebhookPayload generates the "v1=<hex>" signature for tests and deploy verification.
func SignEdgeWebhookPayload(secret, tsStr, nonce string, rawBody []byte) string {
	mac := hmac.New(sha256.New, []byte(strings.TrimSpace(secret)))
	mac.Write([]byte(strings.TrimSpace(tsStr)))
	mac.Write([]byte("."))
	mac.Write([]byte(strings.TrimSpace(nonce)))
	mac.Write([]byte("."))
	mac.Write(rawBody)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}
