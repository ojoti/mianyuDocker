package agent

import (
	"context"
	"net/url"

	"github.com/ojoti/mianyuDocker/internal/model"
	dockerruntime "github.com/ojoti/mianyuDocker/internal/runtime/docker"
)

func (a *Agent) runPTY(ctx context.Context, task model.AgentTask) (*model.ToolResult, error) {
	path := "/internal/v1/agents/" + url.PathEscape(a.config.ID) + "/terminal/" + url.PathEscape(task.ID)
	relay := func(output []byte) (model.TerminalFrame, error) {
		body := model.TerminalExchange{Lease: task.LeaseToken, TerminalFrame: model.TerminalFrame{Data: output}}
		var frame model.TerminalFrame
		err := a.request(ctx, "POST", path, body, &frame, nil)
		return frame, err
	}
	return a.runtime.RunTool(dockerruntime.WithTerminal(ctx, relay), task)
}
