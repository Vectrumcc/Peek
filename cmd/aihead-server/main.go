package main

import (
	"context"
	"io/fs"
	"log"
	"os/signal"
	"syscall"

	"github.com/johannSo/ai-head/internal/server"
	"github.com/johannSo/ai-head/web"
)

func main() {
	cfg := server.ConfigFromEnv()
	if sub, err := fs.Sub(web.Dist, "dist"); err == nil {
		cfg.DistFS = sub
	}
	srv, err := server.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log.Printf("aihead-server listening on %s", cfg.Addr)
	if err := srv.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
