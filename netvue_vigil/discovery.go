package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mtx26/netvue-bridge/internal/netvue"
)

type camera struct {
	Stream string `json:"stream"`
	Serial string `json:"serial_hash"`
	MAC    string `json:"mac_hash"`
}

func fingerprint(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}

func serialHash(device netvue.DiscoveryResult) string {
	if device.Metadata == nil || device.Metadata.SerialNumber == "" {
		return ""
	}
	return fingerprint(strings.ToUpper(device.Metadata.SerialNumber))
}

func (c camera) matches(device netvue.DiscoveryResult) bool {
	return c.Serial != "" && serialHash(device) == c.Serial
}

func privateIPv4(name string) (*net.IPNet, error) {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return nil, err
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return nil, err
	}
	for _, addr := range addrs {
		if subnet, ok := addr.(*net.IPNet); ok && subnet.IP.To4() != nil && subnet.IP.IsPrivate() {
			return subnet, nil
		}
	}
	return nil, errors.New("no private IPv4 address on " + name)
}

// Re-read the default interface on reconnect: the NUC itself can use DHCP.
func uplink() (string, error) {
	file, err := os.Open("/proc/net/route")
	if err != nil {
		return "", err
	}
	defer file.Close()
	var name string
	var best uint64
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 8 || fields[7] != "00000000" || fields[1] != "00000000" {
			continue
		}
		metric, err := strconv.ParseUint(fields[6], 10, 32)
		if err == nil && (name == "" || metric < best) {
			name, best = fields[0], metric
		}
	}
	if err := lines.Err(); err != nil {
		return "", err
	}
	if name == "" {
		return "", errors.New("waiting for a default IPv4 route")
	}
	return name, nil
}

// A neighbor entry is a hint, never a camera identity. Old and new leases
// can coexist in the kernel table until its next garbage collection.
func fromNeighbors(ctx context.Context, table io.Reader, iface string, lan *net.IPNet, wanted []camera, found map[string]string) {
	lines := bufio.NewScanner(table)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 6 || fields[5] != iface || fields[2] == "0x0" || !lan.Contains(net.ParseIP(fields[0])) {
			continue
		}
		link := fingerprint(strings.ToLower(fields[3]))
		for _, c := range wanted {
			if c.MAC != link || found[c.Stream] != "" {
				continue
			}
			d, err := netvue.DiscoverCamera(ctx, lan.IP.String(), fields[0])
			if err == nil && c.matches(d) {
				found[c.Stream] = d.Host
			}
		}
	}
}

func cameraNetwork() (string, *net.IPNet, error) {
	iface, err := uplink()
	if err != nil {
		return "", nil, err
	}
	lan, err := privateIPv4(iface)
	return iface, lan, err
}

// With no allowlist, report enrollment IDs but never open a camera session.
func discoveryOnly(ctx context.Context) {
	slog.Info("Discovery only. Add the serial hashes of your cameras in Configuration, then restart.")
	seen := map[string]string{}
	for ctx.Err() == nil {
		_, lan, err := cameraNetwork()
		var devices []netvue.DiscoveryResult
		if err == nil {
			devices, err = netvue.DiscoverLANMetadata(ctx, lan.IP.String(), 3*time.Second)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("Netvue discovery failed", "error", err)
		} else if len(devices) == 0 {
			slog.Warn("No cameras replied. Check that the cameras and Home Assistant share a LAN. Retrying in one minute.")
		}
		for _, d := range devices {
			if id := serialHash(d); id != "" && seen[id] != d.Host {
				slog.Info("Camera found", "address", d.Host, "serial_hash", id)
				seen[id] = d.Host
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

func (o options) locate(ctx context.Context, wanted []camera) (string, map[string]string, error) {
	iface, lan, err := cameraNetwork()
	if err != nil {
		return "", nil, err
	}
	found := make(map[string]string, len(wanted))
	if slices.ContainsFunc(wanted, func(c camera) bool { return c.MAC != "" }) {
		table, err := os.Open("/proc/net/arp")
		if err == nil {
			fromNeighbors(ctx, table, iface, lan, wanted, found)
			table.Close()
		} else if !o.Broadcast {
			return "", nil, err
		}
	}
	if o.Broadcast && len(found) < len(wanted) {
		devices, err := netvue.DiscoverLANMetadata(ctx, lan.IP.String(), 3*time.Second)
		if err != nil && ctx.Err() == nil {
			slog.Warn("Netvue discovery failed", "error", err)
		}
		for _, d := range devices {
			id := serialHash(d)
			if id == "" {
				continue
			}
			for _, c := range wanted {
				if c.Serial == id {
					found[c.Stream] = d.Host
					break
				}
			}
		}
	}
	return lan.IP.String(), found, nil
}
