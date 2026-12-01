package hikvision

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"net/url"
	"testing"
)

func TestAESRoundTrip(t *testing.T) {
	orig := "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQTestSecretValue123456"
	hexEnc, err := EncryptSecretHex(orig)
	if err != nil {
		t.Fatalf("EncryptSecretHex error: %v", err)
	}
	dec := DecryptSecretHex(hexEnc)
	if dec != orig {
		t.Fatalf("DecryptSecretHex mismatch: got %q, want %q", dec, orig)
	}
}

func TestRSAPrivateChunkedRoundTrip(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey failed: %v", err)
	}
	parsed, err := ParsePKCS8PrivateKey(base64.StdEncoding.EncodeToString(der))
	if err != nil {
		t.Fatalf("ParsePKCS8PrivateKey failed: %v", err)
	}

	// 1. Test PrivateKey encrypt (for bodySecret) -> PublicKey verify (Hash(0))
	payload := `{"beginDate":"2026-12-01","endDate":"2026-12-01","page":1,"size":100,"extra":"` +
		url.QueryEscape("广州耀威包装容器有限公司测试长字符串填充超过单块长度限制117字节") + `"}`
	encPriv, err := RSAEncryptPrivateBase64(parsed, payload)
	if err != nil {
		t.Fatalf("RSAEncryptPrivateBase64 failed: %v", err)
	}
	sigBytes, _ := base64.StdEncoding.DecodeString(encPriv)
	maxBlock := parsed.Size() - 11
	for i, off := 0, 0; off < len(payload); i, off = i+1, off+maxBlock {
		end := off + maxBlock
		if end > len(payload) {
			end = len(payload)
		}
		blkSig := sigBytes[i*parsed.Size() : (i+1)*parsed.Size()]
		if err := rsa.VerifyPKCS1v15(&parsed.PublicKey, 0, []byte(payload[off:end]), blkSig); err != nil {
			t.Fatalf("VerifyPKCS1v15 chunk %d failed: %v", i, err)
		}
	}

	// 2. Test PublicKey encrypt (simulating Hikvision response) -> PrivateKey decrypt + URL decode
	var srvCipher []byte
	for off := 0; off < len(payload); off += maxBlock {
		end := off + maxBlock
		if end > len(payload) {
			end = len(payload)
		}
		chunkEnc, err := rsa.EncryptPKCS1v15(rand.Reader, &parsed.PublicKey, []byte(payload[off:end]))
		if err != nil {
			t.Fatalf("EncryptPKCS1v15 failed: %v", err)
		}
		srvCipher = append(srvCipher, chunkEnc...)
	}
	dec, err := RSADecryptPrivateBase64AndDecode(parsed, base64.StdEncoding.EncodeToString(srvCipher))
	if err != nil {
		t.Fatalf("RSADecryptPrivateBase64AndDecode failed: %v", err)
	}
	want, _ := url.QueryUnescape(payload)
	if dec != want {
		t.Fatalf("RSA roundtrip mismatch:\ngot:  %q\nwant: %q", dec, want)
	}
}

func TestParseJSONMapStringEventInfo(t *testing.T) {
	encoded := `{"employeeNo":"40","personName":"谭春娥","deviceSerial":"GT7038436-1","gmtCreate":"2026-12-01 20:46:30","authResult":1}`
	m := parseJSONMap(encoded)
	if m == nil {
		t.Fatalf("expected non-nil map from JSON-encoded eventInfo string")
	}
	if got := getString(m, "employeeNo"); got != "40" {
		t.Fatalf("employeeNo = %q, want 40", got)
	}
	if got := getString(m, "deviceSerial"); got != "GT7038436-1" {
		t.Fatalf("deviceSerial = %q, want GT7038436-1", got)
	}
}
