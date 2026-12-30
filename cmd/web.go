package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"dev-support-agent/internal/agent"
	"dev-support-agent/internal/bootstrap"
	"dev-support-agent/internal/config"
	"dev-support-agent/internal/graph"
	"dev-support-agent/internal/handler"

	"github.com/spf13/cobra"
)

func newWebCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "web",
		Short: "启动 HTTP 服务（默认 :8000）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			if cfg.JWTSecret == "" {
				return errors.New("web requires JWT_SECRET (use the existing Python signing key when migrating)")
			}
			switch cfg.JWTAlgorithm {
			case "HS256", "HS384", "HS512":
			default:
				return errors.New("unsupported JWT_ALGORITHM")
			}
			return bootstrap.WithServices(ctx, cfg, func(s bootstrap.Services) error {
				evaluate := func(ctx context.Context) (map[string]any, error) { return graph.Evaluate(ctx, s.Redis, s.Runner) }
				h := handler.NewServer(s.DB, cfg, s.Runner, s.Chat, evaluate, agent.Mask)
				return serve(ctx, cfg.Addr, h, out)
			})
		},
	}
}

// serve 监听指定地址，收到退出信号后最多等待 30 秒，让在途请求和 SSE 推送收尾。
func serve(ctx context.Context, addr string, h http.Handler, out io.Writer) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	// 限制请求头读取和空闲连接时间，避免统一的写入时限提前截断长对话。
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	fmt.Fprintf(out, "DevSupport AI listening on %s\n", ln.Addr())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// 退出信号已经取消了父上下文，平滑关闭需要独立的等待时间。
		shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			_ = srv.Close()
			return err
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
