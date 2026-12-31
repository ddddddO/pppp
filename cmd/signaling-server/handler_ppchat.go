package main

import (
	"encoding/json"
	"log"
	"net/http"
	"sort"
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
	mu    sync.RWMutex
	rooms map[string]*Room
}

type ppchatRoomInfo struct {
	Room      string `json:"room"`
	Connected int    `json:"connected"`
	Available bool   `json:"available"`
}

func NewPPChatSignalingServer() *ppchatSignalingServer {
	return &ppchatSignalingServer{
		rooms: make(map[string]*Room),
	}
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
	w.Header().Add("Vary", "Origin")
	origin := r.Header.Get("Origin")
	switch origin {
	case "https://ddddddo.github.io", "http://localhost:8080", "http://127.0.0.1:8080":
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.Header().Set("Access-Control-Max-Age", "600")
	}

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
