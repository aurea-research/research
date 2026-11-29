package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCompletionIgnoresReasoningAndPreservesWhitespace(t *testing.T) {
	body := `{"choices":[{"finish_reason":"length","message":{"reasoning_content":"ignored"}}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Messages []map[string]string }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Messages[1]["content"] != "prompt" {
			t.Error("unexpected request")
		}
		w.Header().Set("Retry-After", "2")
		w.Write([]byte(body))
	}))
	defer server.Close()
	c := Client{server.Client(), server.URL, "test"}
	result, err := c.Complete(context.Background(), Kimi, "prompt", 128)
	if err != nil || result.Content != "" || result.Finish == nil || *result.Finish != "length" || result.Retry != 2*time.Second || result.Sent == 0 || result.Received != int64(len(body)) {
		t.Fatalf("unexpected result %+v / %v", result, err)
	}
}

func TestRetryAfterAndCancellation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var h = make(http.Header)
	h.Set("Retry-After", now.Add(27*time.Second).Format(http.TimeFormat))
	if delay := RetryAfter(h, now); delay != 27*time.Second {
		t.Fatal(delay)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Wait(ctx, time.Hour); err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatal(err)
	}
}
