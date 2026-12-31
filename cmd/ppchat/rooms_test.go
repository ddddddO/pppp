package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRoomListEndpoint(t *testing.T) {
	tests := []struct {
		name        string
		signaling   string
		want        string
		wantErrText string
	}{
		{
			name:      "secure websocket",
			signaling: "wss://example.test/ws_ppchat?room=ignored",
			want:      "https://example.test/api/ppchat/rooms",
		},
		{
			name:      "websocket with base path",
			signaling: "ws://localhost:8081/service/ws_ppchat",
			want:      "http://localhost:8081/service/api/ppchat/rooms",
		},
		{
			name:        "unsupported scheme",
			signaling:   "https://example.test/ws_ppchat",
			wantErrText: "scheme must be ws or wss",
		},
		{
			name:        "unexpected path",
			signaling:   "wss://example.test/signal",
			wantErrText: "path must end with /ws_ppchat",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := roomListEndpoint(tt.signaling)
			if tt.wantErrText != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErrText) {
					t.Fatalf("expected error containing %q, got %v", tt.wantErrText, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("roomListEndpoint() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("roomListEndpoint() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestHealthEndpoint(t *testing.T) {
	got, err := healthEndpoint("wss://example.test/service/ws_ppchat?room=ignored")
	if err != nil {
		t.Fatalf("healthEndpoint() error = %v", err)
	}
	if want := "https://example.test/service/healthz"; got != want {
		t.Fatalf("healthEndpoint() = %q, want %q", got, want)
	}
}

func TestWaitForSignalingServerRetriesUntilReady(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		requests++
		if requests == 1 {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	var output bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := waitForSignalingServer(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws_ppchat", &output, []time.Duration{time.Millisecond})
	if err != nil {
		t.Fatalf("waitForSignalingServer() error = %v", err)
	}
	if requests != 2 {
		t.Fatalf("health check requests = %d, want 2", requests)
	}
	if !strings.Contains(output.String(), "Checking signaling server") ||
		!strings.Contains(output.String(), "retrying") ||
		!strings.Contains(output.String(), "is ready") {
		t.Fatalf("unexpected health check output: %q", output.String())
	}
}

func TestPrintRoomList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ppchat/rooms" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintln(w, `[{"room":"available-room","connected":1,"available":true},{"room":"full-room","connected":2,"available":false}]`)
	}))
	defer server.Close()

	var output bytes.Buffer
	if err := printRoomList(&output, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws_ppchat"); err != nil {
		t.Fatalf("printRoomList() error = %v", err)
	}
	want := "ROOM\tSTATUS\tCLIENTS\navailable-room\tAvailable\t1/2\nfull-room\tFull\t2/2\n"
	if got := output.String(); got != want {
		t.Fatalf("printRoomList() = %q, want %q", got, want)
	}
}

func TestPrintRoomListEmpty(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `[]`)
	}))
	defer server.Close()

	var output bytes.Buffer
	if err := printRoomList(&output, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws_ppchat"); err != nil {
		t.Fatalf("printRoomList() error = %v", err)
	}
	if got, want := output.String(), "No active rooms.\n"; got != want {
		t.Fatalf("printRoomList() = %q, want %q", got, want)
	}
}
