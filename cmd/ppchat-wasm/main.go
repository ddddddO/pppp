//go:build js && wasm

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"syscall/js"
	"time"
)

const (
	defaultSignalingURL = "wss://pppp-9hxy.onrender.com/ws_ppchat"
	healthCheckURL      = "https://pppp-9hxy.onrender.com/healthz"
	roomsAPIURL         = "https://pppp-9hxy.onrender.com/api/ppchat/rooms"
	invitationsAPIURL   = "https://pppp-9hxy.onrender.com/api/ppchat/invitations"
	defaultRoom         = "room1"
	inviteRoomPrefix    = "invite_"

	healthCheckTimeout   = 2 * time.Minute
	healthRequestTimeout = 10 * time.Second
)

var healthRetryDelays = []int{2000, 4000, 8000, 10000}

type roomInfo struct {
	Room      string `json:"room"`
	Connected int    `json:"connected"`
	Available bool   `json:"available"`
}

type invitationInfo struct {
	Room      string `json:"room"`
	ExpiresAt string `json:"expiresAt"`
}

var (
	document           js.Value
	statusElement      js.Value
	progressStatus     js.Value
	progressSteps      []js.Value
	roomListStatus     js.Value
	roomList           js.Value
	roomInput          js.Value
	inviteError        js.Value
	connectButton      js.Value
	createInviteButton js.Value
	invitePanel        js.Value
	inviteURLInput     js.Value
	inviteExpiryStatus js.Value
	inviteStatus       js.Value
	copyInviteButton   js.Value
	leaveButton        js.Value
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
	inviteRoomID       string
	inviteExpiresAt    int64
	inviteCountdown    js.Value
	role               string
	signalingRunID     int
	peerRunID          int
	remoteDescSet      bool
	pendingICE         []js.Value
	callbacks          []js.Func
	roomSwitching      bool
	roomSwitchRunID    int
	inviteRequestRunID int
	roomFetchPending   bool
	roomRefreshQueued  bool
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
	progressStatus = document.Call("getElementById", "progress-status")
	progressSteps = []js.Value{
		document.Call("getElementById", "step-server"),
		document.Call("getElementById", "step-room"),
		document.Call("getElementById", "step-chat"),
	}
	roomInput = document.Call("getElementById", "room")
	inviteError = document.Call("getElementById", "invite-error")
	connectButton = document.Call("getElementById", "connect")
	createInviteButton = document.Call("getElementById", "create-invite")
	invitePanel = document.Call("getElementById", "invite-panel")
	inviteURLInput = document.Call("getElementById", "invite-url")
	inviteExpiryStatus = document.Call("getElementById", "invite-expiry-status")
	inviteStatus = document.Call("getElementById", "invite-status")
	copyInviteButton = document.Call("getElementById", "copy-invite")
	leaveButton = document.Call("getElementById", "leave")
	messageInput = document.Call("getElementById", "message")
	sendButton = document.Call("getElementById", "send")
	messages = document.Call("getElementById", "messages")
	roomListStatus = document.Call("getElementById", "room-list-status")
	roomList = document.Call("getElementById", "rooms")
	refreshRoomsButton = document.Call("getElementById", "refresh-rooms")
	retryHealthButton = document.Call("getElementById", "retry-health")

	query := js.Global().Get("URLSearchParams").New(js.Global().Get("location").Get("search"))
	queryRoom := ""
	if query.Call("has", "room").Bool() {
		queryRoom = query.Call("get", "room").String()
		roomInput.Set("value", queryRoom)
	} else {
		roomInput.Set("value", defaultRoom)
	}

	connectButton.Set("onclick", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		connect()
		return nil
	})))
	createInviteButton.Set("onclick", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		createInvite()
		return nil
	})))
	copyInviteButton.Set("onclick", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		copyInviteLink()
		return nil
	})))
	leaveButton.Set("onclick", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		leaveRoom()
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
	js.Global().Call("addEventListener", "pagehide", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		clearInviteCountdown()
		closeCurrentConnections()
		return nil
	})))
	roomList.Set("onclick", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		target := args[0].Get("target").Call("closest", "button[data-room]")
		if target.IsNull() || target.IsUndefined() || target.Get("disabled").Bool() || healthActive || roomSwitching {
			return nil
		}
		roomInput.Set("value", target.Call("getAttribute", "data-room").String())
		connect()
		return nil
	})))

	setProgressStep(0)
	setProgressStatus("Checking that the signaling server is available...")
	setStatus("Checking the signaling server...")
	messageInput.Set("disabled", true)
	sendButton.Set("disabled", true)
	setupRoomListCallbacks()
	refreshRooms()
	if strings.HasPrefix(queryRoom, inviteRoomPrefix) {
		ensureServerReady(statusElement, func() {
			validateInvite(queryRoom)
		})
	}
	<-make(chan struct{})
}

