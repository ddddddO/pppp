package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
)

const signalingStartupTimeout = 2 * time.Minute

var healthRetryDelays = []time.Duration{
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
	10 * time.Second,
}

// シグナリング用メッセージ構造体
type SignalMessage struct {
	Type      string                     `json:"type"` // "hello", "offer", "answer", "candidate"
	Room      string                     `json:"room"`
	SenderID  string                     `json:"senderId"` // 自分のID
	SDP       *webrtc.SessionDescription `json:"sdp,omitempty"`
	Candidate *webrtc.ICECandidateInit   `json:"candidate,omitempty"`
}

func main() {
	// 1. フラグの定義
	serverURL := flag.String("server", "wss://pppp-9hxy.onrender.com/ws_ppchat", "Signaling server URL.")
	roomID := flag.String("room", "room1", "Room ID to join.")
	listRooms := flag.Bool("list-rooms", false, "List active ppchat rooms and exit.")
	debug := flag.Bool("debug", false, "Output detailed logs.")
	flag.Parse()

	if *listRooms {
		if err := ensureSignalingReady(*serverURL, os.Stderr); err != nil {
			log.Fatalf("[Health] Signaling server did not become ready: %v", err)
		}
		if err := printRoomList(os.Stdout, *serverURL); err != nil {
			log.Fatalf("[Rooms] Failed to fetch room list: %v", err)
		}
		return
	}

	myID := fmt.Sprintf("peer-%d", time.Now().UnixNano())

	// 2. シグナリングサーバー (WebSocket) に接続
	if err := ensureSignalingReady(*serverURL, os.Stderr); err != nil {
		log.Fatalf("[Health] Signaling server did not become ready: %v", err)
	}
	connectURL := fmt.Sprintf("%s?room=%s", *serverURL, *roomID)
	log.Printf("[Signaling] Connecting to server: %s ...", connectURL)
	wsConn, _, err := websocket.DefaultDialer.Dial(connectURL, nil)
	if err != nil {
		log.Fatalf("[Signaling] Connection failed: %v", err)
	}
	defer wsConn.Close()
	log.Printf("[Signaling] Connected to server (my ID: %s)", myID)

	// 3. WebRTC Configuration の構築 (STUN の有無を制御)
	var iceServers []webrtc.ICEServer
	if *debug {
		log.Println("[WebRTC] Using STUN server")
	}
	iceServers = append(iceServers, webrtc.ICEServer{
		URLs: []string{"stun:stun.l.google.com:19302"},
	})
	config := webrtc.Configuration{
		ICEServers: iceServers,
	}
	peerConnection, err := webrtc.NewPeerConnection(config)
	if err != nil {
		log.Fatalf("Failed to create PeerConnection: %v", err)
	}
	defer peerConnection.Close()

	// ICE Candidate がローカルで発見されたらシグナリングサーバー経由で送信
	var writeMu sync.Mutex
	peerConnection.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			if *debug {
				log.Println("[ICE] Candidate gathering complete")
			}
			return
		}
		if *debug {
			log.Printf("[ICE] Candidate gathered: %s", c.ToJSON().Candidate)

			if cc, err := c.ToICE(); err == nil {
				log.Printf("[debug:ICE candidate] Typ: %6s, Addr: %s:%d\n", cc.Type().String(), cc.Address(), cc.Port())
			}
		}

		candidate := c.ToJSON()
		sendSignal(wsConn, &writeMu, SignalMessage{
			Type:      "candidate",
			Room:      *roomID,
			SenderID:  myID,
			Candidate: &candidate,
		})
	})

	peerConnection.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		if *debug {
			log.Printf("[ICE State] %s", state.String())
		}

		if state == webrtc.ICEConnectionStateConnected {
			pair, err := peerConnection.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
			if err == nil && pair != nil && *debug {
				log.Printf("[debug:ICE established] Local: %s:%d (%s) <==> Remote: %s:%d (%s)",
					pair.Local.Address, pair.Local.Port, pair.Local.Typ,
					pair.Remote.Address, pair.Remote.Port, pair.Remote.Typ,
				)
			}
		}
	})

	peerConnection.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if *debug {
			log.Printf("[PeerState] %s", state.String())
		}
	})

	// 4. DataChannel の準備
	// メインスレッドに DataChannel を渡すためのチャネル
	dcReady := make(chan *webrtc.DataChannel, 1)

	setupDataChannel := func(d *webrtc.DataChannel) {
		d.OnOpen(func() {
			fmt.Printf("\n==================================================\n")
			fmt.Printf("[P2P connected] Data channel '%s' is open.\n", d.Label())
			fmt.Printf("Type a message and press Enter to send it directly over P2P.\n")
			fmt.Printf("==================================================\n> ")
			// メインスレッドに通知
			dcReady <- d
		})

		d.OnMessage(func(msg webrtc.DataChannelMessage) {
			fmt.Printf("\r\033[K[Peer]: %s\n> ", string(msg.Data))
		})
	}

	// Guest 側: Host から DataChannel が届いた時のハンドラ
	peerConnection.OnDataChannel(func(d *webrtc.DataChannel) {
		setupDataChannel(d)
	})

	// 5. ロール自動決定とシグナリング処理
	var roleOnce sync.Once
	var role string

	helloTicker := time.NewTicker(2 * time.Second)

	// Tickerは最初の実行まで2秒待機してしまうため、ループに入る前に即座に1回送信する
	sendSignal(wsConn, &writeMu, SignalMessage{Type: "hello", Room: *roomID, SenderID: myID})

	go func() {
		for range helloTicker.C {
			sendSignal(wsConn, &writeMu, SignalMessage{Type: "hello", Room: *roomID, SenderID: myID})
		}
	}()

	// 受信ループ
	go func() {
		// RemoteDescription がセットされる前に届いた Candidate を保留するバッファ
		var pendingCandidates []webrtc.ICECandidateInit

		for {
			var msg SignalMessage
			err := wsConn.ReadJSON(&msg)
			if err != nil {
				log.Printf("[Signaling] Disconnected: %v", err)
				return
			}

			// 自分自身のメッセージや、別ルームのメッセージは無視
			if msg.SenderID == myID || msg.Room != *roomID {
				continue
			}

			switch msg.Type {
			case "hello":
				roleOnce.Do(func() {
					helloTicker.Stop() // 相手が見つかったので hello の定期送信を止める

					// ID の大小でロールを決定（タイブレーク）
					if myID < msg.SenderID {
						role = "host"
						log.Printf("[Role] Acting as Host (offerer; peer: %s)", msg.SenderID)

						// Hostになった時も、すれ違い防止のために相手へ hello を1回だけ返す
						sendSignal(wsConn, &writeMu, SignalMessage{Type: "hello", Room: *roomID, SenderID: myID})

						// Host は DataChannel を作成して Offer を送る
						dataChannel, err := peerConnection.CreateDataChannel("ppchat", nil)
						if err != nil {
							log.Printf("Failed to create DataChannel: %v", err)
							return
						}
						setupDataChannel(dataChannel)

						offer, err := peerConnection.CreateOffer(nil)
						if err != nil {
							log.Printf("Failed to create offer: %v", err)
							return
						}
						if err := peerConnection.SetLocalDescription(offer); err != nil {
							log.Printf("SetLocalDescription failed: %v", err)
							return
						}

						sendSignal(wsConn, &writeMu, SignalMessage{
							Type:     "offer",
							Room:     *roomID,
							SenderID: myID,
							SDP:      &offer,
						})

					} else {
						role = "guest"
						log.Printf("[Role] Acting as Guest (answerer; peer: %s)", msg.SenderID)

						// Host側に自分の存在を認識させるため、Guestになったら即座にhelloを打ち返す
						sendSignal(wsConn, &writeMu, SignalMessage{Type: "hello", Room: *roomID, SenderID: myID})
					}
				})

			case "offer":
				// hello を聞き逃して Offer が先に来てしまった場合の救済措置
				// Offer が来たということは、自分は確実に Guest なのでロールを確定させる
				roleOnce.Do(func() {
					helloTicker.Stop()
					role = "guest"
					log.Printf("[Role] Received an offer; acting as Guest (answerer; peer: %s)", msg.SenderID)
				})

				if role == "guest" && msg.SDP != nil {
					log.Println("[Guest] Offer received. Creating an answer...")
					if err := peerConnection.SetRemoteDescription(*msg.SDP); err != nil {
						log.Printf("SetRemoteDescription failed: %v", err)
						continue
					}

					// Offer (RemoteDescription) の設定が終わったので、保留していた Candidate をまとめて追加
					for _, c := range pendingCandidates {
						peerConnection.AddICECandidate(c)
					}
					pendingCandidates = nil // バッファをクリア

					answer, err := peerConnection.CreateAnswer(nil)
					if err != nil {
						log.Printf("CreateAnswer failed: %v", err)
						continue
					}
					if err := peerConnection.SetLocalDescription(answer); err != nil {
						log.Printf("SetLocalDescription failed: %v", err)
						continue
					}

					sendSignal(wsConn, &writeMu, SignalMessage{
						Type:     "answer",
						Room:     *roomID,
						SenderID: myID,
						SDP:      &answer,
					})
				}

			case "answer":
				if role == "host" && msg.SDP != nil {
					log.Println("[Host] Answer received. Establishing connection...")
					if err := peerConnection.SetRemoteDescription(*msg.SDP); err != nil {
						log.Printf("SetRemoteDescription failed: %v", err)
					}

					// Answer (RemoteDescription) の設定が終わったので、保留していた Candidate をまとめて追加
					for _, c := range pendingCandidates {
						peerConnection.AddICECandidate(c)
					}
					pendingCandidates = nil // バッファをクリア
				}

			case "candidate":
				if msg.Candidate != nil {
					// RemoteDescription がまだ無い場合はバッファに保留する
					if peerConnection.RemoteDescription() == nil {
						// log.Println("[ICE] SDP 未設定のため Candidate を保留します")
						pendingCandidates = append(pendingCandidates, *msg.Candidate)
					} else {
						if err := peerConnection.AddICECandidate(*msg.Candidate); err != nil {
							log.Printf("AddICECandidate failed: %v", err)
						}
					}
				}
			}
		}
	}()

	// 6. メインスレッドの制御
	log.Printf("[Waiting] Waiting for a peer in room '%s'...", *roomID)

	// Ctrl+C ハンドリングをバックグラウンド化
	go func() {
		sigChan := make(chan os.Signal, 1)
		signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
		<-sigChan
		fmt.Println("\nExiting.")
		os.Exit(0)
	}()

	// DataChannel が開通するまでここで待機
	dc := <-dcReady

	// 開通後はメインスレッドで標準入力を監視（Pion のイベントループをブロックしないため）
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		text := strings.TrimSpace(scanner.Text())
		if text != "" {
			if err := dc.SendText(text); err != nil {
				log.Printf("P2P send error: %v", err)
			}
		}
		fmt.Print("> ")
	}
	if err := scanner.Err(); err != nil {
		log.Printf("Failed to read from standard input: %v", err)
	}
}

