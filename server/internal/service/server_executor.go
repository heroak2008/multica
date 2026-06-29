package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nullne/multica/server/internal/events"
	"github.com/nullne/multica/server/internal/util"
	agentpkg "github.com/nullne/multica/server/pkg/agent"
	db "github.com/nullne/multica/server/pkg/db/generated"
	"github.com/nullne/multica/server/pkg/protocol"
)

// ServerExecutor polls cloud runtimes (daemon_ref=NULL) and executes tasks
// via agent.Backend in server mode, for agents configured with remote_server_url.
type ServerExecutor struct {
	Queries *db.Queries
	TaskSvc *TaskService
	Bus     *events.Bus
	Logger  *slog.Logger
}

// NewServerExecutor creates a ServerExecutor.
func NewServerExecutor(q *db.Queries, ts *TaskService, bus *events.Bus, logger *slog.Logger) *ServerExecutor {
	if logger == nil {
		logger = slog.Default()
	}
	return &ServerExecutor{Queries: q, TaskSvc: ts, Bus: bus, Logger: logger}
}

// Run starts the main poll loop. Blocks until ctx is cancelled.
func (se *ServerExecutor) Run(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			se.poll(ctx)
		}
	}
}

func (se *ServerExecutor) poll(ctx context.Context) {
	runtimes, err := se.Queries.ListCloudRuntimes(ctx)
	if err != nil {
		se.Logger.Warn("server executor: list cloud runtimes failed", "error", err)
		return
	}
	for _, rt := range runtimes {
		task, err := se.TaskSvc.ClaimTaskForRuntime(ctx, rt.ID)
		if err != nil {
			se.Logger.Warn("server executor: claim task failed", "runtime_id", util.UUIDToString(rt.ID), "error", err)
			continue
		}
		if task == nil {
			continue
		}
		go se.executeTask(context.Background(), *task, rt)
	}
}

func (se *ServerExecutor) executeTask(ctx context.Context, task db.AgentTaskQueue, runtime db.AgentRuntime) {
	taskID := util.UUIDToString(task.ID)
	agentID := util.UUIDToString(task.AgentID)
	issueID := util.UUIDToString(task.IssueID)
	logger := se.Logger.With("task_id", taskID, "agent_id", agentID, "issue_id", issueID)

	// Load agent to get remote_server_url.
	agent, err := se.Queries.GetAgent(ctx, task.AgentID)
	if err != nil {
		logger.Warn("server executor: load agent failed", "error", err)
		se.TaskSvc.FailTask(ctx, task.ID, "failed to load agent: "+err.Error())
		return
	}
	if agent.RunMode != "server" || !agent.RemoteServerUrl.Valid || agent.RemoteServerUrl.String == "" {
		logger.Warn("server executor: agent has no remote_server_url, skipping")
		se.TaskSvc.FailTask(ctx, task.ID, "agent has no remote_server_url configured")
		return
	}

	// Start the task (queued -> running).
	started, err := se.TaskSvc.StartTask(ctx, task.ID)
	if err != nil {
		logger.Warn("server executor: start task failed", "error", err)
		return
	}
	task = *started

	// Load issue for prompt construction.
	issue, err := se.Queries.GetIssue(ctx, task.IssueID)
	if err != nil {
		logger.Warn("server executor: load issue failed", "error", err)
		se.TaskSvc.FailTask(ctx, task.ID, "failed to load issue: "+err.Error())
		return
	}

	// Build the prompt with inline issue data (remote server has no multica CLI).
	prompt := buildRemotePrompt(issue, task.Context)

	// Resolve model/thinking_level from agent's model_config for the runtime provider.
	model, thinkingLevel := resolveModelConfig(agent.ModelConfig, runtime.Provider)

	// Resolve prior session for resumption.
	var priorSessionID string
	if prior, err := se.Queries.GetLastTaskSession(ctx, db.GetLastTaskSessionParams{
		AgentID: task.AgentID,
		IssueID: task.IssueID,
	}); err == nil {
		if prior.SessionID.Valid {
			priorSessionID = prior.SessionID.String
		}
	}

	logger.Info("executing remote task", "provider", runtime.Provider, "server_url", agent.RemoteServerUrl.String, "model", model, "resume_session", priorSessionID)

	backend, err := agentpkg.New(runtime.Provider, agentpkg.Config{
		Mode:      agentpkg.ModeServer,
		ServerURL: agent.RemoteServerUrl.String,
		Logger:    se.Logger,
	})
	if err != nil {
		logger.Warn("server executor: create backend failed", "error", err)
		se.TaskSvc.FailTask(ctx, task.ID, "create backend: "+err.Error())
		return
	}

	session, err := backend.Execute(ctx, prompt, agentpkg.ExecOptions{
		Model:           model,
		ThinkingLevel:   thinkingLevel,
		SystemPrompt:    agent.Instructions,
		Timeout:         30 * time.Minute,
		ResumeSessionID: priorSessionID,
	})
	if err != nil {
		logger.Warn("server executor: execute failed", "error", err)
		se.TaskSvc.FailTask(ctx, task.ID, "execute: "+err.Error())
		return
	}

	// Drain messages for progress reporting.
	workspaceID := util.UUIDToString(issue.WorkspaceID)
	go func() {
		for msg := range session.Messages {
			se.Bus.Publish(events.Event{
				Type:        protocol.EventTaskMessage,
				WorkspaceID: workspaceID,
				ActorType:   "agent",
				ActorID:     agentID,
				Payload: map[string]any{
					"task_id": taskID,
					"type":    string(msg.Type),
					"content": msg.Content,
				},
			})
		}
	}()

	// Wait for the result.
	result := <-session.Result

	switch result.Status {
	case "completed":
		payload := protocol.TaskCompletedPayload{
			TaskID: taskID,
			Output: result.Output,
		}
		resultBytes, _ := json.Marshal(payload)
		if _, err := se.TaskSvc.CompleteTask(ctx, task.ID, resultBytes, result.SessionID, ""); err != nil {
			logger.Warn("server executor: complete task failed", "error", err)
		}
	case "failed", "aborted", "timeout":
		errMsg := result.Error
		if errMsg == "" {
			errMsg = fmt.Sprintf("task %s with status %s", result.Status, result.Status)
		}
		se.TaskSvc.FailTask(ctx, task.ID, errMsg)
	default:
		se.TaskSvc.FailTask(ctx, task.ID, fmt.Sprintf("unknown result status: %s", result.Status))
	}

	logger.Info("remote task finished", "status", result.Status, "duration_ms", result.DurationMs)
}