func keep(callback js.Func) js.Func {
	callbacks = append(callbacks, callback)
	return callback
}

func setStatus(status string) {
	statusElement.Set("textContent", status)
}

func setProgressStatus(status string) {
	progressStatus.Set("textContent", status)
}

func showInviteError(message string) {
	inviteError.Set("textContent", message)
	inviteError.Set("hidden", false)
}

func clearInviteError() {
	inviteError.Set("textContent", "")
	inviteError.Set("hidden", true)
}

func setProgressStep(current int) {
	for index, step := range progressSteps {
		state := "pending"
		if index < current {
			state = "complete"
		} else if index == current {
			state = "current"
		}
		step.Call("setAttribute", "data-state", state)
		if index == current {
			step.Call("setAttribute", "aria-current", "step")
		} else {
			step.Call("removeAttribute", "aria-current")
		}
	}
}

func setRoomSelectionDisabled(disabled bool) {
	roomInput.Set("disabled", disabled || roomSwitching)
	connectButton.Set("disabled", disabled || roomSwitching)
	createInviteButton.Set("disabled", disabled || roomSwitching)
	refreshRoomsButton.Set("disabled", disabled && healthActive)
	updateRoomConnectButtons()
}

func updateRoomConnectButtons() {
	buttons := roomList.Call("querySelectorAll", "button[data-room]")
	for index := 0; index < buttons.Get("length").Int(); index++ {
		button := buttons.Index(index)
		available := button.Call("getAttribute", "data-available").String() == "true"
		room := button.Call("getAttribute", "data-room").String()
		button.Set("disabled", !available || healthActive || roomSwitching || room == roomID)
	}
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
	setRoomSelectionDisabled(true)
	if roomID == "" {
		setProgressStep(0)
		setProgressStatus("Checking that the signaling server is available...")
	} else {
		setProgressStatus("Verifying the signaling server before connecting...")
	}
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
			setRoomSelectionDisabled(false)
			if roomID == "" {
				setProgressStep(1)
				setProgressStatus("Server is ready. Choose or enter a room.")
				setStatus("Choose a room and connect.")
			} else {
				setProgressStep(2)
				setProgressStatus("Server is ready. Connecting to the selected room...")
			}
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
	setProgressStatus(status)
	for _, target := range healthTargets {
		target.Set("textContent", status)
	}
}

func setupRoomListCallbacks() {
	roomFetchResolved = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		response := args[0]
		if !response.Get("ok").Bool() {
			roomListStatus.Set("textContent", fmt.Sprintf("Failed to load rooms (HTTP %d).", response.Get("status").Int()))
			finishRoomFetch()
			return nil
		}
		response.Call("json").Call("then", roomJSONResolved, roomJSONRejected)
		return nil
	}))
	roomFetchRejected = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		roomListStatus.Set("textContent", "Could not load rooms. Check the server or your network connection.")
		finishRoomFetch()
		return nil
	}))
	roomJSONResolved = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		encoded := js.Global().Get("JSON").Call("stringify", args[0]).String()
		var rooms []roomInfo
		if err := json.Unmarshal([]byte(encoded), &rooms); err != nil {
			roomListStatus.Set("textContent", "Could not read the room list response.")
			finishRoomFetch()
			return nil
		}
		renderRooms(rooms)
		finishRoomFetch()
		return nil
	}))
	roomJSONRejected = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		roomListStatus.Set("textContent", "Could not read the room list response.")
		finishRoomFetch()
		return nil
	}))
}

