// Package main is the Redline load balancer.
//
// rl-lb is a small HTTP reverse proxy that supports round_robin / least_conn /
// random policies, passive outlier ejection, optional active health checks,
// retry-on-next-upstream, and a per-request upstream timeout. It is a crucial
// piece of the Redline fleet because many metastable failures are caused by LB
// behavior (sinkholing to a fast-failing replica, failover dumping load on
// survivors). See SPEC Section 7.2.
//
// Usage:
//
//	rl-lb -config /etc/rl-lb/config.json
//
// Reload the running process with:
//
//	curl -X POST --data-binary @config.json http://<stats-addr>/config
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	configPath := flag.String("config", "", "path to rl-lb config JSON (optional if env RL_LB_CONFIG is set)")
	flag.Parse()
	path := *configPath
	if path == "" {
		path = os.Getenv("RL_LB_CONFIG")
	}
	if path == "" {
		fmt.Fprintln(os.Stderr, "rl-lb: -config path required")
		os.Exit(2)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		log.Fatalf("read config: %v", err)
	}
	cfg, err := LoadConfig(b)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	srv, err := newServer(cfg)
	if err != nil {
		log.Fatalf("server init: %v", err)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.shutdown(ctx)
	}()
	if err := srv.start(); err != nil {
		log.Fatalf("server: %v", err)
	}
}
