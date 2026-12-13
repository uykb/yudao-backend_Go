package http

import (
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"

	"yw-attendance-engine/internal/adapters/db"
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin: func(r *http.Request) bool {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin == "" {
			return true
		}
		return isAllowedOrigin(origin)
	},
}

// WebSocketHandler 全局 WebSocket 适配处理器 (支持鉴权握手、心跳探活与实时通知)
type WebSocketHandler struct {
	cache   *db.HotCache
	clients map[*websocket.Conn]bool
	mu      sync.RWMutex
}

func NewWebSocketHandler(cache *db.HotCache) *WebSocketHandler {
	return &WebSocketHandler{
		cache:   cache,
		clients: make(map[*websocket.Conn]bool),
	}
}

func (h *WebSocketHandler) RegisterRoutes(r *gin.Engine) {
	// 支持前端直接请求 /infra/ws 以及 /admin-api/infra/ws
	r.GET("/infra/ws", h.HandleWebSocket)
	r.GET("/admin-api/infra/ws", h.HandleWebSocket)
}

func (h *WebSocketHandler) HandleWebSocket(c *gin.Context) {
	token := strings.TrimSpace(c.Query("token"))
	if token == "" {
		authHeader := strings.TrimSpace(c.GetHeader("Authorization"))
		if strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
			token = strings.TrimSpace(authHeader[7:])
		}
	}
	if h.cache != nil {
		if token == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": "WebSocket 鉴权失败"})
			return
		}
		if _, ok := h.cache.Get(c.Request.Context(), "yw_go_token:"+token); !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": "WebSocket 令牌无效或已过期"})
			return
		}
	}

	h.mu.RLock()
	clientCount := len(h.clients)
	h.mu.RUnlock()
	if clientCount >= 512 {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"code": 503, "msg": "WebSocket 连接数达到上限"})
		return
	}

	conn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		log.Printf("[WARN] WebSocket upgrade failed: %v", err)
		return
	}

	h.mu.Lock()
	h.clients[conn] = true
	h.mu.Unlock()

	log.Printf("[INFO] WebSocket client connected (remote=%s)", conn.RemoteAddr())

	defer func() {
		h.mu.Lock()
		delete(h.clients, conn)
		h.mu.Unlock()
		_ = conn.Close()
		log.Printf("[INFO] WebSocket client disconnected: %s", conn.RemoteAddr())
	}()

	// 设置读取限制与保活超时
	conn.SetReadLimit(4096)
	_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		return nil
	})

	for {
		messageType, message, err := conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				log.Printf("[DEBUG] WebSocket read close: %v", err)
			}
			break
		}

		_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))

		// 针对前端心跳纯文本 'ping'，立即响应纯文本 'pong'
		if messageType == websocket.TextMessage && string(message) == "ping" {
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := conn.WriteMessage(websocket.TextMessage, []byte("pong")); err != nil {
				break
			}
		}
	}
}
