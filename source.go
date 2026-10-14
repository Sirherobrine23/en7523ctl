package rootfs

import (
	"embed"
	"io/fs"
)

func panik[T any](d T, err error) T {
	if err != nil {
		panic(err)
	}
	return d
}

//go:embed node_modules/**/* static/**/*
var RootFS embed.FS

var (
	StaticFolder = panik(fs.Sub(RootFS, "static/web"))
	NodeModules  = panik(fs.Sub(RootFS, "node_modules"))
)
