package main

import (
	"fmt"

	"dev-support-agent/internal/bootstrap"
	"dev-support-agent/internal/config"
	"dev-support-agent/internal/memory"
	"dev-support-agent/internal/rag"

	"github.com/spf13/cobra"
)

func newInitDBCommand() *cobra.Command {
	var recreate bool
	cmd := &cobra.Command{
		Use:   "init-db",
		Short: "补建 MySQL 表和 Milvus 集合",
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
			if err = memory.InitSchema(ctx, db, "init.sql", recreate); err != nil {
				return err
			}
			// 集合结构由配置决定，创建索引时无需生成向量。
			store := rag.New(cfg, nil)
			defer store.Close()
			if err = store.Ensure(ctx, recreate); err != nil {
				return err
			}
			fmt.Fprintf(out, "[init_db] 19 张 MySQL 表和 Milvus 集合 %q 已就绪。\n", cfg.MilvusCollection)
			return nil
		},
	}
	cmd.Flags().BoolVar(&recreate, "recreate", false, "先删除已有 MySQL 表和 Milvus 集合再重建")
	return cmd
}
