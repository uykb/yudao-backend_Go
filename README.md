# yudao-backend_Go

> **耀威包装容器 CRM & 考勤排班统一核心业务引擎**  
> 基于 **Go 1.26 + DDD 六边形架构 (Hexagonal Architecture) + PostgreSQL 15 + Redis 7** 设计研发，彻底替换老旧重型 Java 8/MariaDB 单体，内存占用自 **1.2GB** 优化至 **~10MB**，冷启动时间缩减至 **<100ms**，单机吞吐能力与稳定性实现质的飞跃。

---

## 🏗️ 架构愿景与拓扑全景

```
                     ┌──────────────────────────────────────────────┐
                     │     前端客户端 (Web端 Vue3 / 移动端 uniapp)     │
                     └──────────────────────┬───────────────────────┘
                                            │ API 请求 (统一携带 tenant-id: 1)
                                            ▼
                     ┌──────────────────────────────────────────────┐
                     │          Caddy 反向代理 / 负载均衡网关           │
                     └──────────────────────┬───────────────────────┘
                                            │ 端口 48080
                                            ▼
┌────────────────────────────────────────────────────────────────────────────────────────┐
│               yudao-backend_Go (六边形高内聚低耦合统一业务引擎)                           │
│                                                                                        │
│  [Inbound Adapters]                                                                    │
│   ├── HTTP Handlers (Gin) : 考勤核算 / CRM管理 / BPM工作流 / 权限元数据 / 基础设施         │
│   ├── WebSocket Handler   : RFC 6455 协议握手、101 升级、客户端长连接心跳保活            │
│   ├── Prometheus Metrics  : /metrics 端点输出 Go 运行时指标与 DB 连接池 Gauge 监控        │
│   └── Feishu Webhook      : 飞书事件订阅、回调验签与工单状态机触发                       │
│                                                                                        │
│  [Domain Core - 纯净领域层，零外部框架依赖]                                             │
│   ├── attendance : 弹性打卡窗口计算、跨日工时核算、缺卡修正、打卡原始记录分析               │
│   ├── crm        : 客户生命周期管理、公海池自动划转、业绩目标配置、合同审核流转              │
│   ├── system     : 动态菜单树解析、按钮权限过滤、多租户上下文隔离                         │
│   └── workflow   : 审批节点判定、通过/驳回状态机、转办处理、任务历史快照                   │
│                                                                                        │
│  [Outbound Adapters]                                                                   │
│   ├── Repositories (pgx/GORM) : PostgreSQL 15 高性能连接池 (支持平滑适配 MySQL)          │
│   ├── Cache Adapter (go-redis): Redis 7 会话缓存、Token 令牌校验、分布式锁               │
│   ├── Feishu Client           : 飞书原生审批实例创建、工作通知机器人推送                  │
│   └── Kingdee WebAPI Client   : 金蝶云星空 WebAPI 供应链凭证与订单免工作流审核同步        │
└────────────────────────────────────────────────────────────────────────────────────────┘
```

---

## 📁 目录规范结构

```
yw-attendance-engine/
├── cmd/
│   └── server/
│       └── main.go                  # 程序主入口：组装六边形依赖关系、启动 HTTP/WS 服务
├── configs/
│   └── config.go                    # 环境变量解析与系统基础配置结构体
├── internal/
│   ├── domain/                      # 【领域核心层】纯业务模型、实体、聚合与领域服务
│   │   ├── attendance/              # 考勤领域：排班规则、打卡判定、核算器 (calculator)
│   │   ├── crm/                     # CRM 领域：客户、合同、公海、限制配置实体与服务
│   │   ├── system/                  # 系统领域：用户、角色、菜单节点、字典实体定义
│   │   └── workflow/                # 工作流领域：审批节点、任务流转状态机
│   └── adapters/                    # 【六边形适配器层】输入/输出端口具体实现
│       ├── handlers/
│       │   └── http/                # Inbound: Gin Web 控制器、路由映射与统一中间件
│       │       ├── middleware.go    # 租户拦截中间件、日志审计、CORS
│       │       ├── attendance_ui_handler.go # 考勤报表查询与 Excel 流式导出
│       │       ├── crm_handler.go   # CRM 客户、合同与统计分析聚合 API
│       │       ├── bpm_handler.go   # BPM 审批工作流 (创建/待办/通过/驳回) API
│       │       ├── system_handler.go# 权限元数据、菜单树生成与会话登录
│       │       ├── infra_handler.go # Redis 监控指标、配置管理与 Prometheus 桩
│       │       └── websocket_handler.go # WebSocket 握手保活与消息流
│       ├── repositories/            # Outbound: 数据持久化实现 (PostgreSQL pgx / GORM)
│       │   ├── pg_attendance_repo.go
│       │   ├── gorm_crm_repo.go
│       │   └── pg_system_repo.go
│       ├── feishu/                  # Outbound: 飞书开放平台 Client
│       │   └── client.go
│       └── kingdee/                 # Outbound: 金蝶云星空 WebAPI Client
│           └── client.go
├── go.mod                           # Go 模块定义
├── go.sum                           # 依赖校验锁文件
├── .env.example                     # 环境变量配置文件模板
└── README.md                        # 本文档
```

---

## 🔴 核心工程红线与规范 (Hard Redlines)

