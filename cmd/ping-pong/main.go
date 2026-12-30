package main

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"syscall/js"
	"time"
)

const (
	canvasWidth  = 800.0
	canvasHeight = 400.0
	paddleWidth  = 10.0
	paddleHeight = 80.0
	ballSize     = 10.0

	initialBallSpeedX    = 4.0
	initialBallSpeedY    = 4.0
	ballSpeedIncrease    = 1.05
	maxBallSpeed         = 12.0
	healthCheckTimeout   = 2 * time.Minute
	healthRequestTimeout = 10 * time.Second
)

const (
	signalingWebSocketURL = "wss://pppp-9hxy.onrender.com/ws_pingpong"
	signalingHealthURL    = "https://pppp-9hxy.onrender.com/healthz"
)

var healthRetryDelays = []int{2000, 4000, 8000, 10000}

var (
	doc               js.Value
	canvas            js.Value
	ctx               js.Value
	ws                js.Value
	healthRetryButton js.Value
	pc                js.Value // RTCPeerConnection
	dataChannel       js.Value // RTCDataChannel
	pendingCandidates []js.Value

	role        string
	p2pReady    bool
	myPaddleY   = (canvasHeight - paddleHeight) / 2
	peerPaddleY = (canvasHeight - paddleHeight) / 2

	ballX  = canvasWidth / 2
	ballY  = canvasHeight / 2
	ballVX = initialBallSpeedX
	ballVY = initialBallSpeedY

	leftScore  int
	rightScore int

	upPressed   bool
	downPressed bool

	myID   string // 自分のユニークID
	peerID string // 相手のユニークID

	healthStatus    = "Waking up the signaling server..."
	healthAttempt   int
	healthRunID     int
	healthStartedAt float64
	healthActive    bool
	healthCallbacks []js.Func
)

// P2P通信用データ構造体（Goネイティブ構造体なので json.Marshal OK）
type Message struct {
	PlayerID   string  `json:"playerId"`
	Y          float64 `json:"y"`
	BX         float64 `json:"bx"`
	BY         float64 `json:"by"`
	LeftScore  int     `json:"leftScore"`
	RightScore int     `json:"rightScore"`
}

func main() {
	// セッションごとに異なるユニークIDを生成 (例: "Player-8F3A")
	myID = fmt.Sprintf("Player-%04X", rand.Intn(0x10000))

	c := make(chan struct{})

	doc = js.Global().Get("document")
	canvas = doc.Call("getElementById", "gameCanvas")
	ctx = canvas.Call("getContext", "2d")
	healthRetryButton = doc.Call("getElementById", "healthRetry")
	healthRetryButton.Set("onclick", keepHealthCallback(js.FuncOf(func(this js.Value, args []js.Value) any {
		startHealthCheck()
		return nil
	})))

	setupInputHandlers()

	// 1. シグナリング接続
	startHealthCheck()

	// 2. ゲームループ
	var renderFrame js.Func
	renderFrame = js.FuncOf(func(this js.Value, args []js.Value) any {
		update()
		draw()
		js.Global().Call("requestAnimationFrame", renderFrame)
		return nil
	})
	js.Global().Call("requestAnimationFrame", renderFrame)

	fmt.Println("WebRTC Go/WASM Pong Started")
	<-c
}

func keepHealthCallback(callback js.Func) js.Func {
	healthCallbacks = append(healthCallbacks, callback)
	return callback
}

func startHealthCheck() {
	if healthActive {
		return
	}
	healthActive = true
	healthAttempt = 0
	healthRunID++
	healthStartedAt = js.Global().Get("Date").Call("now").Float()
	healthStatus = "Waking up the signaling server..."
	healthRetryButton.Set("hidden", true)
	pollSignalingHealth(healthRunID)
}

