package main

import (
	"context"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/hapiy/hapiy/internal/common"
	"github.com/hapiy/hapiy/internal/config"
	"github.com/hapiy/hapiy/internal/daemon"
	"github.com/hapiy/hapiy/internal/handler"
	mcpserver "github.com/hapiy/hapiy/internal/mcp"
	"github.com/hapiy/hapiy/internal/middleware"
	"github.com/hapiy/hapiy/internal/model"
	"github.com/hapiy/hapiy/internal/relay"
	"github.com/hapiy/hapiy/internal/service"
	"github.com/hapiy/hapiy/internal/sysmem"
	"github.com/hapiy/hapiy/internal/version"
)

// applyMemoryLimit caps the Go heap at half of the machine's physical memory.
// Without a soft limit the runtime keeps its high-water mark for the life of
// the process, which is what let a long-running serve reach a high footprint
// after a very long streaming request. An explicit GOMEMLIMIT wins.
func applyMemoryLimit() {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	total := sysmem.Total()
	if total == 0 {
		return
	}
	limit := int64(total / 2)
	debug.SetMemoryLimit(limit)
	log.Printf("memory: soft limit %d MiB (physical %d MiB)", limit/(1024*1024), int64(total)/(1024*1024))
}

// chatGatewayURL is the loopback base the console assistant POSTs to. A
// wildcard bind is reached through the loopback interface; any other host is
// used as configured so a host-only bind still works.
func chatGatewayURL(cfg *config.Config) string {
	host := strings.TrimSpace(cfg.Host)
	switch host {
	case "", "0.0.0.0", "[::]", "::":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, cfg.Port)
}

func main() {
	// Subcommands: "up" / "down" / "status" manage the backend lifecycle (see
	// internal/daemon); "serve" (or no argument) runs the server itself, which
	// is also what the daemon supervisor re-execs.
	args := os.Args[1:]
	cmd := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd = args[0]
		args = args[1:]
	}
	switch cmd {
	case "up":
		daemon.HandleUp(args)
		return
	case "down":
		daemon.HandleDown(args)
		return
	case "status":
		daemon.HandleStatus(args)
		return
	case "service":
		if err := daemon.RunService(args); err != nil {
			if code, ok := daemon.ExitCode(err); ok {
				os.Exit(code)
			}
			fmt.Fprintf(os.Stderr, "hapiy service: %v\n", err)
			os.Exit(1)
		}
		return
	case "upgrade":
		if err := handler.RunUpgrade(config.Load().WebDistDir); err != nil {
			fmt.Fprintf(os.Stderr, "hapiy upgrade: %v\n", err)
			os.Exit(1)
		}
		return
	case "version", "--version", "-v":
		fmt.Println(version.Version)
		return
	case "", "serve":
		runServe()
	default:
		fmt.Fprintf(os.Stderr, "hapiy: unknown command %q\n", cmd)
		fmt.Fprintln(os.Stderr, "usage: hapiy [serve|up [--supervise]|down|status|service <action>|upgrade|version]")
		os.Exit(2)
	}
}

