package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/phpdave11/gofpdf"
)

func pdfFile(t testing.TB, pages, shade int) []byte {
	t.Helper()
	document := gofpdf.New("P", "mm", "A4", "")
	for page := range pages {
		document.AddPage()
		document.Rect(float64(10+shade), float64(10+page%200), 50, 50, "F")
	}
	var output bytes.Buffer
	if err := document.Output(&output); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

// 每個請求各帶了幾份 PDF；%PDF- 的 base64 開頭固定。
func pdfCount(body []byte) int { return strings.Count(string(body), "JVBERi") }

// PDF 從第一個請求就要送出，之後每一步與每個 Run 都只能往後追加；沒有開啟時完全不送。
func TestPDFsKeepPromptPrefixSmoke(t *testing.T) {
	for _, protocol := range []string{"chat", "claude", "responses"} {
		for _, enabled := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/%v", protocol, enabled), func(t *testing.T) {
				server := newPromptCacheServer(t, protocol, func(request int) (string, string) {
					if request%2 == 0 {
						return "", ""
					}
					return "file_read", fmt.Sprintf(`{"path":"%d.pdf"}`, request)
				})
				runner, session, _ := imageRunner(t, server)
				runner.PDFInput = enabled
				attached, scans := pdfFile(t, 2, 1), 0
				runner.Tools.(*fakeTools).execute = func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
					return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "沒有文字層", DocumentName: "掃描.pdf",
						Document: func(int64) ([]byte, string, error) {
							scans++
							return pdfFile(t, 1, 1+scans), "原檔:1-1", nil // 重新組合的內容每次不同。
						}}, nil
				}
				for run := 1; run <= 3; run++ {
					input := attachmentInput(t, session, run)
					if run == 1 {
						input = attachmentInput(t, session, run, attached, pngFile(t, 1))
					}
					if _, err := runner.Run(t.Context(), input, nil); err != nil {
						t.Fatal(err)
					}
				}
				var previous []string
				for index, body := range server.bodies {
					want := 0
					if enabled {
						want = min(index+1, 2) // 附件加上掃描頁；相同的掃描頁只附一次。
					}
					if got := pdfCount(body); got != want || imageCount(body) != 1 {
						t.Errorf("第 %d 次請求帶有 %d 份 PDF、%d 張圖片，應為 %d 份與 1 張", index+1, got, imageCount(body), want)
					}
					if enabled && !bytes.Contains(body, []byte(base64.StdEncoding.EncodeToString(attached))) {
						t.Errorf("第 %d 次請求的 PDF 與原檔不同", index+1)
					}
					segments, _ := promptSegments(t, body)
					if index > 0 {
						assertExtends(t, fmt.Sprintf("第 %d 次請求", index+1), previous, segments)
					}
					previous = segments
				}
				last := string(server.bodies[len(server.bodies)-1])
				if len(server.bodies) != 6 || strings.Contains(last, "已附上 掃描.pdf，共 1 頁") != enabled || strings.Contains(last, "相同的 PDF 已附在前面的訊息") != enabled {
					t.Errorf("共 %d 次請求；結果說明不正確", len(server.bodies))
				}
			})
		}
	}
}

// 接受圖片但不接受 PDF 的模型，只多付出一次被拒收的請求，圖片照常送出。
func TestModelWithoutPDFSupportContinuesSmoke(t *testing.T) {
	for _, protocol := range []string{"chat", "claude", "responses"} {
		t.Run(protocol, func(t *testing.T) {
			server := newPromptCacheServer(t, protocol, func(int) (string, string) { return "", "" })
			server.reject = func(body string) string {
				if pdfCount([]byte(body)) > 0 {
					return "messages[1].content[0]: unsupported content part type: file"
				}
				return ""
			}
			runner, session, _ := imageRunner(t, server)
			runner.PDFInput = true
			for run := 1; run <= 2; run++ {
				if _, err := runner.Run(t.Context(), attachmentInput(t, session, run, pdfFile(t, 1, run), pngFile(t, run)), nil); err != nil {
					t.Fatal(err)
				}
			}
			if len(server.bodies) != 3 || pdfCount(server.bodies[0]) != 1 {
				t.Fatalf("共 %d 次請求，應為 3 次且只有第一次帶 PDF", len(server.bodies))
			}
			previous, _ := promptSegments(t, server.bodies[1])
			for index, body := range server.bodies[1:] {
				if pdfCount(body) != 0 || imageCount(body) != index+1 || !strings.Contains(string(body), domain.PDFsNotAccepted) || strings.Contains(string(body), domain.ImagesNotAccepted) {
					t.Errorf("第 %d 次請求：%d 份 PDF、%d 張圖片", index+2, pdfCount(body), imageCount(body))
				}
			}
			segments, _ := promptSegments(t, server.bodies[2])
			assertExtends(t, "第 3 次請求", previous, segments)
		})
	}
}

