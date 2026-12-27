package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cogitor-iot-platform/internal/models"
)

func mcpToolCall(t *testing.T, e *testEnv, as, tool string, args map[string]any) (string, bool) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+e.tokens[as])
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("mcp %s: status %d body=%s", tool, rec.Code, rec.Body.String())
	}
	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	// The stateless streamable HTTP handler replies as an SSE stream.
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if err := json.Unmarshal([]byte(payload), &resp); err == nil && len(resp.Result.Content) > 0 {
			return resp.Result.Content[0].Text, resp.Result.IsError
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err == nil && len(resp.Result.Content) > 0 {
		return resp.Result.Content[0].Text, resp.Result.IsError
	}
	t.Fatalf("mcp %s: no JSON-RPC response in body %q", tool, rec.Body.String())
	return "", false
}

func TestMCPOTAUploadThroughHTTP(t *testing.T) {
	e := newTestEnv(t)
	e.user("bob")
	e.device("bob", "host", "srv1")

	// A 5MB image base64-encodes past the SDK's 4MB default request body limit.
	content := make([]byte, 5<<20)
	for i := range content {
		content[i] = byte(i)
	}
	sum := sha256.Sum256(content)

	text, isErr := mcpToolCall(t, e, "bob", "upload_firmware", map[string]any{
		"product_id": "host", "version": "9.9.9",
		"content_base64": base64.StdEncoding.EncodeToString(content),
	})
	if isErr {
		t.Fatalf("upload_firmware: %s", text)
	}
	var fw models.OTAFirmware
	if err := json.Unmarshal([]byte(text), &fw); err != nil {
		t.Fatalf("upload_firmware result: %v (%s)", err, text)
	}
	if fw.ID <= 0 || !fw.Hosted || fw.Size != int64(len(content)) || fw.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("upload_firmware result = %+v", fw)
	}

	text, isErr = mcpToolCall(t, e, "bob", "notify_firmware", map[string]any{"firmware_id": fw.ID})
	if isErr {
		t.Fatalf("notify_firmware: %s", text)
	}
	var note models.OTANotifyResult
	if err := json.Unmarshal([]byte(text), &note); err != nil || note.FirmwareID != fw.ID || note.Started != 1 {
		t.Fatalf("notify_firmware result = %+v (err %v, %s)", note, err, text)
	}

	text, isErr = mcpToolCall(t, e, "bob", "delete_firmware", map[string]any{"id": fw.ID})
	if isErr || !strings.Contains(text, `"deleted": true`) {
		t.Fatalf("delete_firmware: isError=%v text=%s", isErr, text)
	}
}
