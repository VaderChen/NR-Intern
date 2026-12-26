package mcpclient

import (
	"AgenticService/src/domain"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestExecutionFromResultKeepsImages(t *testing.T) {
	manager := &Manager{}
	result := manager.executionFromResult(nil, domain.ToolCall{ID: "a", Name: "capture"}, ServerConfig{ID: "camera"}, &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: "畫面"},
		&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "camera://0", MIMEType: "image/png", Blob: []byte("內嵌")}},
		&mcp.ImageContent{Data: []byte("第一張"), MIMEType: "image/png"}, &mcp.ImageContent{Data: []byte("第二張"), MIMEType: "image/jpeg"},
	}})
	if !reflect.DeepEqual(result.Images, [][]byte{[]byte("內嵌"), []byte("第一張"), []byte("第二張")}) {
		t.Errorf("%d 張圖片", len(result.Images))
	}
}
