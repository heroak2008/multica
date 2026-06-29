package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// claudeServerBackend implements Backend by connecting to an already-running
// `claude serve` instance via its HTTP API. Unlike the process-mode backend,
// this does not spawn a child process — it streams events over an HTTP response
// body.
//
// API protocol: `claude serve` exposes POST /v1/run with streaming NDJSON
// responses that use the same event format as --output-format stream-json.
// The remote server should be started with --dangerously-skip-permissions
// to avoid control_request events that require interactive approval.

type claudeServerBackend struct {
	cfg Config
}

// newClaudeServerBackend creates a server-mode backend for claude.
func newClaudeServerBackend(cfg Config) (*claudeServerBackend, error) {
	if cfg.ServerURL == "" {
		return nil, fmt.Errorf("claude server mode requires ServerURL")
	}
	return &claudeServerBackend{cfg: cfg}, nil
}

func (b *claudeServerBackend) Execute(ctx context.Context, prompt string, opts ExecOptions) (*Session, error) {
	timeout := opts.Timeout
	runCtx, cancel := runContext(ctx, timeout)

	msgCh := make(chan Message, 256)
	resCh := make(chan Result, 1)

	go func() {
		defer cancel()
		defer close(msgCh)
		defer close(resCh)

		startTime := time.Now()
		scanResult := b.streamEvents(runCtx, prompt, opts, msgCh)
		duration := time.Since(startTime)

		if runCtx.Err() == context.DeadlineExceeded {
			scanResult.status = "timeout"
			scanResult.errMsg = fmt.Sprintf("claude server timed out after %s", timeout)
		} else if runCtx.Err() == context.Canceled {
			scanResult.status = "aborted"
			scanResult.errMsg = "execution cancelled"
		}

		b.cfg.Logger.Info("claude server finished",
			"status", scanResult.status,
			"duration", duration.Round(time.Millisecond).String(),
		)

		resCh <- Result{
			Status:     scanResult.status,
			Output:     scanResult.output,
			Error:      scanResult.errMsg,
			DurationMs: duration.Milliseconds(),
			SessionID:  scanResult.sessionID,
		}
	}()

	return &Session{Messages: msgCh, Result: resCh}, nil
}

// streamEvents sends a prompt to the claude serve HTTP API and reads
// streaming NDJSON events from the response body. The event format is
// the same as the --output-format stream-json protocol used by the
// process-mode claude backend.
func (b *claudeServerBackend) streamEvents(ctx context.Context, prompt string, opts ExecOptions, ch chan<- Message) eventResult {
	var output strings.Builder
	var sessionID string
	finalStatus := "completed"
	var finalError string
	usage := make(map[string]TokenUsage)
	fallbackModel := opts.Model

	body, err := b.sendPrompt(ctx, prompt, opts)
	if err != nil {
		return eventResult{status: "failed", errMsg: err.Error()}
	}
	defer body.Close()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 1024*1024), 10*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var msg claudeSDKMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			b.cfg.Logger.Warn("claude server: skipping unparseable JSON line", "error", err)
			continue
		}

		if msg.SessionID != "" {
			sessionID = msg.SessionID
		}
		if msg.Model != "" && fallbackModel == "" {
			fallbackModel = msg.Model
		}

		switch msg.Type {
		case "assistant":
			handleClaudeAssistant(msg, ch, &output, usage)
		case "user":
			handleClaudeUser(msg, ch)
		case "system":
			trySend(ch, Message{Type: MessageStatus, Status: "running", SessionID: sessionID})
		case "result":
			if msg.ResultText != "" {
				output.Reset()
				output.WriteString(msg.ResultText)
				trySend(ch, Message{Type: MessageText, Content: msg.ResultText})
			}
			if msg.IsError {
				finalStatus = "failed"
				finalError = msg.ResultText
			}
		case "log":
			if l := msg.Log; l != nil {
				b.cfg.Logger.Warn("claude server log event", "level", l.Level, "message", l.Message)
			}
		case "error":
			errMsg := msg.ResultText
			if errMsg == "" {
				errMsg = "unknown claude error"
			}
			b.cfg.Logger.Warn("claude server error event", "error", errMsg)
			trySend(ch, Message{Type: MessageError, Content: errMsg})
			finalStatus = "failed"
			finalError = errMsg
		}
	}

	if scanErr := scanner.Err(); scanErr != nil {
		b.cfg.Logger.Warn("claude server response scanner error", "error", scanErr)
		if finalStatus == "completed" {
			finalStatus = "failed"
			finalError = fmt.Sprintf("response read error: %v", scanErr)
		}
	}

	return eventResult{
		status:    finalStatus,
		errMsg:    finalError,
		output:    output.String(),
		sessionID: sessionID,
	}
}

// sendPrompt sends the prompt to the claude serve HTTP API and returns the
// streaming response body.
//
// Claude Code serve exposes POST /v1/run with a JSON body containing the
// prompt and optional parameters like model and cwd.
func (b *claudeServerBackend) sendPrompt(ctx context.Context, prompt string, opts ExecOptions) (io.ReadCloser, error) {
	reqBody := map[string]any{
		"prompt": prompt,
	}
	if opts.Cwd != "" {
		reqBody["cwd"] = opts.Cwd
	}
	if opts.Model != "" {
		reqBody["model"] = opts.Model
	}
	if opts.SystemPrompt != "" {
		reqBody["system"] = opts.SystemPrompt
	}
	if opts.ResumeSessionID != "" {
		reqBody["resume"] = opts.ResumeSessionID
	}
	if opts.MaxTurns > 0 {
		reqBody["max_turns"] = opts.MaxTurns
	}

	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("marshal request body: %w", err)
	}

	endpoint := strings.TrimRight(b.cfg.ServerURL, "/") + "/v1/run"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(bodyBytes)))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/x-ndjson, application/json-lines")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send prompt to %s: %w", endpoint, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("claude server returned %d: %s", resp.StatusCode, string(body))
	}

	return resp.Body, nil
}