func pollSignalingHealth(runID int) {
	if runID != healthRunID || !healthActive {
		return
	}
	elapsed := js.Global().Get("Date").Call("now").Float() - healthStartedAt
	if elapsed >= float64(healthCheckTimeout/time.Millisecond) {
		healthActive = false
		healthStatus = "Signaling server did not start in 2 minutes. Use Retry below."
		healthRetryButton.Set("hidden", false)
		return
	}

	controller := js.Global().Get("AbortController").New()
	requestOptions := map[string]any{
		"cache":  "no-store",
		"signal": controller.Get("signal"),
	}
	promise := js.Global().Call("fetch", signalingHealthURL, js.ValueOf(requestOptions))
	requestTimeout := js.Global().Call("setTimeout", keepHealthCallback(js.FuncOf(func(this js.Value, args []js.Value) any {
		controller.Call("abort")
		return nil
	})), int(healthRequestTimeout/time.Millisecond))
	resolved := keepHealthCallback(js.FuncOf(func(this js.Value, args []js.Value) any {
		js.Global().Call("clearTimeout", requestTimeout)
		if runID != healthRunID || !healthActive {
			return nil
		}
		response := args[0]
		if response.Get("ok").Bool() {
			healthActive = false
			healthStatus = "Connecting to the signaling server..."
			healthRetryButton.Set("hidden", true)
			setupSignaling(signalingWebSocketURL)
			return nil
		}
		scheduleSignalingHealthRetry(runID, fmt.Sprintf("HTTP %d", response.Get("status").Int()))
		return nil
	}))
	rejected := keepHealthCallback(js.FuncOf(func(this js.Value, args []js.Value) any {
		js.Global().Call("clearTimeout", requestTimeout)
		if runID == healthRunID && healthActive {
			scheduleSignalingHealthRetry(runID, "network error")
		}
		return nil
	}))
	promise.Call("then", resolved, rejected)
}

func scheduleSignalingHealthRetry(runID int, reason string) {
	delay := healthRetryDelays[len(healthRetryDelays)-1]
	if healthAttempt < len(healthRetryDelays) {
		delay = healthRetryDelays[healthAttempt]
	}
	healthAttempt++
	healthStatus = fmt.Sprintf("Signaling server is starting (%s). Retrying in %d seconds...", reason, delay/1000)
	callback := keepHealthCallback(js.FuncOf(func(this js.Value, args []js.Value) any {
		pollSignalingHealth(runID)
		return nil
	}))
	js.Global().Call("setTimeout", callback, delay)
}

// --------------------------------------------------
// WebRTC & シグナリング処理 (修正版)
// --------------------------------------------------

// JSオブジェクトを安全にJSON文字列化して送信するヘルパー関数
func sendJSSignal(msgType string, key string, val js.Value) {
	obj := js.Global().Get("Object").New()
	obj.Set("type", msgType)
	obj.Set(key, val)
	jsonStr := js.Global().Get("JSON").Call("stringify", obj).String()
	ws.Call("send", jsonStr)
}

func setupSignaling(url string) {
	ws = js.Global().Get("WebSocket").New(url)

	ws.Set("onmessage", js.FuncOf(func(this js.Value, args []js.Value) any {
		dataStr := args[0].Get("data").String()

		// JSのJSON.parseでパースしてJavaScriptオブジェクトを保持
		msgObj := js.Global().Get("JSON").Call("parse", dataStr)
		msgType := msgObj.Get("type").String()

		switch msgType {
		case "paired":
			role = msgObj.Get("role").String()
			fmt.Println("Role assigned:", role)
			initWebRTC()

		case "offer":
			if role == "joiner" {
				offer := msgObj.Get("sdp")
				handleOffer(offer)
			}

		case "answer":
			if role == "host" {
				answer := msgObj.Get("sdp")
				promise := pc.Call("setRemoteDescription", answer)
				promise.Call("then", js.FuncOf(func(this js.Value, args []js.Value) any {
					drainPendingCandidates()
					return nil
				}))
			}

		case "candidate":
			cand := msgObj.Get("candidate")
			if !cand.IsNull() && !cand.IsUndefined() {
				if pc.Get("remoteDescription").IsNull() {
					pendingCandidates = append(pendingCandidates, cand)
				} else {
					addIceCandidate(cand)
				}
			}

		case "peer_left":
			p2pReady = false
			if !pc.IsUndefined() && !pc.IsNull() {
				pc.Call("close")
			}
			js.Global().Get("location").Call("reload")
		}
		return nil
	}))
}

func addIceCandidate(candidate js.Value) {
	rtcCand := js.Global().Get("RTCIceCandidate").New(candidate)
	pc.Call("addIceCandidate", rtcCand)
}

func drainPendingCandidates() {
	for _, candidate := range pendingCandidates {
		addIceCandidate(candidate)
	}
	pendingCandidates = nil
}

