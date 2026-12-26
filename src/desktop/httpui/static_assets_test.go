package httpui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"AgenticService/src/web/console"
)

// 頁面引用與按需載入的檔案都必須內嵌在程式裡，並以瀏覽器願意執行的類型提供（回應帶有 nosniff）。
func TestConsoleAssetsAreServed(t *testing.T) {
	assets, err := console.Assets()
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{static: http.FileServer(http.FS(assets)), mux: http.NewServeMux()}
	server.mux.HandleFunc("/", server.serveStatic)
	get := func(path, contentType string) string {
		t.Helper()
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8790"+path, nil))
		if recorder.Code != http.StatusOK || !strings.HasPrefix(recorder.Header().Get("Content-Type"), contentType) || recorder.Body.Len() == 0 {
			t.Fatalf("%s：狀態 %d，類型 %q，長度 %d", path, recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.Len())
		}
		return recorder.Body.String()
	}
	page := get("/", "text/html")
	scripts := regexp.MustCompile(`<script src="([^"]+)"`).FindAllStringSubmatch(page, -1)
	if len(scripts) == 0 {
		t.Fatal("頁面沒有引用任何程式")
	}
	for _, match := range scripts {
		get(match[1], "text/javascript")
	}
	lazy := regexp.MustCompile(`loadScript\("([^"]+)"\)`).FindAllStringSubmatch(get("/rich-text.js", "text/javascript"), -1)
	if len(lazy) != 2 {
		t.Fatalf("按需載入的程式 = %v", lazy)
	}
	for _, match := range lazy {
		get(match[1], "text/javascript")
	}
	// 各語言的翻譯條目必須相同，否則切換語言後會有部分文字維持中文；日文的「秒」「分」與中文相同，不必翻譯。
	same := map[string]bool{"ja/秒": true, "ja/分": true}
	var reference map[string]string
	for _, language := range []string{"en", "ja", "ko"} {
		var catalog map[string]string
		if err := json.Unmarshal([]byte(get("/i18n/"+language+".json", "application/json")), &catalog); err != nil {
			t.Fatalf("%s：%v", language, err)
		}
		if reference == nil {
			reference = catalog
		}
		for source := range reference {
			if strings.TrimSpace(catalog[source]) == "" && !same[language+"/"+source] {
				t.Errorf("%s 缺少翻譯：%s", language, source)
			}
		}
		for source := range catalog {
			if _, known := reference[source]; !known {
				t.Errorf("只有 %s 有這條翻譯：%s", language, source)
			}
		}
	}
}
