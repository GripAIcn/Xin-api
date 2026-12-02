package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"Xin-api/config"
	"Xin-api/internal/middleware"
	"Xin-api/internal/router"
	"Xin-api/internal/service"
	"Xin-api/internal/store/postgresql"
	storeRedis "Xin-api/internal/store/redis"
)

func main() {
	if err := run(config.Load(), os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(cfg *config.Config, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "claim-legacy-settlement", "claim-legacy-pg-settlement":
			return runClaim(cfg, args)
		default:
			return fmt.Errorf("unknown command: %s", args[0])
		}
	}
	runGateway(cfg, ":"+cfg.Server.Port)
	return nil
}

func runClaim(cfg *config.Config, args []string) error {
	if len(args) != 3 || strings.TrimSpace(args[2]) == "" {
		return fmt.Errorf("usage: xin-api %s LEDGER_UUID REQUEST_ID", args[0])
	}
	id, err := uuid.Parse(args[1])
	if err != nil {
		return fmt.Errorf("invalid ledger UUID: %w", err)
	}
	db, err := postgresql.OpenExistingPostgres()
	if err != nil {
		return err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	defer sqlDB.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if args[0] == "claim-legacy-pg-settlement" {
		err = postgresql.ClaimLegacyPGSettlement(ctx, db, id.String(), args[2])
	} else {
		rdb := storeRedis.OpenRedisClient(cfg.Redis)
		defer rdb.Close()
		err = postgresql.ClaimLegacySettlement(ctx, db, rdb, id.String(), args[2])
	}
	if err == nil {
		log.Printf("legacy settlement %s queued for recovery", args[2])
	}
	return err
}

func runGateway(cfg *config.Config, addr string) {
	// 2. 初始化 PostgreSQL 核心驱动
	db := postgresql.NewPostgres(cfg.Billing.USDCNYRate, cfg.Admin.InitPassword)

	// 3. 初始化 Redis 分布式协同层
	rdb := storeRedis.NewRedisClient(cfg.Redis)
	backup, err := postgresql.OpenSettlementBackup(db, rdb)
	if err != nil {
		log.Fatalf("open settlement backup: %v", err)
	}

	// 4. 数据面组件初始化
	channelRepo := postgresql.NewChannelRepo(db)

	breaker := service.NewCircuitBreaker(rdb, channelRepo, cfg.CircuitBreaker, backup.LedgerID())

	// 启动熔断恢复协程
	workerCtx, cancelWorkers := context.WithCancel(context.Background())
	defer cancelWorkers()
	go breaker.RecoveryLoop(workerCtx, cfg.CircuitBreaker.RecoveryInterval)

	// 5.1 渠道指标聚合：启动回填最近 7 天，之后每 60 秒增量重算
	metricRepo := postgresql.NewChannelMetricRepo(db)
	metricAggregator := service.NewChannelMetricAggregator(metricRepo)
	go metricAggregator.Run(workerCtx)
	go postgresql.RunSettlementRecovery(workerCtx, db, backup)

	// 6. 构建无状态控制面 Engine
	//gin.SetMode(gin.ReleaseMode) // 生产环境切换为 Release 模式以榨干 Gin 的性能
	r := gin.New()
	r.Use(gin.Recovery()) // 引入崩溃恢复切面，防止单点故障引发多米诺骨牌级雪崩

	// 请求上下文中间件：生成 xin_req_* 请求 ID 并回写 X-Request-Id 响应头
	r.Use(middleware.RequestContextMiddleware())

	// CORS 中间件 — 允许前端开发服务器跨域访问
	r.Use(cors.New(cors.Config{
		AllowOrigins:     []string{"http://localhost:5173", "http://localhost:9090", "http://127.0.0.1:5173"},
		AllowMethods:     []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Origin", "Content-Type", "Authorization", "x-goog-api-key"},
		ExposeHeaders:    []string{middleware.HeaderRequestID},
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	}))

	// 6. 【控制面】动态路由与核心鉴权切面总装
	router.SetupRouter(r, db, *cfg, breaker, rdb, metricAggregator, backup)

	// 7. 静态前端 SPA (生产模式)
	// 静态资源缓存策略：必须在静态路由注册前声明。
	// /assets 等文件名带内容哈希，可长期强缓存；HTML 入口必须每次回源校验，
	// 否则发版后会继续引用已被删除的旧 chunk。
	r.Use(func(c *gin.Context) {
		path := c.Request.URL.Path
		switch {
		case strings.HasPrefix(path, "/assets/"),
			strings.HasPrefix(path, "/fonts/"),
			strings.HasPrefix(path, "/brand/"):
			c.Header("Cache-Control", "public, max-age=31536000, immutable")
		case path == "/og.png", path == "/favicon.ico", path == "/apple-touch-icon.png":
			c.Header("Cache-Control", "public, max-age=604800")
		case path == "/", path == "/features", path == "/docs", path == "/faq", path == "/contact":
			c.Header("Cache-Control", "no-cache")
		}
		c.Next()
	})
	r.StaticFile("/", "./web/dist/index.html")
	// 预渲染的公开页面：与 web/scripts/prerender.ts 的 PUBLIC_PAGES 保持一致。
	// 必须显式注册，否则会被 NoRoute 兜底成控制台外壳（带 noindex），无法被搜索引擎收录
	for _, pagePath := range []string{"/features", "/docs", "/faq", "/contact"} {
		r.StaticFile(pagePath, "./web/dist"+pagePath+"/index.html")
	}
	r.Static("/assets", "./web/dist/assets")
	// 本地字体等 public 静态资源，避免被 NoRoute 回退为 HTML
	r.Static("/fonts", "./web/dist/fonts")
	// 根目录静态文件：SEO 与站点图标，必须在 NoRoute 之前显式注册，
	// 否则会被 SPA 兜底成 HTML 外壳（Content-Type 也会变成 text/html）
	r.StaticFile("/robots.txt", "./web/dist/robots.txt")
	r.StaticFile("/sitemap.xml", "./web/dist/sitemap.xml")
	r.StaticFile("/favicon.ico", "./web/dist/favicon.ico")
	r.StaticFile("/apple-touch-icon.png", "./web/dist/apple-touch-icon.png")
	r.StaticFile("/og.png", "./web/dist/og.png")
	r.Static("/brand", "./web/dist/brand")
	r.NoRoute(func(c *gin.Context) {
		// 带静态后缀的路径一律不兜底：避免把 HTML 外壳当作资源返回（软 404 / 重复内容），
		// 同时保证站长平台的文件验证（如 baidu_verify_xxx.html）能独立生效
		if filepath.Ext(c.Request.URL.Path) != "" {
			c.Status(http.StatusNotFound)
			return
		}
		c.File("./web/dist/app.html")
	})

	stop, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	log.Printf("[CONTROL-PLANE] Xin-api Admin Server is running on %s", listener.Addr())
	if err := serveGateway(stop, listener, r, 5*time.Second); err != nil {
		log.Fatalf("serve gateway: %v", err)
	}
	log.Println("[CONTROL-PLANE] Xin-api Server exited safely.")
}

// Shutdown closes the listener immediately. After the grace period, interrupt
// remaining upstream I/O, then let each handler finish its bounded billing handoff.
func serveGateway(stop context.Context, listener net.Listener, handler http.Handler, grace time.Duration) error {
	requests, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	var active sync.RWMutex
	srv := &http.Server{
		BaseContext: func(net.Listener) context.Context { return requests },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			active.RLock()
			defer active.RUnlock()
			if requests.Err() != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			handler.ServeHTTP(w, r)
		}),
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(listener) }()
	select {
	case err := <-served:
		return err
	case <-stop.Done():
	}

	log.Println("[CONTROL-PLANE] Draining active requests...")
	drain, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	err := srv.Shutdown(drain)
	if errors.Is(err, context.DeadlineExceeded) {
		cancelRequests()
		err = srv.Close()
		// Close unblocks slow readers/writers but does not join their handlers.
		active.Lock()
		active.Unlock()
	}
	return err
}