func TestReadAttachedFileFollowsEachSetting(t *testing.T) {
	directory := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	picture, document := write("a.pdf", pngFile(t, 1)), write("b.png", pdfFile(t, 1, 1))
	large := write("c.pdf", pdfFile(t, 1, 1))
	if err := os.Truncate(large, maxRequestPDFBytes+1); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path         string
		images, pdfs bool
		want         bool
	}{{picture, true, false, true}, {picture, false, true, false}, {document, true, false, false}, {document, false, true, true}, {large, true, true, false}} {
		if got := readAttachedFile(test.path, test.images, test.pdfs) != nil; got != test.want {
			t.Errorf("%s（圖片 %v、PDF %v）：是否讀取 = %v", filepath.Base(test.path), test.images, test.pdfs, got)
		}
	}
}

// 同一則訊息的附件合計超過上限時，放得下的先送，其餘留給工具讀取。
func TestAttachedPDFsStayWithinRequestLimits(t *testing.T) {
	server := newPromptCacheServer(t, "claude", func(int) (string, string) { return "", "" })
	runner, session, _ := imageRunner(t, server)
	input := attachmentInput(t, session, 1, pdfFile(t, 60, 1), pdfFile(t, 50, 2), []byte("%PDF-1.7 壞掉的檔案"), pdfFile(t, 40, 3))
	images := runner.attachedImages(withPDFInput(t.Context(), true), input, logging.Discard())
	if len(images) != 2 || images[0].Pages != 60 || images[1].Pages != 40 {
		t.Errorf("應送出 60 頁與 40 頁兩份：%+v", images)
	}
}

func TestResultPDFOverTheLimitIsExplained(t *testing.T) {
	server := newPromptCacheServer(t, "chat", func(int) (string, string) { return "", "" })
	runner, session, _ := imageRunner(t, server)
	data := pdfFile(t, maxRequestPDFPages+1, 1)
	result := domain.ToolExecution{Content: "結果", Document: func(int64) ([]byte, string, error) { return data, "", nil }}
	if images := runner.keepResultImages(withPDFInput(t.Context(), true), session.ID, &result); len(images) != 0 || !strings.Contains(result.Content, "這些頁面無法附上") {
		t.Errorf("附上 %d 份：%s", len(images), result.Content)
	}
}

// PDF 與圖片共用一次請求的總量，兩者各自沒有超過時仍可能一起超過。
func TestPDFsCountTowardTheRequestSize(t *testing.T) {
	picture := func(id string) domain.ImageRef {
		return domain.ImageRef{ID: id, MediaType: "image/png", Width: 28, Height: 28, Size: maxRequestImageBytes / 3}
	}
	visible := (&ContextManager{}).visibleImages(withPDFInput(withImageInput(t.Context(), true), true), testSession(), sequenced(
		domain.Message{ID: "1", Role: "user", Images: []domain.ImageRef{picture("a")}},
		domain.Message{ID: "2", Role: "user", Images: []domain.ImageRef{pdfRef("p", 1, maxRequestPDFBytes)}},
		domain.Message{ID: "3", Role: "user", Images: []domain.ImageRef{picture("b")}},
	), 1_000_000)
	if len(visible[0].Message.Images) != 0 || len(visible[1].Message.Images) != 1 || len(visible[2].Message.Images) != 1 {
		t.Errorf("應只省略最早的圖片：%d %d %d", len(visible[0].Message.Images), len(visible[1].Message.Images), len(visible[2].Message.Images))
	}
}