func initWebRTC() {
	config := map[string]any{
		"iceServers": []any{
			map[string]any{"urls": "stun:stun.l.google.com:19302"},
		},
	}
	pc = js.Global().Get("RTCPeerConnection").New(js.ValueOf(config))

	// ICE Candidate 発生時
	pc.Set("onicecandidate", js.FuncOf(func(this js.Value, args []js.Value) any {
		evt := args[0]
		candidate := evt.Get("candidate")
		if !candidate.IsNull() && !candidate.IsUndefined() {
			sendJSSignal("candidate", "candidate", candidate)
		}
		return nil
	}))

	if role == "host" {
		// HostがDataChannelを作成
		dc := pc.Call("createDataChannel", "gameData")
		setupDataChannel(dc)

		// Offer作成
		promise := pc.Call("createOffer")
		promise.Call("then", js.FuncOf(func(this js.Value, args []js.Value) any {
			offer := args[0]
			pc.Call("setLocalDescription", offer)
			sendJSSignal("offer", "sdp", offer)
			return nil
		}))
	} else {
		// JoinerはDataChannel受信を待機
		pc.Set("ondatachannel", js.FuncOf(func(this js.Value, args []js.Value) any {
			dc := args[0].Get("channel")
			setupDataChannel(dc)
			return nil
		}))
	}
}

func handleOffer(offer js.Value) {
	remotePromise := pc.Call("setRemoteDescription", offer)
	remotePromise.Call("then", js.FuncOf(func(this js.Value, args []js.Value) any {
		drainPendingCandidates()
		promise := pc.Call("createAnswer")
		promise.Call("then", js.FuncOf(func(this js.Value, args []js.Value) any {
			answer := args[0]
			pc.Call("setLocalDescription", answer)
			sendJSSignal("answer", "sdp", answer)
			return nil
		}))
		return nil
	}))
}

func setupDataChannel(dc js.Value) {
	dataChannel = dc

	dataChannel.Set("onopen", js.FuncOf(func(this js.Value, args []js.Value) any {
		fmt.Println("WebRTC DataChannel OPEN! P2P Connected!")
		p2pReady = true
		return nil
	}))

	dataChannel.Set("onmessage", js.FuncOf(func(this js.Value, args []js.Value) any {
		dataStr := args[0].Get("data").String()
		var msg Message
		if err := json.Unmarshal([]byte(dataStr), &msg); err != nil {
			return nil
		}

		peerPaddleY = msg.Y
		peerID = msg.PlayerID

		if role == "joiner" {
			leftScore = msg.LeftScore
			rightScore = msg.RightScore
			ballX = msg.BX
			ballY = msg.BY
		}
		return nil
	}))
}

func sendStateP2P() {
	if !p2pReady || dataChannel.Get("readyState").String() != "open" {
		return
	}

	msg := Message{
		PlayerID:   myID,
		Y:          myPaddleY,
		BX:         ballX,
		BY:         ballY,
		LeftScore:  leftScore,
		RightScore: rightScore,
	}
	b, _ := json.Marshal(msg)
	dataChannel.Call("send", string(b))
}

// --------------------------------------------------
// 入力・ロジック・描画処理
// --------------------------------------------------
func setupInputHandlers() {
	doc.Call("addEventListener", "keydown", js.FuncOf(func(this js.Value, args []js.Value) any {
		key := args[0].Get("key").String()
		if key == "ArrowUp" || key == "w" {
			upPressed = true
		}
		if key == "ArrowDown" || key == "s" {
			downPressed = true
		}
		return nil
	}))

	doc.Call("addEventListener", "keyup", js.FuncOf(func(this js.Value, args []js.Value) any {
		key := args[0].Get("key").String()
		if key == "ArrowUp" || key == "w" {
			upPressed = false
		}
		if key == "ArrowDown" || key == "s" {
			downPressed = false
		}
		return nil
	}))

	handleTouch := js.FuncOf(func(this js.Value, args []js.Value) any {
		handlePaddleTouch(args[0], false)
		return nil
	})
	controlArea := doc.Call("getElementById", "touchControl")
	handleControlTouch := js.FuncOf(func(this js.Value, args []js.Value) any {
		handlePaddleTouch(args[0], true)
		return nil
	})

	for _, eventName := range []string{"touchstart", "touchmove"} {
		canvas.Call("addEventListener", eventName, handleTouch, map[string]any{"passive": false})
		controlArea.Call("addEventListener", eventName, handleControlTouch, map[string]any{"passive": false})
	}
}

func handlePaddleTouch(e js.Value, controlArea bool) {
	e.Call("preventDefault")
	touches := e.Get("touches")
	if touches.Get("length").Int() == 0 {
		return
	}

	touch := touches.Index(0)
	rect := e.Get("currentTarget").Call("getBoundingClientRect")
	clientY := touch.Get("clientY").Float()
	rectTop := rect.Get("top").Float()
	rectHeight := rect.Get("height").Float()
	if controlArea {
		position := (clientY - rectTop) / rectHeight
		if position < 0 {
			position = 0
		} else if position > 1 {
			position = 1
		}
		myPaddleY = position * (canvasHeight - paddleHeight)
	} else {
		scaleY := canvasHeight / rectHeight
		myPaddleY = (clientY-rectTop)*scaleY - (paddleHeight / 2)
	}
	clampPaddle()
}