func runServe() {
	// Load configuration
	cfg := config.Load()

	applyMemoryLimit()

	encKey, err := config.LoadEncryptionKey(cfg)
	if err != nil {
		log.Fatalf("Failed to load encryption key: %v", err)
	}

	// Set Gin mode
	if cfg.Env == "production" {
		gin.SetMode(gin.ReleaseMode)
	}

	// Initialize database
	db, err := model.InitDB(cfg.DatabasePath)
	if err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}

	// Relative backup paths resolve against the directory holding the live
	// database (e.g. ~/.hapiy/backup → ~/.hapiy/backups).
	service.SetBackupBaseDir(filepath.Dir(cfg.DatabasePath))

	// Return space stranded by earlier deletes (e.g. cleared log captures) to
	// the filesystem. Non-fatal: a locked or read-only database should still
	// serve.
	if err := model.ShrinkDatabase(db); err != nil {
		log.Printf("Warning: failed to shrink database: %v", err)
	}

	// Auto-migrate models
	if err := model.DeduplicateAgentConfigRecordNames(db); err != nil {
		log.Fatalf("Failed to deduplicate agent config records: %v", err)
	}
	if err := model.AutoMigrate(db); err != nil {
		log.Fatalf("Failed to migrate database: %v", err)
	}
	if err := model.MigrateProviderEndpoints(db); err != nil {
		log.Fatalf("Failed to migrate model endpoints: %v", err)
	}

	// The overload guard reads its thresholds from the system settings.
	middleware.LoadOverloadConfig(db)
	if err := model.NormalizeModelEndpoints(db); err != nil {
		log.Fatalf("Failed to normalize model endpoints: %v", err)
	}

	// Rename the legacy "故障转移" event-source mark to "故障转移" so
	// dashboard filters keep grouping old rows under the current label.
	if err := service.MigrateLogSources(db); err != nil {
		log.Fatalf("Failed to migrate log sources: %v", err)
	}
	if err := service.MigrateLogErrorOrigins(db); err != nil {
		log.Fatalf("Failed to migrate log error origins: %v", err)
	}

	// The console assistant authenticates in-process now. Drop the token row
	// older builds created for it so it stops appearing in the token list
	// with a key users can copy.
	if err := service.RetireLegacyAssistantToken(db); err != nil {
		log.Fatalf("Failed to retire the legacy assistant token: %v", err)
	}

	// Seed the built-in agent type (opencode) for the 接管配置文件 feature.
	if err := model.EnsureDefaultAgentTypes(db); err != nil {
		log.Fatalf("Failed to seed default agent types: %v", err)
	}

	if err := model.MigrateTopologySchema(db); err != nil {
		log.Fatalf("Failed to migrate legacy topology schema: %v", err)
	}

	// Fold legacy automatic-disable state into the single auto_disable_states
	// table and drop the old dual-source structures.
	if err := model.MigrateAutoDisableState(db); err != nil {
		log.Fatalf("Failed to migrate auto-disable state: %v", err)
	}

	// The 模型信息 module is retired — drop its table so the schema no
	// longer advertises a feature with no UI or handler backing it.
	if err := model.DropPriceConfigTable(db); err != nil {
		log.Fatalf("Failed to drop retired price_configs table: %v", err)
	}

	// Drop archived topology versions stored in the legacy nested-document
	// format: the version archive was rebuilt around the flat topology, so old
	// snapshots are unreadable and are intentionally discarded (no migration).
	// Snapshots written since are kept — the purge only drops rows that do not
	// decode as a flat topology.
	if err := handler.PurgeLegacyTopologyVersions(db); err != nil {
		log.Printf("Warning: Failed to purge legacy topology versions: %v", err)
	}

	creds, err := handler.CreateDefaultAdmin(db)
	if err != nil {
		log.Printf("Warning: Failed to create default admin: %v", err)
	} else if creds.Username != "" {
		log.Printf("================================================================")
		log.Printf("Default admin created: username=%q password=%q", creds.Username, creds.Password)
		log.Printf("Save this password now — it will not be logged again.")
		log.Printf("================================================================")
	}

	// A fresh install always has one usable key to paste into an agent; the
	// key itself stays random per install. Existing tokens are never touched.
	if err := handler.EnsureDefaultToken(db); err != nil {
		log.Printf("Warning: Failed to ensure default token: %v", err)
	}

	// Initialize relay engine (loads providers and compiles execution plans)
	if err := handler.RebuildFlatAssignmentsIfNeeded(db); err != nil {
		log.Fatalf("Failed to rebuild topology assignments: %v", err)
	}
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		log.Printf("Warning: Failed to load providers: %v", err)
	}

	// Start background sync for provider config changes
	go engine.SyncLoop()
	defer engine.Stop()

	// Initialize batched log writer (flushes every 5s)
	service.InitLogWriter(db)
	defer service.Logs().Stop()

	// Captured request/response bodies and uploaded files live under
	// <state dir>/captures, next to the database, never inside it.
	service.InitCaptureStore(filepath.Join(filepath.Dir(cfg.DatabasePath), "captures"))

	// Initialize per-request log file capture (writes JSON files to disk)
	service.InitLogCaptureWriter(db)

	service.InitQuotaLedger(db)

	// Exchange-rate scheduler: daily auto refresh with 30-minute retry on
	// failure when auto refresh is enabled.
	service.StartExchangeRateScheduler(db)

	// Auto-recovery scheduler: re-enables disabled providers/BaseURLs/keys
	// either by probing the upstream (probe mode) or after a configured
	// cooldown elapses since the disable (timed mode).
	service.StartRecoverySchedulerWithRecordReplay(db, func() (int, int) {
		var rows []model.DisabledRecord
		if err := db.Where("resolved_at IS NULL").Find(&rows).Error; err != nil {
			log.Printf("auto-recovery: load disabled records: %v", err)
			return 0, 0
		}
		resolved := 0
		for i := range rows {
			if engine.ReplayDisabledRecord(&rows[i]) {
				resolved++
				var p model.Provider
				providerName := ""
				if err := db.First(&p, "id = ?", rows[i].ProviderID).Error; err == nil {
					providerName = p.Name
				}
				service.LogEvent(service.LogSourceChannelRecoveredAuto, providerName, service.ChannelEventMessage(rows[i].Dimension, rows[i].Value), "恢复方式: 自动探针")
			}
		}
		return resolved, len(rows)
	})

	// Data-backup scheduler: never / daily / weekly. No-change runs only add a
	// history record; a file is written when content actually changed.
	service.StartBackupScheduler(db)

	// Topology auto-archive: startup compensation + 5-minute stable-window.
	stopTopologyArchive := handler.StartTopologyVersionAutoArchive(db)
	defer stopTopologyArchive()

	// Active-request retention: load persisted setting and periodically
	// evict finished entries past their retention window.
	handler.InitActiveRequestRetention(db)
	stopRetentionEviction := common.Global().StartEvictionLoop(30 * time.Second)
	defer stopRetentionEviction()

	// Self-update: periodic version check against the GitHub release, surfaced
	// by /v1/dashboard/update and the version dialog in the sidebar.
	updateCtl := handler.NewUpdateController(cfg.WebDistDir)
	updateCtl.Start(context.Background())

	// Create Gin router
	r := gin.Default()

	// All 404/fallback routing (agent taxi rewrite, own model list, SPA)
	// lives in a single NoRoute handler — see registerNoRoute.
	r.NoRoute(noRouteHandler(db, engine, cfg.WebDistDir))

	// Sessions live next to the database so a restart (self-upgrade, `hapiy
	// up`) keeps the dashboard logged in instead of bouncing to /login.
	sessions := middleware.NewSessionStoreAt(filepath.Join(filepath.Dir(cfg.DatabasePath), "sessions.json"))

	// Middleware
	r.Use(middleware.CORS())
	r.Use(middleware.RequestID())
	r.Use(func(c *gin.Context) {
		c.Set("db", db)
		c.Next()
	})

	// Health check
	r.GET("/health", func(c *gin.Context) {
		c.JSON(200, gin.H{"status": "ok", "version": version.Version})
	})

	// Metrics endpoint (no auth required for monitoring)
	r.GET("/metrics", func(c *gin.Context) {
		c.JSON(200, common.Global().Snapshot())
	})

	// MCP endpoint (Streamable HTTP). It carries its own auth: the MCP key
	// generated in 设置 → 其他 → MCP, not the dashboard session. A disabled
	// endpoint answers 404 so an unconfigured install looks like it has no
	// MCP route at all.
	r.Any(mcpserver.EndpointPath, mcpserver.Handler(db, engine, version.Version))

	// API v1 routes
	v1 := r.Group("/v1")
	{
		// The overload guard is mounted on the relay routes below, never here:
		// login and the rest of the dashboard must stay reachable while it is
		// tripped, so the guard can be inspected and cleared from the browser.
		dashboard := v1.Group("/dashboard")
		dashboard.POST("/users/login", handler.Login(db, sessions))
		dashboard.POST("/users/logout", handler.Logout(db, sessions))
		dashboardAuthed := dashboard.Group("")
		dashboardAuthed.Use(middleware.AuthRequired(db, sessions))
		dashboardAuthed.Use(handler.AuditSystemAdmin(db))
		dashboard.Use(handler.AuditSystemAdmin(db))
		{
			// Providers
			dashboardAuthed.GET("/providers", handler.ListProviders(db))
			dashboardAuthed.POST("/providers", handler.CreateProvider(db, engine))
			dashboardAuthed.GET("/providers/disable-status", handler.ListProviderDisableStatus(db))
			dashboardAuthed.POST("/providers/disable-status/reset-all", handler.ResetAllProviderDisableStatus(db, engine))
			dashboardAuthed.POST("/providers/:id/disable-status/reset", handler.ResetProviderDisableStatus(db, engine))
			dashboardAuthed.POST("/providers/:id/disable-status/reset-dimension", handler.ResetProviderDisableDimension(db, engine))
			dashboardAuthed.POST("/providers/:id/disable-status/disable", handler.DisableProviderValue(db, engine))
			dashboardAuthed.GET("/disabled-records", handler.ListDisabledRecords(db, engine))
			dashboardAuthed.POST("/disabled-records/:id/replay", handler.ReplayDisabledRecord(db, engine))
			dashboardAuthed.POST("/disabled-records/:id/restore-direct", handler.RestoreDisabledRecordDirectly(db, engine))
			dashboardAuthed.POST("/disabled-records/:id/extend-countdown", handler.ExtendDisabledRecordCountdown(db))
			dashboardAuthed.GET("/providers/:id", handler.GetProvider(db))
			dashboardAuthed.PUT("/providers/:id", handler.UpdateProvider(db, engine))
			dashboardAuthed.PUT("/providers/:id/dedupe-v1", handler.SetProviderDedupeV1Suffix(db))
			dashboardAuthed.DELETE("/providers/:id", handler.DeleteProvider(db, engine))
			dashboardAuthed.POST("/providers/:id/toggle", handler.ToggleProvider(db, engine))
			dashboardAuthed.POST("/providers/:id/workflow-toggle", handler.ToggleWorkflow(db, engine))
			dashboardAuthed.POST("/providers/fetch-models", handler.FetchModels())

			// Agent config takeover (接管配置文件) & agent-type rules (管理规则)
			dashboardAuthed.GET("/agent-types", handler.ListAgentTypes(db))
			dashboardAuthed.GET("/agent-type-rules", handler.ListAgentTypeRules(db))
			dashboardAuthed.POST("/agent-type-rules", handler.CreateAgentTypeRule(db))
			dashboardAuthed.PUT("/agent-type-rules/:id", handler.UpdateAgentTypeRule(db))
			dashboardAuthed.DELETE("/agent-type-rules/:id", handler.DeleteAgentTypeRule(db))
			dashboardAuthed.GET("/agent-type-rules/:name/template", handler.GetAgentTypeRuleTemplate())
			dashboardAuthed.GET("/agent-config-files", handler.ListAgentConfigFiles(db))
			dashboardAuthed.POST("/agent-config-files", handler.CreateAgentConfigFile(db, encKey))
			dashboardAuthed.GET("/agent-config-files/check", handler.CheckAgentConfigPath())
			dashboardAuthed.GET("/agent-config-files/read", handler.ReadAgentConfigPath())
			dashboardAuthed.POST("/agent-config-files/read-remote", handler.ReadAgentConfigRemotePath())
			dashboardAuthed.POST("/agent-config-files/test-ssh", handler.TestAgentSshConnection())
			dashboardAuthed.GET("/agent-config-files/:id/content", handler.GetAgentConfigFileContent(db, encKey))
			dashboardAuthed.PUT("/agent-config-files/:id/content", handler.PutAgentConfigFileContent(db, encKey))
			dashboardAuthed.GET("/agent-config-files/:id/versions", handler.ListAgentConfigVersions(db, encKey))
			dashboardAuthed.GET("/agent-config-files/:id/versions/:vid", handler.GetAgentConfigVersion(db))
			dashboardAuthed.POST("/agent-config-files/:id/versions/archive", handler.ArchiveAgentConfigVersion(db, encKey))
			dashboardAuthed.POST("/agent-config-files/:id/versions/:vid/restore", handler.RestoreAgentConfigVersion(db, encKey))
			dashboardAuthed.PUT("/agent-config-files/:id", handler.UpdateAgentConfigFile(db, encKey))
			dashboardAuthed.DELETE("/agent-config-files/:id", handler.DeleteAgentConfigFile(db))
			dashboardAuthed.GET("/agent-config-files/:id/models", handler.GetAgentConfigFileModels(db, encKey))
			dashboardAuthed.POST("/agent-config-files/:id/apply-recommendations", handler.ApplyAgentRecommendations(db, encKey))
			dashboardAuthed.POST("/agent-config-files/:id/apply-recommendation-template", handler.ApplyRecommendationTemplate(db, encKey))
			dashboardAuthed.POST("/agent-config-files/:id/apply-recommendation-config", handler.ApplyRecommendationConfig(db, encKey))
			dashboardAuthed.POST("/agent-config-files/:id/sync-model-fields", handler.SyncAgentConfigFileModelFields(db, encKey))
			dashboardAuthed.GET("/agent-config-files/:id/managed-options", handler.ManagedProviderOptions(db))
			dashboardAuthed.GET("/agent-config-files/:id/managed-providers", handler.ListManagedProviders(db, encKey))
			dashboardAuthed.POST("/agent-config-files/:id/managed-providers", handler.CreateManagedProvider(db, encKey))
			dashboardAuthed.PUT("/agent-config-files/:id/managed-providers/:mid", handler.UpdateManagedProvider(db, encKey))
			dashboardAuthed.DELETE("/agent-config-files/:id/managed-providers/:mid", handler.DeleteManagedProvider(db, encKey))
			dashboardAuthed.POST("/agent-config-files/:id/managed-providers/:mid/sync", handler.SyncManagedProvider(db, encKey))
			dashboardAuthed.GET("/agent-config-files/:id/model-config-sources", handler.ListAgentModelConfigSources(db))
			dashboardAuthed.PUT("/agent-config-files/:id/model-config-sources", handler.SaveAgentModelConfigSources(db))

			// Tokens
			dashboardAuthed.GET("/tokens", handler.ListTokens(db))
			dashboardAuthed.POST("/tokens", handler.CreateToken(db))
			dashboardAuthed.GET("/tokens/:id", handler.GetToken(db))
			dashboardAuthed.PUT("/tokens/:id", handler.UpdateToken(db))
			dashboardAuthed.DELETE("/tokens/:id", handler.DeleteToken(db))
			dashboardAuthed.POST("/tokens/:id/toggle", handler.ToggleToken(db))
			dashboardAuthed.POST("/tokens/:id/rotate", handler.RotateTokenKey(db))

			// Logs
			dashboardAuthed.GET("/logs", handler.ListLogs(db))
			dashboardAuthed.POST("/logs/clear", handler.ClearLogs(db))
			dashboardAuthed.GET("/logs/stats", handler.GetLogStats(db))
			dashboardAuthed.GET("/logs/sources", handler.ListLogSources(db))
			dashboardAuthed.GET("/logs/models", handler.ListLogModels(db))
			dashboardAuthed.POST("/usage/clear", handler.ClearUsage(db))
			dashboardAuthed.GET("/logs/capture", handler.ListLogFiles(db))
			dashboardAuthed.GET("/logs/capture/pairs", handler.ListLogCapturePairs(db))
			dashboardAuthed.GET("/logs/capture/pairs/:request_id", handler.ReadLogCapturePair(db))
			dashboardAuthed.GET("/logs/capture/pairs/:request_id/merged-response", handler.ReadLogCaptureMergedResponse(db))
			dashboardAuthed.GET("/logs/capture/prefixes", handler.ListLogCapturePrefixes(db))
			dashboardAuthed.GET("/logs/capture/sources", handler.ListLogCaptureSources(db))
			dashboardAuthed.GET("/logs/capture/models", handler.ListLogCaptureModels(db))
			dashboardAuthed.GET("/logs/capture/:id", handler.ReadLogFile(db))
			dashboardAuthed.GET("/logs/capture-file", handler.ReadLogCaptureFile(db))
			dashboardAuthed.POST("/log-capture/clear", handler.ClearLogFiles(db))

			// Users
			dashboardAuthed.GET("/users/me", handler.GetCurrentUser(db))
			dashboardAuthed.PUT("/users/me/username", handler.UpdateUsername(db, sessions))
			dashboardAuthed.PUT("/users/me/password", handler.UpdatePassword(db))

			// Rules (rewrite, heartbeat, concurrency, failover)
			dashboardAuthed.GET("/rules/:type", handler.ListRules(db))
			dashboardAuthed.POST("/rules/:type", handler.CreateRule(db))
			dashboardAuthed.PUT("/rules/:type/:id", handler.UpdateRule(db))
			dashboardAuthed.DELETE("/rules/:type/:id", handler.DeleteRule(db))
			dashboardAuthed.POST("/rules/:type/:id/test", handler.TestRewriteRule(db))

			dashboardAuthed.GET("/models-dev", handler.ModelsDevList())

			// Settings
			dashboardAuthed.GET("/settings", handler.ListSettings(db))
			dashboardAuthed.PUT("/settings", handler.UpsertSetting(db))
			dashboardAuthed.GET("/settings/base-url-paths", handler.ListBaseUrlPaths(db))
			dashboardAuthed.PUT("/settings/base-url-paths", handler.ReplaceBaseUrlPaths(db))

			// Data backups
			dashboardAuthed.GET("/backups", handler.ListBackups(db))
			dashboardAuthed.POST("/backups", handler.CreateBackup(db))
			dashboardAuthed.GET("/backups/path", handler.ResolveBackupPath())
			dashboardAuthed.GET("/backups/:id/download", handler.DownloadBackup(db))
			dashboardAuthed.POST("/backups/:id/restore", handler.RestoreBackup(db, engine))
			dashboardAuthed.DELETE("/backups/:id", handler.DeleteBackup(db))
			dashboardAuthed.POST("/exchange-rate/refresh", handler.RefreshExchangeRate(db))
			dashboardAuthed.POST("/exchange-rate/test", handler.TestExchangeRate())

			dashboardAuthed.GET("/topology", handler.TopologyGet(db))
			dashboardAuthed.PUT("/topology", handler.TopologyPut(db, engine))
			dashboardAuthed.GET("/topology/versions", handler.TopologyVersionList(db))
			dashboardAuthed.POST("/topology/versions/archive", handler.TopologyVersionArchive(db))
			dashboardAuthed.GET("/topology/versions/:id", handler.TopologyVersionGet(db))
			dashboardAuthed.POST("/topology/versions/:id/restore", handler.TopologyVersionRestore(db, engine))

			// Flat topology (canvas-style node/wire model)
			dashboardAuthed.GET("/flat-topology", handler.GetFlatTopology(db))
			dashboardAuthed.PUT("/flat-topology", handler.SaveFlatTopology(db, engine))
			dashboardAuthed.GET("/flat-topology/validate", handler.ValidateFlatTopology(db))

			// 并行控制滑动窗口当前占用（前端轮询展示）
			dashboardAuthed.GET("/concurrency/windows", handler.ListConcurrencyWindows(db))

			// Topology canvas layout (node positions)
			dashboardAuthed.GET("/layout", handler.GetLayout(db))
			dashboardAuthed.PUT("/layout", handler.PutLayout(db))

			// Channel affinity
			dashboardAuthed.GET("/channel-affinity", handler.GetChannelAffinity(db))
			dashboardAuthed.PUT("/channel-affinity", handler.SaveChannelAffinity(db, engine))

			// Table configs (per-table column display config)
			dashboardAuthed.GET("/table-configs/:id", handler.GetTableConfig(db))
			dashboardAuthed.PUT("/table-configs/:id", handler.UpsertTableConfig(db))

			// Runtime metrics (dashboard-authenticated)
			dashboardAuthed.GET("/runtime/metrics", handler.RuntimeMetrics(db))
			dashboardAuthed.GET("/active-requests/config", handler.GetActiveRequestConfig(db))
			dashboardAuthed.PUT("/active-requests/config", handler.PutActiveRequestConfig(db))
			dashboardAuthed.GET("/active-requests", handler.ActiveRequests())
			dashboardAuthed.POST("/active-requests/:requestId/kill", handler.KillActiveRequest())
			dashboardAuthed.GET("/events", handler.DashboardEvents(sessions))

			// Self-update (version dialog in the sidebar + settings page)
			dashboardAuthed.GET("/update", updateCtl.StatusHandler())
			dashboardAuthed.POST("/update/check", updateCtl.CheckHandler())
			dashboardAuthed.POST("/update/apply", updateCtl.ApplyHandler())

			// Memory guard: state for the banner and a supervised restart.
			dashboardAuthed.GET("/system/status", handler.SystemStatusHandler())
			dashboardAuthed.POST("/system/restart", handler.SystemRestartHandler())

			// MCP endpoint settings (设置 → 其他 → MCP)
			dashboardAuthed.GET("/mcp", mcpserver.StatusHandler(db))
			dashboardAuthed.PUT("/mcp", mcpserver.UpdateHandler(db))
			dashboardAuthed.POST("/mcp/key", mcpserver.RotateKeyHandler(db))

			// Console chat (Agent panel): threads live per account. Every turn
			// is POSTed back through the public relay ingress (see
			// handler.chatGatewayPath), so it shares auth, dispatch, rewrites,
			// failover and the usage log with any external app. 直连 is the only
			// deliberate exception and says so in the UI.
			dashboardAuthed.GET("/chat/models", handler.ChatModels(db, engine))
			dashboardAuthed.GET("/chat/model-usage", handler.ChatModelUsage(db))
			dashboardAuthed.GET("/chat/threads", handler.ListChatThreads(db))
			dashboardAuthed.POST("/chat/threads", handler.CreateChatThread(db))
			dashboardAuthed.PATCH("/chat/threads/:id", handler.UpdateChatThread(db))
			dashboardAuthed.DELETE("/chat/threads/:id", handler.DeleteChatThread(db))
			dashboardAuthed.GET("/chat/threads/:id/messages", handler.ListChatMessages(db))
			dashboardAuthed.POST("/chat/threads/:id/messages", handler.SendChatMessage(db, engine, chatGatewayURL(cfg)))
			dashboardAuthed.POST("/chat/ui-actions/:id/result", handler.CompleteChatUIAction())
		}

		// The relay ingress lives only under /proxy now (see proxyRelay
		// below). It used to also be mounted on this /v1 group; that pair was
		// retired so there is a single public entry. /v1 keeps only the
		// dashboard API, plus the own-model-list GET handled by
		// noRouteHandler.
	}

	// Agent taxi entry (`/proxy/...`). Both the bare form
	// (`/proxy/chat/completions`) and the source-marked form
	// (`/proxy/__<source>/chat/completions`) are accepted: the optional mark
	// is kept in the gin context (service.SetSourceMark) and the `/proxy`
	// prefix (plus the mark, when present) is stripped, leaving the agent's
	// own request path untouched — e.g. opencode points its base URL at
	// `<gateway>/proxy` and posts `/chat/completions`. The mark is never
	// injected as a request header, so nothing the client sent is modified.
	// The path is deliberately NOT normalized to /v1: dispatch matches the
	// provider's declared endpoint against exactly what the agent sent, and
	// the relay appends that same path to the upstream base URL. The Vite dev
	// server forwards the prefix unchanged so dev and production see
	// identical paths.
	proxyRelay := r.Group("/proxy")
	proxyRelay.Use(middleware.OverloadProtection(nil))
	proxyRelay.Use(proxyIngressMiddleware())
	proxyRelay.Use(middleware.TokenAuth(db))
	{
		// Any POST path is relayed; the provider `endpoints` whitelist
		// decides what is actually servable.
		proxyRelay.POST("/*rest", handler.Relay(db, engine))
	}

	// Production mode: serve the built frontend from the same Go origin so
	// the API is same-origin (no dev proxy needed).
	// Nothing to do here: the NoRoute handler already serves webDist when set.

	// Start server
	addr := cfg.Host + ":" + cfg.Port
	daemon.RecordServePort(cfg.Env, cfg.Port)
	log.Printf("Server starting on %s", addr)
	if err := r.Run(addr); err != nil {
		log.Fatalf("Failed to start server: %v", err)
		os.Exit(1)
	}
}

