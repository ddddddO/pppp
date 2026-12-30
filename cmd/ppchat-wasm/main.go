//go:build js && wasm

package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"syscall/js"
	"time"
)

const (
	defaultSignalingURL = "wss://pppp-9hxy.onrender.com/ws_ppchat"
	healthCheckURL      = "https://pppp-9hxy.onrender.com/healthz"
	roomsAPIURL         = "https://pppp-9hxy.onrender.com/api/ppchat/rooms"
	defaultRoom         = "room1"

	healthCheckTimeout   = 2 * time.Minute
	healthRequestTimeout = 10 * time.Second
)

var healthRetryDelays = []int{2000, 4000, 8000, 10000}

type roomInfo struct {
	Room      string `json:"room"`
	Connected int    `json:"connected"`
	Available bool   `json:"available"`
}

var (
	document           js.Value
	statusElement      js.Value
	roomListStatus     js.Value
	roomList           js.Value
	roomInput          js.Value
	connectButton      js.Value
	messageInput       js.Value
	sendButton         js.Value
	refreshRoomsButton js.Value
	retryHealthButton  js.Value
	messages           js.Value
	webSocket          js.Value
	peerConnection     js.Value
	dataChannel        js.Value
	helloInterval      js.Value
	helloTimer         js.Func
	myID               string
	roomID             string
	role               string
	remoteDescSet      bool
	pendingICE         []js.Value
	callbacks          []js.Func
	roomFetchPending   bool
	roomFetchResolved  js.Func
	roomFetchRejected  js.Func
	roomJSONResolved   js.Func
	roomJSONRejected   js.Func
	healthActive       bool
	healthStartedAt    float64
	healthAttempt      int
	healthRunID        int
	healthTargets      []js.Value
	healthWaiters      []func()
)

func main() {
	document = js.Global().Get("document")
	statusElement = document.Call("getElementById", "status")
	roomInput = document.Call("getElementById", "room")
	connectButton = document.Call("getElementById", "connect")
	messageInput = document.Call("getElementById", "message")
	sendButton = document.Call("getElementById", "send")
	messages = document.Call("getElementById", "messages")
	roomListStatus = document.Call("getElementById", "room-list-status")
	roomList = document.Call("getElementById", "rooms")
	refreshRoomsButton = document.Call("getElementById", "refresh-rooms")
	retryHealthButton = document.Call("getElementById", "retry-health")

	query := js.Global().Get("URLSearchParams").New(js.Global().Get("location").Get("search"))
	if query.Call("has", "room").Bool() {
		roomInput.Set("value", query.Call("get", "room").String())
	} else {
		roomInput.Set("value", defaultRoom)
	}

	connectButton.Set("onclick", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		connect()
		return nil
	})))
	sendButton.Set("onclick", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		sendChat()
		return nil
	})))
	messageInput.Set("onkeydown", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		event := args[0]
		if event.Get("key").String() == "Enter" {
			event.Call("preventDefault")
			sendChat()
		}
		return nil
	})))
	refreshRoomsButton.Set("onclick", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		refreshRooms()
		return nil
	})))
	retryHealthButton.Set("onclick", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		startHealthCheck()
		return nil
	})))
	roomList.Set("onclick", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		target := args[0].Get("target").Call("closest", "button[data-room]")
		if target.IsNull() || target.IsUndefined() || target.Get("disabled").Bool() || connectButton.Get("disabled").Bool() {
			return nil
		}
		roomInput.Set("value", target.Call("getAttribute", "data-room").String())
		connect()
		return nil
	})))

	setStatus("Choose a room and connect.")
	messageInput.Set("disabled", true)
	sendButton.Set("disabled", true)
	setupRoomListCallbacks()
	refreshRooms()
	<-make(chan struct{})
}

func keep(callback js.Func) js.Func {
	callbacks = append(callbacks, callback)
	return callback
}

func setStatus(status string) {
	statusElement.Set("textContent", status)
}

func refreshRooms() {
	if roomFetchPending {
		return
	}
	roomFetchPending = true
	roomListStatus.Set("textContent", "Loading room list...")
	ensureServerReady(roomListStatus, fetchRoomList)
}

func fetchRoomList() {
	fetchOptions := js.ValueOf(map[string]any{"cache": "no-store"})
	promise := js.Global().Call("fetch", roomsAPIURL, fetchOptions)
	promise.Call("then", roomFetchResolved, roomFetchRejected)
}

func ensureServerReady(statusTarget js.Value, done func()) {
	healthTargets = append(healthTargets, statusTarget)
	healthWaiters = append(healthWaiters, done)
	if !healthActive {
		startHealthCheck()
	}
}

