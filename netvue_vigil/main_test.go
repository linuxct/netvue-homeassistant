package main

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mtx26/netvue-bridge/internal/netvue"
	"github.com/mtx26/netvue-bridge/internal/netvue/netvuetest"
)

func TestSwappedDHCPLeases(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := netvuetest.Start(t, netvuetest.Options{Host: netvuetest.AllocHost(71), SerialNumber: "FRONT"})
	b := netvuetest.Start(t, netvuetest.Options{Host: netvuetest.AllocHost(71), SerialNumber: "BACK"})
	const front = "02:00:00:00:00:01"
	const back = "02:00:00:00:00:02"
	cameras := []camera{{"front", fingerprint("FRONT"), fingerprint(front)}, {"back", fingerprint("BACK"), fingerprint(back)}}
	lan := &net.IPNet{IP: net.IPv4(127, 0, 0, 1), Mask: net.CIDRMask(8, 32)}
	// The old entries haven't expired yet, but each address now belongs to
	// the other camera. Never assign streams by the first MAC match alone.
	entry := func(ip, mac string) string { return fmt.Sprintf("%s 0x1 0x2 %s * eth0\n", ip, mac) }
	stale := entry(b.Host(), front) + entry(a.Host(), back)
	current := entry(a.Host(), front) + entry(b.Host(), back)
	found := map[string]string{}
	fromNeighbors(ctx, strings.NewReader(stale+current), "eth0", lan, cameras, found)
	if found["front"] != a.Host() || found["back"] != b.Host() {
		t.Fatalf("streams followed expired leases: %v", found)
	}

	// A second lease change between discovery and the media connection
	// must not put the other camera's footage in the recording.
	for _, quality := range []int{netvue.QualityHD, netvue.QualitySD} {
		err := netvue.StreamVigil(ctx, lan.IP.String(), b.Host(), cameras[0].matches, netvue.RTSPOutput{}, quality, nil)
		if err == nil || ctx.Err() != nil || b.State().Logins != 0 {
			t.Fatalf("wrong camera was not rejected before login: %v, state %+v", err, b.State())
		}
	}
}

func TestCameraOutages(t *testing.T) {
	a := netvuetest.Start(t, netvuetest.Options{Host: netvuetest.AllocHost(71), SerialNumber: "FRONT"})
	b := netvuetest.Start(t, netvuetest.Options{Host: netvuetest.AllocHost(71), SerialNumber: "BACK"})
	server, err := netvue.ListenRTSP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	cameras := []camera{{Stream: "front", Serial: fingerprint("FRONT")}, {Stream: "back", Serial: fingerprint("BACK")}}
	find := func(context.Context, []camera) (string, map[string]string, error) {
		return "127.0.0.1", map[string]string{"front": a.Host(), "back": b.Host()}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	done := make(chan error, 1)
	go func() { done <- supervise(ctx, server, cameras, find, 30*time.Millisecond) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	waitLive := func(cam *netvuetest.Camera, previous int) {
		t.Helper()
		if err := cam.Wait(ctx, "HD and SD video", func(s netvuetest.Snapshot) bool {
			return s.Streaming == 2 && s.VideoFrames >= previous+4 &&
				slices.Contains(s.Qualities, netvue.QualityHD) && slices.Contains(s.Qualities, netvue.QualitySD)
		}); err != nil {
			t.Fatal(err)
		}
	}
	waitLive(a, 0)
	waitLive(b, 0)
	bLogins := b.State().Logins
	for _, offline := range [][]*netvuetest.Camera{{a}, {a, b}} {
		for _, cam := range offline {
			cam.SetOffline(true)
		}
		for _, cam := range offline {
			if err := cam.Wait(ctx, "disconnected", func(s netvuetest.Snapshot) bool { return s.Streaming == 0 }); err != nil {
				t.Fatal(err)
			}
		}
		for _, cam := range offline {
			frames := cam.State().VideoFrames
			cam.SetOffline(false)
			waitLive(cam, frames)
		}
		if len(offline) == 1 && b.State().Logins != bLogins {
			t.Error("an outage restarted the healthy camera")
		}
	}
}