func pdfRef(id string, pages int, size int64) domain.ImageRef {
	return domain.ImageRef{ID: id, MediaType: domain.PDFMediaType, Pages: pages, Size: size, Name: id + ".pdf"}
}

func TestVisiblePDFsKeepTheNewestWithinLimits(t *testing.T) {
	manager := &ContextManager{}
	ctx := withPDFInput(withImageInput(t.Context(), true), true)
	picture := domain.ImageRef{ID: "picture", MediaType: "image/png", Width: 28, Height: 28, Size: 10}
	sent := func(ctx context.Context, limit int, messages ...domain.Message) string {
		t.Helper()
		var names []string
		for _, item := range manager.visibleImages(ctx, testSession(), sequenced(messages...), limit) {
			for _, image := range item.Message.Images {
				names = append(names, item.Message.ID+":"+image.ID)
			}
		}
		return strings.Join(names, " ")
	}
	message := func(id string, images ...domain.ImageRef) domain.Message {
		return domain.Message{ID: id, Role: "user", Content: id, Images: images}
	}
	a, b, c := pdfRef("a", 60, 100), pdfRef("b", 60, 100), pdfRef("c", 10, 100)
	part := func(id, source string) domain.ImageRef {
		reference := pdfRef(id, 2, 100)
		reference.Source = source
		return reference
	}
	big := pdfRef("big", 1, maxRequestPDFBytes)
	for _, test := range []struct {
		name     string
		messages []domain.Message
		want     string
	}{
		{"超過頁數時省略較早的，圖片保留", []domain.Message{message("1", a, picture), message("2", b)}, "1:picture 2:b"},
		{"放得下時全部保留", []domain.Message{message("1", a), message("2", c), message("3", picture)}, "1:a 2:c 3:picture"},
		{"相同的檔案只附在最早的一則", []domain.Message{message("1", a), message("2", a), message("3", a, c)}, "1:a 3:c"},
		{"被擠掉後重新讀取的檔案要看得到", []domain.Message{message("1", a), message("2", b), message("3", a)}, "3:a"},
		{"重新組合的相同頁面只附一次", []domain.Message{message("1", part("x", "s:3-4")), message("2", part("y", "s:3-4")), message("3", part("z", "s:5-5"))}, "1:x 3:z"},
		{"總量上限", []domain.Message{message("1", c), message("2", big)}, "2:big"},
	} {
		if got := sent(ctx, 1_000_000, test.messages...); got != test.want {
			t.Errorf("%s：%q，應為 %q", test.name, got, test.want)
		}
	}
	both := message("1", c, picture)
	if got := sent(ctx, 1_000, both); got != "1:picture" {
		t.Errorf("放不進 Context 時應先省略 PDF：%q", got)
	}
	if got := sent(withImageInput(t.Context(), true), 1_000_000, both); got != "1:picture" {
		t.Errorf("只開啟圖片時：%q", got)
	}
	if got := sent(withPDFInput(t.Context(), true), 1_000_000, both); got != "1:c" {
		t.Errorf("只開啟 PDF 時：%q", got)
	}
	manager.Capabilities = &fakeCapabilities{capabilities: domain.ModelCapabilities{RejectsPDFs: true}}
	if got := sent(ctx, 1_000_000, both); got != "1:picture" {
		t.Errorf("模型不接受 PDF 時：%q", got)
	}
}

func TestPDFName(t *testing.T) {
	for name, want := range map[string]string{
		"報告.pdf": "報告.pdf", "A.PDF": "A.PDF", `C:\資料\b.pdf`: "b.pdf", "../c": "c.pdf", "": "document.pdf", "/": "document.pdf",
		strings.Repeat("長", 300) + ".pdf": strings.Repeat("長", 100) + ".pdf",
	} {
		if got := pdfName(name); got != want {
			t.Errorf("%q → %q，應為 %q", name, got, want)
		}
	}
}
