package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func newPPChatTestServer(t *testing.T) *ppchatSignalingServer {
	t.Helper()
	server, err := NewPPChatSignalingServer()
	if err != nil {
		t.Fatalf("create ppchat signaling server: %v", err)
	}
	return server
}

func TestHandlePPChatRoomsReturnsOccupiedRoomsInOrder(t *testing.T) {
	server := newPPChatTestServer(t)
	server.rooms["full-room"] = &Room{
		clients: map[*ppchatClient]bool{
			{}: true,
			{}: true,
		},
	}
	server.rooms["waiting-room"] = &Room{
		clients: map[*ppchatClient]bool{
			{}: true,
		},
	}
	server.rooms["empty-room"] = &Room{
		clients: make(map[*ppchatClient]bool),
	}

	request := httptest.NewRequest(http.MethodGet, "/api/ppchat/rooms", nil)
	request.Header.Set("Origin", "https://ddddddo.github.io")
	response := httptest.NewRecorder()
	server.handlePPChatRooms(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, response.Code)
	}
	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "https://ddddddo.github.io" {
		t.Fatalf("unexpected CORS origin: %q", got)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("unexpected cache policy: %q", got)
	}

	var rooms []ppchatRoomInfo
	if err := json.Unmarshal(response.Body.Bytes(), &rooms); err != nil {
		t.Fatalf("decode room list: %v", err)
	}
	want := []ppchatRoomInfo{
		{Room: "full-room", Connected: 2, Available: false},
		{Room: "waiting-room", Connected: 1, Available: true},
	}
	if !reflect.DeepEqual(rooms, want) {
		t.Fatalf("unexpected rooms:\n got: %#v\nwant: %#v", rooms, want)
	}
}

func TestHandlePPChatRoomsRejectsUnsupportedMethods(t *testing.T) {
	server := newPPChatTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/api/ppchat/rooms", nil)
	response := httptest.NewRecorder()

	server.handlePPChatRooms(response, request)

	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected status %d, got %d", http.StatusMethodNotAllowed, response.Code)
	}
	if got := response.Header().Get("Allow"); got != "GET, OPTIONS" {
		t.Fatalf("unexpected Allow header: %q", got)
	}
}

func TestHandlePPChatRoomsAllowsPagesPreflight(t *testing.T) {
	server := newPPChatTestServer(t)
	request := httptest.NewRequest(http.MethodOptions, "/api/ppchat/rooms", nil)
	request.Header.Set("Origin", "https://ddddddo.github.io")
	response := httptest.NewRecorder()

	server.handlePPChatRooms(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("expected status %d, got %d", http.StatusNoContent, response.Code)
	}
	if got := response.Header().Get("Access-Control-Allow-Methods"); got != "GET, OPTIONS" {
		t.Fatalf("unexpected allowed methods: %q", got)
	}
}

func TestPPChatClientLeaveFreesRoomAndNotifiesPeer(t *testing.T) {
	server := newPPChatTestServer(t)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ws_ppchat":
			server.handleWSPPChat(w, r)
		case "/api/ppchat/rooms":
			server.handlePPChatRooms(w, r)
		}
	}))
	defer httpServer.Close()

	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws_ppchat?room=leave-test"
	host, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("connect first client: %v", err)
	}
	defer host.Close()
	guest, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("connect second client: %v", err)
	}
	defer guest.Close()

	if rooms := server.listRooms(); len(rooms) != 1 || rooms[0].Connected != 2 || rooms[0].Available {
		t.Fatalf("expected full room before leave, got %#v", rooms)
	}

	if err := host.WriteJSON(map[string]string{"type": "leave", "room": "leave-test"}); err != nil {
		t.Fatalf("send leave message: %v", err)
	}
	host.Close()

	if err := guest.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set guest read deadline: %v", err)
	}
	var peerLeft map[string]string
	if err := guest.ReadJSON(&peerLeft); err != nil {
		t.Fatalf("read peer-left notification: %v", err)
	}
	if peerLeft["type"] != "peer_left" || peerLeft["room"] != "leave-test" {
		t.Fatalf("unexpected peer-left notification: %#v", peerLeft)
	}

	rooms := server.listRooms()
	if len(rooms) != 1 || rooms[0].Connected != 1 || !rooms[0].Available {
		t.Fatalf("expected room to become available, got %#v", rooms)
	}

	rejoiningClient, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("connect replacement client: %v", err)
	}
	defer rejoiningClient.Close()
	rooms = server.listRooms()
	if len(rooms) != 1 || rooms[0].Connected != 2 || rooms[0].Available {
		t.Fatalf("expected replacement client to fill room, got %#v", rooms)
	}

	if err := guest.Close(); err != nil {
		t.Fatalf("close second client: %v", err)
	}
	if err := rejoiningClient.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set replacement client read deadline: %v", err)
	}
	if err := rejoiningClient.ReadJSON(&peerLeft); err != nil {
		t.Fatalf("read disconnect notification: %v", err)
	}
	rooms = server.listRooms()
	if len(rooms) != 1 || rooms[0].Connected != 1 || !rooms[0].Available {
		t.Fatalf("expected room to become available after disconnect, got %#v", rooms)
	}

	if err := rejoiningClient.Close(); err != nil {
		t.Fatalf("close replacement client: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(server.listRooms()) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if rooms := server.listRooms(); len(rooms) != 0 {
		t.Fatalf("expected room to be removed after all clients disconnect, got %#v", rooms)
	}
}