// buildRemotePrompt constructs a prompt with inline issue data for remote servers
// that have no access to the multica CLI or workspace.
func buildRemotePrompt(issue db.Issue, taskContext []byte) string {
	var b strings.Builder

	// Add verification flow context if present.
	role := taskContextRole(taskContext)
	switch role {
	case "criteria":
		b.WriteString("You are the verifier agent generating acceptance criteria for this issue.\n")
		b.WriteString("Define clear, testable acceptance criteria, then include this block exactly once:\n\n")
		b.WriteString("<!--multica:criteria\n")
		b.WriteString("{\"criteria\":[{\"id\":\"AC-1\",\"title\":\"...\",\"check\":\"...\",\"severity\":\"must\"}]}\n")
		b.WriteString("-->\n\n")
	case "validator":
		b.WriteString("You are the verifier agent reviewing completed work.\n")
		if raw := marshalContextField(taskContext, "acceptance_criteria"); raw != "" {
			b.WriteString("Verify the work against these acceptance criteria:\n")
			b.WriteString(raw + "\n\n")
		}
		b.WriteString("Then include this block exactly once:\n\n")
		b.WriteString("<!--multica:verification\n")
		b.WriteString("{\"decision\":\"pass|fail\",\"summary\":\"...\",\"failed_checks\":[{\"id\":\"AC-1\",\"reason\":\"...\"}]}\n")
		b.WriteString("-->\n\n")
	case "rework":
		b.WriteString("You are the executor agent. Your previous work was rejected during verification.\n")
		if raw := marshalContextField(taskContext, "verification_summary"); raw != "" {
			b.WriteString("Verification summary: " + raw + "\n")
		}
		if raw := marshalContextField(taskContext, "failed_checks"); raw != "" {
			b.WriteString("Failed checks:\n" + raw + "\n\n")
		}
		b.WriteString("Fix the issues identified and resubmit.\n\n")
	}

	fmt.Fprintf(&b, "Issue: %s\n", issue.Title)
	if issue.Description.Valid && issue.Description.String != "" {
		fmt.Fprintf(&b, "Description: %s\n\n", issue.Description.String)
	} else {
		b.WriteString("\n")
	}
	b.WriteString("Complete this task and provide your results.\n")

	return b.String()
}

// taskContextRole extracts the verification flow role from task context.
func taskContextRole(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var ctx struct {
		Role string `json:"role"`
	}
	if err := json.Unmarshal(raw, &ctx); err != nil {
		return ""
	}
	return ctx.Role
}

// marshalContextField extracts a named field from task context as a JSON string.
func marshalContextField(raw []byte, field string) string {
	if len(raw) == 0 {
		return ""
	}
	var ctx map[string]json.RawMessage
	if err := json.Unmarshal(raw, &ctx); err != nil {
		return ""
	}
	val, ok := ctx[field]
	if !ok {
		return ""
	}
	return string(val)
}

// resolveModelConfig extracts model and thinking_level for a provider from
// the agent's model_config JSON.
func resolveModelConfig(raw []byte, provider string) (model string, thinkingLevel string) {
	if len(raw) == 0 {
		return "", ""
	}
	var mc map[string]struct {
		Model         string `json:"model"`
		ThinkingLevel string `json:"thinking_level"`
	}
	if err := json.Unmarshal(raw, &mc); err != nil {
		return "", ""
	}
	cfg, ok := mc[provider]
	if !ok {
		return "", ""
	}
	return cfg.Model, cfg.ThinkingLevel
}
