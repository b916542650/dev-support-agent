package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
)

// main 将中断和终止信号传给当前命令，待命令释放资源后再决定退出状态。
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		log.Print(err)
		os.Exit(1)
	}
}
