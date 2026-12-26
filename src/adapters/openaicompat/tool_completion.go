package openaicompat

import (
	"AgenticService/src/domain"
	"errors"
	"io"
)

// 工具批次必須全數完整才可交給 Harness；EOF 只表示參數未完成，不能
// 擅自補括號、執行已完成的前半批，或把它當成可重送的 HTTP 錯誤。
func acceptCompleteToolCalls(result *domain.ModelResponse, calls []domain.ToolCall, err error) error {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		result.StopReason = "tool_arguments_incomplete"
		result.ToolCalls = nil
		result.Continuation = nil
		return nil
	}
	if err != nil {
		return err
	}
	result.ToolCalls = calls
	return nil
}
