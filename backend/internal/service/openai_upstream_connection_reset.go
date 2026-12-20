package service

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"syscall"
)

// openAIUpstreamConnectionResetMarkers are transport error texts that mean the
// established connection or one of its streams was torn down, as opposed to a
// dial/proxy/timeout failure where replaying would only repeat the failure.
var openAIUpstreamConnectionResetMarkers = []string{
	"connection reset by peer",
	"connection was forcibly closed",
	"unexpected eof",
	"broken pipe",
	"http2: client connection lost",
	"server sent goaway",
	"stream error: stream id",
}

// openAIUpstreamNonResetMarkers exclude dial errors even when the wrapped error text
// also carries a reset signature. Dial, DNS and deadline failures need
// different handling and must keep their existing classification.
var openAIUpstreamNonResetMarkers = []string{
	"connection refused",
	"no route to host",
	"network is unreachable",
	"no such host",
	"dial tcp",
	"proxyconnect",
	"timeout",
	"deadline exceeded",
	"context canceled",
}

// isOpenAIUpstreamConnectionResetError reports whether err is a reset/EOF that
// happened on an already-established upstream connection. Timeouts, context
// cancellation and dialing failures are explicitly excluded: the purchase
// boundary classifies those failures separately.
func isOpenAIUpstreamConnectionResetError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return false
	}
	// A reset during the TCP/TLS handshake belongs to dialing, not to an
	// established connection: nothing was sent upstream yet, so the normal
	// reachability handling must own it.
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return false
	}
	if errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.EOF) {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(err.Error()))
	for _, marker := range openAIUpstreamNonResetMarkers {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	for _, marker := range openAIUpstreamConnectionResetMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// openAIUpstreamRequestMayHaveReachedUpstreamViaPlugin reports a plugin hand-off
// that may already have executed upstream. Replaying it could duplicate side
// effects (and billing), so the reset retry is skipped — the same guard
// handleOpenAIUpstreamTransportError applies before failing over.
func openAIUpstreamRequestMayHaveReachedUpstreamViaPlugin(err error) bool {
	var pluginErr *PluginTransportError
	return errors.As(err, &pluginErr) && pluginErr != nil && pluginErr.RequestSent
}
