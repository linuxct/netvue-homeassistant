package netvue

import (
	"context"
	"errors"
	"net"
)

// StreamVigil runs one session. Unlike an address-based reconnect, every new
// connection must verify the device before login, including the SD session.
func StreamVigil(ctx context.Context, source, host string, matches func(DiscoveryResult) bool, output RTSPOutput, quality int, observe func(SessionEvent)) error {
	device, err := discover(ctx, source, host)
	if err != nil {
		return err
	}
	if !matches(device.discoveryResult()) {
		return errors.New("camera identity changed")
	}
	publisher := newVideoPublisher(output)
	defer publisher.Close()
	return runSession(ctx, publisher, nil, observe, quality, func(ctx context.Context) (net.Conn, bool, error) {
		conn, err := connectAndAuthenticate(ctx, device)
		return conn, device.audio && quality == QualityHD, err
	})
}
