package main

import (
	"context"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/johannSo/ai-head/internal/server"
	"github.com/johannSo/ai-head/web"
)

// healthcheck probes /api/version on AIHEAD_ADDR; used by the Docker HEALTHCHECK.
func healthcheck() int {
	addr := os.Getenv("AIHEAD_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + net.JoinHostPort(host, port) + "/api/version")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, resp.Status)
		return 1
	}
	return 0
}

func main() {
	if len(os.Args) > 1 && strings.EqualFold(os.Args[1], "healthcheck") {
		os.Exit(healthcheck())
	}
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
