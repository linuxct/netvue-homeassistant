package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mtx26/netvue-bridge/internal/netvue"
)

type options struct {
	Password  string   `json:"rtsp_password"`
	Broadcast bool     `json:"broadcast_discovery"`
	Cameras   []camera `json:"cameras"`
}

func (o options) validate() error {
	if !regexp.MustCompile(`^[a-zA-Z0-9._~-]{16,64}$`).MatchString(o.Password) {
		return errors.New("set a separate RTSP password: 16–64 letters, numbers or . _ ~ -")
	}
	if len(o.Cameras) == 0 && !o.Broadcast {
		return errors.New("add a camera or enable broadcast discovery to find cameras")
	}
	seen, serials := map[string]bool{}, map[string]bool{}
	for _, c := range o.Cameras {
		if seen[c.Stream] || strings.HasSuffix(c.Stream, "_sd") || serials[c.Serial] {
			return errors.New("use distinct cameras and stream names; _sd is reserved for detection")
		}
		if !o.Broadcast && c.MAC == "" {
			return fmt.Errorf("%s: enable broadcast discovery or supply a MAC hash", c.Stream)
		}
		seen[c.Stream], serials[c.Serial] = true, true
	}
	return nil
}

func main() {
	bridge := flag.String("bridge", "hassio", "private container bridge interface")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, *bridge); err != nil {
		slog.Error("Vigil bridge stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, bridge string) error {
	// Supervisor writes a root-only file. Drop privileges before opening sockets.
	raw, err := os.ReadFile("/data/options.json")
	if err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		if err := syscall.Setgroups(nil); err != nil {
			return err
		}
		if err := syscall.Setgid(10001); err != nil {
			return err
		}
		if err := syscall.Setuid(10001); err != nil {
			return err
		}
	}
	var cfg options
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("read app options: %w", err)
	}
	if err := cfg.validate(); err != nil {
		return err
	}
	if len(cfg.Cameras) == 0 {
		discoveryOnly(ctx)
		return nil
	}
	addr, err := privateIPv4(bridge)
	if err != nil {
		return err
	}
	server, err := netvue.ListenRTSP(net.JoinHostPort(addr.IP.String(), "8560"))
	if err != nil {
		return err
	}
	defer server.Close()
	server.RequireCredentials("netvue", cfg.Password)
	slog.Info("RTSP listening", "interface", bridge, "port", server.Port())
	return supervise(ctx, server, cfg.Cameras, cfg.locate, 15*time.Second)
}

type lookup func(context.Context, []camera) (string, map[string]string, error)

func supervise(parent context.Context, server *netvue.RTSPServer, cameras []camera, find lookup, interval time.Duration) error {
	ctx, cancel := context.WithCancel(parent)
	var streams sync.WaitGroup
	defer streams.Wait()
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- server.Wait() }()
	finished := make(chan string, 2*len(cameras))
	active := make(map[string]bool)
	start := func(c camera, source, host, path string, quality int) {
		if active[path] {
			return
		}
		active[path] = true
		streams.Go(func() {
			stream(ctx, server, c, path, source, host, quality)
			finished <- path
		})
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-stopped:
			return fmt.Errorf("RTSP listener: %w", err)
		case path := <-finished:
			delete(active, path)
			continue
		case <-timer.C:
			timer.Reset(interval)
		}
		if len(active) == 2*len(cameras) {
			continue
		}
		var wanted []camera
		for _, c := range cameras {
			if !active[c.Stream] || !active[c.Stream+"_sd"] {
				wanted = append(wanted, c)
			}
		}
		source, found, err := find(ctx, wanted)
		if err != nil {
			slog.Warn("Cannot find camera network", "error", err)
			continue
		}
		for _, c := range wanted {
			host := found[c.Stream]
			if host == "" {
				slog.Warn("Waiting for camera on the LAN", "stream", c.Stream)
				continue
			}
			start(c, source, host, c.Stream, netvue.QualityHD)
			start(c, source, host, c.Stream+"_sd", netvue.QualitySD)
		}
	}
}

func stream(ctx context.Context, server *netvue.RTSPServer, c camera, path, source, host string, quality int) {
	log := slog.With("stream", path)
	output := netvue.RTSPOutput{Server: server, Path: "/" + path, Log: log}
	live := false
	err := netvue.StreamVigil(ctx, source, host, c.matches, output, quality, func(event netvue.SessionEvent) {
		if !live && !event.FrameAt.IsZero() {
			log.Info("Stream live", "width", event.Width, "height", event.Height)
			live = true
		}
	})
	if err != nil && ctx.Err() == nil {
		log.Warn("Stream interrupted; rediscovering camera", "reason", netvue.SessionDiagnostic(err))
	}
}
