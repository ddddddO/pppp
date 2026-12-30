package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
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
