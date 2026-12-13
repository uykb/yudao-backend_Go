package hikvision

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
)

// defaultAESKey matches legacy AttendanceHikvisionConfigServiceImpl.AES_KEY ("YW_HIK_2026_KEY!") for decrypting historical ECB rows.
var defaultAESKey = []byte("YW_HIK_2026_KEY!")

var appSecretWarnOnce sync.Once

const gcmPrefix = "gcm:v1:"

func deriveGCMKey() []byte {
	raw := strings.TrimSpace(os.Getenv("APP_SECRET_KEY"))
	if raw == "" {
		appSecretWarnOnce.Do(func() {
			log.Printf("[WARN] APP_SECRET_KEY is not set; using fallback derived key for AES-256-GCM")
		})
		raw = string(defaultAESKey)
	}
	sum := sha256.Sum256([]byte(raw))
	return sum[:]
}

// ValidateExternalURL guards outbound HTTP calls against SSRF (loopback, link-local/IMDS, private/non-HTTP schemes).
func ValidateExternalURL(rawURL string, requireFeishuHost bool) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return errors.New("empty URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return errors.New("invalid URL format")
	}
	scheme := strings.ToLower(u.Scheme)
	if requireFeishuHost {
		if scheme != "https" {
			return errors.New("webhook URL must use https")
		}
	} else if scheme != "http" && scheme != "https" {
		return errors.New("URL scheme must be http or https")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return errors.New("missing URL host")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return errors.New("internal hostname is not allowed")
	}
	if requireFeishuHost {
		if host != "open.feishu.cn" && host != "open.larksuite.com" {
			return errors.New("webhook host must be open.feishu.cn or open.larksuite.com")
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
			return errors.New("private or loopback IP address is not allowed")
		}
	}
	return nil
}

// EncryptSecretHex encrypts plaintext using AES-256-GCM with a random 12-byte nonce ("gcm:v1:<hex>").
func EncryptSecretHex(plaintext string) (string, error) {
	if strings.TrimSpace(plaintext) == "" {
		return "", nil
	}
	block, err := aes.NewCipher(deriveGCMKey())
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return gcmPrefix + hex.EncodeToString(sealed), nil
}

// DecryptSecretHex decrypts AES-256-GCM ("gcm:v1:...") or legacy AES-128-ECB lowercase hex ciphertext back to plaintext.
// Falls back to returning the original string if it is not valid ciphertext (legacy compatibility).
func DecryptSecretHex(ciphertext string) string {
	trimmed := strings.TrimSpace(ciphertext)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, gcmPrefix) {
		raw, err := hex.DecodeString(strings.TrimPrefix(trimmed, gcmPrefix))
		if err != nil {
			return ""
		}
		block, err := aes.NewCipher(deriveGCMKey())
		if err != nil {
			return ""
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return ""
		}
		ns := gcm.NonceSize()
		if len(raw) < ns {
			return ""
		}
		plain, err := gcm.Open(nil, raw[:ns], raw[ns:], nil)
		if err != nil {
			return ""
		}
		return string(plain)
	}
	raw, err := hex.DecodeString(trimmed)
	if err != nil || len(raw) == 0 || len(raw)%aes.BlockSize != 0 {
		return trimmed
	}
	block, err := aes.NewCipher(defaultAESKey)
	if err != nil {
		return trimmed
	}
	out := make([]byte, len(raw))
	bs := block.BlockSize()
	for i := 0; i < len(raw); i += bs {
		block.Decrypt(out[i:i+bs], raw[i:i+bs])
	}
	unpadded, err := pkcs7Unpad(out, bs)
	if err != nil {
		return trimmed
	}
	return string(unpadded)
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	padLen := blockSize - (len(data) % blockSize)
	padding := bytes.Repeat([]byte{byte(padLen)}, padLen)
	return append(data, padding...)
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("invalid padded data length")
	}
	padLen := int(data[len(data)-1])
	if padLen == 0 || padLen > blockSize || padLen > len(data) {
		return nil, errors.New("invalid PKCS7 padding")
	}
	for i := len(data) - padLen; i < len(data); i++ {
		if data[i] != byte(padLen) {
			return nil, errors.New("invalid PKCS7 padding bytes")
		}
	}
	return data[:len(data)-padLen], nil
}

// ParsePKCS8PrivateKey parses a base64 (optionally PEM-wrapped) PKCS#8 RSA private key.
func ParsePKCS8PrivateKey(privBase64 string) (*rsa.PrivateKey, error) {
	clean := strings.TrimSpace(privBase64)
	clean = strings.ReplaceAll(clean, "-----BEGIN PRIVATE KEY-----", "")
	clean = strings.ReplaceAll(clean, "-----END PRIVATE KEY-----", "")
	clean = strings.ReplaceAll(clean, "-----BEGIN RSA PRIVATE KEY-----", "")
	clean = strings.ReplaceAll(clean, "-----END RSA PRIVATE KEY-----", "")
	clean = strings.ReplaceAll(clean, "\r", "")
	clean = strings.ReplaceAll(clean, "\n", "")
	clean = strings.ReplaceAll(clean, " ", "")

	der, err := base64.StdEncoding.DecodeString(clean)
	if err != nil {
		return nil, err
	}
	if key, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		if rsaKey, ok := key.(*rsa.PrivateKey); ok {
			return rsaKey, nil
		}
		return nil, errors.New("key is not RSA private key")
	}
	return x509.ParsePKCS1PrivateKey(der)
}

// RSAEncryptPrivateBase64 replicates Java Hutool rsa.encryptBase64(plain, KeyType.PrivateKey)
// using PKCS#1 v1.5 type-1 padding in chunks of (keyBytes - 11).
func RSAEncryptPrivateBase64(priv *rsa.PrivateKey, plaintext string) (string, error) {
	if priv == nil {
		return "", errors.New("nil RSA private key")
	}
	data := []byte(plaintext)
	maxBlock := priv.Size() - 11
	if maxBlock <= 0 {
		return "", errors.New("invalid RSA key size")
	}
	var out bytes.Buffer
	for offset := 0; offset < len(data); offset += maxBlock {
		end := offset + maxBlock
		if end > len(data) {
			end = len(data)
		}
		// crypto.Hash(0) performs raw PKCS#1 v1.5 type-1 private-key encryption without ASN.1 DigestInfo prefix.
		block, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.Hash(0), data[offset:end])
		if err != nil {
			return "", err
		}
		out.Write(block)
	}
	return base64.StdEncoding.EncodeToString(out.Bytes()), nil
}

// RSADecryptPrivateBase64AndDecode replicates Java Hutool rsa.decryptStr(b64, KeyType.PrivateKey) + URLUtil.decode.
func RSADecryptPrivateBase64AndDecode(priv *rsa.PrivateKey, cipherBase64 string) (string, error) {
	if priv == nil {
		return "", errors.New("nil RSA private key")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(cipherBase64))
	if err != nil {
		return "", err
	}
	blockSize := priv.Size()
	if blockSize <= 0 || len(raw)%blockSize != 0 {
		return "", errors.New("invalid RSA ciphertext block length")
	}
	var plain bytes.Buffer
	for offset := 0; offset < len(raw); offset += blockSize {
		chunk, err := rsa.DecryptPKCS1v15(rand.Reader, priv, raw[offset:offset+blockSize])
		if err != nil {
			return "", err
		}
		plain.Write(chunk)
	}
	decrypted := plain.String()
	decoded, err := url.QueryUnescape(decrypted)
	if err != nil {
		return decrypted, nil
	}
	return decoded, nil
}
