package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var upgraderPPChat = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

type ppchatClient struct {
	conn      *websocket.Conn
	send      chan []byte
	closeOnce sync.Once
}

type Room struct {
	mu      sync.Mutex
	clients map[*ppchatClient]bool
}

type ppchatSignalingServer struct {
	mu           sync.RWMutex
	rooms        map[string]*Room
	inviteSecret []byte
}

const (
	ppchatInvitePrefix = "invite_"
	ppchatInviteTTL    = 10 * time.Minute
)

var errInvalidPPChatInvitation = fmt.Errorf("invalid invitation")

type ppchatRoomInfo struct {
	Room      string `json:"room"`
	Connected int    `json:"connected"`
	Available bool   `json:"available"`
}

type ppchatInvitation struct {
	Room      string    `json:"room"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func NewPPChatSignalingServer() (*ppchatSignalingServer, error) {
	inviteSecret := make([]byte, 32)
	if _, err := rand.Read(inviteSecret); err != nil {
		return nil, fmt.Errorf("generate ppchat invitation secret: %w", err)
	}
	return &ppchatSignalingServer{
		rooms:        make(map[string]*Room),
		inviteSecret: inviteSecret,
	}, nil
}

func (s *ppchatSignalingServer) createInvitation(expiresAt time.Time) (string, error) {
	randomID := make([]byte, 24)
	if _, err := rand.Read(randomID); err != nil {
		return "", fmt.Errorf("generate invitation room ID: %w", err)
	}

	expiresAtNanos := strconv.FormatInt(expiresAt.UnixNano(), 10)
	randomPart := base64.RawURLEncoding.EncodeToString(randomID)
	payload := expiresAtNanos + "." + randomPart
	mac := hmac.New(sha256.New, s.inviteSecret)
	if _, err := mac.Write([]byte(payload)); err != nil {
		return "", fmt.Errorf("sign invitation room ID: %w", err)
	}
	signature := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return ppchatInvitePrefix + expiresAtNanos + "." + randomPart + "." + signature, nil
}

func (s *ppchatSignalingServer) invitationExpiry(roomID string) (time.Time, bool, error) {
	if !strings.HasPrefix(roomID, ppchatInvitePrefix) {
		return time.Time{}, false, nil
	}
	parts := strings.Split(strings.TrimPrefix(roomID, ppchatInvitePrefix), ".")
	if len(parts) != 3 {
		return time.Time{}, true, errInvalidPPChatInvitation
	}
	expiresAtNanos, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return time.Time{}, true, errInvalidPPChatInvitation
	}
	randomID, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(randomID) != 24 {
		return time.Time{}, true, errInvalidPPChatInvitation
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return time.Time{}, true, errInvalidPPChatInvitation
	}

	payload := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, s.inviteSecret)
	if _, err := mac.Write([]byte(payload)); err != nil {
		return time.Time{}, true, fmt.Errorf("verify invitation room ID: %w", err)
	}
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return time.Time{}, true, errInvalidPPChatInvitation
	}
	return time.Unix(0, expiresAtNanos), true, nil
}

func (s *ppchatSignalingServer) listRooms() []ppchatRoomInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rooms := make([]ppchatRoomInfo, 0, len(s.rooms))
	for roomID, room := range s.rooms {
		room.mu.Lock()
		connected := len(room.clients)
		room.mu.Unlock()
		if connected == 0 {
			continue
		}
		if strings.HasPrefix(roomID, ppchatInvitePrefix) {
			continue
		}
		rooms = append(rooms, ppchatRoomInfo{
			Room:      roomID,
			Connected: connected,
			Available: connected < 2,
		})
	}
	sort.Slice(rooms, func(i, j int) bool {
		return rooms[i].Room < rooms[j].Room
	})
	return rooms
}

func (s *ppchatSignalingServer) handlePPChatRooms(w http.ResponseWriter, r *http.Request) {
	setPPChatCORS(w, r, "GET, OPTIONS")

	if r.Method == http.MethodOptions {
		if w.Header().Get("Access-Control-Allow-Origin") == "" {
			http.Error(w, "origin is not allowed", http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET, OPTIONS")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(s.listRooms()); err != nil {
		log.Printf("Failed to encode ppchat room list: %v", err)
	}
}

func setPPChatCORS(w http.ResponseWriter, r *http.Request, methods string) {
	w.Header().Add("Vary", "Origin")
	origin := r.Header.Get("Origin")
	switch origin {
	case "https://ddddddo.github.io", "http://localhost:8080", "http://127.0.0.1:8080":
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Methods", methods)
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.Header().Set("Access-Control-Max-Age", "600")
	}
}

func (s *ppchatSignalingServer) handlePPChatInvitations(w http.ResponseWriter, r *http.Request) {
	setPPChatCORS(w, r, "GET, POST, OPTIONS")
	if r.Method == http.MethodOptions {
		if w.Header().Get("Access-Control-Allow-Origin") == "" {
			http.Error(w, "origin is not allowed", http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	switch r.Method {
	case http.MethodPost:
		expiresAt := time.Now().Add(ppchatInviteTTL)
		roomID, err := s.createInvitation(expiresAt)
		if err != nil {
			log.Printf("Failed to create ppchat invitation: %v", err)
			http.Error(w, "could not create invitation", http.StatusInternalServerError)
			return
		}
		if err := json.NewEncoder(w).Encode(ppchatInvitation{Room: roomID, ExpiresAt: expiresAt}); err != nil {
			log.Printf("Failed to encode ppchat invitation: %v", err)
		}
	case http.MethodGet:
		roomID := r.URL.Query().Get("room")
		expiresAt, isInvitation, err := s.invitationExpiry(roomID)
		if err != nil || !isInvitation {
			http.Error(w, "invalid invitation", http.StatusNotFound)
			return
		}
		if !time.Now().Before(expiresAt) {
			http.Error(w, "invitation expired", http.StatusGone)
			return
		}
		if err := json.NewEncoder(w).Encode(ppchatInvitation{Room: roomID, ExpiresAt: expiresAt}); err != nil {
			log.Printf("Failed to encode ppchat invitation validation: %v", err)
		}
	default:
		w.Header().Set("Allow", "GET, POST, OPTIONS")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *ppchatSignalingServer) removeClient(roomID string, client *ppchatClient) {
	s.mu.Lock()
	defer s.mu.Unlock()

	room, exists := s.rooms[roomID]
	if !exists {
		return
	}

	room.mu.Lock()
	delete(room.clients, client)
	client.closeOnce.Do(func() {
		close(client.send)
	})
	if len(room.clients) > 0 {
		message, err := json.Marshal(map[string]string{
			"type": "peer_left",
			"room": roomID,
		})
		if err != nil {
			log.Printf("Failed to encode peer-left message for room %s: %v", roomID, err)
		} else {
			for peer := range room.clients {
				select {
				case peer.send <- message:
				default:
					peer.closeOnce.Do(func() {
						close(peer.send)
					})
					delete(room.clients, peer)
				}
			}
		}
	}
	isEmpty := len(room.clients) == 0
	room.mu.Unlock()

	// 部屋が空になったらメモリから削除
	if isEmpty {
		delete(s.rooms, roomID)
		log.Printf("[Room %s] 空になったため削除しました", roomID)
	}
}

func (s *ppchatSignalingServer) handleWSPPChat(w http.ResponseWriter, r *http.Request) {
	roomID := r.URL.Query().Get("room")
	if roomID == "" {
		http.Error(w, "room query parameter is required", http.StatusBadRequest)
		return
	}
	expiresAt, isInvitation, err := s.invitationExpiry(roomID)
	if err != nil {
		http.Error(w, "invalid invitation", http.StatusNotFound)
		return
	}
	if isInvitation && !time.Now().Before(expiresAt) {
		http.Error(w, "invitation expired", http.StatusGone)
		return
	}

	s.mu.RLock()
	room := s.rooms[roomID]
	full := false
	if room != nil {
		room.mu.Lock()
		full = len(room.clients) >= 2
		room.mu.Unlock()
	}
	s.mu.RUnlock()
	if full {
		http.Error(w, "room is full", http.StatusConflict)
		return
	}

	conn, err := upgraderPPChat.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("Upgrade error: %v", err)
		return
	}

	client := &ppchatClient{
		conn: conn,
		send: make(chan []byte, 256),
	}

	s.mu.Lock()
	if isInvitation && !time.Now().Before(expiresAt) {
		s.mu.Unlock()
		conn.Close()
		return
	}
	room = s.rooms[roomID]
	if room == nil {
		room = &Room{
			clients: make(map[*ppchatClient]bool),
		}
		s.rooms[roomID] = room
	}
	room.mu.Lock()
	if len(room.clients) >= 2 {
		room.mu.Unlock()
		s.mu.Unlock()
		conn.Close()
		return
	}
	room.clients[client] = true
	room.mu.Unlock()
	s.mu.Unlock()

	log.Printf("[Room %s] クライアントが接続しました", roomID)

	// 書き込み用 goroutine (Ping/Pong 含む)
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer func() {
			ticker.Stop()
			conn.Close()
		}()

		for {
			select {
			case message, ok := <-client.send:
				conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if !ok {
					conn.WriteMessage(websocket.CloseMessage, []byte{})
					return
				}
				if err := conn.WriteMessage(websocket.TextMessage, message); err != nil {
					return
				}
			case <-ticker.C:
				conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
					return
				}
			}
		}
	}()

	// 読み込み用 goroutine (受信パケットの転送)
	defer func() {
		s.removeClient(roomID, client)
		conn.Close()
	}()

	conn.SetReadLimit(65536)
	conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		return nil
	})

	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			break
		}
		var control struct {
			Type string `json:"type"`
			Room string `json:"room"`
		}
		if json.Unmarshal(msg, &control) == nil && control.Type == "leave" && control.Room == roomID {
			break
		}

		// ルーム内の自分以外のクライアントへリレー
		room.mu.Lock()
		for c := range room.clients {
			if c != client {
				select {
				case c.send <- msg:
				default:
					c.closeOnce.Do(func() {
						close(c.send)
					})
					delete(room.clients, c)
				}
			}
		}
		room.mu.Unlock()
	}
}
