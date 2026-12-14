package pluginsdk

import (
	"context"
	"net"
	"net/http"
)

func listenUnix(path string) (net.Listener, error) { return net.Listen("unix", path) }

func unixClient(socket string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}}}
}
