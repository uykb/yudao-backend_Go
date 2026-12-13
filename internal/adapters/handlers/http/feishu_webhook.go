package http

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/db"
)

// FeishuWebhookHandler 飞书回调 Webhook 处理器（用于 URL 挑战验证与考勤代申请审批回调）
type FeishuWebhookHandler struct {
	cache                *db.HotCache
	onAttendanceApproval func(ctx context.Context, approvalCode, instanceCode, status, operator string)
}

// NewFeishuWebhookHandler 创建飞书回调处理器
func NewFeishuWebhookHandler() *FeishuWebhookHandler {
	return &FeishuWebhookHandler{}
}

// SetCache 注入进程内缓存，用于飞书事件 event_id 幂等去重
func (h *FeishuWebhookHandler) SetCache(cache *db.HotCache) {
	h.cache = cache
}

// SetAttendanceApprovalHook 注册考勤代申请审批回调钩子
func (h *FeishuWebhookHandler) SetAttendanceApprovalHook(fn func(ctx context.Context, approvalCode, instanceCode, status, operator string)) {
	h.onAttendanceApproval = fn
}

// RegisterRoutes 注册飞书 Webhook 路由（多路径兼容）
func (h *FeishuWebhookHandler) RegisterRoutes(r *gin.Engine) {
	webhookRoutes := []string{
		"/webhook/feishu",
		"/admin-api/crm/feishu/webhook",
		"/admin-api/attendance/feishu/webhook",
	}

	for _, p := range webhookRoutes {
		r.GET(p, func(c *gin.Context) {
			c.String(http.StatusOK, "Feishu Webhook Gateway Online (Go SQLite Engine)")
		})
		r.POST(p, h.HandleFeishuCallback)
	}
}

// FeishuCallbackPayload 飞书回调结构（兼容 1.0 event_callback 与 2.0 schema + 可选 AES 加密）
type FeishuCallbackPayload struct {
	Encrypt string `json:"encrypt"`

	// 验证 Challenge 报文
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Token     string `json:"token"`

	// 2.0 事件报文
	Schema string `json:"schema"`
	Header struct {
		EventID    string `json:"event_id"`
		EventType  string `json:"event_type"`
		CreateTime string `json:"create_time"`
		Token      string `json:"token"`
		AppID      string `json:"app_id"`
	} `json:"header"`
	Event struct {
		Type         string          `json:"type"`
		ApprovalCode string          `json:"approval_code"`
		InstanceCode string          `json:"instance_code"`
		Status       string          `json:"status"` // APPROVED / REJECTED / CANCELED / DELETED
		CustomKey    string          `json:"custom_key"`
		Operator     string          `json:"operator"`
		OperateTime  json.RawMessage `json:"operate_time"`
		Remark       string          `json:"remark"`
	} `json:"event"`
}

// decryptFeishuEventBody 使用飞书 Encrypt Key 进行 AES-256-CBC 解密
func decryptFeishuEventBody(encryptStr, encryptKey string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encryptStr))
	if err != nil {
		return nil, err
	}
	if len(raw) < aes.BlockSize {
		return nil, fmt.Errorf("ciphertext too short")
	}
	keyHash := sha256.Sum256([]byte(encryptKey))
	block, err := aes.NewCipher(keyHash[:])
	if err != nil {
		return nil, err
	}
	iv := raw[:aes.BlockSize]
	ciphertext := raw[aes.BlockSize:]
	if len(ciphertext)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("ciphertext not a multiple of block size")
	}
	mode := cipher.NewCBCDecrypter(block, iv)
	plaintext := make([]byte, len(ciphertext))
	mode.CryptBlocks(plaintext, ciphertext)

	if len(plaintext) == 0 {
		return nil, fmt.Errorf("empty plaintext")
	}
	pad := int(plaintext[len(plaintext)-1])
	if pad <= 0 || pad > aes.BlockSize || pad > len(plaintext) {
		return nil, fmt.Errorf("invalid pkcs7 padding")
	}
	for i := len(plaintext) - pad; i < len(plaintext); i++ {
		if int(plaintext[i]) != pad {
			return nil, fmt.Errorf("invalid pkcs7 padding bytes")
		}
	}
	return plaintext[:len(plaintext)-pad], nil
}