func startHealthCheck() {
	if healthActive {
		return
	}
	healthActive = true
	healthStartedAt = js.Global().Get("Date").Call("now").Float()
	healthAttempt = 0
	healthRunID++
	retryHealthButton.Set("hidden", true)
	setHealthStatus("Waking up the signaling server...")
	pollHealth(healthRunID)
}

func pollHealth(runID int) {
	if runID != healthRunID || !healthActive {
		return
	}
	elapsed := js.Global().Get("Date").Call("now").Float() - healthStartedAt
	if elapsed >= float64(healthCheckTimeout/time.Millisecond) {
		healthActive = false
		setHealthStatus("The signaling server did not start within 2 minutes. Retry the check.")
		retryHealthButton.Set("hidden", false)
		return
	}

	controller := js.Global().Get("AbortController").New()
	fetchOptions := js.ValueOf(map[string]any{
		"cache":  "no-store",
		"signal": controller.Get("signal"),
	})
	promise := js.Global().Call("fetch", healthCheckURL, fetchOptions)
	requestTimeout := js.Global().Call("setTimeout", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		controller.Call("abort")
		return nil
	})), int(healthRequestTimeout/time.Millisecond))
	resolved := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		js.Global().Call("clearTimeout", requestTimeout)
		if runID != healthRunID || !healthActive {
			return nil
		}
		response := args[0]
		if response.Get("ok").Bool() {
			healthActive = false
			retryHealthButton.Set("hidden", true)
			waiters := healthWaiters
			healthWaiters = nil
			healthTargets = nil
			for _, waiter := range waiters {
				waiter()
			}
			return nil
		}
		scheduleHealthRetry(runID, fmt.Sprintf("HTTP %d", response.Get("status").Int()))
		return nil
	}))
	rejected := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		js.Global().Call("clearTimeout", requestTimeout)
		if runID == healthRunID && healthActive {
			scheduleHealthRetry(runID, "network error")
		}
		return nil
	}))
	promise.Call("then", resolved, rejected)
}

func scheduleHealthRetry(runID int, reason string) {
	delay := healthRetryDelays[len(healthRetryDelays)-1]
	if healthAttempt < len(healthRetryDelays) {
		delay = healthRetryDelays[healthAttempt]
	}
	healthAttempt++
	setHealthStatus(fmt.Sprintf("Signaling server is starting (%s). Retrying in %d seconds...", reason, delay/1000))
	timer := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		pollHealth(runID)
		return nil
	}))
	js.Global().Call("setTimeout", timer, delay)
}

func setHealthStatus(status string) {
	for _, target := range healthTargets {
		target.Set("textContent", status)
	}
}

func setupRoomListCallbacks() {
	roomFetchResolved = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		response := args[0]
		if !response.Get("ok").Bool() {
			roomFetchPending = false
			roomListStatus.Set("textContent", fmt.Sprintf("Failed to load rooms (HTTP %d).", response.Get("status").Int()))
			return nil
		}
		response.Call("json").Call("then", roomJSONResolved, roomJSONRejected)
		return nil
	}))
	roomFetchRejected = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		roomFetchPending = false
		roomListStatus.Set("textContent", "Could not load rooms. Check the server or your network connection.")
		return nil
	}))
	roomJSONResolved = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		roomFetchPending = false
		encoded := js.Global().Get("JSON").Call("stringify", args[0]).String()
		var rooms []roomInfo
		if err := json.Unmarshal([]byte(encoded), &rooms); err != nil {
			roomListStatus.Set("textContent", "Could not read the room list response.")
			return nil
		}
		renderRooms(rooms)
		return nil
	}))
	roomJSONRejected = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		roomFetchPending = false
		roomListStatus.Set("textContent", "Could not read the room list response.")
		return nil
	}))
}

func renderRooms(rooms []roomInfo) {
	for roomList.Get("firstChild").Truthy() {
		roomList.Call("removeChild", roomList.Get("firstChild"))
	}
	if len(rooms) == 0 {
		roomListStatus.Set("textContent", "There are no active rooms.")
		return
	}

	for _, room := range rooms {
		item := document.Call("createElement", "li")
		name := document.Call("createElement", "span")
		name.Set("textContent", room.Room)
		status := document.Call("createElement", "span")
		status.Get("classList").Call("add", "room-status")
		if room.Available {
			status.Set("textContent", fmt.Sprintf("Waiting (%d/2 · available)", room.Connected))
			status.Get("classList").Call("add", "available")
		} else {
			status.Set("textContent", fmt.Sprintf("Full (%d/2)", room.Connected))
			status.Get("classList").Call("add", "full")
		}
		selectButton := document.Call("createElement", "button")
		selectButton.Set("type", "button")
		selectButton.Set("textContent", "Connect")
		selectButton.Call("setAttribute", "data-room", room.Room)
		selectButton.Set("disabled", !room.Available)

		item.Call("appendChild", name)
		item.Call("appendChild", status)
		item.Call("appendChild", selectButton)
		roomList.Call("appendChild", item)
	}
	roomListStatus.Set("textContent", fmt.Sprintf("%d active room(s)", len(rooms)))
}

