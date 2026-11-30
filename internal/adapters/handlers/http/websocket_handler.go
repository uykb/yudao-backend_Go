package http

import (
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin: func(r *http.Request) bool {
		return true // 允许跨域连接（对齐多域名与开发环境）
	},
}

// WebSocketHandler 全局 WebSocket 适配处理器 (支持心跳探活与实时通知)
type WebSocketHandler struct {
	clients map[*websocket.Conn]bool
	mu      sync.RWMutex
}

func NewWebSocketHandler() *WebSocketHandler {
	return &WebSocketHandler{
		clients: make(map[*websocket.Conn]bool),
	}
}

func (h *WebSocketHandler) RegisterRoutes(r *gin.Engine) {
	// 支持前端直接请求 /infra/ws 以及 /admin-api/infra/ws
	r.GET("/infra/ws", h.HandleWebSocket)
	r.GET("/admin-api/infra/ws", h.HandleWebSocket)
}

func (h *WebSocketHandler) HandleWebSocket(c *gin.Context) {
	token := c.Query("token")
	conn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		log.Printf("[WARN] WebSocket upgrade failed: %v", err)
		return
	}

	h.mu.Lock()
	h.clients[conn] = true
	h.mu.Unlock()

	log.Printf("[INFO] WebSocket client connected (token_len=%d, remote=%s)", len(token), conn.RemoteAddr())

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
			if err := conn.WriteMessage(websocket.TextMessage, []byte("pong")); err != nil {
				break
			}
		}
	}
}
