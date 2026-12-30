package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// TestCommandValidation 验证帮助命令可独立运行，并拒绝误用重建选项和多余参数。
func TestCommandValidation(t *testing.T) {
	var buf bytes.Buffer
	for _, args := range [][]string{{"help"}, {"--help"}, {"-h"}} {
		buf.Reset()
		if err := run(context.Background(), args, &buf); err != nil || !strings.Contains(buf.String(), "init-db") {
			t.Fatalf("help: %s %v", buf.String(), err)
		}
	}
	for _, args := range [][]string{{"unknown"}, {"web", "--recreate"}, {"seed-data", "force"}, {"init-db", "--reset"}, {"init-db", "--recreate", "again"}} {
		if err := run(context.Background(), args, &buf); err == nil {
			t.Fatalf("accepted invalid arguments: %v", args)
		}
	}
}

// TestNoStartupStorageWrites 用不可达的 MySQL 地址启动后立即退出，检查启动流程不依赖建表或写入。
func TestNoStartupStorageWrites(t *testing.T) {
	// 切换到空目录，防止开发环境的 .env 干扰测试。
	t.Chdir(t.TempDir())
	t.Setenv("MYSQL_DSN", "")
	t.Setenv("MYSQL_HOST", "127.0.0.1")
	t.Setenv("MYSQL_PORT", "1")
	t.Setenv("DASHSCOPE_API_KEY", "")
	t.Setenv("JWT_SECRET", "test")
	t.Setenv("HTTP_ADDR", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, args := range [][]string{nil, {"web"}} {
		var out bytes.Buffer
		if err := run(ctx, args, &out); err != nil || !strings.Contains(out.String(), "listening on") {
			t.Fatalf("%v: %s %v", args, out.String(), err)
		}
	}
}

func TestSubcommandHelp(t *testing.T) {
	for _, name := range []string{"web", "init-db", "seed-data", "load-data", "eval", "benchmark"} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			if err := run(t.Context(), []string{name, "--help"}, &out); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), name) || strings.Contains(out.String(), "--recreate") != (name == "init-db") {
				t.Fatalf("unexpected help: %s", out.String())
			}
		})
	}
}
