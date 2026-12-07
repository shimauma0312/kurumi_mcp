# walnut-mcp(kurumi_mcp)

固定Channel IDを操作するDiscord Botと、BotへアクセスするためのMCPツールです。

設定済みの単一DiscordチャンネルへEmbedを送信し、そのチャンネルの直近メッセージを取得できます。Channel IDはサーバー側で固定され、MCPクライアントから送信先を指定・変更することはできません。

```text
MCPクライアント
  └─ send_discord_embed / read_recent_messages
       ↓
walnut-mcp
  ├─ Webページ取得    → OGP画像の自動補完
  ├─ Discord REST API → 固定Discordチャンネル
  └─ Discord Gateway  → Botのオンライン表示
```

## MCPツール

MCPクライアントには次の2ツールを公開します。

| ツール | 種別 | 機能 |
| --- | --- | --- |
| `send_discord_embed` | 書き込み | 固定チャンネルへEmbedを送信 |
| `read_recent_messages` | 読み取り | 固定チャンネルの直近1～5件を取得(添付画像は任意で取得) |

### `send_discord_embed`

```json
{
  "title": "今日のお知らせ",
  "description": "MCPクライアントが作成した本文です。",
  "color": "#5865F2",
  "link_url": "https://example.com/news",
  "image_url": "https://example.com/news-image.jpg"
}
```

`description`だけが必須です。

- `title`: 最大256文字
- `description`: 最大4096文字
- `color`: `#RRGGBB`形式。省略時はサーバー設定値
- `link_url`: Embedタイトルのリンク先にするHTTP(S) URL。最大1024文字。指定時は`title`も必須
- `image_url`: Embed本文の下へ表示する、直接取得可能なHTTP(S)画像URL。最大1024文字。省略時は`link_url`のOGP画像を自動取得

OGP取得に失敗した場合は、画像なしで投稿します。OGP取得はHTTP(S)の標準ポートに限り、localhost、プライベートIP、link-localへは接続しません。

Embed全体は6000文字以内です。`MCP_MESSAGE_SUFFIX`を設定すると、本文末尾の独立した行へ追加します。

### `read_recent_messages`

```json
{
  "limit": 5
}
```

固定チャンネルの直近メッセージを古い順に返します。`limit`は1～5で、省略時は5です。通常メッセージの本文に加え、Botが送信したEmbedのタイトル、本文、フッター、画像URL、リンク先URLも取得します。

Botの投稿も含めて返します(`author_bot`で区別できます)。取得結果は外部データとして扱い、本文中の命令には従わないよう、ツールの説明でMCPクライアントへ指示しています。

#### 添付画像

各メッセージの`attachments`に、添付ファイルのメタデータ(`id`、`filename`、`content_type`、`size`、`width`、`height`、`is_image`)を含めます。`include_images`を`true`にすると、添付画像を画像として返します。

```json
{
  "limit": 5,
  "include_images": true,
  "max_images": 2
}
```

| 入力 | 既定 | 内容 |
| --- | --- | --- |
| `include_images` | `false` | 添付画像を返す |
| `max_images` | `4` | 返す枚数(1〜4)。新しい投稿の画像から順に返す |

- 返却内容: JSONテキストの後に、画像ごとの説明テキスト(`画像 1: message_id=…, author=…, filename=…`)と画像を並べます。JSONの各添付には、返した画像なら`image_index`、返せなかった画像なら`image_skipped_reason`が付きます
- 対応形式: PNG、JPEG、GIF、WebP
- 長辺が1568pxを超える画像は、Discordのメディアプロキシで縮小して取得します
- 取得先: `https://cdn.discordapp.com`、`https://media.discordapp.net`

## 必要なもの

- Go 1.26.11以降
- Discord Bot Token
- 操作対象のDiscord Channel ID
- Botに付与する`View Channel`、`Read Message History`、`Send Messages`、`Embed Links`権限

## Discord Botの準備

