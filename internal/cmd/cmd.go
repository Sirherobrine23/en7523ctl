package cmd

import (
	"context"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/migrate"
)

type ContextType string

const (
	ConfigCtx ContextType = "cfg"
	Migration ContextType = "mgr"
)

func SaveContexts(ctx context.Context, cfg *config.Config, mgr *migrate.Manager) context.Context {

	if cfg != nil {
		ctx = context.WithValue(ctx, ConfigCtx, cfg)
	}
	if mgr != nil {
		ctx = context.WithValue(ctx, Migration, mgr)
	}
	return ctx
}

func MigrateConfig(ctx context.Context) (mgr *migrate.Manager, ok bool) {
	switch v := ctx.Value(Migration).(type) {
	case migrate.Manager:
		return &v, true
	case *migrate.Manager:
		return v, v != nil
	default:
		return nil, false
	}
}

func ConfigConfig(ctx context.Context) (mgr *config.Config, ok bool) {
	switch v := ctx.Value(ConfigCtx).(type) {
	case config.Config:
		return &v, true
	case *config.Config:
		return v, v != nil
	default:
		return nil, false
	}
}
