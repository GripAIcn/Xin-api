# Xin API 🚀

[中文](./README.md) | English

<p align="center">
  <strong>A high-performance gateway for unified LLM API management, full-link tracing, and smart distribution</strong>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.25+-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go Version">
  <img src="https://img.shields.io/badge/Gin-1.12-00ADD8?style=flat-square" alt="Gin Framework">
  <img src="https://img.shields.io/badge/React-19-61DAFB?style=flat-square&logo=react&logoColor=white" alt="React">
  <img src="https://img.shields.io/badge/PostgreSQL-16-336791?style=flat-square&logo=postgresql&logoColor=white" alt="PostgreSQL">
  <img src="https://img.shields.io/badge/Redis-7-DC382D?style=flat-square&logo=redis&logoColor=white" alt="Redis">
  <img src="https://img.shields.io/badge/Nginx-Alpine-009639?style=flat-square&logo=nginx&logoColor=white" alt="Nginx">
  <img src="https://img.shields.io/badge/Docker-Ready-2496ED?style=flat-square&logo=docker&logoColor=white" alt="Docker Ready">
</p>

---

## ✨ Introduction

Xin API is a high-performance Large Language Model (LLM) gateway service that seamlessly integrates with mainstream models like OpenAI, Anthropic Claude, DeepSeek, Gemini, and more — providing unified API access, channel routing, billing, and observability.