func connect() {
	roomID = strings.TrimSpace(roomInput.Get("value").String())
	if roomID == "" {
		setStatus("Enter a room name.")
		return
	}
	if !peerConnection.IsUndefined() && !peerConnection.IsNull() {
		peerConnection.Call("close")
	}
	dataChannel = js.Undefined()
	roomInput.Set("disabled", true)
	connectButton.Set("disabled", true)
	messageInput.Set("disabled", true)
	sendButton.Set("disabled", true)
	myID = fmt.Sprintf("web-%d", time.Now().UnixNano())
	role = ""
	remoteDescSet = false
	pendingICE = nil
	ensureServerReady(statusElement, connectToSignaling)
}

func connectToSignaling() {
	setStatus("Connecting to the signaling server...")
	connectURL := defaultSignalingURL + "?room=" + url.QueryEscape(roomID)
	webSocket = js.Global().Get("WebSocket").New(connectURL)
	webSocket.Set("onopen", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		setStatus("Waiting for a peer...")
		sendSignal("hello", "", js.Undefined())
		helloTimer = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
			if role == "" && webSocket.Get("readyState").Int() == 1 {
				sendSignal("hello", "", js.Undefined())
			}
			return nil
		}))
		helloInterval = js.Global().Call("setInterval", helloTimer, 2000)
		return nil
	})))
	webSocket.Set("onmessage", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		handleSignal(args[0].Get("data").String())
		return nil
	})))
	webSocket.Set("onerror", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		setStatus("Could not connect to the signaling server.")
		enableReconnect()
		return nil
	})))
	webSocket.Set("onclose", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		stopHello()
		setStatus("Signaling connection closed. Check the room and reconnect.")
		enableReconnect()
		return nil
	})))
}

func enableReconnect() {
	roomInput.Set("disabled", false)
	connectButton.Set("disabled", false)
	messageInput.Set("disabled", true)
	sendButton.Set("disabled", true)
}

func handleSignal(raw string) {
	message := js.Global().Get("JSON").Call("parse", raw)
	if senderID := message.Get("senderId"); !senderID.IsUndefined() && senderID.String() == myID {
		return
	}

	switch message.Get("type").String() {
	case "hello":
		if role != "" {
			return
		}
		peerID := message.Get("senderId").String()
		if myID < peerID {
			role = "host"
			setStatus("Peer found. Starting connection as host...")
			createPeerConnection()
			sendSignal("hello", "", js.Undefined())
			startOffer()
		} else {
			role = "guest"
			setStatus("Peer found. Waiting for an offer from the host...")
			createPeerConnection()
			sendSignal("hello", "", js.Undefined())
		}
	case "offer":
		if role == "" {
			role = "guest"
			stopHello()
			setStatus("Offer received. Creating an answer...")
			createPeerConnection()
		}
		if role == "guest" && !message.Get("sdp").IsUndefined() {
			handleOffer(message.Get("sdp"))
		}
	case "answer":
		if role == "host" && !message.Get("sdp").IsUndefined() {
			setRemoteDescription(message.Get("sdp"), func() {
				setNegotiationStatus()
				drainPendingICE()
			})
		}
	case "candidate":
		candidate := message.Get("candidate")
		if candidate.IsUndefined() || candidate.IsNull() {
			return
		}
		if !remoteDescSet {
			pendingICE = append(pendingICE, candidate)
		} else {
			addICECandidate(candidate)
		}
	}
}

func createPeerConnection() {
	configuration := js.ValueOf(map[string]any{
		"iceServers": []any{
			map[string]any{"urls": "stun:stun.l.google.com:19302"},
		},
	})
	peerConnection = js.Global().Get("RTCPeerConnection").New(configuration)
	peerConnection.Set("onicecandidate", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		candidate := args[0].Get("candidate")
		if !candidate.IsNull() && !candidate.IsUndefined() {
			sendSignal("candidate", "candidate", candidate)
		}
		return nil
	})))
	peerConnection.Set("oniceconnectionstatechange", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		state := peerConnection.Get("iceConnectionState").String()
		if state == "connected" || state == "completed" {
			setStatus("P2P connection established.")
		} else if state == "failed" {
			setStatus("P2P connection failed. This network may require a TURN server, which is not currently supported.")
		} else if state == "disconnected" {
			setStatus("P2P connection temporarily disconnected.")
		}
		return nil
	})))
	peerConnection.Set("ondatachannel", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		setupDataChannel(args[0].Get("channel"))
		return nil
	})))
}

