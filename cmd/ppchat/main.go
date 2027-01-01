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
const defaultPPChatWebURL = "https://ddddddo.github.io/pppp/ppchat/"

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
	createInvite := flag.Bool("invite", false, "Create an invite link and join its private room.")
	inviteURL := flag.String("invite-url", "", "Join a private room using its invitation URL.")
	webURL := flag.String("web-url", defaultPPChatWebURL, "ppChat web URL used to build the invite link.")
	debug := flag.Bool("debug", false, "Output detailed logs.")
	flag.Parse()

	if *createInvite && *inviteURL != "" {
		log.Fatal("Use either -invite or -invite-url, not both.")
	}
	if *listRooms && (*createInvite || *inviteURL != "") {
		log.Fatal("-list-rooms cannot be combined with invitation flags.")
	}
	if *createInvite {
		if _, err := invitationURL(*webURL, "room"); err != nil {
			log.Fatalf("[Invite] Invalid ppChat web URL: %v", err)
		}
	}
	inviteRoomID := ""
	if *inviteURL != "" {
		var err error
		inviteRoomID, err = roomFromInvitationURL(*inviteURL)
		if err != nil {
			log.Fatalf("[Invite] Invalid invitation URL: %v", err)
		}
	}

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
	if *createInvite {
		invitation, err := createInvitation(*serverURL)
		if err != nil {
			log.Fatalf("[Invite] Failed to create invitation: %v", err)
		}
		*roomID = invitation.Room
		link, err := invitationURL(*webURL, invitation.Room)
		if err != nil {
			log.Fatalf("[Invite] Failed to build invitation URL: %v", err)
		}
		if _, err := fmt.Fprintf(os.Stdout, "[Invite] Link (valid until %s):\n%s\n", invitation.ExpiresAt.Local().Format(time.RFC3339), link); err != nil {
			log.Fatalf("[Invite] Failed to print invitation link: %v", err)
		}
	}
	if inviteRoomID != "" {
		invitation, err := validateInvitation(*serverURL, inviteRoomID)
		if err != nil {
			log.Fatalf("[Invite] Could not join invitation: %v", err)
		}
		*roomID = invitation.Room
	}
	connectURL := fmt.Sprintf("%s?room=%s", *serverURL, *roomID)
	log.Printf("[Signaling] Connecting to server: %s ...", connectURL)
	wsConn, _, err := websocket.DefaultDialer.Dial(connectURL, nil)
	if err != nil {
		log.Fatalf("[Signaling] Connection failed: %v", err)
	}
	log.Printf("[Signaling] Connected to server (my ID: %s)", myID)

	// 3. WebRTC Configuration の構築
	if *debug {
		log.Println("[WebRTC] Using STUN server")
	}
	config := webrtc.Configuration{
		ICEServers: []webrtc.ICEServer{{URLs: []string{"stun:stun.l.google.com:19302"}}},
	}
	var writeMu sync.Mutex
	defer func() {
		_ = wsConn.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, "client exiting"),
			time.Now().Add(time.Second),
		)
		_ = wsConn.Close()
	}()
	peerConnection, err := webrtc.NewPeerConnection(config)
	if err != nil {
		log.Fatalf("Failed to create PeerConnection: %v", err)
	}
	defer func() {
		if peerConnection != nil {
			peerConnection.Close()
		}
	}()

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	type candidateEvent struct {
		peer      *webrtc.PeerConnection
		candidate webrtc.ICECandidateInit
	}
	type dataChannelEvent struct {
		peer    *webrtc.PeerConnection
		channel *webrtc.DataChannel
	}
	type inputEvent struct {
		text string
		err  error
		done bool
	}

	candidates := make(chan candidateEvent, 64)
	openedChannels := make(chan dataChannelEvent, 4)
	incomingSignals := make(chan SignalMessage)
	signalingErrors := make(chan error, 1)
	var activeDataChannel *webrtc.DataChannel
	var pendingCandidates []webrtc.ICECandidateInit
	role := ""

	setupDataChannel := func(pc *webrtc.PeerConnection, channel *webrtc.DataChannel) {
		channel.OnOpen(func() {
			select {
			case openedChannels <- dataChannelEvent{peer: pc, channel: channel}:
			default:
			}
		})
		channel.OnMessage(func(msg webrtc.DataChannelMessage) {
			fmt.Printf("\r\033[K[Peer]: %s\n> ", string(msg.Data))
		})
	}

	newPeerConnection := func() (*webrtc.PeerConnection, error) {
		pc, err := webrtc.NewPeerConnection(config)
		if err != nil {
			return nil, err
		}
		pc.OnICECandidate(func(candidate *webrtc.ICECandidate) {
			if candidate == nil {
				if *debug {
					log.Println("[ICE] Candidate gathering complete")
				}
				return
			}
			if *debug {
				log.Printf("[ICE] Candidate gathered: %s", candidate.ToJSON().Candidate)
			}
			select {
			case candidates <- candidateEvent{peer: pc, candidate: candidate.ToJSON()}:
			default:
				log.Printf("[ICE] Dropped candidate because the signaling queue is full")
			}
		})
		pc.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
			if *debug {
				log.Printf("[ICE State] %s", state.String())
			}
		})
		pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
			if *debug {
				log.Printf("[PeerState] %s", state.String())
			}
		})
		pc.OnDataChannel(func(channel *webrtc.DataChannel) {
			setupDataChannel(pc, channel)
		})
		return pc, nil
	}

	peerConnection, err = newPeerConnection()
	if err != nil {
		log.Fatalf("Failed to create PeerConnection: %v", err)
	}

	go func() {
		for {
			var message SignalMessage
			if err := wsConn.ReadJSON(&message); err != nil {
				select {
				case signalingErrors <- err:
				default:
				}
				return
			}
			select {
			case incomingSignals <- message:
			case <-ctx.Done():
				return
			}
		}
	}()

	helloTicker := time.NewTicker(2 * time.Second)
	defer helloTicker.Stop()
	sendHello := func() {
		sendSignal(wsConn, &writeMu, SignalMessage{Type: "hello", Room: *roomID, SenderID: myID})
	}
	sendHello()
	log.Printf("[Waiting] Waiting for a peer in room '%s'...", *roomID)

	var input <-chan inputEvent
	startInput := func() {
		if input != nil {
			return
		}
		lines := make(chan inputEvent)
		input = lines
		go func() {
			scanner := bufio.NewScanner(os.Stdin)
			for scanner.Scan() {
				select {
				case lines <- inputEvent{text: strings.TrimSpace(scanner.Text())}:
				case <-ctx.Done():
					return
				}
			}
			select {
			case lines <- inputEvent{err: scanner.Err(), done: true}:
			case <-ctx.Done():
			}
		}()
	}

	for {
		select {
		case <-ctx.Done():
			fmt.Println("\nExiting.")
			return
		case err := <-signalingErrors:
			log.Printf("[Signaling] Disconnected: %v", err)
			return
		case <-helloTicker.C:
			if role == "" {
				sendHello()
			}
		case event := <-candidates:
			if event.peer == peerConnection {
				candidate := event.candidate
				sendSignal(wsConn, &writeMu, SignalMessage{
					Type:      "candidate",
					Room:      *roomID,
					SenderID:  myID,
					Candidate: &candidate,
				})
			}
		case event := <-openedChannels:
			if event.peer != peerConnection {
				continue
			}
			activeDataChannel = event.channel
			fmt.Printf("\n==================================================\n")
			fmt.Printf("[P2P connected] Data channel '%s' is open.\n", event.channel.Label())
			fmt.Printf("Type a message and press Enter to send it directly over P2P.\n")
			fmt.Printf("==================================================\n> ")
			startInput()
		case event := <-input:
			if event.done {
				if event.err != nil {
					log.Printf("Failed to read from standard input: %v", event.err)
				}
				return
			}
			if event.text != "" {
				if activeDataChannel == nil || activeDataChannel.ReadyState() != webrtc.DataChannelStateOpen {
					fmt.Print("\n[Chat] No peer is connected; message not sent.\n> ")
					continue
				}
				if err := activeDataChannel.SendText(event.text); err != nil {
					log.Printf("P2P send error: %v", err)
				}
			}
			fmt.Print("> ")
		case message := <-incomingSignals:
			if message.SenderID == myID || message.Room != *roomID {
				continue
			}
			switch message.Type {
			case "peer_left":
				log.Println("[Room] Peer left. Waiting for another peer...")
				activeDataChannel = nil
				peerConnection.Close()
				peerConnection, err = newPeerConnection()
				if err != nil {
					log.Printf("Failed to recreate PeerConnection: %v", err)
					return
				}
				role = ""
				pendingCandidates = nil
				sendHello()
			case "hello":
				if role != "" {
					continue
				}
				if myID < message.SenderID {
					role = "host"
					log.Printf("[Role] Acting as Host (offerer; peer: %s)", message.SenderID)
					sendHello()
					channel, err := peerConnection.CreateDataChannel("ppchat", nil)
					if err != nil {
						log.Printf("Failed to create DataChannel: %v", err)
						continue
					}
					setupDataChannel(peerConnection, channel)
					offer, err := peerConnection.CreateOffer(nil)
					if err != nil {
						log.Printf("Failed to create offer: %v", err)
						continue
					}
					if err := peerConnection.SetLocalDescription(offer); err != nil {
						log.Printf("SetLocalDescription failed: %v", err)
						continue
					}
					sendSignal(wsConn, &writeMu, SignalMessage{
						Type:     "offer",
						Room:     *roomID,
						SenderID: myID,
						SDP:      &offer,
					})
				} else {
					role = "guest"
					log.Printf("[Role] Acting as Guest (answerer; peer: %s)", message.SenderID)
					sendHello()
				}
			case "offer":
				if role == "" {
					role = "guest"
					log.Printf("[Role] Received an offer; acting as Guest (answerer; peer: %s)", message.SenderID)
				}
				if role != "guest" || message.SDP == nil {
					continue
				}
				log.Println("[Guest] Offer received. Creating an answer...")
				if err := peerConnection.SetRemoteDescription(*message.SDP); err != nil {
					log.Printf("SetRemoteDescription failed: %v", err)
					continue
				}
				for _, candidate := range pendingCandidates {
					if err := peerConnection.AddICECandidate(candidate); err != nil {
						log.Printf("AddICECandidate failed: %v", err)
					}
				}
				pendingCandidates = nil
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
			case "answer":
				if role != "host" || message.SDP == nil {
					continue
				}
				log.Println("[Host] Answer received. Establishing connection...")
				if err := peerConnection.SetRemoteDescription(*message.SDP); err != nil {
					log.Printf("SetRemoteDescription failed: %v", err)
					continue
				}
				for _, candidate := range pendingCandidates {
					if err := peerConnection.AddICECandidate(candidate); err != nil {
						log.Printf("AddICECandidate failed: %v", err)
					}
				}
				pendingCandidates = nil
			case "candidate":
				if message.Candidate == nil {
					continue
				}
				if peerConnection.RemoteDescription() == nil {
					pendingCandidates = append(pendingCandidates, *message.Candidate)
				} else if err := peerConnection.AddICECandidate(*message.Candidate); err != nil {
					log.Printf("AddICECandidate failed: %v", err)
				}
			}
		}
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

type invitationInfo struct {
	Room      string    `json:"room"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func createInvitation(signalingURL string) (invitationInfo, error) {
	endpoint, err := invitationEndpoint(signalingURL)
	if err != nil {
		return invitationInfo{}, err
	}
	request, err := http.NewRequest(http.MethodPost, endpoint, nil)
	if err != nil {
		return invitationInfo{}, fmt.Errorf("create invitation request: %w", err)
	}
	return requestInvitation(request)
}

func validateInvitation(signalingURL, roomID string) (invitationInfo, error) {
	endpoint, err := invitationEndpoint(signalingURL)
	if err != nil {
		return invitationInfo{}, err
	}
	request, err := http.NewRequest(http.MethodGet, endpoint+"?room="+url.QueryEscape(roomID), nil)
	if err != nil {
		return invitationInfo{}, fmt.Errorf("create invitation validation request: %w", err)
	}
	return requestInvitation(request)
}

func invitationEndpoint(signalingURL string) (string, error) {
	return httpEndpoint(signalingURL, "/api/ppchat/invitations", "/ws_ppchat")
}

func requestInvitation(request *http.Request) (invitationInfo, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return invitationInfo{}, fmt.Errorf("%s %s: %w", request.Method, request.URL, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return invitationInfo{}, fmt.Errorf("%s %s returned %s", request.Method, request.URL, response.Status)
	}

	var invitation invitationInfo
	if err := json.NewDecoder(response.Body).Decode(&invitation); err != nil {
		return invitationInfo{}, fmt.Errorf("decode invitation response: %w", err)
	}
	return invitation, nil
}

func roomFromInvitationURL(inviteURL string) (string, error) {
	parsed, err := url.ParseRequestURI(inviteURL)
	if err != nil {
		return "", fmt.Errorf("parse URL: %w", err)
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return "", fmt.Errorf("URL scheme must be http or https")
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("URL must include a host")
	}
	roomID := parsed.Query().Get("room")
	if roomID == "" {
		return "", fmt.Errorf("URL is missing the room query parameter")
	}
	return roomID, nil
}

func invitationURL(webURL, roomID string) (string, error) {
	parsed, err := url.Parse(webURL)
	if err != nil {
		return "", fmt.Errorf("parse ppChat web URL: %w", err)
	}
	if (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return "", fmt.Errorf("ppChat web URL must be an absolute http or https URL")
	}
	query := parsed.Query()
	query.Set("room", roomID)
	parsed.RawQuery = query.Encode()
	parsed.Fragment = ""
	return parsed.String(), nil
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
	if _, err := fmt.Fprintf(out, "[Health] Checking signaling server at %s...\n", endpoint); err != nil {
		return fmt.Errorf("write initial health check status: %w", err)
	}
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