func finishRoomFetch() {
	roomFetchPending = false
	if roomRefreshQueued {
		roomRefreshQueued = false
		refreshRoomListAfterConnection()
	}
}

func refreshRoomListAfterConnection() {
	if roomFetchPending {
		roomRefreshQueued = true
		return
	}
	roomFetchPending = true
	roomListStatus.Set("textContent", "Refreshing room list...")
	fetchRoomList()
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
		selectButton.Call("setAttribute", "data-available", fmt.Sprintf("%t", room.Available))
		selectButton.Set("disabled", !room.Available || healthActive || roomSwitching || room.Room == roomID)

		item.Call("appendChild", name)
		item.Call("appendChild", status)
		item.Call("appendChild", selectButton)
		roomList.Call("appendChild", item)
	}
	roomListStatus.Set("textContent", fmt.Sprintf("%d active room(s)", len(rooms)))
}

func createInvite() {
	if healthActive || roomSwitching || createInviteButton.Get("disabled").Bool() {
		return
	}
	clearInviteError()
	inviteRequestRunID++
	runID := inviteRequestRunID
	setRoomSelectionDisabled(true)
	setStatus("Creating an invite link...")
	requestInvitation(http.MethodPost, "", func(invitation invitationInfo) {
		if runID != inviteRequestRunID {
			return
		}
		expiresAt, err := time.Parse(time.RFC3339Nano, invitation.ExpiresAt)
		if err != nil || invitation.Room == "" || !expiresAt.After(time.Now()) {
			setStatus("The server returned an invalid invitation.")
			setRoomSelectionDisabled(false)
			return
		}
		roomInput.Set("value", invitation.Room)
		showInvitation(invitation.Room, expiresAt)
		connectToRoom(invitation.Room)
	}, func(message string) {
		if runID != inviteRequestRunID {
			return
		}
		setStatus(message)
		setRoomSelectionDisabled(false)
	})
}

func validateInvite(roomID string) {
	inviteRequestRunID++
	runID := inviteRequestRunID
	setRoomSelectionDisabled(true)
	setStatus("Checking the invitation link...")
	requestInvitation(http.MethodGet, roomID, func(invitation invitationInfo) {
		if runID != inviteRequestRunID {
			return
		}
		if invitation.Room != roomID {
			showInviteError("This invitation link is invalid. Ask the person who shared it to create a new link.")
			setRoomSelectionDisabled(false)
			return
		}
		expiresAt, err := time.Parse(time.RFC3339Nano, invitation.ExpiresAt)
		if err != nil || !expiresAt.After(time.Now()) {
			showInviteError("This invitation link has expired. Ask the person who shared it to create a new link.")
			setRoomSelectionDisabled(false)
			return
		}
		roomInput.Set("value", roomID)
		clearInviteError()
		setStatus("Invitation verified. Connecting to the room...")
		connectToRoom(roomID)
	}, func(message string) {
		if runID != inviteRequestRunID {
			return
		}
		showInviteError(message)
		setRoomSelectionDisabled(false)
	})
}

