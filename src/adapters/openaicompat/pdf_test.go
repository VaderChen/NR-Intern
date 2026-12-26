package openaicompat

import (
	"AgenticService/src/domain"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func syntheticPDF(size int) (domain.ImageRef, []byte) {
	reference, data := syntheticImage(size)
	reference.ID, reference.MediaType, reference.Width, reference.Height = "image_pdf", domain.PDFMediaType, 0, 0
	reference.Pages, reference.Name = 2, "季報 \"Q3\".pdf"
	return reference, data
}

// 三種協定的區塊格式不同；檔名有引號時也要維持有效的 JSON。
func TestPDFContentFormats(t *testing.T) {
	document, data := syntheticPDF(3*imageChunk + 1)
	picture, pictureData := syntheticImage(7)
	request := domain.ModelRequest{
		History: []domain.Message{
			{Role: "user", Content: "請看附件", Images: []domain.ImageRef{document, picture}},
			{Role: "assistant", ToolCalls: []domain.ToolCall{{ID: "a", Name: "document_read"}}},
			{Role: "tool", ToolCallID: "a", Content: "結果", Images: []domain.ImageRef{document}},
		},
		OpenImage: func(_ context.Context, image domain.ImageRef) (io.ReadCloser, error) {
			if image.PDF() {
				return io.NopCloser(bytes.NewReader(data)), nil
			}
			return io.NopCloser(bytes.NewReader(pictureData)), nil
		},
	}
	model := &Model{instructionRole: "system"}
	chat := chatRequest{Messages: model.messages(request, nil)}
	codex := codexRequest{Input: codexInput(request, nil)}
	chatBody, _, err := chat.encode(encodedItems[chatMessage]{})
	if err != nil {
		t.Fatal(err)
	}
	codexBody, _, err := codex.encode(encodedItems[codexInputItem]{})
	if err != nil {
		t.Fatal(err)
	}
	claudeBody, _, _, err := model.encodeClaudeRequest(request, model.messages(request, nil), "synthetic", true, encodedItems[claudeMessage]{})
	if err != nil {
		t.Fatal(err)
	}
	if shape := DescribeCodexInput(codex.Input); !strings.HasPrefix(shape, "0:message/user/img:2 ") {
		t.Errorf("請求結構摘要沒有計入 PDF：%s", shape)
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	url := "data:application/pdf;base64," + encoded
	for name, test := range map[string]struct {
		body *requestBody
		want map[string]any
	}{
		"chat":      {chatBody, map[string]any{"type": "file", "file": map[string]any{"filename": document.Name, "file_data": url}}},
		"responses": {codexBody, map[string]any{"type": "input_file", "filename": document.Name, "file_data": url}},
		"claude":    {claudeBody, map[string]any{"type": "document", "title": document.Name, "source": map[string]any{"type": "base64", "media_type": "application/pdf", "data": encoded}}},
	} {
		test.body.embedImages(t.Context(), request)
		body, err := bodyBytes(test.body, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		var decoded any
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatalf("%s：%v", name, err)
		}
		want, _ := json.Marshal(test.want)
		found := 0
		var walk func(any)
		walk = func(value any) {
			switch value := value.(type) {
			case map[string]any:
				delete(value, "cache_control")
				if got, _ := json.Marshal(value); bytes.Equal(got, want) {
					found++
				}
				for _, item := range value {
					walk(item)
				}
			case []any:
				for _, item := range value {
					walk(item)
				}
			}
		}
		walk(decoded)
		if found != 2 || !strings.Contains(string(body), base64.StdEncoding.EncodeToString(pictureData)) {
			t.Errorf("%s：找到 %d 個 PDF 區塊，應為 2", name, found)
		}
		if name != "claude" && !strings.Contains(string(body), toolPDFsText) {
			t.Errorf("%s：工具結果附帶 PDF 時的說明不正確", name)
		}
	}
}

// 拒收時一次只移除一種內容；接受圖片的模型不能因為 PDF 而失去圖片。
func TestRejectPDFsKeepsImages(t *testing.T) {
	document, _ := syntheticPDF(9)
	picture, _ := syntheticImage(9)
	const none, pdfs, images = "", pdfsRejectedProgress, imagesRejectedProgress
	for _, test := range []struct {
		name          string
		status        int
		message       string
		only          bool // 只送出 PDF。
		want          string
		noPDFs, noPic bool
	}{
		{"未知類型", 400, "Invalid value: 'file'. Supported values are: 'text' and 'image_url'.", false, pdfs, true, false},
		{"不支援 PDF", 400, "this model does not support PDF input", false, pdfs, true, false},
		{"頁數過多", 400, "messages.0.content.0.pdf: A maximum of 100 PDF pages may be provided.", false, pdfs, false, false},
		{"檔案有密碼", 400, "The PDF specified is password protected.", false, pdfs, false, false},
		{"請求過大", 413, "Request exceeds the maximum size", false, pdfs, false, false},
		{"過大的說明提到不支援", 413, "PDF of this size is not supported", false, pdfs, false, false},
		{"只提到圖片", 400, "Model does not support images.", false, images, false, true},
		{"只提到圖片但只有 PDF", 400, "Model does not support images.", true, pdfs, true, false},
		{"其他錯誤", 400, "max_tokens is too large", false, none, false, false},
		{"模型名稱含 pdf", 404, "model my-pdf-model not found", false, none, false, false},
		{"驗證失敗", 401, "pdf access denied", false, none, false, false},
	} {
		model, err := New(Config{BaseURL: "http://127.0.0.1", Model: "my-pdf-model"})
		if err != nil {
			t.Fatal(err)
		}
		history := []domain.Message{{Role: "user", Images: []domain.ImageRef{document, picture}}}
		if test.only {
			history[0].Images = history[0].Images[:1]
		}
		rejection := &ProviderError{StatusCode: test.status, Message: test.message}
		if got := model.rejectImages(rejection, "my-pdf-model", history); got != test.want {
			t.Errorf("%s：%q，應為 %q", test.name, got, test.want)
		}
		if got := model.Capabilities(""); got.RejectsPDFs != test.noPDFs || got.RejectsImages != test.noPic {
			t.Errorf("%s：不接受 PDF = %v、不接受圖片 = %v", test.name, got.RejectsPDFs, got.RejectsImages)
		}
		request := domain.ModelRequest{History: history, OpenImage: func(context.Context, domain.ImageRef) (io.ReadCloser, error) { return nil, nil }}
		left := model.omitImages(request, "my-pdf-model", nil)[0]
		keptPDF, keptImage := false, false
		for _, item := range left.Images {
			keptPDF, keptImage = keptPDF || item.PDF(), keptImage || !item.PDF()
		}
		if keptPDF != (test.want != pdfs) || keptImage != (test.want != images && !test.only) {
			t.Errorf("%s：保留 PDF = %v、圖片 = %v", test.name, keptPDF, keptImage)
		}
		if len(history[0].Images) == 0 || !history[0].Images[0].PDF() {
			t.Fatalf("%s：改動了原本的歷史", test.name)
		}
	}
	model, _ := New(Config{BaseURL: "http://127.0.0.1", Model: "m"})
	history := []domain.Message{{Role: "user", Images: []domain.ImageRef{document, picture}}}
	large := &ProviderError{StatusCode: 413}
	if first, left := model.rejectImages(large, "m", history), model.omitImages(domain.ModelRequest{History: history, OpenImage: func(context.Context, domain.ImageRef) (io.ReadCloser, error) { return nil, nil }}, "m", nil); first != pdfs || model.rejectImages(large, "m", left) != images {
		t.Error("移除 PDF 後仍然過大時，才移除圖片")
	}
	if model.rejectImages(errors.New("連線中斷"), "m", history) != "" {
		t.Error("連線錯誤不是拒收")
	}
}
