package harness

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func pngFile(t testing.TB, shade int) []byte {
	t.Helper()
	pixels := image.NewGray(image.Rect(0, 0, 60, 30))
	for index := range pixels.Pix {
		pixels.Pix[index] = uint8(index*shade + shade)
	}
	var output bytes.Buffer
	if err := png.Encode(&output, pixels); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

// imageRunner 加上圖片儲存，並讓 file_read 附上圖片。回傳圖片所在目錄。
func imageRunner(t testing.TB, server *promptCacheServer) (*Runner, domain.Session, string) {
	t.Helper()
	runner, session := promptCacheRunner(t, server)
	root := t.TempDir()
	directory := filepath.Join(root, "sessions", session.ID)
	if err := os.MkdirAll(directory, 0o750); err != nil {
		t.Fatal(err)
	}
	store, err := filestore.NewImageRepository(root)
	if err != nil {
		t.Fatal(err)
	}
	runner.Images, runner.ImageInput = store, true
	tools := runner.Tools.(*fakeTools)
	count := 100
	tools.execute = func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		count++
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "圖片檔", Images: [][]byte{pngFile(t, count)}}, nil
	}
	return runner, session, filepath.Join(directory, "images")
}

func attachmentInput(t testing.TB, session domain.Session, run int, files ...[]byte) Input {
	t.Helper()
	input := Input{RunID: fmt.Sprintf("run_%d", run), Session: session, UserInput: fmt.Sprintf("第 %d 個要求", run)}
	if len(files) > 0 {
		var attachments []domain.Attachment
		for index, data := range files {
			path := filepath.Join(t.TempDir(), fmt.Sprintf("附件 %d.png", index))
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			attachments = append(attachments, domain.Attachment{ID: fmt.Sprintf("attachment_%d", index), Path: path, MediaType: "image/png"})
		}
		input.Metadata = map[string]any{"attachments": attachments}
	}
	return input
}

func imageCount(body []byte) int { return strings.Count(string(body), "iVBORw0KGgo") }

// 圖片從第一個請求就要送出，之後每一步與每個 Run 都只能往後追加，否則提示快取會失效。
func TestImagesKeepPromptPrefixSmoke(t *testing.T) {
	for _, protocol := range []string{"chat", "claude", "responses"} {
		for _, mode := range []ToolCallMode{ToolCallModeNative, ToolCallModeInstruction} {
			t.Run(protocol+"/"+string(mode), func(t *testing.T) {
				server := newPromptCacheServer(t, protocol, func(request int) (string, string) {
					if request%3 == 0 || mode == ToolCallModeInstruction {
						return "", ""
					}
					return "file_read", fmt.Sprintf(`{"path":"%d.png"}`, request)
				})
				runner, session, _ := imageRunner(t, server)
				runner.ToolCallMode = mode
				attached := pngFile(t, 1)
				for run := 1; run <= 3; run++ {
					input := attachmentInput(t, session, run)
					if run == 1 {
						input = attachmentInput(t, session, run, attached, []byte("純文字附件"))
					}
					if _, err := runner.Run(t.Context(), input, nil); err != nil {
						t.Fatal(err)
					}
				}
				want := []int{1, 2, 3, 3, 4, 5, 5, 6, 7}
				if mode == ToolCallModeInstruction {
					want = []int{1, 1, 1}
				}
				var previous []string
				for index, body := range server.bodies {
					if got := imageCount(body); got != want[index] || !bytes.Contains(body, []byte(base64.StdEncoding.EncodeToString(attached))) {
						t.Errorf("第 %d 次請求帶有 %d 張圖片，應為 %d", index+1, got, want[index])
					}
					segments, _ := promptSegments(t, body)
					if index > 0 {
						assertExtends(t, fmt.Sprintf("第 %d 次請求", index+1), previous, segments)
					}
					previous = segments
				}
				if len(server.bodies) != len(want) {
					t.Errorf("共 %d 次請求，應為 %d", len(server.bodies), len(want))
				}
			})
		}
	}
}