func requestInvitation(method, roomID string, succeeded func(invitationInfo), failed func(string)) {
	endpoint := invitationsAPIURL
	options := map[string]any{
		"method": method,
		"cache":  "no-store",
	}
	if method == http.MethodGet {
		endpoint += "?room=" + url.QueryEscape(roomID)
	}
	promise := js.Global().Call("fetch", endpoint, js.ValueOf(options))
	resolved := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		response := args[0]
		if !response.Get("ok").Bool() {
			status := response.Get("status").Int()
			switch {
			case method == http.MethodGet && status == http.StatusGone:
				failed("This invitation link has expired. Ask the person who shared it to create a new link.")
			case method == http.MethodGet && status == http.StatusNotFound:
				failed("This invitation link is invalid or expired. Ask the person who shared it to create a new link.")
			default:
				failed(fmt.Sprintf("Could not %s invitation (HTTP %d).", invitationAction(method), status))
			}
			return nil
		}
		parsed := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
			encoded := js.Global().Get("JSON").Call("stringify", args[0]).String()
			var invitation invitationInfo
			if err := json.Unmarshal([]byte(encoded), &invitation); err != nil {
				failed("Could not read the invitation response.")
				return nil
			}
			succeeded(invitation)
			return nil
		}))
		rejected := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
			failed("Could not read the invitation response.")
			return nil
		}))
		response.Call("json").Call("then", parsed, rejected)
		return nil
	}))
	rejected := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		failed("Could not reach the signaling server to process the invitation.")
		return nil
	}))
	promise.Call("then", resolved, rejected)
}

func invitationAction(method string) string {
	if method == http.MethodPost {
		return "create"
	}
	return "validate"
}

func showInvitation(roomID string, expiresAt time.Time) {
	clearInviteCountdown()
	inviteRoomID = roomID
	inviteExpiresAt = expiresAt.UnixMilli()
	invitePanel.Set("hidden", false)
	createInviteButton.Set("hidden", true)
	inviteURLInput.Set("value", invitationURL(roomID))
	inviteStatus.Set("textContent", "")
	copyInviteButton.Set("disabled", false)
	updateInviteCountdown()
	timer := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		updateInviteCountdown()
		return nil
	}))
	inviteCountdown = js.Global().Call("setInterval", timer, 1000)
}

func invitationURL(roomID string) string {
	pageURL := js.Global().Get("URL").New(js.Global().Get("location").Get("href"))
	pageURL.Get("searchParams").Call("set", "room", roomID)
	return pageURL.Get("href").String()
}

func updateInviteCountdown() {
	remainingMillis := inviteExpiresAt - int64(js.Global().Get("Date").Call("now").Float())
	if remainingMillis <= 0 {
		inviteExpiryStatus.Set("textContent", "This invitation has expired. People already in the room can keep chatting.")
		copyInviteButton.Set("disabled", true)
		clearInviteCountdown()
		return
	}
	remainingSeconds := (remainingMillis + 999) / 1000
	inviteExpiryStatus.Set("textContent", fmt.Sprintf("This link can be used to join for %02d:%02d.", remainingSeconds/60, remainingSeconds%60))
}

func clearInviteCountdown() {
	if !inviteCountdown.IsUndefined() && !inviteCountdown.IsNull() {
		js.Global().Call("clearInterval", inviteCountdown)
		inviteCountdown = js.Undefined()
	}
}

func clearInvitation() {
	inviteRequestRunID++
	clearInviteCountdown()
	inviteRoomID = ""
	inviteExpiresAt = 0
	invitePanel.Set("hidden", true)
	createInviteButton.Set("hidden", false)
	inviteURLInput.Set("value", "")
	inviteExpiryStatus.Set("textContent", "")
	inviteStatus.Set("textContent", "")
	copyInviteButton.Set("disabled", false)
}

func copyInviteLink() {
	if inviteRoomID == "" || inviteExpiresAt <= int64(js.Global().Get("Date").Call("now").Float()) {
		return
	}
	clipboard := js.Global().Get("navigator").Get("clipboard")
	if clipboard.IsUndefined() || clipboard.IsNull() {
		inviteURLInput.Call("select")
		inviteStatus.Set("textContent", "Clipboard access is unavailable. Select and copy the link above.")
		return
	}
	promise := clipboard.Call("writeText", inviteURLInput.Get("value").String())
	succeeded := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		inviteStatus.Set("textContent", "Invite link copied.")
		return nil
	}))
	failed := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		inviteURLInput.Call("select")
		inviteStatus.Set("textContent", "Could not copy the link. Select and copy it above.")
		return nil
	}))
	promise.Call("then", succeeded).Call("catch", failed)
}

