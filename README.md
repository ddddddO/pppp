## P2P Ping-Pong!

Play!👉 https://ddddddo.github.io/pppp/

If two people connect, they can play a game of table tennis!

![](./assets/image.png)

> [!TIP]
> If the game doesn't start even after both players have joined, try reloading the page a few times! (This is because the instance hosting the signaling server may be down and taking a while to start up.)

### Flow

```console
                       +--------------------------------+
                       | Static Web Host (GitHub Pages) |
                       +---------------+----------------+
                                       |
                           1. Download WASM (HTTPS)
                                       |
           +---------------------------+---------------------------+
           |                                                       |
           v                                                       v
+--------------------+                                    +--------------------+
| Browser (Client A) |                                    | Browser (Client B) |
+--+-------+---------+                                    +---------+-------+--+
   |       |                                                        |       |
   |       |          2. Matchmaking & Connection (wss://)          |       |
   |       +----------------> [ Signaling Server ] <----------------+       |
   |                            (Render.com)                                |
   |                                                                        |
   |                  3. Discover Public IP/Port (UDP)                      |
   +------------------------> [   STUN Server    ] <------------------------+
   |                            (Google STUN)                               |
   |                                                                        |
   |                  4. Exchange IP/Port Info (ICE Candidate)              |
   |   +--------------------> [ Signaling Server ] -------------------+     |
   |   |                        (Render.com)                          |     |
   |   +<-------------------------------------------------------------+     |
   |                                                                        |
   |                  5. Direct P2P Game Data (WebRTC)                      |
   +========================================================================+
```

1. ゲーム本体（WASM）のダウンロード
1. マッチングとシグナリング接続の確立
1. 自分のパブリックIP・ポート番号の確認

    各ブラウザが自動的に STUN サーバーに問い合わせる

1. IP・ポート情報（ICE Candidate / SDP）の交換

    3で判明した自分のパブリックIP・ポート番号や通信設定（SDP / ICE Candidate）を、シグナリングサーバーをバケツリレーして相手のブラウザに届ける（WebSocket経由）

1. WebRTC による P2P 直接通信の開始 

    お互いのIPアドレスとポート番号が揃ったため、ブラウザ同士が直接トンネル（DataChannel）を繋ぐ。ここから先は Render.com や Google のサーバーを一切通さず、パドル位置やボール座標などのゲームデータを直接やり取りする（P2P）

#### シーケンス図（接続に成功する場合）

```mermaid
sequenceDiagram
    participant A as Browser A (Host)
    participant S as Signaling Server
    participant B as Browser B (Joiner)
    participant STUN as Google STUN

    A->>S: WebSocket接続
    S-->>A: paired(role=host)
    A->>A: RTCPeerConnection / DataChannel作成、Offer作成・設定
    A->>STUN: STUN Binding Request
    STUN-->>A: 公開側アドレス候補
    B->>S: WebSocket接続
    S->>A: paired(role=host)
    S-->>B: paired(role=joiner)
    B->>B: RTCPeerConnection作成
    Note over A,S: 以下はOfferが2人目の接続後に中継された成功例
    A->>S: Offer（SDP）
    S-->>B: Offer（SDP）
    B->>B: Offerを設定、Answer作成・設定
    B->>STUN: STUN Binding Request
    STUN-->>B: 公開側アドレス候補
    B->>S: Answer（SDP）
    S-->>A: Answer（SDP）
    A->>S: ICE Candidate（個別に送信）
    S-->>B: ICE Candidate
    B->>S: ICE Candidate（個別に送信）
    S-->>A: ICE Candidate
    Note over A,B: Candidate収集・交換はSDP交換と並行して進み、早く届いた候補は省略
    A->>B: ICE疎通確認（STUN）
    B->>A: ICE疎通確認（STUN）
    A-->>B: DataChannelでゲーム状態を送信
    B-->>A: DataChannelでパドル状態を送信
```

> [!NOTE]
> Ping-Pongのシグナリングサーバーは、最初の接続者にもすぐ `paired(role=host)` を通知する。2人目が接続する前にHostのOfferやICE Candidateが送られると、相手がまだいないため中継されず、接続に失敗することがある。図はシグナリングが両者接続後に届いた場合を示す。

## ppChat

### Installation
```console
go install github.com/ddddddO/pppp/cmd/ppchat@latest
```

- Host

```console
ppchat -room test-room1
```

- Guest

```console
ppchat -room test-room1
```

### Flow