// noRouteHandler is the single catch-all handler for every mode. Only one
// NoRoute can be registered on a Gin engine, so own-model-list and SPA/dist
// serving share it. In order it:
//
//  1. serves the own model list for any GET whose path ends with the
//     configured `own_model_list_endpoint` (colloquially `<baseurl>/v1/models`).
//  2. when webDist is non-empty, serves the built SPA from it (static assets,
//     index.html fallback for client-side routes, 404 for unknown API paths);
//     otherwise returns plain 404.
//
// The agent taxi ingress `/proxy/...` is handled by a real route registered in
// main (see proxyRelay), NOT here — running handlers inside the
// NoRoute callback is unsafe because gin pre-sets the 404 status on the
// response writer before the callback runs, which leaks a 404 status line to
// the client for streamed responses.
func noRouteHandler(db *gorm.DB, engine *relay.Engine, webDist string) gin.HandlerFunc {
	if webDist != "" {
		info, err := os.Stat(webDist)
		if err != nil || !info.IsDir() {
			log.Printf("Warning: frontend dist dir %q not found; serving API only", webDist)
			webDist = ""
		} else {
			log.Printf("Serving frontend from %s (production mode)", webDist)
			// Go 的 mime 表不认识 .webmanifest，FileServer 会把 manifest 嗅探成
			// text/plain；装 PWA 时部分浏览器按 JSON MIME 校验，这里显式声明。
			_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
		}
	}
	modelList := func(c *gin.Context) bool {
		endpoint, err := service.GetSetting(db, "own_model_list_endpoint")
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "配置读取失败", "code": "SETTING_READ_FAILED"})
			return true
		}
		expected := strings.TrimSpace(endpoint)
		// The agent hits this through the /proxy ingress (bare or
		// `__<source>`-marked, which never rewrites the path to /v1), so also
		// accept the configured endpoint with its leading /v1 stripped:
		// `/models` must resolve the same list as `/v1/models`.
		alternate := ""
		if strings.HasPrefix(expected, "/v1/") {
			alternate = strings.TrimPrefix(expected, "/v1")
		}
		if c.Request.Method != http.MethodGet || expected == "" ||
			!(strings.HasSuffix(c.Request.URL.Path, expected) ||
				(alternate != "" && strings.HasSuffix(c.Request.URL.Path, alternate))) {
			return false
		}
		middleware.TokenAuth(db)(c)
		if c.IsAborted() {
			return true
		}
		handler.OwnModelList(db, engine)(c)
		return true
	}

	// logUnhandled records one failed usage row for a request no route could
	// serve, so an unrecognized path still shows up in 使用记录 instead of
	// vanishing. Only requests that answer 404 (never the SPA/static fallback)
	// are recorded.
	logUnhandled := func(c *gin.Context) {
		method := c.Request.Method
		reqPath := c.Request.URL.Path
		name, userID := bearerTokenLookup(db, c.GetHeader("Authorization"))
		service.LogRelayFailure(service.LogRelayFailureInput{
			UserID:        userID,
			TokenName:     name,
			RequestID:     c.GetString("request_id"),
			IP:            c.ClientIP(),
			DownstreamURL: service.RequestURL(c, "", reqPath),
			Source:        service.ResolveSourceMark("", reqPath),
			Error:         fmt.Errorf("无法处理的请求（未匹配任何入口）：%s %s", method, reqPath),
		})
	}

	return func(c *gin.Context) {
		if modelList(c) {
			return
		}
		if webDist == "" {
			if c.Request.Method != http.MethodGet {
				logUnhandled(c)
				c.String(http.StatusNotFound, "404 page not found")
				return
			}
			endpoint, err := service.GetSetting(db, "own_model_list_endpoint")
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "配置读取失败", "code": "SETTING_READ_FAILED"})
				return
			}
			expected := strings.TrimSpace(endpoint)
			logUnhandled(c)
			if expected == "" {
				c.JSON(http.StatusNotFound, gin.H{"error": "模型列表接口未配置", "code": "OWN_MODEL_LIST_ENDPOINT_UNCONFIGURED"})
				return
			}
			c.JSON(http.StatusNotFound, gin.H{"error": "路径不存在", "code": "PATH_NOT_FOUND"})
			return
		}
		fileServer := http.FileServer(http.Dir(webDist))
		p := path.Clean(c.Request.URL.Path)
		if p == "." {
			p = "/"
		}
		if p == "/" || strings.HasPrefix(p, "/assets/") {
			// 入口 HTML 必须每次回源校验：SPA 的 JS 名字带哈希，没有这个头
			// 浏览器会按 Last-Modified 启发式缓存 index.html，长驻标签页就
			// 一直跑升级前的旧代码（历史上出现过"弹窗预览和保存后不一致"）。
			if p == "/" {
				c.Writer.Header().Set("Cache-Control", "no-cache")
			}
			fileServer.ServeHTTP(c.Writer, c.Request)
			return
		}
		if strings.HasPrefix(p, "/health") ||
			strings.HasPrefix(p, "/metrics") ||
			strings.HasPrefix(p, "/v1") ||
			strings.HasPrefix(p, "/proxy") {
			logUnhandled(c)
			c.String(http.StatusNotFound, "404 page not found")
			return
		}
		// 静态文件（/logo.svg, /manifest.webmanifest, /icon-192.png 等）
		// 先尝试直接 serve，文件不存在才走 SPA fallback 返回 index.html。
		// 否则浏览器请求 manifest / 图标会拿到 index.html（text/html），
		// 导致 PWA 识别不了、图标加载不出来。
		if info, err := os.Stat(filepath.Join(webDist, p)); err == nil && !info.IsDir() {
			fileServer.ServeHTTP(c.Writer, c.Request)
			return
		}
		// A non-GET request can never be a client-side route: answer 404 and
		// record it instead of serving index.html for it.
		if c.Request.Method != http.MethodGet {
			logUnhandled(c)
			c.String(http.StatusNotFound, "404 page not found")
			return
		}
		req := c.Request.Clone(c.Request.Context())
		req.URL.Path = "/"
		c.Writer.Header().Set("Cache-Control", "no-cache")
		fileServer.ServeHTTP(c.Writer, req)
	}
}