func connect() {
	if roomSwitching {
		return
	}
	targetRoom := strings.TrimSpace(roomInput.Get("value").String())
	if targetRoom == "" {
		setStatus("Enter a room name.")
		return
	}
	if inviteRoomID != "" && targetRoom != inviteRoomID {
		clearInvitation()
	}
	if strings.HasPrefix(targetRoom, inviteRoomPrefix) {
		validateInvite(targetRoom)
		return
	}
	clearInviteError()
	connectToRoom(targetRoom)
}

func connectToRoom(targetRoom string) {
	if targetRoom == roomID && !webSocket.IsUndefined() && !webSocket.IsNull() && webSocket.Get("readyState").Int() < 2 {
		return
	}
	if !webSocket.IsUndefined() && !webSocket.IsNull() && webSocket.Get("readyState").Int() < 2 {
		switchRoom(targetRoom)
		return
	}
	startConnection(targetRoom)
}

func startConnection(targetRoom string) {
	if inviteRoomID != "" && targetRoom != inviteRoomID {
		clearInvitation()
	}
	roomSwitchRunID++
	roomSwitching = true
	roomID = targetRoom
	roomInput.Set("value", roomID)
	closePeerConnection()
	setRoomSelectionDisabled(true)
	setProgressStep(2)
	setProgressStatus("Connecting to the selected room...")
	messageInput.Set("disabled", true)
	sendButton.Set("disabled", true)
	leaveButton.Set("hidden", true)
	messages.Set("textContent", "")
	myID = fmt.Sprintf("web-%d", time.Now().UnixNano())
	role = ""
	remoteDescSet = false
	pendingICE = nil
	ensureServerReady(statusElement, connectToSignaling)
}

func switchRoom(targetRoom string) {
	if targetRoom == roomID {
		return
	}
	roomSwitchRunID++
	runID := roomSwitchRunID
	roomSwitching = true
	setRoomSelectionDisabled(true)
	setStatus("Leaving the current room...")
	setProgressStatus(fmt.Sprintf("Leaving the current room and joining %q...", targetRoom))
	messageInput.Set("disabled", true)
	sendButton.Set("disabled", true)
	leaveButton.Set("hidden", true)
	stopHello()

	socket := webSocket
	sendSignal("leave", "", js.Undefined())
	signalingRunID++
	webSocket = js.Undefined()
	closePeerConnection()
	role = ""
	remoteDescSet = false
	pendingICE = nil

	finished := false
	finish := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		if finished || runID != roomSwitchRunID {
			return nil
		}
		finished = true
		roomID = ""
		refreshRoomListAfterConnection()
		startConnection(targetRoom)
		return nil
	}))
	socket.Set("onclose", finish)
	socket.Call("close", 1000, "switching rooms")
	js.Global().Call("setTimeout", finish, 500)
}

func connectToSignaling() {
	setRoomSelectionDisabled(true)
	setStatus("Connecting to the signaling server...")
	leaveButton.Set("hidden", false)
	connectURL := defaultSignalingURL + "?room=" + url.QueryEscape(roomID)
	signalingRunID++
	runID := signalingRunID
	socket := js.Global().Get("WebSocket").New(connectURL)
	webSocket = socket
	socket.Set("onopen", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		if runID != signalingRunID {
			return nil
		}
		roomSwitching = false
		updateRoomConnectButtons()
		refreshRoomListAfterConnection()
		setStatus("Waiting for a peer...")
		setProgressStatus("Room selected. Waiting for a peer to join...")
		sendSignal("hello", "", js.Undefined())
		startHello()
		return nil
	})))
	socket.Set("onmessage", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		if runID != signalingRunID {
			return nil
		}
		handleSignal(args[0].Get("data").String())
		return nil
	})))
	socket.Set("onerror", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		if runID != signalingRunID {
			return nil
		}
		if strings.HasPrefix(roomID, inviteRoomPrefix) {
			showInviteError("Could not connect to this invitation room. The invitation may have expired; ask for a new link.")
		} else {
			setStatus("Could not connect to the signaling server.")
		}
		enableReconnect()
		return nil
	})))
	socket.Set("onclose", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		if runID != signalingRunID {
			return nil
		}
		stopHello()
		if strings.HasPrefix(roomID, inviteRoomPrefix) {
			showInviteError("Could not connect to this invitation room. The invitation may have expired; ask for a new link.")
		} else {
			setStatus("Signaling connection closed. Check the room and reconnect.")
		}
		enableReconnect()
		return nil
	})))
}