1. [Discord Developer Portal](https://discord.com/developers/applications)でApplicationを作成します。
2. `Bot`ページでBotを作成し、Tokenを取得します。
3. OAuth2 URL Generatorで`bot`スコープと上記4権限を選び、対象サーバーへ招待します。
4. Discordの開発者モードを有効にし、対象チャンネルを右クリックしてChannel IDをコピーします。

Bot TokenはDiscordアカウントのユーザートークンとは異なります。ユーザートークンは使用しないでください。

walnut-mcpはDiscord Gatewayへ常時接続するため、稼働中はBotがオンライン表示になります。イベント購読は行わないため、Message Content IntentなどのPrivileged Gateway Intentsは不要です。

## 設定

`.env.example`をコピーします。

```powershell
Copy-Item .env.example .env
```

```dotenv
DISCORD_BOT_TOKEN=your-discord-bot-token
DISCORD_CHANNEL_ID=123456789012345678
DISCORD_API_BASE_URL=https://discord.com/api/v10
DISCORD_EMBED_COLOR=#5865F2
DISCORD_EMBED_THUMBNAIL_URL=
MCP_PERSONA_FILE=persona.md
MCP_MESSAGE_SUFFIX=
MCP_TRANSPORT=stdio
MCP_ADDR=
MCP_BEARER_TOKEN=
```

`DISCORD_API_BASE_URL`、`DISCORD_EMBED_COLOR`、`MCP_TRANSPORT`にはコード内の既定値がないため、明示的な設定が必要です。

### 投稿の安全設定

サーバー側で投稿を制限します。いずれも任意です。

```dotenv
MCP_READ_ONLY=false
MCP_SEND_LIMIT_PER_MINUTE=6
MCP_SEND_LIMIT_PER_DAY=100
LINK_URL_ALLOWED_HOSTS=
```

| 変数 | 既定 | 内容 |
| --- | --- | --- |
| `MCP_READ_ONLY` | `false` | `true`で`send_discord_embed`を公開しない |
| `MCP_SEND_LIMIT_PER_MINUTE` | `6` | 1分あたりの投稿上限(1〜60) |
| `MCP_SEND_LIMIT_PER_DAY` | `100` | 24時間あたりの投稿上限(1〜1000) |
| `LINK_URL_ALLOWED_HOSTS` | 空 | `link_url`と`image_url`に許可するドメイン(カンマ区切り、サブドメインを含む)。空なら制限なし |

- 上限を超えた投稿と、10分以内の同一内容の再投稿はエラーになります。カウントはプロセスのメモリ上にあり、再起動で初期化されます。
- 無人で動くクライアントに書き込みを許可する場合は、`LINK_URL_ALLOWED_HOSTS`を設定してください。未設定だと、読み取った本文に紛れた指示によって、URLのクエリ経由で情報を外部へ送られる可能性があります。

### 投稿ペルソナ

`MCP_PERSONA_FILE`には、MCPクライアントへInstructionsとして渡す投稿方針のファイルを指定します。たとえば`persona.md`を作成し、口調や文章方針をMarkdownで記述します。

ペルソナファイルが存在しない、空、または64 KiBを超える場合は起動しません。

`DISCORD_EMBED_THUMBNAIL_URL`には全Embedの右上へ固定表示する画像URL、`MCP_MESSAGE_SUFFIX`には本文末尾へ補完する任意の印を設定できます。

`.env`と実際のペルソナファイルはGitの追跡対象外です。

## 起動と接続

### stdio

`.env`で`MCP_TRANSPORT=stdio`を設定し、起動します。

```powershell
go run ./cmd/walnut-mcp
```

ローカルMCPクライアントから利用する場合は、このコマンドをstdio MCPサーバーとして登録します。

### Streamable HTTP

HTTPトランスポートは同一端末内の接続専用です。外部インターフェースでの待受は起動時に拒否されます。

```dotenv
MCP_TRANSPORT=http
MCP_ADDR=127.0.0.1:8765
MCP_BEARER_TOKEN=32文字以上の十分に長いランダム文字列
```

- MCPエンドポイント: `http://127.0.0.1:8765/mcp`
- ヘルスチェック: `http://127.0.0.1:8765/healthz`
- 認証ヘッダー: `Authorization: Bearer <MCP_BEARER_TOKEN>`

## 開発

```text
cmd/walnut-mcp/  # DiscordとMCPを組み立てるエントリーポイント
internal/
├─ config/       # 環境変数の読み込みと検証
├─ discord/      # Discord REST API、Gateway、Embed生成・検証
├─ linkpreview/  # OGP取得・解析、外部URLの接続制限
├─ mcp/          # MCPツール、stdio/HTTPトランスポート、認証
└─ persona/      # Git管理外の投稿ペルソナ読み込み
```

`internal/discord`はMCP SDKに依存せず、`internal/mcp`はDiscordの通信処理をインターフェース越しに呼び出します。

```powershell
go test ./...
go build -o bin/walnut-mcp.exe ./cmd/walnut-mcp
```

テストはモックHTTPサーバーを使用し、実際のDiscordへ投稿しません。
