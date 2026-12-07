package server

import (
	"bytes"
	"context"
	"testing"

	"github.com/go-kit/log"
	"github.com/stretchr/testify/require"

	"github.com/bzed/runakefli/internal/config"
)

func newSwap() (log.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return log.NewLogfmtLogger(&buf), &buf
}

func TestWarnInsecureTransport(t *testing.T) {
	cfg := &config.Config{}

	// No addr configured, then loopback (incl. empty-host) addresses: silent.
	logger, out := newSwap()
	warnInsecureTransport(logger, cfg)
	cfg.ClickHouse.Addr = []string{"localhost:9000", "127.0.0.1:9000", "127.0.0.2:9000", "[::1]:9000", ":9440"}
	warnInsecureTransport(logger, cfg)
	require.Empty(t, out.String())

	// A non-loopback address warns, naming the address.
	logger, out = newSwap()
	cfg.ClickHouse.Addr = []string{"db.internal:9000"}
	warnInsecureTransport(logger, cfg)
	require.Contains(t, out.String(), "not encrypted")
	require.Contains(t, out.String(), "db.internal:9000")

	// With TLS on and verification on, no warning.
	logger, out = newSwap()
	cfg.ClickHouse.TLS.Enabled = true
	warnInsecureTransport(logger, cfg)
	require.Empty(t, out.String())

	// With TLS on but verification skipped, the insecure_skip_verify warning fires.
	logger, out = newSwap()
	cfg.ClickHouse.TLS.InsecureSkipVerify = true
	warnInsecureTransport(logger, cfg)
	require.Contains(t, out.String(), "insecure_skip_verify")
}

// TestMigrateSchemaWarnsCleartext checks that MigrateSchema warns about a
// cleartext ClickHouse transport before it tries to connect. The context is
// already cancelled, so the connection attempt fails fast and the test never
// depends on a reachable ClickHouse.
func TestMigrateSchemaWarnsCleartext(t *testing.T) {
	cfg := &config.Config{}
	cfg.ClickHouse.Addr = []string{"192.0.2.1:9000"} // non-loopback (TEST-NET-1)

	logger, out := newSwap()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled: MigrateSchema fails before it connects

	err := MigrateSchema(ctx, cfg, logger)
	require.Error(t, err)
	require.Contains(t, out.String(), "not encrypted")
}