// HandleFeishuCallback 处理飞书审批实例事件回调并触发考勤代申请入账
func (h *FeishuWebhookHandler) HandleFeishuCallback(c *gin.Context) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 512*1024))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "读取请求体失败"})
		return
	}

	var payload FeishuCallbackPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		log.Printf("[WARN] Failed to unmarshal feishu callback: %v, body: %s", err, string(body))
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "ignored"})
		return
	}

	encryptKey := strings.TrimSpace(os.Getenv("FEISHU_ENCRYPT_KEY"))
	if encryptKey != "" {
		if strings.TrimSpace(payload.Encrypt) == "" {
			log.Printf("[WARN] Rejected unencrypted Feishu callback while FEISHU_ENCRYPT_KEY is configured")
			c.JSON(http.StatusForbidden, gin.H{"code": 403, "msg": "encrypted payload required"})
			return
		}
		if sig := strings.TrimSpace(c.GetHeader("X-Lark-Signature")); sig != "" {
			ts := c.GetHeader("X-Lark-Request-Timestamp")
			nonce := c.GetHeader("X-Lark-Request-Nonce")
			sum := sha256.Sum256([]byte(ts + nonce + encryptKey + string(body)))
			expectedSig := hex.EncodeToString(sum[:])
			if subtle.ConstantTimeCompare([]byte(strings.ToLower(sig)), []byte(expectedSig)) != 1 {
				log.Printf("[WARN] Rejected Feishu callback due to X-Lark-Signature mismatch")
				c.JSON(http.StatusForbidden, gin.H{"code": 403, "msg": "invalid signature"})
				return
			}
		}
		decrypted, dErr := decryptFeishuEventBody(payload.Encrypt, encryptKey)
		if dErr != nil {
			log.Printf("[WARN] Failed to decrypt Feishu callback: %v", dErr)
			c.JSON(http.StatusForbidden, gin.H{"code": 403, "msg": "decrypt failed"})
			return
		}
		payload = FeishuCallbackPayload{}
		if err := json.Unmarshal(decrypted, &payload); err != nil {
			log.Printf("[WARN] Failed to unmarshal decrypted Feishu callback: %v", err)
			c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "invalid decrypted payload"})
			return
		}
	} else if strings.TrimSpace(payload.Encrypt) != "" {
		log.Printf("[WARN] Received encrypted Feishu callback but FEISHU_ENCRYPT_KEY is not configured")
		c.JSON(http.StatusForbidden, gin.H{"code": 403, "msg": "encrypt key not configured"})
		return
	}

	if expectedToken := strings.TrimSpace(os.Getenv("FEISHU_VERIFICATION_TOKEN")); expectedToken != "" {
		actualToken := strings.TrimSpace(payload.Header.Token)
		if actualToken == "" {
			actualToken = strings.TrimSpace(payload.Token)
		}
		if subtle.ConstantTimeCompare([]byte(expectedToken), []byte(actualToken)) != 1 {
			log.Printf("[WARN] Rejected Feishu callback due to verification token mismatch")
			c.JSON(http.StatusForbidden, gin.H{"code": 403, "msg": "invalid verification token"})
			return
		}
	}

	// 1. 处理飞书 URL 验证握手 (Challenge)
	if payload.Type == "url_verification" {
		log.Printf("[INFO] Answering Feishu URL verification challenge")
		c.JSON(http.StatusOK, gin.H{"challenge": payload.Challenge})
		return
	}

	if evtID := strings.TrimSpace(payload.Header.EventID); evtID != "" && h.cache != nil {
		if !h.cache.SetNXMemory("feishu:webhook:evt:"+evtID, "1", 24*time.Hour) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "duplicate event ignored"})
			return
		}
	}

	// 2. 解析审批实例状态变更事件 (2.0 header.event_type 或 1.0 event.type / instance_code)
	eventType := payload.Header.EventType
	if eventType == "" {
		eventType = payload.Event.Type
	}
	if eventType == "approval_instance" || payload.Event.InstanceCode != "" {
		approvalCode := payload.Event.ApprovalCode
		instanceCode := payload.Event.InstanceCode
		status := payload.Event.Status
		operator := payload.Event.Operator

		log.Printf("[INFO] Received Feishu Approval Event: code=%s instance=%s, status=%s, operator=%s",
			approvalCode, instanceCode, status, operator)

		if h.onAttendanceApproval != nil {
			go func() {
				defer func() {
					if r := recover(); r != nil {
						log.Printf("[FeishuWebhook] Panic recovered in approval hook: %v", r)
					}
				}()
				hookCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				h.onAttendanceApproval(hookCtx, approvalCode, instanceCode, status, operator)
			}()
		}
	}

	// 按照飞书协议必须返回 200 与 {"code": 0}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success"})
}