func TestPPChatInvitationsAreHiddenAndValidated(t *testing.T) {
	server := newPPChatTestServer(t)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ws_ppchat":
			server.handleWSPPChat(w, r)
		case "/api/ppchat/invitations":
			server.handlePPChatInvitations(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer httpServer.Close()

	request := httptest.NewRequest(http.MethodPost, "/api/ppchat/invitations", nil)
	request.Header.Set("Origin", "https://ddddddo.github.io")
	response := httptest.NewRecorder()
	server.handlePPChatInvitations(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("create invitation status = %d, want %d", response.Code, http.StatusOK)
	}
	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "https://ddddddo.github.io" {
		t.Fatalf("unexpected CORS origin: %q", got)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("unexpected cache policy: %q", got)
	}

	var invitation ppchatInvitation
	if err := json.Unmarshal(response.Body.Bytes(), &invitation); err != nil {
		t.Fatalf("decode invitation: %v", err)
	}
	if time.Until(invitation.ExpiresAt) <= 0 || time.Until(invitation.ExpiresAt) > ppchatInviteTTL {
		t.Fatalf("unexpected invitation expiry: %s", invitation.ExpiresAt)
	}

	validateRequest := httptest.NewRequest(http.MethodGet, "/api/ppchat/invitations?room="+url.QueryEscape(invitation.Room), nil)
	validateResponse := httptest.NewRecorder()
	server.handlePPChatInvitations(validateResponse, validateRequest)
	if validateResponse.Code != http.StatusOK {
		t.Fatalf("validate invitation status = %d, want %d", validateResponse.Code, http.StatusOK)
	}

	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws_ppchat?room=" + url.QueryEscape(invitation.Room)
	host, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("connect invitation host: %v", err)
	}
	defer host.Close()
	if rooms := server.listRooms(); len(rooms) != 0 {
		t.Fatalf("invitation room leaked into the public room list: %#v", rooms)
	}

	invitationParts := strings.Split(invitation.Room, ".")
	randomChar := "A"
	if strings.HasPrefix(invitationParts[1], randomChar) {
		randomChar = "B"
	}
	invitationParts[1] = randomChar + invitationParts[1][1:]
	tamperedRoom := strings.Join(invitationParts, ".")
	tamperedRequest := httptest.NewRequest(http.MethodGet, "/api/ppchat/invitations?room="+url.QueryEscape(tamperedRoom), nil)
	tamperedResponse := httptest.NewRecorder()
	server.handlePPChatInvitations(tamperedResponse, tamperedRequest)
	if tamperedResponse.Code != http.StatusNotFound {
		t.Fatalf("tampered invitation status = %d, want %d", tamperedResponse.Code, http.StatusNotFound)
	}

	expiredRoom, err := server.createInvitation(time.Now().Add(-time.Second))
	if err != nil {
		t.Fatalf("create expired invitation: %v", err)
	}
	expiredRequest := httptest.NewRequest(http.MethodGet, "/api/ppchat/invitations?room="+url.QueryEscape(expiredRoom), nil)
	expiredResponse := httptest.NewRecorder()
	server.handlePPChatInvitations(expiredResponse, expiredRequest)
	if expiredResponse.Code != http.StatusGone {
		t.Fatalf("expired invitation status = %d, want %d", expiredResponse.Code, http.StatusGone)
	}
}

func TestExpiredPPChatInvitationRejectsNewClientsButKeepsExistingClients(t *testing.T) {
	server := newPPChatTestServer(t)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws_ppchat" {
			server.handleWSPPChat(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	defer httpServer.Close()

	expiresAt := time.Now().Add(500 * time.Millisecond)
	roomID, err := server.createInvitation(expiresAt)
	if err != nil {
		t.Fatalf("create invitation: %v", err)
	}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws_ppchat?room=" + url.QueryEscape(roomID)
	host, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("connect host: %v", err)
	}
	defer host.Close()
	guest, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("connect guest: %v", err)
	}
	defer guest.Close()

	time.Sleep(time.Until(expiresAt) + 20*time.Millisecond)
	if err := host.WriteMessage(websocket.TextMessage, []byte("chat continues")); err != nil {
		t.Fatalf("send message after invitation expiry: %v", err)
	}
	if err := guest.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatalf("set guest read deadline: %v", err)
	}
	messageType, message, err := guest.ReadMessage()
	if err != nil {
		t.Fatalf("read message after invitation expiry: %v", err)
	}
	if messageType != websocket.TextMessage || string(message) != "chat continues" {
		t.Fatalf("unexpected message after invitation expiry: type=%d body=%q", messageType, message)
	}

	_, response, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err == nil {
		t.Fatal("expected expired invitation to reject a new client")
	}
	if response == nil || response.StatusCode != http.StatusGone {
		t.Fatalf("new client response = %#v, want HTTP %d", response, http.StatusGone)
	}
	if rooms := server.listRooms(); len(rooms) != 0 {
		t.Fatalf("expired invitation room leaked into the public room list: %#v", rooms)
	}
}
