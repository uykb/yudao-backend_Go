package hikvision

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
)

// defaultAESKey matches Java AttendanceHikvisionConfigServiceImpl.AES_KEY ("YW_HIK_2026_KEY!").
var defaultAESKey = []byte("YW_HIK_2026_KEY!")

// EncryptSecretHex encrypts plaintext using AES-128-ECB + PKCS7 padding and returns lowercase hex.
func EncryptSecretHex(plaintext string) (string, error) {
	if strings.TrimSpace(plaintext) == "" {
		return "", nil
	}
	block, err := aes.NewCipher(defaultAESKey)
	if err != nil {
		return "", err
	}
	padded := pkcs7Pad([]byte(plaintext), block.BlockSize())
	out := make([]byte, len(padded))
	bs := block.BlockSize()
	for i := 0; i < len(padded); i += bs {
		block.Encrypt(out[i:i+bs], padded[i:i+bs])
	}
	return hex.EncodeToString(out), nil
}

// DecryptSecretHex decrypts Hutool AES-128-ECB lowercase hex ciphertext back to plaintext.
// Falls back to returning the original string if it is not valid hex ciphertext (legacy compatibility).
func DecryptSecretHex(ciphertext string) string {
	trimmed := strings.TrimSpace(ciphertext)
	if trimmed == "" {
		return ""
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
