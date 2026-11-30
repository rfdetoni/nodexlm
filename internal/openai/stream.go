package openai

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/protocol"
)

func relayStream(ctx context.Context, w http.ResponseWriter, reader io.Reader, path string, legacy bool, previousResponse string, started *bool, completed func([]byte), observe func([]byte)) (result error) {
	sequence := 0
	defer func() {
		if result != nil && path == "/v1/responses" {
			result = &streamFailure{cause: result, sequence: sequence}
		}
	}()
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	var lines []string
	size := 0
	terminal := false
	send := func() error {
		if len(lines) == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var data []string
		event := ""
		for _, line := range lines {
			if strings.HasPrefix(line, "data:") {
				data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
			if strings.HasPrefix(line, "event:") {
				event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			}
		}
		payload := strings.Join(data, "\n")
		rewrite := false
		if payload != "" && payload != "[DONE]" {
			if legacy {
				payload = string(legacyChatResponse([]byte(payload), true))
				rewrite = true
			}
			var item map[string]json.RawMessage
			if json.Unmarshal([]byte(payload), &item) != nil || item == nil {
				return errors.New("Runtime returned an invalid SSE event")
			}

			if nested := item["response"]; path == "/v1/responses" && len(nested) > 0 {
				normalized, e := normalizeResponse(nested, previousResponse)
				if e != nil {
					return e
				}
				item["response"] = normalized
				encoded, _ := json.Marshal(item)
				payload = string(encoded)
				rewrite = true
			}
			var current int
			if json.Unmarshal(item["sequence_number"], &current) == nil && current >= sequence {
				sequence = current + 1
			}
			kind, _ := stringField(item, "type")
			if nested := item["response"]; len(nested) > 0 {
				observe(nested)
			} else {
				observe([]byte(payload))
			}
			if event == "" {
				event = kind
			}
			if path == "/v1/responses" && (event == "response.completed" || event == "response.incomplete" || event == "response.failed") {
				terminal = true
				if event != "response.failed" {
					completed(item["response"])
				}
			}
		}
		if payload == "[DONE]" {
			if path == "/v1/responses" {
				return errors.New("Runtime sent [DONE] before a terminal Responses event")
			}
			terminal = true
		}
		if event == "error" {
			terminal = true
		}
		if rewrite {
			kept := lines[:0]
			for _, line := range lines {
				if !strings.HasPrefix(line, "data:") {
					kept = append(kept, line)
				}
			}
			for _, line := range strings.Split(payload, "\n") {
				kept = append(kept, "data: "+line)
			}
			lines = kept
		}
		if !*started {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("X-Accel-Buffering", "no")
			*started = true
		}
		controller := http.NewResponseController(w)
		_ = controller.SetWriteDeadline(time.Now().Add(15 * time.Second))
		defer controller.SetWriteDeadline(time.Time{})
		if _, err := io.WriteString(w, strings.Join(lines, "\n")+"\n\n"); err != nil {
			return err
		}
		lines = nil
		return controller.Flush()
	}
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := scanner.Text()
		size += len(line) + 1
		if size > 1<<20 {
			return errors.New("Runtime SSE event exceeded the size limit")
		}
		if line == "" {
			size = 0
			if err := send(); err != nil {
				return err
			}
			if terminal {
				return nil
			}
		} else {
			lines = append(lines, line)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if !terminal {
		return errors.New("Runtime stream ended before its terminal event")
	}
	return nil
}

type streamFailure struct {
	cause    error
	sequence int
}

func (e *streamFailure) Error() string { return e.cause.Error() }
func (e *streamFailure) Unwrap() error { return e.cause }
func streamError(w http.ResponseWriter, path string, err error) error {
	code, message := protocol.InferenceError(err)
	var raw []byte
	var e error
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(15 * time.Second))
	if path == "/v1/responses" {
		sequence := 0
		var failure *streamFailure
		if errors.As(err, &failure) {
			sequence = failure.sequence
		}
		raw, _ = json.Marshal(map[string]any{"type": "error", "message": message, "code": code, "param": nil, "sequence_number": sequence})
		_, e = fmt.Fprintf(w, "event: error\ndata: %s\n\n", raw)
	} else {
		raw, _ = json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": "server_error", "param": nil, "code": code}})
		_, e = fmt.Fprintf(w, "data: %s\n\n", raw)
	}
	_ = http.NewResponseController(w).Flush()
	return e
}
