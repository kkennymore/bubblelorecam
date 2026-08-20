package remote

import (
	"context"
	"log/slog"
	"sync"

	"github.com/fatedier/frp/client"
	"github.com/fatedier/frp/pkg/config/source"
	frpcfg "github.com/fatedier/frp/pkg/config/v1"
	"github.com/samber/lo"
)

// frpTunnel runs the frp client (frpc) in-process as a library. frp is
// compiled into the app; the companion cmd/frps provides the server side.
// loginFailExit=false makes frp retry forever with heartbeats, so a
// lost/recovered network heals by itself and the proxies are re-registered on
// relogin (no state is lost: URLs and ports stay the same).
type frpTunnel struct {
	logger *slog.Logger
	cfg    Config
	cancel context.CancelFunc

	mu  sync.Mutex
	svc *client.Service
}

func newFRPTunnel(logger *slog.Logger, cfg Config, cancel context.CancelFunc) *frpTunnel {
	return &frpTunnel{logger: logger, cfg: cfg, cancel: cancel}
}

func (t *frpTunnel) Run(ctx context.Context) error {
	serverHost, serverPort := SplitHostPort(t.cfg.Server, 7000)
	common := &frpcfg.ClientCommonConfig{
		ServerAddr:    serverHost,
		ServerPort:    serverPort,
		LoginFailExit: lo.ToPtr(false), // keep retrying forever
		Auth: frpcfg.AuthClientConfig{
			Method: frpcfg.AuthMethodToken,
			Token:  t.cfg.Auth,
		},
		Transport: frpcfg.ClientTransportConfig{
			// Fast dead-link detection: the default 2h keep-alive means a
			// dropped network is only noticed ages later. 30s keeps the
			// reconnection snappy while staying cheap.
			DialServerKeepAlive: 30,
		},
		Log: frpcfg.LogConfig{To: "console", Level: "warn"},
	}
	if err := common.Complete(); err != nil {
		return err
	}

	pxyHTTP := &frpcfg.TCPProxyConfig{}
	pxyHTTP.Name = "cam-http"
	pxyHTTP.Type = string(frpcfg.ProxyTypeTCP)
	pxyHTTP.LocalIP = "127.0.0.1"
	pxyHTTP.LocalPort = t.cfg.HTTPLocal
	pxyHTTP.RemotePort = t.cfg.HTTPPort

	pxyMedia := &frpcfg.TCPProxyConfig{}
	pxyMedia.Name = "cam-media"
	pxyMedia.Type = string(frpcfg.ProxyTypeTCP)
	pxyMedia.LocalIP = "127.0.0.1"
	pxyMedia.LocalPort = t.cfg.MediaLocal
	pxyMedia.RemotePort = t.cfg.MediaPort

	cs := source.NewConfigSource()
	if err := cs.ReplaceAll([]frpcfg.ProxyConfigurer{pxyHTTP, pxyMedia}, nil); err != nil {
		return err
	}
	agg := source.NewAggregator(cs)

	svc, err := client.NewService(client.ServiceOptions{
		Common:                 common,
		ConfigSourceAggregator: agg,
	})
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.svc = svc
	t.mu.Unlock()

	err = svc.Run(ctx)
	if err == nil {
		err = ctx.Err()
	}
	return err
}

func (t *frpTunnel) Stop() {
	t.mu.Lock()
	svc := t.svc
	t.svc = nil
	t.mu.Unlock()
	if svc != nil {
		svc.Close()
	}
	if t.cancel != nil {
		t.cancel()
	}
}