// シグナリングサーバーへ JSON メッセージを送信
func sendSignal(ws *websocket.Conn, writeMu *sync.Mutex, msg SignalMessage) {
	writeMu.Lock()
	defer writeMu.Unlock()
	if err := ws.WriteJSON(msg); err != nil {
		log.Printf("[Signaling] Send error: %v", err)
	}
}

type roomInfo struct {
	Room      string `json:"room"`
	Connected int    `json:"connected"`
	Available bool   `json:"available"`
}

func printRoomList(out io.Writer, signalingURL string) error {
	endpoint, err := roomListEndpoint(signalingURL)
	if err != nil {
		return err
	}

	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Get(endpoint)
	if err != nil {
		return fmt.Errorf("GET %s: %w", endpoint, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s returned %s", endpoint, response.Status)
	}

	var rooms []roomInfo
	if err := json.NewDecoder(response.Body).Decode(&rooms); err != nil {
		return fmt.Errorf("decode room list: %w", err)
	}

	if len(rooms) == 0 {
		_, err := fmt.Fprintln(out, "No active rooms.")
		return err
	}
	if _, err := fmt.Fprintln(out, "ROOM\tSTATUS\tCLIENTS"); err != nil {
		return err
	}
	for _, room := range rooms {
		status := "Full"
		if room.Available {
			status = "Available"
		}
		if _, err := fmt.Fprintf(out, "%s\t%s\t%d/2\n", room.Room, status, room.Connected); err != nil {
			return err
		}
	}
	return nil
}

func roomListEndpoint(signalingURL string) (string, error) {
	return httpEndpoint(signalingURL, "/api/ppchat/rooms", "/ws_ppchat")
}

func healthEndpoint(signalingURL string) (string, error) {
	return httpEndpoint(signalingURL, "/healthz", "/ws_ppchat", "/ws_pingpong")
}

func httpEndpoint(signalingURL, endpointPath string, websocketPaths ...string) (string, error) {
	u, err := url.Parse(signalingURL)
	if err != nil {
		return "", fmt.Errorf("parse signaling URL: %w", err)
	}
	switch u.Scheme {
	case "ws":
		u.Scheme = "http"
	case "wss":
		u.Scheme = "https"
	default:
		return "", fmt.Errorf("signaling URL scheme must be ws or wss")
	}
	websocketPath := ""
	for _, candidate := range websocketPaths {
		if strings.HasSuffix(u.Path, candidate) {
			websocketPath = candidate
			break
		}
	}
	if websocketPath == "" {
		return "", fmt.Errorf("signaling URL path must end with %s", strings.Join(websocketPaths, " or "))
	}
	u.Path = strings.TrimSuffix(u.Path, websocketPath) + endpointPath
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func ensureSignalingReady(signalingURL string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), signalingStartupTimeout)
	defer cancel()
	return waitForSignalingServer(ctx, signalingURL, out, healthRetryDelays)
}

func waitForSignalingServer(ctx context.Context, signalingURL string, out io.Writer, retryDelays []time.Duration) error {
	if len(retryDelays) == 0 {
		return fmt.Errorf("health check retry schedule is empty")
	}
	endpoint, err := healthEndpoint(signalingURL)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 10 * time.Second}
	attempt := 0
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return fmt.Errorf("create health check request: %w", err)
		}
		response, requestErr := client.Do(request)
		if requestErr == nil {
			response.Body.Close()
			if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices {
				if _, err := fmt.Fprintln(out, "[Health] Signaling server is ready."); err != nil {
					return fmt.Errorf("write health check status: %w", err)
				}
				return nil
			}
			requestErr = fmt.Errorf("health check returned %s", response.Status)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}

		delay := retryDelays[len(retryDelays)-1]
		if attempt < len(retryDelays) {
			delay = retryDelays[attempt]
		}
		attempt++
		if _, err := fmt.Fprintf(out, "[Health] Signaling server is starting (%v); retrying in %s.\n", requestErr, delay); err != nil {
			return fmt.Errorf("write health check status: %w", err)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
