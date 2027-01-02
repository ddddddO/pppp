## GitHub Pages

[🏓 P2P Ping-Pong](https://ddddddo.github.io/pppp/) | [💬 ppChat (P2P Chat)](https://ddddddo.github.io/pppp/ppchat/)

Before connecting, the web clients and ppchat CLI check whether the signaling server is awake. If it is starting, they retry with increasing delays (2, 4, 8, then 10 seconds) for up to 2 minutes.

## P2P Ping-Pong!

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
   |                  3. Offer/Answer & ICE Candidate exchange              |
   |   +--------------------> [ Signaling Server ] -------------------+     |
   |   |                        (Render.com)                          |     |
   |   +<-------------------------------------------------------------+     |
   |                                                                        |
   |                  4. STUN candidate gathering (UDP)                     |
   +------------------------> [   STUN Server    ] <------------------------+
   |                            (Google STUN)                               |
   |                                                                        |
   |                  5. Direct P2P Game Data (WebRTC)                      |
   +========================================================================+
```

1. ゲーム本体（WASM）のダウンロード
1. マッチングとシグナリング接続の確立
1. WebRTCの接続交渉を開始

    HostがOfferを作成してシグナリングサーバー経由でGuestに送り、GuestはAnswerを返す。PeerConnectionでローカル記述を設定するとICE Candidateの収集が始まり、Candidateも見つかり次第シグナリングサーバー経由で交換される（trickle ICE）。この交換と候補収集は一部並行して進む

1. ICEによる経路の確認

    STUNサーバーへの問い合わせで得た候補などを使い、交換した候補間の疎通確認を行ってICEが利用可能な経路を選ぶ。この確認もOffer/AnswerやCandidate交換と一部並行して進む

1. WebRTC による P2P 直接通信の開始 

    ICEで接続が成立すると、ブラウザ同士がDataChannelでゲームデータを直接やり取りする。通常のP2Pデータ通信はシグナリングサーバーやSTUNサーバーを経由しない

#### シーケンス図（接続に成功する場合・概略）

```mermaid
sequenceDiagram
    participant A as Browser A (Host)
    participant S as Signaling Server
    participant B as Browser B (Joiner)
    participant STUN as Google STUN

    A->>S: WebSocket接続
    S-->>A: paired(role=host)
    A->>A: RTCPeerConnection / DataChannel作成、createOffer開始（非同期）
    B->>S: WebSocket接続
    S->>A: paired(role=host)
    S-->>B: paired(role=joiner)
    B->>B: RTCPeerConnection作成
    A->>A: Offerを設定して送信、ICE候補収集開始
    Note over A,B: この成功例ではOffer作成が2人目の接続後に完了。実際のタイミングは非同期
    par SDPの交換
        A->>S: Offer（SDP）
        S-->>B: Offer（SDP）
        B->>B: Offerを設定、Answer作成・設定
        B->>S: Answer（SDP）
        S-->>A: Answer（SDP）
    and ICE候補の収集・交換（ローカル記述設定後）
        A->>STUN: STUN Binding Request
        STUN-->>A: 公開側アドレス候補
        A->>S: ICE Candidate（個別に送信）
        S-->>B: ICE Candidate
        B->>STUN: STUN Binding Request
        STUN-->>B: 公開側アドレス候補
        B->>S: ICE Candidate（個別に送信）
        S-->>A: ICE Candidate
    end
    Note over A,B: Candidateは見つかり次第交換され、実際の順序はこの図と異なる場合がある
    A->>B: ICE疎通確認（STUN形式のBinding Requestを相手候補へ送信）
    B->>A: ICE疎通確認（STUN形式のBinding Requestを相手候補へ送信）
    Note over A,B: 疎通確認のSTUNパケットは相手端末との直接通信。Google STUNサーバーへの問い合わせではない
    loop ゲームプレイ中、フレームごとに繰り返す
        A-->>B: DataChannelでゲーム状態を送信
        B-->>A: DataChannelでパドル状態を送信
    end
```

> [!NOTE]
> Ping-Pongのシグナリングサーバーは、最初の接続者にもすぐ `paired(role=host)` を通知する。Hostはその直後にOffer作成を始めるため、OfferやICE Candidateが2人目の接続前に送られると中継されず、接続に失敗することがある。図は必要なシグナリングが相手接続後に届いた成功例を簡略化して示す。

## ppChat

| PC: Progress | PC: Chat | Mobile: Room list | Mobile: Chat |
|:---:|:---:|:---:|:---:|
| <img src="./assets/ppchat/web-progress.png" height="360" alt="ppChat web progress and room selection"> | <img src="./assets/ppchat/pc.png" height="360" alt="ppChat web chat"> | <img src="./assets/ppchat/mobile1.png" height="360" alt="ppChat mobile room list"> | <img src="./assets/ppchat/mobile2.png" height="360" alt="ppChat mobile chat"> |

| PC: Invite link | Mobile: Invite link |
|:---:|:---:|
| <img src="./assets/ppchat/pc-invite.png" height="420" alt="ppChat web invitation link after creating a private room"> | <img src="./assets/ppchat/mobile-invite.png" height="420" alt="ppChat mobile invitation link after creating a private room"> |

Browser version: https://ddddddo.github.io/pppp/ppchat/

You can add ppChat to your phone's home screen: on iPhone, open the page in Safari, tap **Share**, then **Add to Home Screen**; on Android, open it in Chrome and select **Install app** or **Add to Home screen** from the menu. The installed app still needs an internet connection to connect to the signaling server and chat.

The browser version lists active rooms and their availability (1/2 clients means available; 2/2 means full). The list is fetched when the page loads and can be refreshed with the Refresh button. While connected or waiting in a room, you can connect to another available room from the list; the current room is left automatically and the list is refreshed. Room names appear in the public list, so do not include confidential or personal information.

The web client shows progress through signaling-server availability, room selection, and chat. Use **Leave** or reload the page to leave; the other participant will remain in the room and can be joined by someone else. The room list refreshes after joining a room and again after chat connects. The CLI leaves its room when it exits, including with Ctrl+C, and waits in the room for a replacement peer if the other participant leaves.

Use **Create invite link** to generate a random private room and connect to it. Copy and share the displayed URL; opening it automatically joins that room. New participants can join for 10 minutes after the link is created. Invitation rooms are omitted from the public room list, and participants who joined before the deadline can keep chatting after it. Expired or invalid invitation links show an explicit error and suggest asking the inviter for a new link.

[ppChat ネットワーク構成図 (PDF)](./assets/ppchat/network-configuration.pdf)  
[電気通信事業の届出](./assets/ppchat/todokede.png)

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

- List active rooms

```console
ppchat -list-rooms
```

- Create an invitation link and join its room as the host

```console
ppchat -invite
```

- Join a room from an invitation URL

```console
ppchat -invite-url "https://ddddddo.github.io/pppp/ppchat/?room=INVITATION_ROOM"
```

`-invite` prints the invitation URL before joining. Use `-web-url` to select a different ppChat web page when creating the URL. The invitation expires 10 minutes after creation; `-invite-url` validates it before connecting.

### Flow

```console
                    +--------------------------+
                    |     Signaling Server     |
                    |  (WebSocket / Room Mgmt) |
                    +------------+-------------+
                                 |
                  1. Signaling   |   1. Signaling
                 (room / hello) |   (room / hello)
              2. Offer/Answer & ICE Candidate exchange
                    (relayed by Signaling Server)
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
     | ICE candidate gathering       ICE candidate gathering
     v                                                  v
+----------------------------------------------------------+
|                       STUN Server                        |
|                (e.g., stun.l.google.com)                 |
+----------------------------------------------------------+
```

1. Connect to the signaling server and find a peer in the room.
1. Exchange the Offer/Answer and ICE Candidates. STUN candidate gathering and ICE connectivity checks happen alongside this negotiation.
1. Once ICE establishes a route, communicate peer-to-peer over the DataChannel.

#### シーケンス図

SDP交換とICE Candidateの収集・交換は並行して進みます。Candidateは見つかり次第中継されます。以下の図は順序を簡略化した説明です。

```mermaid
sequenceDiagram
    participant H as ppchat Host
    participant S as シグナリングサーバー
    participant G as ppchat Guest
    participant STUN as Google STUNサーバー

    H->>S: WebSocket接続（room）
    G->>S: WebSocket接続（room）
    loop 相手が見つかるまで2秒ごとに再送
        H->>S: helloを送信
        G->>S: helloを送信
    end
    S-->>H: Guestのhelloを中継
    S-->>G: Hostのhelloを中継
    Note over H,G: Sender IDを比較してHostとGuestを決定
    H->>H: DataChannelとOfferを作成してローカル記述を設定
    H->>S: Offer（SDP）を送信
    S-->>G: Offer（SDP）を中継
    G->>G: Offerを設定してAnswerを作成、ローカル記述を設定
    G->>S: Answer（SDP）を送信
    S-->>H: Answer（SDP）を中継
    H->>STUN: STUN Binding Request
    STUN-->>H: 外部から見えるアドレス候補
    H->>S: ICE Candidateを送信
    S-->>G: ICE Candidateを中継
    G->>STUN: STUN Binding Request
    STUN-->>G: 外部から見えるアドレス候補
    G->>S: ICE Candidateを送信
    S-->>H: ICE Candidateを中継
    H->>G: ICE疎通確認（STUN形式のパケット）
    G->>H: ICE疎通確認（STUN形式のパケット）
    loop チャットメッセージを送信するたびに繰り返す
        H-->>G: DataChannelでチャットメッセージを送信
        G-->>H: DataChannelでチャットメッセージを送信
    end
```

## Note
- シグナリングサーバーをホストしてるサービス(https://dashboard.render.com/project)
    - しばらく音沙汰ないとインスタンスが落ちるから、その状態でリクエスト受けると立ち上げで時間かかるのでレスポンスも遅くなるとのこと
- [UDPホールパンチングのメモ](https://github.com/ddddddO/work/issues/63)
- ICE（Interactive Connectivity Establishment）は、WebRTCで通信経路を見つける仕組み。各端末がローカルアドレスやSTUNで得た公開側アドレスなどの候補（ICE Candidate）を集め、シグナリング経由で交換し、候補間の疎通確認を行って利用する経路を選ぶ。この実装ではSTUNを使い、TURNリレーは設定していない
- シグナリングサーバーがあるならSTUNサーバーは不要か？
    - 役割が異なる。シグナリングサーバーはOffer/AnswerやICE Candidateを相手に中継するが、WebSocket接続で見える送信元アドレス・ポートはTCPのものであり、NAT配下のUDP通信で相手から到達できるアドレス・ポートと同じとは限らない
    - STUNはUDPで外部から見えるアドレス・ポートを調べ、ICE Candidateとして接続候補に加えるのを助ける。一般的なIPv4 NAT配下の端末同士では、STUNがないと利用可能な候補が足りず直接接続できない場合があるため、接続成功率を高める目的で使う
    - STUNは必須ではなく、同一LAN内や公開アドレス・適切なポート転送がある環境では、STUNなしでも接続できる場合がある。またSTUNだけで接続が保証されるわけではない。この実装にはTURNがないため、直接接続できないネットワークでは接続に失敗する
    - 参考:
        - [WebRTC.org: Peer connections — SignalingとICE Candidate交換](https://webrtc.org/getting-started/peer-connections)
        - [RFC 8445: Interactive Connectivity Establishment (ICE)](https://www.rfc-editor.org/rfc/rfc8445.html)
        - [RFC 8489: Session Traversal Utilities for NAT (STUN)](https://www.rfc-editor.org/rfc/rfc8489.html)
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