func setNegotiationStatus() {
	if !dataChannel.IsUndefined() && !dataChannel.IsNull() && dataChannel.Get("readyState").String() == "open" {
		setStatus("P2P chat connected.")
		return
	}
	if !peerConnection.IsUndefined() && !peerConnection.IsNull() {
		state := peerConnection.Get("iceConnectionState").String()
		if state == "connected" || state == "completed" {
			setStatus("P2P connection established.")
			return
		}
	}
	setStatus("Checking ICE connection...")
}

func startOffer() {
	dataChannel = peerConnection.Call("createDataChannel", "ppchat")
	setupDataChannel(dataChannel)
	setStatus("Creating offer...")
	promise := peerConnection.Call("createOffer")
	then(promise, func(offer js.Value) {
		setStatus("Offer created. Setting local description...")
		setLocalDescription(offer, func() {
			sendSignal("offer", "sdp", sessionDescriptionJSON(peerConnection.Get("localDescription")))
			setStatus("Offer sent. Waiting for an answer...")
		})
	})
}

func handleOffer(offer js.Value) {
	setRemoteDescription(offer, func() {
		drainPendingICE()
		promise := peerConnection.Call("createAnswer")
		then(promise, func(answer js.Value) {
			setLocalDescription(answer, func() {
				sendSignal("answer", "sdp", sessionDescriptionJSON(peerConnection.Get("localDescription")))
				setNegotiationStatus()
			})
		})
	})
}

func sessionDescriptionJSON(description js.Value) js.Value {
	result := js.Global().Get("Object").New()
	result.Set("type", description.Get("type"))
	result.Set("sdp", description.Get("sdp"))
	return result
}

func setLocalDescription(description js.Value, done func()) {
	then(peerConnection.Call("setLocalDescription", description), func(js.Value) {
		done()
	})
}

func setRemoteDescription(description js.Value, done func()) {
	then(peerConnection.Call("setRemoteDescription", description), func(js.Value) {
		remoteDescSet = true
		done()
	})
}

func drainPendingICE() {
	for _, candidate := range pendingICE {
		addICECandidate(candidate)
	}
	pendingICE = nil
}

func addICECandidate(candidate js.Value) {
	iceCandidate := js.Global().Get("RTCIceCandidate").New(candidate)
	then(peerConnection.Call("addIceCandidate", iceCandidate), func(js.Value) {})
}

func setupDataChannel(channel js.Value) {
	dataChannel = channel
	dataChannel.Set("onopen", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		setStatus("P2P chat connected.")
		messageInput.Set("disabled", false)
		sendButton.Set("disabled", false)
		messageInput.Call("focus")
		return nil
	})))
	dataChannel.Set("onclose", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		messageInput.Set("disabled", true)
		sendButton.Set("disabled", true)
		setStatus("Chat connection closed.")
		return nil
	})))
	dataChannel.Set("onmessage", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		appendMessage("Peer", args[0].Get("data").String())
		return nil
	})))
}

func sendChat() {
	text := strings.TrimSpace(messageInput.Get("value").String())
	if text == "" || dataChannel.IsUndefined() || dataChannel.Get("readyState").String() != "open" {
		return
	}
	dataChannel.Call("send", text)
	appendMessage("You", text)
	messageInput.Set("value", "")
	messageInput.Call("focus")
}

func appendMessage(sender, text string) {
	item := document.Call("createElement", "li")
	item.Set("textContent", sender+": "+text)
	messages.Call("appendChild", item)
	messages.Set("scrollTop", messages.Get("scrollHeight"))
}

func sendSignal(messageType, key string, value js.Value) {
	if webSocket.IsUndefined() || webSocket.Get("readyState").Int() != 1 {
		return
	}
	message := js.Global().Get("Object").New()
	message.Set("type", messageType)
	message.Set("room", roomID)
	message.Set("senderId", myID)
	if key != "" {
		message.Set(key, value)
	}
	encoded := js.Global().Get("JSON").Call("stringify", message).String()
	webSocket.Call("send", encoded)
}

func stopHello() {
	if !helloInterval.IsUndefined() && !helloInterval.IsNull() {
		js.Global().Call("clearInterval", helloInterval)
		helloInterval = js.Undefined()
	}
}

func then(promise js.Value, fulfilled func(js.Value)) {
	onFulfilled := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		value := js.Undefined()
		if len(args) > 0 {
			value = args[0]
		}
		fulfilled(value)
		return nil
	}))
	onRejected := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		message := "unknown error"
		if len(args) > 0 {
			if value := args[0].Get("message"); !value.IsUndefined() {
				message = value.String()
			} else {
				message = args[0].String()
			}
		}
		setStatus("WebRTC error: " + message)
		return nil
	}))
	promise.Call("then", onFulfilled).Call("catch", onRejected)
}
