package main

import (
	"fmt"

	"dev-support-agent/internal/bootstrap"
	"dev-support-agent/internal/config"
	"dev-support-agent/internal/loader"
	"dev-support-agent/internal/rag"

	"github.com/spf13/cobra"
)

func newLoadDataCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "load-data",
		Short: "重建知识集合并登记文档",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			db, err := bootstrap.OpenDB(cfg)
			if err != nil {
				return err
			}
			defer db.Close()
			_, embed, err := config.Models(ctx, cfg)
			if err != nil {
				return err
			}
			store := rag.New(cfg, embed)
			defer store.Close()
			// 知识导入会重建向量集合，先确认用于登记文档的数据库可达。
			if err = db.PingContext(ctx); err != nil {
				return err
			}
			docs, chunks, err := loader.Ingest(ctx, cfg.KnowledgeDir, db, store)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "[ingest] 完成：文档 %d 篇，切片 %d 个。\n", docs, chunks)
			return nil
		},
	}
}
