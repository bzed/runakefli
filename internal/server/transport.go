package server

import (
	"net"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"

	"github.com/bzed/runakefli/internal/config"
)

// warnInsecureTransport warns once when the ClickHouse transport is not safe.
// It warns in two cases:
//   - TLS is off and at least one addr is not loopback: password, tenant names
//     and log data cross that network in cleartext (see docs/divergences.md,
//     Storage transport). Warns regardless of authentication: the data itself is
//     the secret.
//   - TLS is on but certificate verification is disabled
//     (clickhouse.tls.insecure_skip_verify): the connection is encrypted but a
//     man in the middle can impersonate the server. Loki has no equivalent, so
//     the wording here is Rúnakefli's own.
func warnInsecureTransport(logger log.Logger, cfg *config.Config) {
	if cfg.ClickHouse.TLS.Enabled {
		if cfg.ClickHouse.TLS.InsecureSkipVerify {
			level.Warn(logger).Log("msg", "clickhouse TLS certificate verification is disabled (insecure_skip_verify); use only for development") //nolint:gosec // G104: logger Log error is not actionable (as in Loki)
		}
		return
	}
	for _, addr := range cfg.ClickHouse.Addr {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			host = addr
		}
		if host == "" || host == "localhost" {
			continue
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			continue
		}
		level.Warn(logger).Log("msg", "clickhouse transport is not encrypted: password and log data cross the network in cleartext; enable clickhouse.tls", "addr", addr) //nolint:gosec // G104: logger Log error is not actionable (as in Loki)
		return
	}
}