// 不支援圖片的模型只多付出一次被拒收的請求；工作照常完成，之後的請求仍只往後追加。
func TestTextOnlyModelContinuesWithoutImagesSmoke(t *testing.T) {
	for _, protocol := range []string{"chat", "claude", "responses"} {
		t.Run(protocol, func(t *testing.T) {
			server := newPromptCacheServer(t, protocol, func(request int) (string, string) {
				if request%2 == 0 {
					return "file_read", fmt.Sprintf(`{"path":"%d.png"}`, request)
				}
				return "", ""
			})
			server.reject = func(body string) string {
				if imageCount([]byte(body)) > 0 {
					return "Model does not support images. Please use a model that does."
				}
				return ""
			}
			runner, session, _ := imageRunner(t, server)
			for run := 1; run <= 2; run++ {
				if _, err := runner.Run(t.Context(), attachmentInput(t, session, run, pngFile(t, run)), nil); err != nil {
					t.Fatal(err)
				}
			}
			if len(server.bodies) != 5 || imageCount(server.bodies[0]) != 1 {
				t.Fatalf("共 %d 次請求，應為 5 次且只有第一次帶圖片", len(server.bodies))
			}
			previous, _ := promptSegments(t, server.bodies[1])
			for index, body := range server.bodies[2:] {
				if imageCount(body) != 0 || !strings.Contains(string(body), domain.ImagesNotAccepted) {
					t.Errorf("第 %d 次請求仍帶圖片，或沒有說明圖片未附上", index+3)
				}
				segments, _ := promptSegments(t, body)
				assertExtends(t, fmt.Sprintf("第 %d 次請求", index+3), previous, segments)
				previous = segments
			}
		})
	}
}

// 圖片遺失時改以文字註明，不能讓整段對話從此無法繼續。
func TestMissingImagesDoNotBlockConversationSmoke(t *testing.T) {
	for _, protocol := range []string{"chat", "claude", "responses"} {
		t.Run(protocol, func(t *testing.T) {
			server := newPromptCacheServer(t, protocol, func(int) (string, string) { return "", "" })
			runner, session, directory := imageRunner(t, server)
			if _, err := runner.Run(t.Context(), attachmentInput(t, session, 1, pngFile(t, 1), pngFile(t, 2)), nil); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(directory); err != nil {
				t.Fatal(err)
			}
			for run := 2; run <= 3; run++ {
				if _, err := runner.Run(t.Context(), attachmentInput(t, session, run), nil); err != nil {
					t.Fatal(err)
				}
			}
			complete := 0
			for _, body := range server.bodies[1:] {
				if imageCount(body) == 0 && strings.Contains(string(body), domain.ImagesUnreadable) {
					complete++
				}
			}
			if complete != 2 {
				t.Errorf("有 %d 個請求以文字註明，應為 2", complete)
			}
		})
	}
}

func TestImageInputCanBeDisabled(t *testing.T) {
	server := newPromptCacheServer(t, "chat", func(request int) (string, string) {
		if request == 1 {
			return "file_read", `{"path":"a.png"}`
		}
		return "", ""
	})
	runner, session, directory := imageRunner(t, server)
	runner.SetImageInput(false)
	if _, err := runner.Run(t.Context(), attachmentInput(t, session, 1, pngFile(t, 1)), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Errorf("關閉時不應保存圖片：%v", err)
	}
	last := string(server.bodies[len(server.bodies)-1])
	if imageCount([]byte(last)) != 0 || !strings.Contains(last, "目前的設定不把圖片送給模型") {
		t.Error("關閉時仍送出圖片，或沒有說明原因")
	}
	// 開啟時保存的圖片，在關閉後也不能送出。
	runner.SetImageInput(true)
	if _, err := runner.Run(t.Context(), attachmentInput(t, session, 2, pngFile(t, 2)), nil); err != nil {
		t.Fatal(err)
	}
	runner.SetImageInput(false)
	if _, err := runner.Run(t.Context(), attachmentInput(t, session, 3), nil); err != nil {
		t.Fatal(err)
	}
	count := len(server.bodies)
	if imageCount(server.bodies[count-2]) != 1 || imageCount(server.bodies[count-1]) != 0 {
		t.Error("切換設定後，歷史中的圖片沒有跟著改變")
	}
}

