package main

import (
	"log"
	"net/http"
	"os"
	"sync"

	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

type Client struct {
	conn *websocket.Conn
	peer *Client
	role string
}

var (
	mutex         sync.Mutex
	waitingClient *Client
)

func handleWSPingPong(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Println("Upgrade err:", err)
		return
	}

	client := &Client{conn: conn}

	mutex.Lock()
	if waitingClient == nil {
		// 1名目: Host
		client.role = "host"
		waitingClient = client
		mutex.Unlock()

		log.Println("Client A connected (Host), waiting for peer...")
		conn.WriteJSON(map[string]string{"type": "paired", "role": "host"})
	} else {
		// 2名目: Joiner
		client.role = "joiner"
		peer := waitingClient
		waitingClient = nil
		mutex.Unlock()

		client.peer = peer
		peer.peer = client

		log.Println("Client B connected (Joiner), pairing complete!")

		// 両者に通知
		peer.conn.WriteJSON(map[string]string{"type": "paired", "role": "host"})
		client.conn.WriteJSON(map[string]string{"type": "paired", "role": "joiner"})
	}

	// メッセージの中継（WebRTCシグナリングデータのパススルー）
	defer func() {
		conn.Close()
		mutex.Lock()
		if waitingClient == client {
			waitingClient = nil
		}
		if client.peer != nil {
			peer := client.peer
			client.peer = nil
			peer.peer = nil
			peer.role = "host"
			waitingClient = peer
			_ = peer.conn.WriteJSON(map[string]string{"type": "peer_left"})
		}
		mutex.Unlock()
	}()

	for {
		var msg map[string]any
		if err := conn.ReadJSON(&msg); err != nil {
			break
		}
		// 相手へシグナリングメッセージをそのまま転送
		if client.peer != nil {
			client.peer.conn.WriteJSON(msg)
		}
	}
}

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8081"
	}

	http.HandleFunc("/ws_pingpong", handleWSPingPong)
	http.HandleFunc("/healthz", handleHealth)
	ppchatSignalingServer, err := NewPPChatSignalingServer()
	if err != nil {
		log.Fatalf("Failed to initialize ppchat signaling server: %v", err)
	}
	http.HandleFunc("/ws_ppchat", ppchatSignalingServer.handleWSPPChat)
	http.HandleFunc("/api/ppchat/rooms", ppchatSignalingServer.handlePPChatRooms)
	http.HandleFunc("/api/ppchat/invitations", ppchatSignalingServer.handlePPChatInvitations)

	log.Printf("Signaling server listening on :%s...", port)
	if err := http.ListenAndServe(":"+port, nil); err != nil {
		log.Fatal(err)
	}
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET, OPTIONS")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte("ok\n")); err != nil {
		log.Printf("Failed to write health check response: %v", err)
	}
}
