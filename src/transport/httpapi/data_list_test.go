package httpapi

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"AgenticService/src/application"
	"AgenticService/src/domain"
)

func TestWriteDataListMatchesWriteData(t *testing.T) {
	for name, values := range map[string][]domain.Message{
		"nil": nil, "空清單": {}, "一筆": {{ID: "1", Content: "<b>&\u2028\"引號\"\n"}},
		"多筆": {{ID: "1", Role: "user"}, {ID: "2", Metadata: map[string]any{"b": 1, "a": []any{"x"}}}, {}},
	} {
		want, got := httptest.NewRecorder(), httptest.NewRecorder()
		writeData(want, http.StatusOK, values)
		writeDataList(got, http.StatusOK, values)
		if got.Code != want.Code || got.Body.String() != want.Body.String() || got.Header().Get("Content-Type") != want.Header().Get("Content-Type") {
			t.Errorf("%s：\n got %s\nwant %s", name, got.Body, want.Body)
		}
	}
}

func eachOf[T any](values []T) func(func(T) error) error {
	return func(visit func(T) error) error {
		for _, value := range values {
			if err := visit(value); err != nil {
				return err
			}
		}
		return nil
	}
}

// 逐筆編碼的匯出必須與一次編碼逐位元組相同。
func TestSessionExportMatchesWriteData(t *testing.T) {
	message := domain.Message{ID: "m", Role: "tool", Content: "<b>&\u2028\"引號\"\n", Metadata: map[string]any{"b": 1, "a": "x"}}
	type document struct {
		Session  domain.Session         `json:"session"`
		Project  *domain.Project        `json:"project,omitempty"`
		Plans    []domain.Plan          `json:"plans,omitempty"`
		Messages []domain.Message       `json:"messages"`
		Entries  *[]domain.SessionEntry `json:"entries,omitempty"`
		Runs     []domain.Run           `json:"runs,omitempty"`
		Metadata map[string]any         `json:"metadata,omitempty"`
	}
	full := document{
		Session: domain.Session{ID: "s", Title: "標題 & <對話>"}, Project: &domain.Project{ID: "p"},
		Plans: []domain.Plan{{ID: "plan"}}, Messages: []domain.Message{message, {ID: "n"}},
		Entries: &[]domain.SessionEntry{{ID: "e", Message: &message}, {ID: "f"}}, Runs: []domain.Run{{ID: "r"}, {ID: "q"}},
		Metadata: map[string]any{"exported_at": "now"},
	}
	// 新增欄位時必須一併處理，不能悄悄從匯出中消失。
	if got, want := reflect.TypeFor[application.SessionExport]().NumField(), reflect.TypeFor[document]().NumField(); got != want {
		t.Fatalf("匯出有 %d 個欄位，這個測試只涵蓋 %d 個", got, want)
	}
	for name, value := range map[string]document{
		"完整": full, "空白": {Messages: []domain.Message{}},
		"空清單": {Messages: []domain.Message{}, Entries: &[]domain.SessionEntry{}, Runs: []domain.Run{}, Metadata: map[string]any{}},
	} {
		export := application.SessionExport{Session: value.Session, Project: value.Project, Plans: value.Plans,
			Messages: eachOf(value.Messages), Runs: value.Runs, Metadata: value.Metadata}
		if value.Entries != nil {
			export.Entries = eachOf(*value.Entries)
		}
		want, got := httptest.NewRecorder(), httptest.NewRecorder()
		writeData(want, http.StatusOK, value)
		streamBody(got, httptest.NewRequest(http.MethodGet, "/", nil), jsonContentType, func(output io.Writer) error { return writeSessionExport(output, export) })
		if got.Code != want.Code || got.Body.String() != want.Body.String() || got.Header().Get("Content-Type") != want.Header().Get("Content-Type") {
			t.Errorf("%s：\n got %s\nwant %s", name, got.Body, want.Body)
		}
	}
}

func TestWriteMessagesMatchesWriteData(t *testing.T) {
	for _, values := range [][]domain.Message{{}, {{ID: "1", Content: "<b>&\u2028\"引號\"\n"}, {ID: "2", Metadata: map[string]any{"b": 1, "a": []any{"x"}}}, {}}} {
		want, got := httptest.NewRecorder(), httptest.NewRecorder()
		writeData(want, http.StatusOK, values)
		streamBody(got, httptest.NewRequest(http.MethodGet, "/", nil), jsonContentType, func(output io.Writer) error { return writeMessages(output, eachOf(values)) })
		if got.Code != want.Code || got.Body.String() != want.Body.String() || got.Header().Get("Content-Type") != want.Header().Get("Content-Type") {
			t.Errorf("\n got %s\nwant %s", got.Body, want.Body)
		}
	}
}

// 尚未送出內容前的錯誤維持一般的錯誤格式；已送出一部分才失敗時，Client 必須能察覺內容不完整。
func TestStreamBodyReportsFailures(t *testing.T) {
	handler := &Handler{}
	failAfter := func(size int) http.Handler {
		return handler.recoverer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			streamBody(writer, request, jsonContentType, func(output io.Writer) error {
				return writeMessages(output, func(visit func(domain.Message) error) error {
					for range size {
						if err := visit(domain.Message{Content: strings.Repeat("x", 40<<10)}); err != nil {
							return err
						}
					}
					return fmt.Errorf("%w: session", domain.ErrNotFound)
				})
			})
		}))
	}
	server := httptest.NewServer(failAfter(0))
	defer server.Close()
	response, err := http.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound || !strings.Contains(string(body), `"code":"not_found"`) || strings.Contains(string(body), `"data"`) {
		t.Fatalf("狀態 %d，內容 %s", response.StatusCode, body)
	}
	partial := httptest.NewUnstartedServer(failAfter(3))
	partial.Config.ErrorLog = log.New(io.Discard, "", 0)
	partial.Start()
	defer partial.Close()
	if response, err = http.Get(partial.URL); err == nil {
		_, err = io.ReadAll(response.Body)
		_ = response.Body.Close()
	}
	if err == nil {
		t.Fatal("中途失敗時 Client 收到看似完整的回應")
	}
}
