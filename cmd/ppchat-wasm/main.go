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
	roomsAPIURL         = "https://pppp-9hxy.onrender.com/api/ppchat/rooms"
	defaultRoom         = "room1"
)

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
	roomList.Set("onclick", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		target := args[0].Get("target").Call("closest", "button[data-room]")
		if target.IsNull() || target.IsUndefined() || target.Get("disabled").Bool() || connectButton.Get("disabled").Bool() {
			return nil
		}
		roomInput.Set("value", target.Call("getAttribute", "data-room").String())
		connect()
		return nil
	})))

	setStatus("ルームを選んで接続してください")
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
	roomListStatus.Set("textContent", "ルーム一覧を取得中...")
	fetchOptions := js.ValueOf(map[string]any{"cache": "no-store"})
	promise := js.Global().Call("fetch", roomsAPIURL, fetchOptions)
	promise.Call("then", roomFetchResolved, roomFetchRejected)
}

func setupRoomListCallbacks() {
	roomFetchResolved = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		response := args[0]
		if !response.Get("ok").Bool() {
			roomFetchPending = false
			roomListStatus.Set("textContent", fmt.Sprintf("ルーム一覧の取得に失敗しました（HTTP %d）", response.Get("status").Int()))
			return nil
		}
		response.Call("json").Call("then", roomJSONResolved, roomJSONRejected)
		return nil
	}))
	roomFetchRejected = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		roomFetchPending = false
		roomListStatus.Set("textContent", "ルーム一覧を取得できません。サーバーまたは通信状態を確認してください")
		return nil
	}))
	roomJSONResolved = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		roomFetchPending = false
		encoded := js.Global().Get("JSON").Call("stringify", args[0]).String()
		var rooms []roomInfo
		if err := json.Unmarshal([]byte(encoded), &rooms); err != nil {
			roomListStatus.Set("textContent", "ルーム一覧の応答を読み取れませんでした")
			return nil
		}
		renderRooms(rooms)
		return nil
	}))
	roomJSONRejected = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		roomFetchPending = false
		roomListStatus.Set("textContent", "ルーム一覧の応答を読み取れませんでした")
		return nil
	}))
}

func renderRooms(rooms []roomInfo) {
	for roomList.Get("firstChild").Truthy() {
		roomList.Call("removeChild", roomList.Get("firstChild"))
	}
	if len(rooms) == 0 {
		roomListStatus.Set("textContent", "現在、接続中のルームはありません")
		return
	}

	for _, room := range rooms {
		item := document.Call("createElement", "li")
		name := document.Call("createElement", "span")
		name.Set("textContent", room.Room)
		status := document.Call("createElement", "span")
		status.Get("classList").Call("add", "room-status")
		if room.Available {
			status.Set("textContent", fmt.Sprintf("待機中（%d/2・空きあり）", room.Connected))
			status.Get("classList").Call("add", "available")
		} else {
			status.Set("textContent", fmt.Sprintf("満室（%d/2）", room.Connected))
			status.Get("classList").Call("add", "full")
		}
		selectButton := document.Call("createElement", "button")
		selectButton.Set("type", "button")
		selectButton.Set("textContent", "接続")
		selectButton.Call("setAttribute", "data-room", room.Room)
		selectButton.Set("disabled", !room.Available)

		item.Call("appendChild", name)
		item.Call("appendChild", status)
		item.Call("appendChild", selectButton)
		roomList.Call("appendChild", item)
	}
	roomListStatus.Set("textContent", fmt.Sprintf("%d件の接続中ルーム", len(rooms)))
}

func connect() {
	roomID = strings.TrimSpace(roomInput.Get("value").String())
	if roomID == "" {
		setStatus("ルーム名を入力してください")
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
	setStatus("シグナリングサーバーに接続中...")

	connectURL := defaultSignalingURL + "?room=" + url.QueryEscape(roomID)
	webSocket = js.Global().Get("WebSocket").New(connectURL)
	webSocket.Set("onopen", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		setStatus("相手を待っています...")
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
		setStatus("シグナリングサーバーへの接続に失敗しました")
		enableReconnect()
		return nil
	})))
	webSocket.Set("onclose", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		stopHello()
		setStatus("シグナリング接続が切断されました。ルームを確認して再接続してください")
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
			setStatus("相手を発見しました。Hostとして接続を開始します...")
			createPeerConnection()
			sendSignal("hello", "", js.Undefined())
			startOffer()
		} else {
			role = "guest"
			setStatus("相手を発見しました。HostからのOfferを待っています...")
			createPeerConnection()
			sendSignal("hello", "", js.Undefined())
		}
	case "offer":
		if role == "" {
			role = "guest"
			stopHello()
			setStatus("Offerを受信しました。Answerを作成しています...")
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
			setStatus("P2P接続が確立しました")
		} else if state == "failed" {
			setStatus("P2P接続に失敗しました。TURN未対応のため、このネットワーク間では接続できない可能性があります")
		} else if state == "disconnected" {
			setStatus("P2P接続が一時的に切断されました")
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
		setStatus("P2Pチャット接続完了")
		return
	}
	if !peerConnection.IsUndefined() && !peerConnection.IsNull() {
		state := peerConnection.Get("iceConnectionState").String()
		if state == "connected" || state == "completed" {
			setStatus("P2P接続が確立しました")
			return
		}
	}
	setStatus("ICE接続を確認中...")
}

func startOffer() {
	dataChannel = peerConnection.Call("createDataChannel", "ppchat")
	setupDataChannel(dataChannel)
	setStatus("Offerを作成しています...")
	promise := peerConnection.Call("createOffer")
	then(promise, func(offer js.Value) {
		setStatus("Offerを作成しました。ローカル記述を設定しています...")
		setLocalDescription(offer, func() {
			sendSignal("offer", "sdp", sessionDescriptionJSON(peerConnection.Get("localDescription")))
			setStatus("Offerを送信しました。相手からAnswerを待っています...")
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
		setStatus("P2Pチャット接続完了")
		messageInput.Set("disabled", false)
		sendButton.Set("disabled", false)
		messageInput.Call("focus")
		return nil
	})))
	dataChannel.Set("onclose", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		messageInput.Set("disabled", true)
		sendButton.Set("disabled", true)
		setStatus("チャット接続が切断されました")
		return nil
	})))
	dataChannel.Set("onmessage", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		appendMessage("相手", args[0].Get("data").String())
		return nil
	})))
}

func sendChat() {
	text := strings.TrimSpace(messageInput.Get("value").String())
	if text == "" || dataChannel.IsUndefined() || dataChannel.Get("readyState").String() != "open" {
		return
	}
	dataChannel.Call("send", text)
	appendMessage("自分", text)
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
		setStatus("WebRTCエラー: " + message)
		return nil
	}))
	promise.Call("then", onFulfilled).Call("catch", onRejected)
}