[Screenshots](#-screenshots) · [Quick Start](#-quick-start)

### Core Features

- **🎯 Unified API Gateway**: Expose `/v1/chat/completions`, `/v1/responses`, `/v1/messages` (Anthropic Messages compatible), and `/v1beta/models/{model}:generateContent` as inbound endpoints, standardizing different LLM APIs behind a unified gateway
- **🔀 Smart Distribution**: Route by priority plus weighted round-robin within the same priority; retry automatically and exclude failed channels
- **🛡️ Circuit Breaker**: Redis-backed distributed passive circuit breaker that isolates a channel after consecutive failures and probes for recovery at a configurable interval
- **⚡ Login rate limiting** uses a Redis token bucket per client IP. The data-plane `rpm_limit` and `tpm_limit` settings are reserved.
- **👥 Unified Channel Management**: Manage upstream provider channels with weights, priorities, and status, including per-channel model management (create/update/delete, enable/disable, fetch models from upstream)
- **🗂️ Model Management**: Aggregate available models across channels by logical model name, with cross-channel bulk create, edit, and enable/disable
- **🔁 Model Name Mapping**: Register the upstream model name per "channel × external model name"; rewrite the outgoing request to the upstream name and restore the external name in responses
- **🧩 Protocol adapters** support OpenAI Chat, OpenAI Responses, Anthropic Messages, and Gemini. The `openai_responses` channel provider forwards native Responses requests, including streaming and client-side function calls.
- **💰 Billing and settlement** use price plans that can be shared across channel models. Total input selects the context tier. The gateway applies the service-mode multiplier and prices ordinary input, output, cache reads, and short- and long-duration cache writes separately. When the provider reports only a cache-write total, the short-duration rate applies. Each charge records the effective rates, channel-model multiplier, exchange rate, and amount settled in CNY.
- **🧾 Billing reconciliation** lets administrators record provider statement details, preview charges, and settle verified usage at the rates captured for the request. Once the statement period ends, administrators can close a case with a partial or zero charge. The request ID links the decision to the corresponding request and billing records within the ledger.
- **🔑 API Key Management**: Flexible API key distribution and revocation
- **🧪 Channel Health Check**: One-click manual channel testing, supporting single/batch testing of multi-model connectivity
- **📋 Full-Link Logging**: Request logs, billing logs, and audit logs, with optional request/response payload persistence (disabled by default)
- **📈 Channel Metrics Aggregation**: 60-second windows for success rate, TTFT, latency, TPOT, RPM/TPM, with a 7-day backfill on startup
- **🌐 Web Admin Dashboard**: Modern management UI built with React 19 + Tailwind CSS
- **🐳 Containerized Deployment**: Out-of-the-box Docker Compose deployment

---

## 🏗️ Architecture

### Tech Stack

| Layer | Technology |
|-------|------------|
| **Frontend** | React 19 + TypeScript + Vite + Tailwind CSS + Radix UI + Zustand |
| **Backend** | Go 1.25 + Gin 1.12 + GORM + JWT |
| **Database** | PostgreSQL 16 (metadata; tables created via AutoMigrate on startup) |
| **Cache** | Redis 7 (channel query cache, circuit breaker state) |
| **Proxy** | Nginx (reverse proxy, SSE passthrough) |
| **Deployment** | Docker + Docker Compose |

---

## 🚀 Quick Start

### Prerequisites

- **Docker Compose deployment** requires Docker and Docker Compose. The image build provides Go and Node.js.
- **Local development** uses Go 1.25+, Node.js 20.19+ on the 20.x line or 22.12+, PostgreSQL 16, and Redis 7.

### Docker Compose One-Click Deployment (Recommended)

```bash
# 1. Clone the repository
git clone https://github.com/GripAIcn/Xin-api.git
cd Xin-api

# 2. Configure environment variables (Compose reads build/.env)
cp .env.example build/.env
# Set the PostgreSQL and Redis passwords in build/.env and use the output of openssl rand -base64 48 for JWT_SECRET

# 3. Build and start services
cd build
docker compose up -d --build

# 4. Access the services
# Console login: http://localhost/login
# API Endpoint:  http://localhost/v1
```

On first startup the gateway creates the database, tables, and `admin` account. Set `ADMIN_INIT_PASSWORD` to choose the initial password, or leave it empty to generate one. To find the generated password, run `docker compose logs app` from `build/` and check the first startup log. The console requires a password change on first login.

### Local Development Setup

#### 1. Start Dependencies

```bash
# Configure local services from the repository root
cp .env.example .env
# Set JWT_SECRET in .env to the output of openssl rand -base64 48
docker compose --env-file .env -f build/docker-compose.yml up -d --wait postgres redis
```

#### 2. Start Backend

```bash
# Run from the repository root so the backend can load the same .env
go mod download
go run ./cmd/xin_api
```

#### 3. Start Frontend Dev Server

```bash
cd web
npm ci
npm run dev
```

Sign in at `http://localhost:5173/login`. Vite forwards requests starting with `/v1` to `http://localhost:8080`. If you used a generated admin password, check the first startup log in the backend terminal.

---

## 🔧 Configuration

### Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `PROXY_PORT` | `8080` | Backend service port |
| `GATEWAY_NODE` | Hostname | Gateway instance identifier, stored in `request_logs.gateway_node` |
| `GIN_MODE` | `release` (`.env.example`) | Gin run mode (debug/release) |
| `POSTGRES_HOST` | `127.0.0.1` | PostgreSQL host |
| `POSTGRES_USER` | `root` | PostgreSQL username |
| `POSTGRES_PASSWORD` | empty | PostgreSQL password (Compose default `123456`) |
| `POSTGRES_DB` | `gateway` | Database name; created automatically if missing |
| `POSTGRES_PORT` | `5432` | PostgreSQL port |
| `REDIS_HOST` | `127.0.0.1` | Redis host |
| `REDIS_PORT` | `6379` | Redis port |
| `REDIS_PASSWORD` | empty | Redis password (Compose default `123456`) |
| `REDIS_DB` | `0` | Redis database number |
| `REDIS_POOL_SIZE` | `20` | Redis connection pool size |
| `JWT_SECRET` | Required | JWT signing secret. Use at least 32 random characters. |
| `JWT_EXPIRE` | `24h` | JWT expiration time |
| `ADMIN_INIT_PASSWORD` | Generated | Password used when creating the admin account. When empty, the gateway logs the generated password on first startup. |
| `CB_FAILURE_THRESHOLD` | `5` | Consecutive failure threshold for the circuit breaker |
| `CB_RECOVERY_INTERVAL` | `60s` | Circuit breaker recovery probe interval |
| `CACHE_CHANNEL_EXPIRE` | `300s` | Channel cache expiration time |
| `ENABLE_TIERED_PRICING_MIGRATION` | `false` | On existing ledgers, set to `true` and restart after all old instances have stopped to enable tiered pricing and high-precision rates. New ledgers enable them automatically. |
| `LOG_REQUEST_BODY` | `false` | Persist request bodies to `request_payloads` |
| `LOG_RESPONSE_BODY` | `false` | Persist response bodies (streaming responses capped at 1 MiB) |
| `PROXY_REQUEST_TIMEOUT` | `120s` | Upstream first-byte (response header) timeout / non-streaming body read limit |
| `PROXY_MAX_BODY_MB` | `10` | Max request body size (MB) |
| `PROXY_STREAM_KEEPALIVE_INTERVAL` | `15s` | Downstream SSE idle keepalive interval (`0` disables) |
| `PROXY_STREAM_IDLE_TIMEOUT` | `300s` | Upstream stream idle limit; stream is ended on timeout (`0` disables) |
| `USD_CNY_RATE` | `7.2` | Initial USD→CNY settlement rate (written to `exchange_rates` only once) |
| `BILLING_STATEMENT_PERIODS` | `[]` | Provider statement periods by ledger and channel. A partial or zero-charge closure requires a matching completed period. See the [environment example](.env.example). |
| `NGINX_HTTP_PORT` | `80` | Nginx HTTP port (Docker Compose only) |
| `NGINX_HTTPS_PORT` | `443` | Nginx HTTPS port (Docker Compose only) |

---

## 🌐 Live Demo

Try Xin API Admin Dashboard at [http://api.gripai.cn/](http://api.gripai.cn/)

- **Username**: admin
- **Password**: 12345678

---

## 📸 Screenshots

These screenshots show the current web interface. The dashboard and request logs use sample data.

### Landing Page

![Xin API landing page with a console sign-in button and a curl example for /v1/chat/completions](screenshot/landing.png)

### Dashboard

![Dashboard showing token usage by ordinary input, cache reads, cache writes, and output, alongside the cache hit rate](screenshot/dashboard.png)

### Request log details

Open a request in the usage log to compare its reported token counts with the corresponding charges.

![Request details showing ordinary input, cache reads, and cache writes, with separate unit prices and subtotals for short- and long-duration writes](screenshot/detail.png)

### Admin Dashboard Features

- **📊 Dashboard**: Overview of requests / success rate / token usage / cost / average time to first token (today, last 7 days, last 30 days), with stacked token usage by ordinary input, cache reads, cache writes, and output. The dashboard also shows the share of input tokens served from cache, request and cost trends, and model, channel, and error rankings
- **Model catalog** lets users search available models, copy a model ID for API requests, and see which routes are free or billed at each multiplier.
- **🔑 API Key Management**: Distribute, list, and revoke the current user's API keys
- **📋 Request logs** can be filtered by time, log type, user, model, channel, and status. Expand a request to inspect ordinary input, cache reads, cache writes, output, and any reasoning tokens reported by the provider.
- **🧾 Billing logs** bring charges, top-ups, and refunds into one view. Each charge shows billed usage, effective unit prices, and the final amount. Administrators can register evidence, preview a settlement, and close a case in the reconciliation dialog.
- **👤 Account & Balance**: View profile and balance; update email/phone and password
- **👥 User Management** (admin): Create accounts, enable/disable, reset passwords, and recharge users
- **🔌 Channel Management** (admin): Configure upstream LLM channels with priority and weight, one-click channel health testing, and per-channel model management (create/update/delete, enable/disable, fetch models from upstream)
- **🗂️ Model Management** (admin): View all channel models aggregated by logical model name; cross-channel create/edit and enable/disable
- **📈 Channel Monitoring** (admin): Aggregated success rate, TTFT, latency, TPOT, RPM/TPM and trend charts by channel / model (aggregated every minute, with a 7-day backfill on startup)
- **💰 Pricing Management** (admin): Maintain price plans (USD/CNY pricing) and model bindings, and configure the USD→CNY settlement rate

---

## 🐳 Production Deployment

### Docker Compose Deployment

For the complete deployment configuration, see the [deployment guide](build/README.en.md).

Deployment directory structure:

```
build/
├── Dockerfile                   # Unified multi-stage build (Node.js + Go + Alpine)
├── Dockerfile.nginx             # Nginx reverse proxy image
├── docker-compose.yml           # Service orchestration (PostgreSQL + Redis + App + Nginx)
├── .dockerignore                # Ignore rules for the build/ context
├── nginx/                       # Nginx configuration files
│   ├── nginx.conf
│   └── default.conf.template    # Site template (PROXY_PORT injected at startup)
└── README.md                    # Deployment guide
```

Start commands:

```bash
cd build

# Prepare environment variables (first deployment)
cp ../.env.example .env
# Set JWT_SECRET, POSTGRES_PASSWORD, and REDIS_PASSWORD in .env

# Build and start all services
docker compose up -d --build

# Check service status
docker compose ps

# View application logs
docker compose logs -f app

# Stop services
docker compose down
```

### Service Architecture

```
User Request → Nginx (HTTP 80)
    ├── /v1/*      → Backend API Service (app:8080)
    ├── /v1beta/*  → Gemini-compatible API (app:8080)
    └── /*         → Frontend Static Files (app:8080, served by the backend)

Backend Dependencies: PostgreSQL + Redis
```

### Service Ports

| Service | Container Port | Host Port | Description |
|---------|---------------|-----------|-------------|
| Nginx | 80/443 | 80/443 | HTTP by default. Port 443 requires a TLS listener and certificate in Nginx. |
| Xin-api | 8080 | - | Backend + Frontend Static Files (Internal) |
| PostgreSQL | 5432 | 127.0.0.1:5432 | Database (loopback only) |
| Redis | 6379 | 127.0.0.1:6379 | Cache Service (loopback only) |

### Data Persistence

Data is automatically persisted via Docker Volumes:

- `xin-api_postgres_data`: PostgreSQL data
- `xin-api_redis_data`: Redis data (AOF)
- `xin-api_nginx_logs`: Nginx logs

### Production Recommendations

1. **Change default passwords**: Update database and Redis passwords, and change the default administrator password
2. **Rotate JWT secret**: Use a strong random string for `JWT_SECRET`
3. **Enable HTTPS**: Configure Nginx SSL certificates
4. **Limit exposed ports**: In production, expose only Nginx ports 80/443
5. **Configure log rotation**: Prevent logs from filling disk space
6. **Regular backups**: Schedule regular PostgreSQL backups

---

## 📄 License

This project is licensed under the [MIT License](LICENSE).

---

<p align="center">
  <strong>⭐ If you find this project helpful, please give it a Star!</strong>
</p>

## Note

This project is released under the MIT license. **In addition**, attribution and a link to this project must be retained at the bottom of the page. If you do not wish to include attribution, prior authorization must be obtained.

The same applies to derivative projects based on this project.

According to the MIT license, users bear the risk and responsibility of using this project, which is unrelated to the developers of this open-source project.
