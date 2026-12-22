package service

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
)

var errCCStreamIdle = errAnthropicNativeStreamIdle

type ccStreamHooks struct {
	OnLine     func(string) error
	BeforeRead func()
	Keepalive  func() error
	written    func() int
}

func ccStreamIntervals(cfg *config.Config, account *Account) (idle, heartbeat time.Duration) {
	if cfg == nil {
		return 0, 0
	}
	idle = anthropicNativeStreamInterval(cfg)
	if isOpenCodeGoSubscription(account) {
		heartbeat = time.Duration(cfg.Gateway.StreamKeepaliveInterval) * time.Second
	}
	return idle, heartbeat
}

func writeCCKeepalive(c *gin.Context, writeHeaders func()) error {
	if c == nil || c.Writer == nil || c.Request == nil || writeHeaders == nil {
		return io.ErrClosedPipe
	}
	if err := c.Request.Context().Err(); err != nil {
		return err
	}
	writeHeaders()
	const beat = ": keepalive\n\n"
	written, err := c.Writer.Write([]byte(beat))
	recordOpenAIStreamKeepaliveBytes(c, written)
	if err != nil {
		return err
	}
	if written != len(beat) {
		return io.ErrShortWrite
	}
	c.Writer.Flush()
	return nil
}

type ccReadEvent struct {
	line       string
	beforeRead bool
	end        bool
	err        error
}

func ccKeepaliveHook(c *gin.Context, headers func(), disconnected *bool) func() error {
	return func() error {
		if *disconnected {
			return io.ErrClosedPipe
		}
		err := writeCCKeepalive(c, headers)
		if err != nil {
			*disconnected = true
		}
		return err
	}
}

func (scan *ccStreamScanState) finish(c *gin.Context, account *Account, requestID string, before int, disconnected *bool) error {
	*disconnected = *disconnected || c.Request == nil || c.Request.Context().Err() != nil
	if *disconnected {
		return nil
	}
	started := OpenAICompactKeepaliveAdjustedWrittenSize(c) != before
	if errors.Is(scan.Err, errCCStreamIdle) && !scan.SawDone && !scan.Terminal.sawFinishReason {
		return ccReadFailure(c, account, requestID, scan.Err, started || scan.Terminal.sawUsage)
	}
	if cause := ccStreamEndError(&scan.Terminal, scan.Err, started); cause != nil {
		return ccReadFailure(c, account, requestID, cause, started || scan.Terminal.sawUsage)
	}
	return nil
}