func enableReconnect() {
	closeCurrentConnections()
	roomSwitching = false
	roomID = ""
	role = ""
	remoteDescSet = false
	pendingICE = nil
	setRoomSelectionDisabled(false)
	leaveButton.Set("hidden", true)
	messageInput.Set("disabled", true)
	sendButton.Set("disabled", true)
	setProgressStep(1)
	setProgressStatus("Server is ready. Choose or enter a room.")
	refreshRooms()
}

func handleSignal(raw string) {
	message := js.Global().Get("JSON").Call("parse", raw)
	if senderID := message.Get("senderId"); !senderID.IsUndefined() && senderID.String() == myID {
		return
	}

	switch message.Get("type").String() {
	case "peer_left":
		closePeerConnection()
		role = ""
		remoteDescSet = false
		pendingICE = nil
		messageInput.Set("disabled", true)
		sendButton.Set("disabled", true)
		setProgressStep(2)
		setProgressStatus("Your peer left. Waiting for someone else to join...")
		setStatus("Peer left. The room is available for another participant.")
		sendSignal("hello", "", js.Undefined())
		startHello()
		refreshRoomListAfterConnection()
	case "hello":
		if role != "" {
			return
		}
		stopHello()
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
	peerRunID++
	runID := peerRunID
	pc := js.Global().Get("RTCPeerConnection").New(configuration)
	peerConnection = pc
	pc.Set("onicecandidate", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		if runID != peerRunID {
			return nil
		}
		candidate := args[0].Get("candidate")
		if !candidate.IsNull() && !candidate.IsUndefined() {
			sendSignal("candidate", "candidate", candidate)
		}
		return nil
	})))
	pc.Set("oniceconnectionstatechange", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		if runID != peerRunID {
			return nil
		}
		state := pc.Get("iceConnectionState").String()
		if state == "connected" || state == "completed" {
			setStatus("P2P connection established.")
		} else if state == "failed" {
			setStatus("P2P connection failed. This network may require a TURN server, which is not currently supported.")
		} else if state == "disconnected" {
			setStatus("P2P connection temporarily disconnected.")
		}
		return nil
	})))
	pc.Set("ondatachannel", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		if runID != peerRunID {
			return nil
		}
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
	pc := peerConnection
	runID := peerRunID
	dataChannel = peerConnection.Call("createDataChannel", "ppchat")
	setupDataChannel(dataChannel)
	setStatus("Creating offer...")
	promise := pc.Call("createOffer")
	then(promise, func(offer js.Value) {
		if runID != peerRunID {
			return
		}
		setStatus("Offer created. Setting local description...")
		setLocalDescription(offer, func() {
			if runID != peerRunID {
				return
			}
			sendSignal("offer", "sdp", sessionDescriptionJSON(peerConnection.Get("localDescription")))
			setStatus("Offer sent. Waiting for an answer...")
		})
	})
}

