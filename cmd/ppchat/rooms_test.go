package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestInvitationEndpoint(t *testing.T) {
	got, err := invitationEndpoint("wss://example.test/service/ws_ppchat?room=ignored")
	if err != nil {
		t.Fatalf("invitationEndpoint() error = %v", err)
	}
	if want := "https://example.test/service/api/ppchat/invitations"; got != want {
		t.Fatalf("invitationEndpoint() = %q, want %q", got, want)
	}
}

func TestCreateAndValidateInvitation(t *testing.T) {
	roomID := "invite_1234567890.ABC.randomSignature"
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ppchat/invitations" {
			http.NotFound(w, r)
			return
		}
		requests++
		switch r.Method {
		case http.MethodPost:
			fmt.Fprintf(w, `{"room":%q,"expiresAt":"2030-01-02T03:04:05Z"}`, roomID)
		case http.MethodGet:
			if got := r.URL.Query().Get("room"); got != roomID {
				t.Errorf("validated room = %q, want %q", got, roomID)
			}
			fmt.Fprintf(w, `{"room":%q,"expiresAt":"2030-01-02T03:04:05Z"}`, roomID)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()
	signalingURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws_ppchat"

	created, err := createInvitation(signalingURL)
	if err != nil {
		t.Fatalf("createInvitation() error = %v", err)
	}
	if created.Room != roomID {
		t.Fatalf("created room = %q, want %q", created.Room, roomID)
	}
	validated, err := validateInvitation(signalingURL, roomID)
	if err != nil {
		t.Fatalf("validateInvitation() error = %v", err)
	}
	if validated.Room != roomID {
		t.Fatalf("validated room = %q, want %q", validated.Room, roomID)
	}
	if requests != 2 {
		t.Fatalf("invitation API request count = %d, want 2", requests)
	}
}

func TestInvitationURLHelpers(t *testing.T) {
	roomID := "invite_1234567890.abc.xyz"
	webURL, err := invitationURL("https://example.test/ppchat/?lang=en#section", roomID)
	if err != nil {
		t.Fatalf("invitationURL() error = %v", err)
	}
	if want := "https://example.test/ppchat/?lang=en&room=" + url.QueryEscape(roomID); webURL != want {
		t.Fatalf("invitationURL() = %q, want %q", webURL, want)
	}

	got, err := roomFromInvitationURL(webURL)
	if err != nil {
		t.Fatalf("roomFromInvitationURL() error = %v", err)
	}
	if got != roomID {
		t.Fatalf("roomFromInvitationURL() = %q, want %q", got, roomID)
	}
	if _, err := roomFromInvitationURL("https://example.test/ppchat/"); err == nil {
		t.Fatal("roomFromInvitationURL() accepted a URL without a room parameter")
	}
	if _, err := invitationURL("javascript:alert(1)", roomID); err == nil {
		t.Fatal("invitationURL() accepted an unsafe scheme")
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