func clampPaddle() {
	if myPaddleY < 0 {
		myPaddleY = 0
	}
	if myPaddleY > canvasHeight-paddleHeight {
		myPaddleY = canvasHeight - paddleHeight
	}
}

func update() {
	if upPressed {
		myPaddleY -= 6.0
	}
	if downPressed {
		myPaddleY += 6.0
	}
	clampPaddle()

	if role == "host" {
		ballX += ballVX
		ballY += ballVY

		// 上下壁バウンド
		if ballY <= 0 || ballY >= canvasHeight-ballSize {
			ballVY *= -1
		}

		// --- パドル当たり判定（Host側で計算） ---

		// 左パドル（Host自身）：厳密に判定
		if ballX <= paddleWidth &&
			ballY+ballSize >= myPaddleY && ballY <= myPaddleY+paddleHeight {
			increaseBallSpeed()
			ballVX *= -1
			ballX = paddleWidth // すり抜け防止の補正
		}

		// 右パドル（Joiner）：マージンを削除し、見た目通り厳密に判定
		if ballX >= canvasWidth-paddleWidth-ballSize &&
			ballY+ballSize >= peerPaddleY &&
			ballY <= peerPaddleY+paddleHeight {
			increaseBallSpeed()
			ballVX *= -1
			ballX = canvasWidth - paddleWidth - ballSize // すり抜け防止の補正
		}

		// --- 得点判定 ＆ ボールリセット ---
		if ballX < 0 {
			rightScore++
			resetBall(1)
		} else if ballX > canvasWidth {
			leftScore++
			resetBall(-1)
		}
	}

	sendStateP2P()
}

func resetBall(dirX float64) {
	ballX = canvasWidth / 2
	ballY = canvasHeight / 2
	ballVX = initialBallSpeedX * dirX
	if rand.Intn(2) == 0 {
		ballVY = initialBallSpeedY
	} else {
		ballVY = -initialBallSpeedY
	}
}

func increaseBallSpeed() {
	speed := math.Hypot(ballVX, ballVY)
	if speed >= maxBallSpeed {
		return
	}

	newSpeed := math.Min(speed*ballSpeedIncrease, maxBallSpeed)
	scale := newSpeed / speed
	ballVX *= scale
	ballVY *= scale
}

func draw() {
	ctx.Set("fillStyle", "black")
	ctx.Call("fillRect", 0, 0, canvasWidth, canvasHeight)

	ctx.Set("strokeStyle", "white")
	ctx.Call("setLineDash", []any{5, 5})
	ctx.Call("beginPath")
	ctx.Call("moveTo", canvasWidth/2, 0)
	ctx.Call("lineTo", canvasWidth/2, canvasHeight)
	ctx.Call("stroke")
	ctx.Call("setLineDash", []any{})

	if !p2pReady {
		ctx.Set("fillStyle", "yellow")
		ctx.Set("font", "20px sans-serif")
		ctx.Set("textAlign", "center")
		ctx.Call("fillText", healthStatus, canvasWidth/2, canvasHeight/2)
		return
	}

	ctx.Set("fillStyle", "white")
	ctx.Set("font", "48px sans-serif")
	ctx.Set("textAlign", "center")
	ctx.Call("fillText", fmt.Sprintf("%d", leftScore), canvasWidth/4, 60)
	ctx.Call("fillText", fmt.Sprintf("%d", rightScore), (canvasWidth*3)/4, 60)

	ctx.Set("font", "16px sans-serif")
	leftID, rightID := myID, peerID
	if role == "joiner" {
		leftID, rightID = peerID, myID
	}
	ctx.Call("fillText", leftID, canvasWidth/4, 90)
	ctx.Call("fillText", rightID, (canvasWidth*3)/4, 90)

	leftY, rightY := myPaddleY, peerPaddleY
	if role == "joiner" {
		leftY, rightY = peerPaddleY, myPaddleY
	}
	ctx.Call("fillRect", 0, leftY, paddleWidth, paddleHeight)
	ctx.Call("fillRect", canvasWidth-paddleWidth, rightY, paddleWidth, paddleHeight)
	ctx.Call("fillRect", ballX, ballY, ballSize, ballSize)
}