func handleOffer(offer js.Value) {
	runID := peerRunID
	setRemoteDescription(offer, func() {
		if runID != peerRunID {
			return
		}
		drainPendingICE()
		pc := peerConnection
		promise := pc.Call("createAnswer")
		then(promise, func(answer js.Value) {
			if runID != peerRunID {
				return
			}
			setLocalDescription(answer, func() {
				if runID != peerRunID {
					return
				}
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
	pc := peerConnection
	runID := peerRunID
	then(pc.Call("setLocalDescription", description), func(js.Value) {
		if runID != peerRunID {
			return
		}
		done()
	})
}

func setRemoteDescription(description js.Value, done func()) {
	pc := peerConnection
	runID := peerRunID
	then(pc.Call("setRemoteDescription", description), func(js.Value) {
		if runID != peerRunID {
			return
		}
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
	runID := peerRunID
	iceCandidate := js.Global().Get("RTCIceCandidate").New(candidate)
	then(peerConnection.Call("addIceCandidate", iceCandidate), func(js.Value) {
		if runID != peerRunID {
			return
		}
	})
}

func setupDataChannel(channel js.Value) {
	dataChannel = channel
	runID := peerRunID
	dataChannel.Set("onopen", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		if runID != peerRunID {
			return nil
		}
		setStatus("P2P chat connected.")
		setProgressStep(3)
		setProgressStatus("Chat connected directly to your peer.")
		leaveButton.Set("hidden", false)
		messageInput.Set("disabled", false)
		sendButton.Set("disabled", false)
		messageInput.Call("focus")
		refreshRoomListAfterConnection()
		return nil
	})))
	dataChannel.Set("onclose", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		if runID != peerRunID {
			return nil
		}
		messageInput.Set("disabled", true)
		sendButton.Set("disabled", true)
		setStatus("Chat connection closed.")
		refreshRoomListAfterConnection()
		return nil
	})))
	dataChannel.Set("onmessage", keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		if runID != peerRunID {
			return nil
		}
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
	item.Get("classList").Call("add", strings.ToLower(sender))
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

func startHello() {
	stopHello()
	helloTimer = keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		if role == "" && !webSocket.IsUndefined() && webSocket.Get("readyState").Int() == 1 {
			sendSignal("hello", "", js.Undefined())
		}
		return nil
	}))
	helloInterval = js.Global().Call("setInterval", helloTimer, 2000)
}

func closePeerConnection() {
	peerRunID++
	if !peerConnection.IsUndefined() && !peerConnection.IsNull() {
		peerConnection.Call("close")
	}
	peerConnection = js.Undefined()
	dataChannel = js.Undefined()
}

func closeCurrentConnections() {
	stopHello()
	signalingRunID++
	if !webSocket.IsUndefined() && !webSocket.IsNull() && webSocket.Get("readyState").Int() < 2 {
		sendSignal("leave", "", js.Undefined())
		webSocket.Call("close", 1000, "leaving room")
	}
	webSocket = js.Undefined()
	closePeerConnection()
}

func leaveRoom() {
	roomSwitchRunID++
	roomSwitching = false
	inviteRequestRunID++
	clearInvitation()
	stopHello()
	socket := webSocket
	waitForClose := !socket.IsUndefined() && !socket.IsNull() && socket.Get("readyState").Int() < 2
	if waitForClose {
		sendSignal("leave", "", js.Undefined())
	}
	signalingRunID++
	webSocket = js.Undefined()
	closePeerConnection()
	roomID = ""
	role = ""
	remoteDescSet = false
	pendingICE = nil
	setRoomSelectionDisabled(false)
	leaveButton.Set("hidden", true)
	messageInput.Set("disabled", true)
	sendButton.Set("disabled", true)
	setProgressStep(1)
	setProgressStatus("You left the room. Choose or enter a room.")
	setStatus("You left the room.")
	if !waitForClose {
		refreshRoomListAfterConnection()
		return
	}

	finished := false
	finish := keep(js.FuncOf(func(this js.Value, args []js.Value) any {
		if !finished {
			finished = true
			refreshRoomListAfterConnection()
		}
		return nil
	}))
	socket.Set("onclose", finish)
	socket.Call("close", 1000, "leaving room")
	js.Global().Call("setTimeout", finish, 500)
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
