package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestHandlePPChatRoomsReturnsOccupiedRoomsInOrder(t *testing.T) {
	server := NewPPChatSignalingServer()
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
	server := NewPPChatSignalingServer()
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
	server := NewPPChatSignalingServer()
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
	server := NewPPChatSignalingServer()
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws_ppchat" {
			server.handleWSPPChat(w, r)
			return
		}
		http.NotFound(w, r)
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
