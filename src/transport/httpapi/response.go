package httpapi

import (
	"AgenticService/src/application"
	"AgenticService/src/domain"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
)

type dataEnvelope struct {
	Data any `json:"data"`
}

type problem struct {
	Type      string `json:"type"`
	Title     string `json:"title"`
	Status    int    `json:"status"`
	Detail    string `json:"detail"`
	Code      string `json:"code"`
	RequestID string `json:"request_id,omitempty"`
}

func writeData(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(dataEnvelope{Data: value})
}

// writeDataList 輸出與 writeData 相同的內容，但逐筆編碼。
// 長對話的訊息可達十幾 MB，整份編碼會在送出前先在記憶體裡放第二份。
func writeDataList[T any](writer http.ResponseWriter, status int, values []T) {
	if values == nil {
		writeData(writer, status, values)
		return
	}
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	output := bufio.NewWriterSize(writer, 32<<10)
	// 狀態碼已送出，編碼失敗時留下不完整的 JSON，讓 Client 明確失敗而不是收到缺漏的清單。
	defer output.Flush()
	_, _ = output.WriteString(`{"data":`)
	if writeJSONList(output, values) == nil {
		_, _ = output.WriteString("}\n")
	}
}

// writeJSONList 逐筆編碼一個陣列；輸出與 json.Encoder 一次編碼相同。
func writeJSONList[T any](output *bufio.Writer, values []T) error {
	return visitJSONList(output, func(visit func(T) error) error {
		for _, value := range values {
			if err := visit(value); err != nil {
				return err
			}
		}
		return nil
	})
}

// visitJSONList 將走訪到的每一筆編碼成同一個陣列。寫出失敗（例如對方已離線）時立即停止走訪。
func visitJSONList[T any](output *bufio.Writer, each func(visit func(T) error) error) error {
	_ = output.WriteByte('[')
	var item bytes.Buffer
	encoder := json.NewEncoder(&item)
	first := true
	if err := each(func(value T) error {
		item.Reset()
		if err := encoder.Encode(&value); err != nil {
			return err
		}
		if !first {
			_ = output.WriteByte(',')
		}
		first = false
		_, err := output.Write(bytes.TrimSuffix(item.Bytes(), []byte{'\n'}))
		return err
	}); err != nil {
		return err
	}
	return output.WriteByte(']')
}

// streamResponse 在第一次實際寫出時才送出狀態碼，在那之前的錯誤仍能以一般的錯誤格式回報。
type streamResponse struct {
	http.ResponseWriter
	contentType string
	started     bool
}

func (w *streamResponse) Write(data []byte) (int, error) {
	if !w.started {
		w.started = true
		w.Header().Set("Content-Type", w.contentType)
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

// streamBody 邊讀邊送。已經送出一部分才失敗時中斷連線，不讓 Client 把不完整的內容當成完整結果。
func streamBody(writer http.ResponseWriter, request *http.Request, contentType string, write func(io.Writer) error) {
	response := &streamResponse{ResponseWriter: writer, contentType: contentType}
	err := write(response)
	switch {
	case err == nil:
	case !response.started:
		writeProblem(writer, request, err)
	default:
		if request.Context().Err() == nil {
			slog.Error("HTTP response interrupted",
				"request_id", request.Header.Get("X-Request-ID"),
				"path", request.URL.Path,
				"error", err,
			)
		}
		panic(http.ErrAbortHandler)
	}
}

const jsonContentType = "application/json; charset=utf-8"

// writeMessages 輸出與 writeData 相同的訊息清單。
func writeMessages(target io.Writer, each func(visit func(domain.Message) error) error) error {
	output := bufio.NewWriterSize(target, 32<<10)
	_, _ = output.WriteString(`{"data":`)
	if err := visitJSONList(output, each); err != nil {
		return err
	}
	_, _ = output.WriteString("}\n")
	return output.Flush()
}

// writeSessionExport 逐筆輸出訊息、紀錄與 Run；欄位順序固定，沒有內容的選用欄位不輸出。
func writeSessionExport(target io.Writer, export application.SessionExport) error {
	output := bufio.NewWriterSize(target, 32<<10)
	// 清單以外的欄位都很小，先一次編碼，再依序接上清單。
	head := struct {
		Session domain.Session  `json:"session"`
		Project *domain.Project `json:"project,omitempty"`
		Plans   []domain.Plan   `json:"plans,omitempty"`
	}{export.Session, export.Project, export.Plans}
	encoded, err := json.Marshal(head)
	if err != nil {
		return err
	}
	_, _ = output.WriteString(`{"data":`)
	_, _ = output.Write(bytes.TrimSuffix(encoded, []byte{'}'}))
	_, _ = output.WriteString(`,"messages":`)
	if err := visitJSONList(output, export.Messages); err != nil {
		return err
	}
	if export.Entries != nil {
		_, _ = output.WriteString(`,"entries":`)
		if err := visitJSONList(output, export.Entries); err != nil {
			return err
		}
	}
	if len(export.Runs) > 0 {
		_, _ = output.WriteString(`,"runs":`)
		if err := writeJSONList(output, export.Runs); err != nil {
			return err
		}
	}
	if len(export.Metadata) > 0 {
		if encoded, err = json.Marshal(export.Metadata); err != nil {
			return err
		}
		_, _ = output.WriteString(`,"metadata":`)
		_, _ = output.Write(encoded)
	}
	_, _ = output.WriteString("}}\n")
	return output.Flush()
}

func writeProblem(writer http.ResponseWriter, request *http.Request, err error) {
	status, code, title := classifyError(err)
	detail := err.Error()
	if status >= http.StatusInternalServerError {
		slog.Error("HTTP request failed",
			"request_id", request.Header.Get("X-Request-ID"),
			"method", request.Method,
			"path", request.URL.Path,
			"error", err,
		)
		detail = "internal server error; use request_id to inspect backend logs"
	}
	writer.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(problem{
		Type:      "about:blank",
		Title:     title,
		Status:    status,
		Detail:    detail,
		Code:      code,
		RequestID: request.Header.Get("X-Request-ID"),
	})
}

func classifyError(err error) (int, string, string) {
	switch {
	case errors.Is(err, errUnauthorized):
		return http.StatusUnauthorized, "unauthorized", "Unauthorized"
	case errors.Is(err, errUnavailable):
		return http.StatusServiceUnavailable, "unavailable", "Service unavailable"
	case errors.Is(err, domain.ErrInvalidInput):
		return http.StatusBadRequest, "invalid_input", "Invalid input"
	case errors.Is(err, domain.ErrNotFound):
		return http.StatusNotFound, "not_found", "Resource not found"
	case errors.Is(err, domain.ErrConflict):
		return http.StatusConflict, "conflict", "Resource conflict"
	case errors.Is(err, domain.ErrCanceled):
		return 499, "canceled", "Request canceled"
	default:
		return http.StatusInternalServerError, "internal_error", "Internal server error"
	}
}