func (s *OpenAIGatewayService) runCCStream(body io.ReadCloser, idle, heartbeat time.Duration, hooks ccStreamHooks) error {
	if body == nil {
		return io.ErrUnexpectedEOF
	}
	consume := func(line string) (bool, error) {
		if hooks.OnLine != nil {
			if err := hooks.OnLine(line); err != nil {
				return true, err
			}
		}
		data, ok := extractOpenAISSEDataLine(line)
		return ok && strings.TrimSpace(data) == "[DONE]", nil
	}
	if idle <= 0 && heartbeat <= 0 {
		var reader io.Reader = body
		if hooks.BeforeRead != nil {
			reader = &flushBeforeUpstreamRead{r: body, flush: hooks.BeforeRead}
		}
		scanner := s.newUpstreamSSEScanner(reader)
		for scanner.Scan() {
			if stop, err := consume(scanner.Text()); stop {
				return err
			}
		}
		return scanner.Err()
	}
	events := make(chan ccReadEvent, 16)
	done := make(chan struct{})
	budget := newSSEQueueBudget(s.cfg)
	send := func(event ccReadEvent) bool {
		if !budget.acquire(len(event.line), done) {
			return false
		}
		select {
		case events <- event:
			return true
		case <-done:
			budget.release(len(event.line))
			return false
		}
	}
	go func() {
		defer close(events)
		defer func() {
			if recover() != nil {
				send(ccReadEvent{end: true, err: errors.New("chat stream reader failed")})
			}
		}()
		var reader io.Reader = body
		if hooks.BeforeRead != nil {
			reader = &flushBeforeUpstreamRead{r: body, flush: func() { send(ccReadEvent{beforeRead: true}) }}
		}
		scanner := s.newUpstreamSSEScanner(reader)
		for scanner.Scan() {
			line := scanner.Text()
			if !send(ccReadEvent{line: line}) {
				return
			}
			if data, ok := extractOpenAISSEDataLine(line); ok && strings.TrimSpace(data) == "[DONE]" {
				return
			}
		}
		send(ccReadEvent{end: true, err: scanner.Err()})
	}()
	defer func() {
		close(done)
		_ = body.Close()
		for event := range events {
			budget.release(len(event.line))
		}
	}()
	var idleTimer, beatTimer *time.Timer
	var idleC, beatC <-chan time.Time
	lastData := time.Now()
	if idle > 0 {
		idleTimer = time.NewTimer(idle)
		idleC = idleTimer.C
		defer idleTimer.Stop()
	}
	if heartbeat > 0 && hooks.Keepalive != nil {
		beatTimer = time.NewTimer(heartbeat)
		beatC = beatTimer.C
		defer beatTimer.Stop()
	}
	process := func(event ccReadEvent) (bool, error) {
		budget.release(len(event.line))
		if event.end {
			return true, event.err
		}
		if event.beforeRead {
			hooks.BeforeRead()
			return false, nil
		}
		if idleTimer != nil {
			if data, ok := extractOpenAISSEDataLine(event.line); ok && strings.TrimSpace(data) != "" {
				lastData = time.Now()
				idleTimer.Reset(idle)
			}
		}
		written := 0
		if beatC != nil && hooks.written != nil {
			written = hooks.written()
		}
		stop, err := consume(event.line)
		if beatC != nil && hooks.written != nil && written != hooks.written() {
			beatTimer.Reset(heartbeat)
		}
		return stop, err
	}
	for {
		select {
		case event, ok := <-events:
			if !ok {
				return io.ErrUnexpectedEOF
			}
			if stop, err := process(event); stop {
				return err
			}
		case <-idleC:
			prevLastData := lastData
			for ready := len(events); ready > 0; ready-- {
				event, ok := <-events
				if !ok {
					return io.ErrUnexpectedEOF
				}
				if stop, err := process(event); stop {
					return err
				}
			}
			if remaining := idle - time.Since(lastData); remaining > 0 {
				if lastData.Equal(prevLastData) {
					idleTimer.Reset(remaining)
				}
				continue
			}
			return errCCStreamIdle
		case <-beatC:
			if err := hooks.Keepalive(); err != nil {
				beatC = nil
			} else {
				beatTimer.Reset(heartbeat)
			}
		}
	}
}

func ccStreamEndError(terminal *openAIRawStreamTerminalState, readErr error, outputStarted bool) error {
	if terminal != nil && (terminal.sawDone || terminal.Terminated() && errors.Is(readErr, errCCStreamIdle)) {
		return nil
	}
	if readErr != nil {
		return readErr
	}
	if terminal == nil || terminal.IsTruncated(outputStarted) {
		return ErrOpenAIUpstreamStreamTruncated
	}
	return nil
}

func ccReadFailure(c *gin.Context, account *Account, requestID string, cause error, outputStarted bool) error {
	var rejected *UpstreamFailoverError
	if errors.As(cause, &rejected) {
		return rejected
	}
	if !outputStarted && (c == nil || !IsResponseCommitted(c)) {
		return newOpenAIRawStreamTruncatedFailoverError(c, account, requestID, cause)
	}
	recordOpenAIRawStreamTruncation(c, account, requestID, cause, "http_error")
	return newOpenAIUpstreamStreamReadError(cause)
}

func ccCanWriteReadError(c *gin.Context) bool {
	return c != nil && c.Request != nil && c.Request.Context().Err() == nil && c.Writer != nil && !c.Writer.Written() && !IsResponseCommitted(c)
}

func ccJSONReadFailover(c *gin.Context, account *Account, cause error) *UpstreamFailoverError {
	if !isOpenCodeGoSubscription(account) || !errors.Is(cause, io.ErrUnexpectedEOF) || errors.Is(cause, ErrUpstreamResponseBodyTooLarge) ||
		!ccCanWriteReadError(c) {
		return nil
	}
	const reason = "upstream_body_unexpected_eof"
	setOpsUpstreamError(c, http.StatusBadGateway, reason, "")
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{AccountID: account.ID, Platform: account.Platform, Kind: "failover", Message: reason, UpstreamStatusCode: http.StatusBadGateway})
	return &UpstreamFailoverError{StatusCode: http.StatusBadGateway, NextAccountAction: NextAccountRetry, Reason: reason, ResponseBody: openAITransportFailoverBody}
}