// 附件位於工具可以寫入的目錄，可能在上傳後被換成其他檔案。
func TestReadImageFileRejectsUnexpectedFiles(t *testing.T) {
	directory := t.TempDir()
	outside := filepath.Join(t.TempDir(), "private.png")
	real := filepath.Join(directory, "real.png")
	for _, path := range []string{outside, real} {
		if err := os.WriteFile(path, pngFile(t, 1), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	text := filepath.Join(directory, "text.png")
	link := filepath.Join(directory, "link.png")
	large := filepath.Join(directory, "large.png")
	if err := os.WriteFile(text, []byte("不是圖片"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(large, pngFile(t, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(large, maxImageFileBytes+1); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Skip("此平台無法建立連結")
	}
	for path, want := range map[string]bool{real: true, text: false, link: false, large: false, directory: false, filepath.Join(directory, "missing.png"): false} {
		if got := readAttachedFile(path, true, false) != nil; got != want {
			t.Errorf("%s：是否讀取 = %v，應為 %v", filepath.Base(path), got, want)
		}
	}
}

func TestKeepResultImagesLimitsAndExplains(t *testing.T) {
	server := newPromptCacheServer(t, "chat", func(int) (string, string) { return "", "" })
	runner, session, _ := imageRunner(t, server)
	result := domain.ToolExecution{Content: "結果", Images: [][]byte{[]byte("壞掉的圖片")}}
	for index := range maxResultImages + 1 {
		result.Images = append(result.Images, pngFile(t, index+1))
	}
	images := runner.keepResultImages(withImageInput(t.Context(), true), session.ID, &result)
	if len(images) != maxResultImages-1 || result.Images != nil {
		t.Errorf("保存 %d 張，原始內容是否已釋放 = %v", len(images), result.Images == nil)
	}
	for _, want := range []string{"第 1 張圖片無法附上", "已附上圖片，60×30", fmt.Sprintf("另有 2 張圖片沒有附上：一次最多 %d 張", maxResultImages)} {
		if !strings.Contains(result.Content, want) {
			t.Errorf("結果文字缺少 %q：%s", want, result.Content)
		}
	}
}

// 超過上限時一次省略一批；同一批期間，已送出的內容不能改變。
func TestVisibleImagesDropsOldestInBatches(t *testing.T) {
	manager := &ContextManager{}
	ctx := withImageInput(t.Context(), true)
	var messages []sequencedMessage
	var previous []string
	changes := 0
	for index := range 60 {
		messages = append(messages, sequenced(domain.Message{
			ID: fmt.Sprint(index), Role: "user", Content: fmt.Sprint("訊息 ", index),
			Images: []domain.ImageRef{{ID: fmt.Sprint("image_", index), Width: 10, Height: 10, Size: 100}},
		})...)
		visible := manager.visibleImages(ctx, testSession(), messages, 1_000)
		count, current := 0, make([]string, len(visible))
		for position, item := range visible {
			count += len(item.Message.Images)
			current[position] = fmt.Sprint(item.Message.Content, len(item.Message.Images))
		}
		if count > maxRequestImages || count < min(index+1, maxRequestImages-imageDropStep+1) || len(visible[index].Message.Images) != 1 {
			t.Fatalf("%d 張圖片時送出 %d 張", index+1, count)
		}
		if !slices.Equal(previous, current[:len(previous)]) {
			changes++
		}
		previous = current
		for _, item := range messages {
			if len(item.Message.Images) != 1 {
				t.Fatal("保留的歷史被改寫")
			}
		}
	}
	if changes != 4 {
		t.Errorf("60 張圖片期間，已送出的內容改變 %d 次，應為 4", changes)
	}
	// 單張很大的圖片也一定保留最新一則。
	huge := sequenced(domain.Message{ID: "a", Images: []domain.ImageRef{{ID: "a", Size: maxRequestImageBytes}}}, domain.Message{ID: "b", Images: []domain.ImageRef{{ID: "b", Size: maxRequestImageBytes}}})
	if visible := manager.visibleImages(ctx, testSession(), huge, 1_000); len(visible[0].Message.Images) != 0 || len(visible[1].Message.Images) != 1 {
		t.Error("總量超過上限時，應只保留最新的圖片")
	}
	manager.Capabilities = &fakeCapabilities{capabilities: domain.ModelCapabilities{RejectsImages: true}}
	if visible := manager.visibleImages(ctx, testSession(), huge, 1_000); len(visible[1].Message.Images) != 0 || !strings.Contains(visible[1].Message.Content, domain.ImagesNotAccepted) {
		t.Error("模型不接受圖片時應全部改為文字")
	}
}

// 最新的訊息不能壓縮；放不進小視窗的圖片要改成文字，不能讓原本可以完成的工作失敗。
func TestImagesLargerThanWindowAreOmitted(t *testing.T) {
	manager := &ContextManager{}
	messages := sequenced(
		domain.Message{ID: "large", Images: []domain.ImageRef{{ID: "a", Width: 1960, Height: 1400}}},
		domain.Message{ID: "small", Images: []domain.ImageRef{{ID: "b", Width: 280, Height: 280}}},
	)
	visible := manager.visibleImages(withImageInput(t.Context(), true), testSession(), messages, 2_000)
	if len(visible[0].Message.Images) != 0 || !strings.Contains(visible[0].Message.Content, domain.ImagesTooLarge) || len(visible[1].Message.Images) != 1 {
		t.Errorf("%+v", visible)
	}
	if visible := manager.visibleImages(withImageInput(t.Context(), true), testSession(), messages, 5_000); len(visible[0].Message.Images) != 1 {
		t.Error("放得下的圖片不應省略")
	}
}

// 指令模式把工具結果改寫成使用者訊息，圖片不能在改寫時遺失。
func TestInstructionMessagesKeepResultImages(t *testing.T) {
	result := toolResult("result", "call", "圖片檔")
	result.Images = []domain.ImageRef{{ID: "image_a"}}
	messages := instructionMessages([]domain.Message{assistantWithCalls("assistant", domain.ToolCall{ID: "call", Name: "file_read"}), result})
	if last := messages[len(messages)-1]; last.Role != "user" || len(last.Images) != 1 {
		t.Errorf("%+v", last)
	}
}
