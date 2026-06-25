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

// opencodeServerBackend implements Backend by connecting to an already-running
// `opencode serve` instance via its HTTP API. Unlike the process-mode backend,
// this does not spawn a child process — it streams events over an HTTP response
// body.
//
// API protocol note: the exact endpoint and request/response format for
// `opencode serve` may vary by version. This implementation targets the
// streaming JSON-lines response body pattern returned by `POST /v1/run`.
// Adjust the request path, body shape, and event parsing if the upstream
// protocol differs.

type opencodeServerBackend struct {
	cfg Config
}

// newOpenCodeServerBackend creates a server-mode backend for opencode.
func newOpenCodeServerBackend(cfg Config) (*opencodeServerBackend, error) {
	if cfg.ServerURL == "" {
		return nil, fmt.Errorf("opencode server mode requires ServerURL")
	}
	return &opencodeServerBackend{cfg: cfg}, nil
}

func (b *opencodeServerBackend) Execute(ctx context.Context, prompt string, opts ExecOptions) (*Session, error) {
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
			scanResult.errMsg = fmt.Sprintf("opencode server timed out after %s", timeout)
		} else if runCtx.Err() == context.Canceled {
			scanResult.status = "aborted"
			scanResult.errMsg = "execution cancelled"
		}

		b.cfg.Logger.Info("opencode server finished",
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

// streamEvents sends a prompt to the opencode serve HTTP API and reads
// streaming JSON events from the response body.
func (b *opencodeServerBackend) streamEvents(ctx context.Context, prompt string, opts ExecOptions, ch chan<- Message) eventResult {
	var output strings.Builder
	var sessionID string
	finalStatus := "completed"
	var finalError string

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

		// The event format is the same as opencode run --format json.
		var event opencodeEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			b.cfg.Logger.Warn("opencode server: skipping unparseable JSON line", "error", err)
			continue
		}

		if event.SessionID != "" {
			sessionID = event.SessionID
		}

		switch event.Type {
		case "text":
			text := event.Part.Text
			if text != "" {
				output.WriteString(text)
				trySend(ch, Message{Type: MessageText, Content: text})
			}
		case "tool_use":
			var input map[string]any
			if event.Part.State != nil && event.Part.State.Input != nil {
				_ = json.Unmarshal(event.Part.State.Input, &input)
			}
			trySend(ch, Message{
				Type:   MessageToolUse,
				Tool:   event.Part.Tool,
				CallID: event.Part.CallID,
				Input:  input,
			})
			if event.Part.State != nil && event.Part.State.Status == "completed" {
				outputStr := extractToolOutputServer(event.Part.State.Output)
				trySend(ch, Message{
					Type:   MessageToolResult,
					Tool:   event.Part.Tool,
					CallID: event.Part.CallID,
					Output: outputStr,
				})
			}
		case "error":
			errMsg := ""
			if event.Error != nil {
				errMsg = event.Error.Message()
			}
			if errMsg == "" {
				errMsg = "unknown opencode error"
			}
			b.cfg.Logger.Warn("opencode server error event", "error", errMsg)
			trySend(ch, Message{Type: MessageError, Content: errMsg})
			finalStatus = "failed"
			finalError = errMsg
		case "step_start":
			trySend(ch, Message{Type: MessageStatus, Status: "running"})
		case "step_finish":
			// Captures final session ID from step_finish if present.
		}
	}

	if scanErr := scanner.Err(); scanErr != nil {
		b.cfg.Logger.Warn("opencode server response scanner error", "error", scanErr)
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

// sendPrompt sends the prompt to the opencode serve HTTP API and returns the
// streaming response body.
//
// TODO: Confirm the exact endpoint and request format for opencode serve.
// The current implementation targets POST /v1/run with a JSON body containing
// prompt, dir, model, and variant fields. Adjust as needed for the actual API.
func (b *opencodeServerBackend) sendPrompt(ctx context.Context, prompt string, opts ExecOptions) (io.ReadCloser, error) {
	reqBody := map[string]any{
		"prompt": prompt,
	}
	if opts.Cwd != "" {
		reqBody["dir"] = opts.Cwd
	}
	if opts.Model != "" {
		reqBody["model"] = opts.Model
	}
	if opts.ThinkingLevel != "" {
		reqBody["variant"] = opts.ThinkingLevel
	}
	if opts.SystemPrompt != "" {
		reqBody["system_prompt"] = opts.SystemPrompt
	}
	if opts.ResumeSessionID != "" {
		reqBody["session"] = opts.ResumeSessionID
	}
	if opts.MaxTurns > 0 {
		b.cfg.Logger.Warn("opencode server does not support --max-turns; ignoring", "maxTurns", opts.MaxTurns)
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
	req.Header.Set("Accept", "application/json-lines, application/x-ndjson")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send prompt to %s: %w", endpoint, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("opencode server returned %d: %s", resp.StatusCode, string(body))
	}

	return resp.Body, nil
}

// extractToolOutputServer converts the tool state output to a string.
func extractToolOutputServer(output any) string {
	if output == nil {
		return ""
	}
	if s, ok := output.(string); ok {
		return s
	}
	data, _ := json.Marshal(output)
	return string(data)
}
