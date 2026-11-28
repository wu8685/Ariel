package tools

import (
	"context"
	"errors"

	"github.com/wu8685/Ariel/internal/puck/toolcontract"
)

type groupBackend interface {
	PostGroup(context.Context, string, toolcontract.PostGroupRequest) (map[string]any, error)
}

func (h *Handler) postGroup(ctx context.Context, call Call) ToolResult {
	value, details := toolcontract.DecodePostGroup(call.Arguments)
	if len(details) != 0 {
		return invalidArguments("invalid post_group arguments", details)
	}
	backend, ok := h.backend.(groupBackend)
	if !ok {
		return toolError("INVALID_ARGUMENT", "unknown Puck tool")
	}
	data, err := backend.PostGroup(ctx, call.AssistantID, value)
	if err != nil {
		var coded FinishError
		if errors.As(err, &coded) {
			return toolError(coded.Code, coded.Code)
		}
		return toolError("PUCK_UNAVAILABLE", err.Error())
	}
	return ToolResult{Success: true, Data: data}
}