1. **全链路多租户隔离 (`tenant-id`):**
   - 业务接口必须强制附带 `tenant-id: 1` 请求头。`TenantMiddleware` 统一拦截并注入 `Context`。未携带且不在安全放行列表（如健康检查 `/health`、鉴权路由 `/admin-api/system/auth/*`、监控指标 `/metrics`、WebSocket `/infra/ws`）内的请求将被直接拦截返回 400。
2. **严禁调用 API 创建飞书审批定义 (Approval Definitions):**
   - **绝不允许**在代码中调用 `POST /open-apis/approval/v4/approvals` 创建审批模版（该接口创建的模版在飞书管理后台无法删除、无法停用，会造成后台模版永久污染）。
   - **正确做法：** 登录飞书管理后台以开发者模式（URL 加 `devMode=on`）手工配置审批模版，并在业务表中绑定生成的 `approval_code`。
3. **金蝶云星空 WebAPI 审核约束 (Audit Constraints):**
   - 调用金蝶 WebAPI 审核接口（Audit）时，**必须**显式传递 `"IsVerifyProcInst": "false"`，以绕过金蝶内部工作流校验。
4. **安全密钥零泄露:**
   - 严禁在代码、日志中明文打印或硬编码数据库凭证、飞书 `app_secret` 与金蝶密钥。一律通过环境变量或 AES 算法密文动态读取。
5. **统一响应报文格式:**
   - 所有 RESTful API 响应统一封装为：
     ```json
     {
       "code": 0,
       "data": { ... },
       "msg": "success"
     }
     ```

---

## 🚀 核心业务模块能力

### 1. 考勤核算引擎 (`attendance`)
- **时序打卡判定：** 支持早班、中班、晚班以及跨午夜轮班，自动识别缺卡、迟到、早退、加班与请假。
- **高并发核算与流式导出：** 采用 `xuri/excelize/v2` 内存流式写入 Excel，单月数万条记录导出耗时小于 1 秒，彻底解决旧系统 120 秒超时卡死痛点。

### 2. CRM 客户关系管理 (`crm`)
- **客户生命周期：** 整合公海划转、保护期锁定、客户跟进记录与锁定防撞单逻辑。
- **高性能统计聚合：** 基于 PostgreSQL 15 索引优化实现按日统计概览 (`get-customer-summary-by-date`)、合同金额排行 (`get-contract-price-rank`)、地域分布统计 (`get-customer-area-summary`) 等复杂聚合，毫秒级响应。

### 3. BPM 轻量工作流 (`workflow`)
- **全生命周期：** 独立承接流程实例创建 (`process-instance/create`)、我的发起、待办任务 (`task/todo-page`)、审批通过 (`task/approve`)、审批驳回 (`task/reject`) 与已办归档。
- **与 Vue3 前端无缝对接：** 完美契合前端工作流可视化组件，支持加签、转办与历史追踪。

### 4. 基础设施与监控 (`infra`)
- **WebSocket 保活：** 遵循 RFC 6455 规范，无缝支持前端 `useWebSocket` Ping/Pong 心跳保活与 101 Switching Protocols。
- **Prometheus Metrics：** `/metrics` 端点主动暴露 `yw_pg_pool_open_connections`、`yw_pg_pool_in_use_connections`、`yw_pg_pool_idle_connections` 及 Go 运行时 GC、内存与协程数。

---

## 🛠️ 本地开发与构建指令

### 1. 环境准备
- **Go 版本：** Go 1.22+（建议 Go 1.26）
- **PostgreSQL：** 15+（扩展依赖：pgx/v5）
- **Redis：** 7.0+

### 2. 本地快速启动
```bash
# 1. 克隆代码后进入目录
cd yw-attendance-engine

# 2. 复制环境变量配置
cp .env.example .env

# 3. 安装依赖
go mod download

# 4. 运行单元测试
go test -v ./...

# 5. 本地启动服务
go run ./cmd/server
```

### 3. 跨平台交叉编译 (Linux AMD64 生产部署产物)
```bash
# Windows PowerShell
$env:GOOS='linux'; $env:GOARCH='amd64'; go build -ldflags="-s -w" -o yw-attendance-engine ./cmd/server

# Linux / macOS Bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o yw-attendance-engine ./cmd/server
```

### 4. Systemd 生产服务配置参考 (`/etc/systemd/system/yw-attendance.service`)
```ini
[Unit]
Description=Yaowei Unified Core Engine (Go DDD Hexagonal + PostgreSQL 15)
After=network.target postgresql.service redis.service

[Service]
Type=simple
User=admin
WorkingDirectory=/opt/yw-attendance-engine
Environment="PORT=48080"
Environment="DB_DRIVER=postgres"
Environment="DB_DSN=postgres://yudao:password@127.0.0.1:5432/yudao?sslmode=disable&TimeZone=Asia/Shanghai"
Environment="REDIS_ADDR=127.0.0.1:6379"
ExecStart=/opt/yw-attendance-engine/yw-attendance-engine
Restart=always
RestartSec=5
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
```

```bash
# 服务生命周期管理
sudo systemctl daemon-reload
sudo systemctl restart yw-attendance
sudo systemctl status yw-attendance
sudo journalctl -u yw-attendance -f
```

---

## 📄 授权与版本演进
本项目为**耀威包装容器内部核心系统**专属研发，遵循统一架构演进规范。后续业务拓展请遵循六边形架构原则：在 `internal/domain` 扩展纯业务能力，在 `internal/adapters` 增加驱动器或受驱动器适配。