```console
                    +--------------------------+
                    |     Signaling Server     |
                    |  (WebSocket / Room Mgmt) |
                    +------------+-------------+
                                 |
                  2. Signaling   |   2. Signaling
              (Offer/Answer/ICE) |   (Offer/Answer/ICE)
                                 v
+------------------+                    +------------------+
|   ppchat Host    |                    |   ppchat Guest   |
|                  |                    | (Auto-retry join)|
+----+--------+----+                    +----+--------+----+
     |        |                              |          |
     |        +========= 3. Direct P2P ======+          |
     |             (WebRTC DataChannel)                 |
     |            [Encrypted Chat Data]                 |
     |                                                  |
     | 1. Query Public IP            1. Query Public IP |
     v                                                  v
+----------------------------------------------------------+
|                       STUN Server                        |
|                (e.g., stun.l.google.com)                 |
+----------------------------------------------------------+
```

#### シーケンス図

```mermaid
sequenceDiagram
    participant H as ppchat Host
    participant S as Signaling Server
    participant G as ppchat Guest
    participant STUN as Google STUN

    H->>S: WebSocket接続（room）
    G->>S: WebSocket接続（room）
    loop 相手を見つけるまで（2秒ごとに再送）
        H->>S: hello
        G->>S: hello
    end
    S-->>H: Guestのhelloを中継
    S-->>G: Hostのhelloを中継
    Note over H,G: Sender IDを比較し、HostとGuestを決定

    H->>H: DataChannel作成、Offer作成・設定
    H->>STUN: STUN Binding Request
    STUN-->>H: 公開側アドレス候補
    H->>S: Offer（SDP）
    S-->>G: Offer（SDP）
    G->>G: Offerを設定、Answer作成・設定
    G->>STUN: STUN Binding Request
    STUN-->>G: 公開側アドレス候補
    G->>S: Answer（SDP）
    S-->>H: Answer（SDP）

    H->>S: ICE Candidate（個別に送信）
    S-->>G: ICE Candidate
    G->>S: ICE Candidate（個別に送信）
    S-->>H: ICE Candidate
    Note over H,G: Candidate収集・交換はSDP交換と並行して進む
    H->>G: ICE疎通確認（STUN）
    G->>H: ICE疎通確認（STUN）
    H-->>G: DataChannelでチャットメッセージ
    G-->>H: DataChannelでチャットメッセージ
```

## Note
- シグナリングサーバーをホストしてるサービス(https://dashboard.render.com/project)
    - しばらく音沙汰ないとインスタンスが落ちるから、その状態でリクエスト受けると立ち上げで時間かかるのでレスポンスも遅くなるとのこと
- [UDPホールパンチングのメモ](https://github.com/ddddddO/work/issues/63)
- ICE（Interactive Connectivity Establishment）は、WebRTCで通信経路を見つける仕組み。各端末がローカルアドレスやSTUNで得た公開側アドレスなどの候補（ICE Candidate）を集め、シグナリング経由で交換し、候補間の疎通確認を行って利用する経路を選ぶ。この実装ではSTUNを使い、TURNリレーは設定していない
- パケットキャプチャ
    ```console
    sudo tcpdump -U -i any -w - | /mnt/c/Program\ Files/Wireshark/Wireshark.exe -k -i -
    ```
    - PC-aは光回線/PC-bはモバイル回線(ドコモ・テザリング)でそれぞれppchatを起動して、Wiresharkを眺めてた。
    - すると、googleへのstunプロトコルのリクエスト後に、peer宛てのstunリクエストを何度もしていることがわかった。以下役割とのこと
        - stunサーバー(google)へのリクエスト: 自分のパブリックIPとポート番号の確認
        - peerへのリクエスト: 通信先候補のホールパンチングと疎通確認
            - [RFCはこのあたり](https://tex2e.github.io/rfc-translater/html/rfc8445.html#2-2--Connectivity-Checks)
- STUN は NAT越え候補の発見と疎通確認を支援するが、対称NAT等では接続できない場合がある。確実な到達性が必要な場合は TURN リレーを併用する
- IPv6ではstunサーバーとシグナリングサーバーは不要になるか？
    - 各端末がグローバルユニキャストアドレスを直接持つ場合、STUNサーバーによる公開アドレスの発見は通常不要
    - 一方、相手のIPアドレスや候補、Offer/Answerを知る仕組みが別途必要であり、この実装ではシグナリングサーバーがその役割を担う
    - 相手のアドレスをメールやQRコード等で直接共有できる構成ならシグナリングサーバーは不要になる可能性がある
    - IPv6では通常NAT越えのホールパンチングは不要だが、ファイアウォールが直接通信を制限する場合はICEの疎通確認が必要になる。状態管理型のファイアウォールでは、この通信によって一時的に通信が許可されることがあるが、厳しい制限がある場合はTURNリレー等が必要