// proxyIngressMiddleware prepares a request that arrived under /proxy for the
// relay: it marks the ingress (so the client URL is rebuilt with the /proxy
// prefix), captures the optional source mark from `/proxy/__<source>` into the
// gin context, and hands the relay the agent's own path — `/proxy` plus the
// mark stripped. Nothing the client sent is rewritten beyond the path.
func proxyIngressMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		service.SetProxyIngress(c)
		mark, path := splitProxyRest(c.Param("rest"))
		if mark != "" {
			service.SetSourceMark(c, mark)
		}
		c.Request.URL.Path = path
		c.Next()
	}
}

// splitProxyRest splits a request path captured after the /proxy prefix into
// an optional source mark ("__<name>"), an optional managed-host mark
// ("_host_<shortid>_") and the remaining agent path. All three forms are
// accepted: the bare path ("/chat/completions"), the 来源-marked path
// ("/__opencode/chat/completions") and the 托管 path that carries both
// ("/__opencode/_host_1a2b3c4d_/chat/completions"). The returned path always
// starts with "/".
func splitProxyRest(rest string) (mark, path string) {
	if strings.HasPrefix(rest, "/__") {
		after := rest[3:]
		if i := strings.Index(after, "/"); i >= 0 {
			if src := after[:i]; src != "" {
				mark = "__" + src
			}
			rest = after[i:]
		} else {
			if src := after; src != "" {
				mark = "__" + src
			}
			rest = ""
		}
	}
	// 托管标记段：只是让配置文件里的块/条目自带归属，转发时要剥掉，否则
	// agent 的路径就平白多出一段（上游只会 404）。
	if strings.HasPrefix(rest, "/"+model.ManagedHostMarkPrefix) {
		seg := rest[1:]
		if i := strings.Index(seg, "/"); i >= 0 {
			if model.ParseManagedHostMarkSegment(seg[:i]) != "" {
				rest = seg[i:]
			}
		} else if model.ParseManagedHostMarkSegment(seg) != "" {
			rest = ""
		}
	}
	if rest == "" || rest[0] != '/' {
		rest = "/" + rest
	}
	return mark, rest
}

// bearerTokenLookup resolves the caller's token name/user from an
// Authorization: Bearer header when no middleware has authenticated the
// request yet (e.g. a path no route matched). Best-effort: a malformed or
// unknown key yields empty strings, never an error.
func bearerTokenLookup(db *gorm.DB, authHeader string) (name, userID string) {
	if db == nil || authHeader == "" {
		return "", ""
	}
	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", ""
	}
	key := strings.TrimSpace(parts[1])
	if key == "" {
		return "", ""
	}
	var token model.Token
	if err := db.Where("key = ?", key).First(&token).Error; err != nil {
		return "", ""
	}
	return token.Name, token.UserID
}
