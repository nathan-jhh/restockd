// Command restockd 自托管 VPS 补货监控与自动锁单服务：单二进制，内嵌前端，SQLite 存储。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/genguzzz/restockd/internal/api"
	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/engine"
	_ "github.com/genguzzz/restockd/internal/provider/blossom"
	_ "github.com/genguzzz/restockd/internal/provider/dmit"
	_ "github.com/genguzzz/restockd/internal/provider/usvps24"
	_ "github.com/genguzzz/restockd/internal/provider/vmiss"
	_ "github.com/genguzzz/restockd/internal/provider/whmcs"
	"github.com/genguzzz/restockd/internal/store"
	"github.com/genguzzz/restockd/web"
)

type runConfig struct {
	listen             string
	dataDir            string
	publicURL          string
	passwordFile       string
	feishuWebhookFile  string
	telegramTokenFile  string
	disableDirect      bool
	seed               bool
	stockWriteInterval time.Duration
}

func main() {
	listen := flag.String("listen", envOr("RESTOCKD_LISTEN", "127.0.0.1:8080"), "HTTP 监听地址（多个用逗号分隔，如 192.168.31.136:8088,127.0.0.1:8088）")
	dataDir := flag.String("data", envOr("RESTOCKD_DATA", "./data"), "数据目录（SQLite）")
	publicURL := flag.String("public-url", os.Getenv("RESTOCKD_PUBLIC_URL"), "对外访问地址，用于通知中的链接")
	passwordFile := flag.String("password-file", os.Getenv("RESTOCKD_PASSWORD_FILE"), "管理员密码文件路径（如 systemd LoadCredential），优先于 RESTOCKD_PASSWORD")
	feishuWebhookFile := flag.String("feishu-webhook-file", os.Getenv("RESTOCKD_FEISHU_WEBHOOK_FILE"), "飞书 Webhook 凭据文件路径（不落库，界面留空时生效）")
	telegramTokenFile := flag.String("telegram-token-file", os.Getenv("RESTOCKD_TELEGRAM_TOKEN_FILE"), "Telegram Bot Token 凭据文件路径（不落库，界面留空时生效）")
	disableDirect := flag.Bool("disable-direct", envBool("RESTOCKD_DISABLE_DIRECT"), "全局禁用内置 direct 出口（强制所有站点经代理出口）")
	stockWriteInterval := flag.Duration("stock-write-interval", envDuration("RESTOCKD_STOCK_WRITE_INTERVAL", 0), "在售期 last_seen_at 落盘最小间隔（如 15m，0 为每次轮询都写）")
	debug := flag.Bool("debug", os.Getenv("RESTOCKD_DEBUG") == "1", "调试日志")
	seed := flag.Bool("seed", true, "数据库为空时写入默认站点（novixlink cox、usvps24）")
	flag.Parse()
	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	cfg := runConfig{
		listen:             *listen,
		dataDir:            *dataDir,
		publicURL:          *publicURL,
		passwordFile:       *passwordFile,
		feishuWebhookFile:  *feishuWebhookFile,
		telegramTokenFile:  *telegramTokenFile,
		disableDirect:      *disableDirect,
		seed:               *seed,
		stockWriteInterval: *stockWriteInterval,
	}
	if err := run(logger, cfg); err != nil {
		logger.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func envBool(key string) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	return v == "1" || v == "true" || v == "yes"
}

func envDuration(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	if d, err := time.ParseDuration(raw); err == nil {
		return d
	}
	return fallback
}

func loadPassword(passwordFile string) (string, error) {
	if path := strings.TrimSpace(passwordFile); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read password file: %w", err)
		}
		if pw := strings.TrimSpace(string(raw)); pw != "" {
			return pw, nil
		}
		return "", errors.New("password file is empty")
	}
	if pw := os.Getenv("RESTOCKD_PASSWORD"); pw != "" {
		return pw, nil
	}
	return "", errors.New("RESTOCKD_PASSWORD or RESTOCKD_PASSWORD_FILE is required")
}

func run(logger *slog.Logger, cfg runConfig) error {
	password, err := loadPassword(cfg.passwordFile)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	st, err := store.Open(filepath.Join(cfg.dataDir, "restockd.db"))
	if err != nil {
		return err
	}
	defer func() {
		chkCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = st.Checkpoint(chkCtx)
		cancel()
		_ = st.Close()
	}()
	st.SetLastSeenThrottle(cfg.stockWriteInterval)
	eng, err := engine.New(engine.Options{
		Store:             st,
		Log:               logger,
		PublicURL:         cfg.publicURL,
		DisableDirect:     cfg.disableDirect,
		FeishuWebhookFile: cfg.feishuWebhookFile,
		TelegramTokenFile: cfg.telegramTokenFile,
		SolverDefaults: engine.SolverSettings{
			FlareSolverrURL: os.Getenv("RESTOCKD_FLARESOLVERR_URL"),
			ExternalURL:     os.Getenv("RESTOCKD_SOLVER_URL"),
			ExternalToken:   os.Getenv("RESTOCKD_SOLVER_TOKEN"),
		},
	})
	if err != nil {
		return err
	}
	if cfg.seed {
		if err := seedSites(ctx, st); err != nil {
			return err
		}
	}
	if err := eng.Start(ctx); err != nil {
		return err
	}
	defer eng.Stop()
	static, err := web.Dist()
	if err != nil {
		return err
	}
	handler, err := api.New(ctx, api.Options{Engine: eng, Store: st, Log: logger, Password: password, Static: static})
	if err != nil {
		return err
	}
	addrs := splitListenAddrs(cfg.listen)
	if len(addrs) == 0 {
		return errors.New("listen address is required")
	}
	listeners := make([]net.Listener, 0, len(addrs))
	for _, addr := range addrs {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			for _, prev := range listeners {
				_ = prev.Close()
			}
			return fmt.Errorf("listen %s: %w", addr, err)
		}
		listeners = append(listeners, ln)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	server.RegisterOnShutdown(handler.CloseStreams)
	errCh := make(chan error, len(listeners))
	for _, ln := range listeners {
		go func(l net.Listener) {
			logger.Info("listening", "addr", l.Addr().String(), "direct_disabled", cfg.disableDirect)
			errCh <- server.Serve(l)
		}(ln)
	}
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return server.Shutdown(shutdownCtx)
}

func splitListenAddrs(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if addr := strings.TrimSpace(part); addr != "" {
			out = append(out, addr)
		}
	}
	return out
}

// seedSites 首次启动预置两个站点；之后由界面管理。
func seedSites(ctx context.Context, st *store.Store) error {
	sites, err := st.ListSites(ctx)
	if err != nil || len(sites) > 0 {
		return err
	}
	defaults := []domain.Site{
		{ID: "novixlink", Kind: "whmcs", Name: "NovixLink 诺联", BaseURL: "https://novixlink.com", Config: map[string]string{"groups": "cox-isp-vps", "currency": "CAD", "location": "US Las Vegas (Cox ISP)"}, IntervalSec: 60, FetchMode: domain.FetchFlareSolverr, Enabled: true},
		{ID: "usvps24", Kind: "usvps24", Name: "usvps24", BaseURL: "https://usvps24.com", Config: map[string]string{}, IntervalSec: 60, FetchMode: domain.FetchDirect, Enabled: true},
	}
	for _, site := range defaults {
		if err := st.SaveSite(ctx, site); err != nil {
			return err
		}
	}
	return nil
}
