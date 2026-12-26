package openaicompat

import (
	"AgenticService/src/domain"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

func syntheticImage(size int) (domain.ImageRef, []byte) {
	data := make([]byte, size)
	_, _ = rand.NewChaCha8([32]byte{byte(size), byte(size >> 8), byte(size >> 16)}).Read(data)
	return domain.ImageRef{ID: fmt.Sprintf("image_%d", size), MediaType: "image/png", Width: 28, Height: 28, Size: int64(size)}, data
}

// 送出的位元組要等於先把圖片放進本文再整份編碼的結果；長度必須事先算對，否則請求會中斷。
func TestEmbeddedImagesMatchWholeEncoding(t *testing.T) {
	var images []domain.ImageRef
	contents := map[string][]byte{}
	for _, size := range []int{1, 2, 3, imageChunk - 1, imageChunk, imageChunk + 1, 3*imageChunk + 2} {
		image, data := syntheticImage(size)
		images, contents[image.ID] = append(images, image), data
	}
	unknown := "使用者自己輸入 nr-image:image_1 與 nr-image:image_999 和 nr-image:"
	request := domain.ModelRequest{
		History: []domain.Message{
			{Role: "user", Content: unknown, Images: images[:4]},
			{Role: "assistant", ToolCalls: []domain.ToolCall{{ID: "a", Name: "file_read"}, {ID: "b", Name: "file_read"}}},
			{Role: "tool", ToolCallID: "a", Content: "第一個結果", Images: images[4:6]},
			{Role: "tool", ToolCallID: "b", Content: "第二個結果", Images: images[6:]},
		},
		OpenImage: func(_ context.Context, image domain.ImageRef) (io.ReadCloser, error) {
			return io.NopCloser(iotest.HalfReader(bytes.NewReader(contents[image.ID]))), nil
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
	claudeBody.fast, claudeBody.thread = true, &claudeThreadUse{}
	defer func() {
		if !claudeBody.fast || claudeBody.thread == nil {
			t.Error("放入圖片後遺失請求的設定")
		}
	}()
	for name, body := range map[string]*requestBody{"chat": chatBody, "responses": codexBody, "claude": claudeBody} {
		plain, err := bodyBytes(body, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := string(plain)
		for _, image := range images {
			want = strings.ReplaceAll(want, imageMarker+image.ID+`"`, base64.StdEncoding.EncodeToString(contents[image.ID])+`"`)
		}
		body.embedImages(t.Context(), request)
		for range 2 { // 重試會從頭再讀一次。
			if got, err := bodyBytes(body, nil, nil); err != nil || string(got) != want {
				t.Errorf("%s：%d bytes，應為 %d（%v）", name, len(got), len(want), err)
			}
		}
		if got, err := io.ReadAll(iotest.OneByteReader(body.reader())); err != nil || string(got) != want {
			t.Errorf("%s 逐 byte 讀取的內容不同：%v", name, err)
		}
		if len(body.images) != len(images) || !strings.Contains(want, "nr-image:image_1 ") || !strings.Contains(want, "nr-image:image_999") {
			t.Errorf("%s 替換了 %d 張圖片，或改動了使用者文字", name, len(body.images))
		}
	}
	// 工具結果必須相連；圖片放在整批結果之後。
	roles := ""
	for _, message := range chat.Messages {
		roles += message.Role + " "
	}
	if roles != "user assistant tool tool user " {
		t.Errorf("訊息順序為 %s", roles)
	}
}

func TestRejectImagesRecognizesProviderMessages(t *testing.T) {
	image, _ := syntheticImage(9)
	history := []domain.Message{{Role: "user", Images: []domain.ImageRef{image}}}
	for _, test := range []struct {
		name          string
		status        int
		message       string
		retry, forget bool
	}{
		{"不支援", 400, "Model does not support images. Please use a model that does.", true, true},
		{"投影檔", 500, "image input is not supported - hint: if this is unexpected, you may need to provide the mmproj", true, true},
		{"未知類型", 400, "messages[6]: unknown variant `image_url`, expected `text`", true, true},
		{"只接受字串", 422, "Input should be a valid string", true, true},
		{"找不到端點", 404, "No endpoints found that support image input", true, true},
		{"個別圖片", 400, "messages.0.content.0.image.source.base64: Could not process image", true, false},
		{"請求過大", 413, "Request exceeds the maximum size", true, false},
		{"模型名稱含 vision", 404, "model my-vision-model not found", false, false},
		{"其他錯誤", 400, "max_tokens is too large", false, false},
		{"驗證失敗", 401, "image access denied", false, false},
		{"流量限制", 429, "Too many images", false, false},
	} {
		model, err := New(Config{BaseURL: "http://127.0.0.1", Model: "my-vision-model"})
		if err != nil {
			t.Fatal(err)
		}
		rejection := &ProviderError{StatusCode: test.status, Message: test.message}
		if got := model.rejectImages(rejection, "my-vision-model", history) != ""; got != test.retry {
			t.Errorf("%s：是否重送 = %v", test.name, got)
		}
		if got := model.Capabilities("").RejectsImages; got != test.forget {
			t.Errorf("%s：是否視為不支援圖片 = %v", test.name, got)
		}
		request := domain.ModelRequest{History: history, OpenImage: func(context.Context, domain.ImageRef) (io.ReadCloser, error) { return nil, nil }}
		if omitted := len(model.omitImages(request, "my-vision-model", nil)[0].Images) == 0; omitted != test.retry {
			t.Errorf("%s：之後是否省略圖片 = %v", test.name, omitted)
		}
		if model.rejectImages(rejection, "my-vision-model", []domain.Message{{Role: "user"}}) != "" {
			t.Errorf("%s：沒有圖片時不應重送", test.name)
		}
	}
}

// 送到一半才發現圖片損壞時，不能讓上游收到完整的請求，也不能等待重試間隔。HTTP/1 與 HTTP/2 都要成立。
func TestUnreadableImageIsReplacedWhileSending(t *testing.T) {
	good, goodData := syntheticImage(5 * imageChunk)
	bad, badData := syntheticImage(4 * imageChunk)
	damaged := errors.New("內容已變更")
	for _, http2 := range []bool{false, true} {
		for _, protocol := range []string{"chat", "claude", "responses", "chat PDF", "claude PDF", "responses PDF"} {
			t.Run(fmt.Sprintf("%s/http2=%v", protocol, http2), func(t *testing.T) {
				bad, note := bad, domain.ImagesUnreadable
				protocol, asPDF := strings.CutSuffix(protocol, " PDF")
				if asPDF {
					bad.MediaType, bad.Pages, bad.Name, note = domain.PDFMediaType, 3, "報告.pdf", domain.PDFsUnreadable
				}
				var complete []string
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						return
					}
					if (r.ProtoMajor == 2) != http2 {
						t.Errorf("使用了 %s", r.Proto)
					}
					complete = append(complete, string(body))
					if protocol == "responses" {
						w.Header().Set("Content-Type", "text/event-stream")
						io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"OK\"}]}]}}\n\n")
						return
					}
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`)
				}))
				server.EnableHTTP2 = http2
				server.StartTLS()
				defer server.Close()
				model, err := New(Config{UseClaude: protocol == "claude", UseResponses: protocol == "responses", APIKey: "x", BaseURL: server.URL + "/v1", Model: "synthetic", DisableStreaming: protocol != "responses", MaxAttempts: 1})
				if err != nil {
					t.Fatal(err)
				}
				model.client = server.Client()
				request := domain.ModelRequest{
					History: []domain.Message{{Role: "user", Content: "第一則", Images: []domain.ImageRef{good}}, {Role: "assistant", Content: "好"}, {Role: "user", Content: "第二則", Images: []domain.ImageRef{bad}}},
					OpenImage: func(_ context.Context, image domain.ImageRef) (io.ReadCloser, error) {
						if image.ID == good.ID {
							return io.NopCloser(bytes.NewReader(goodData)), nil
						}
						return io.NopCloser(io.MultiReader(bytes.NewReader(badData[:3*imageChunk]), iotest.ErrReader(damaged))), nil
					},
				}
				response, err := model.Stream(t.Context(), request, nil)
				if err != nil || response.Content != "OK" {
					t.Fatalf("%q，%v", response.Content, err)
				}
				if len(complete) != 1 || !strings.Contains(complete[0], base64.StdEncoding.EncodeToString(goodData)) ||
					strings.Contains(complete[0], base64.StdEncoding.EncodeToString(badData[:300])) || !strings.Contains(complete[0], note) {
					t.Errorf("上游收到 %d 個完整請求，或內容不正確", len(complete))
				}
			})
		}
	}
}

// 取消請求時，傳輸層可能同時讀取與關閉本文。
func TestBodyReaderClosesOpenImage(t *testing.T) {
	image, data := syntheticImage(2 * imageChunk)
	closed := 0
	body := &requestBody{images: []bodyImage{{id: image.ID, open: func() (io.ReadCloser, error) {
		return struct {
			io.Reader
			io.Closer
		}{bytes.NewReader(data), closerFunc(func() error { closed++; return nil })}, nil
	}}}}
	reader := body.reader()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, iotest.OneByteReader(reader))
	}()
	_ = reader.Close()
	<-done
	if count, err := reader.Read(make([]byte, 9)); count != 0 || err == nil || closed > 1 {
		t.Errorf("關閉後讀到 %d bytes（%v），檔案關閉 %d 次", count, err, closed)
	}
	reader = body.reader()
	_, _ = reader.Read(make([]byte, 9))
	_ = reader.Close()
	if closed == 0 {
		t.Error("沒有關閉讀到一半的檔案")
	}
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }
