# llmgw

Ollama / LM Studio / llama.cpp / vLLM などのローカルLLMの前段に置く、軽量なLLMゲートウェイです。単一バイナリと SQLite ファイル1つで動きます。LiteLLM Proxy（Docker Compose + Postgres）の置き換えを目的にしています。

- **3系統のAPIを同じポートで提供**します：OpenAI互換（`/v1/chat/completions` ほか）、Ollama ネイティブ（`/api/chat` ほか）、Anthropic互換（`/v1/messages`）。どの形式でも、同じ Virtual Key と同じモデル名で同じモデルを呼べます。
- **モデルエイリアス**：クライアントが指定する公開名を「プロバイダ＋実モデル名」に対応付けます。モデルを差し替えるときはエイリアスの向き先を変えるだけです。フォールバック先も設定できます。
- **Virtual Key**：発行、再発行（猶予付き）、無効化、許可するモデル、期限、RPM 上限、同時実行数の上限を設定できます。
- **段階別タイムアウト**（キュー待ち／接続／初回トークン／無通信／全体）と keepalive で、モデルのロードや長い prefill の間も接続を保ちます。
- **プロンプトログ**（本文の保存・検索・JSONL エクスポート）、**管理画面**と **Playground**、ヘルスチェック、同時実行制御、パラメータ上書き、バックアップがあります。

課金、予算、チーム管理、キャッシュ、ガードレールなどは対象外です。

---

## 目次

1. [クイックスタート](#クイックスタート)
2. [基本の概念](#基本の概念)
3. [クライアントの接続設定](#クライアントの接続設定)
4. [タイムアウトの考え方と経路上の整合](#タイムアウトの考え方と経路上の整合)
5. [Traefik の設定例](#traefik-の設定例)
6. [運用](#運用)
7. [LiteLLM からの移行](#litellm-からの移行)
8. [環境変数](#環境変数)
9. [API の対応状況](#api-の対応状況)
10. [開発](#開発)
11. [ライセンス](#ライセンス)

---

## クイックスタート

### Docker Compose

```sh
cp .env.example .env          # LLMGW_SECRET_KEY（必須）と LLMGW_ADMIN_PASSWORD を設定
docker compose up -d --build
docker compose logs llmgw     # LLMGW_ADMIN_PASSWORD 未設定なら初期パスワードが一度だけ出る
```

[docker-compose.yml](docker-compose.yml) は Traefik 配下に置く想定のサンプルです。ホストで動いている Ollama には `http://host.docker.internal:11434` で接続できます（`extra_hosts` で設定済み）。

### バイナリ

```sh
go build -o llmgw ./cmd/llmgw
export LLMGW_SECRET_KEY='長いランダム文字列'   # プロバイダAPIキーの暗号化に使う。後から変えない
export LLMGW_COOKIE_SECURE=false               # http://localhost で管理画面を使う場合
./llmgw serve
```

### 初期設定（管理画面）

1. `http://localhost:4000/admin/` を開き、`admin` でログインします。管理者は「管理者」画面から追加でき、別の管理者でログインすれば `admin` は削除できます。「設定」でパスキーを登録すると、次からはログイン画面の「パスキーでログイン」でパスワードなしでログインできます（[パスキー](#パスキー)）。
2. **プロバイダ**を追加します（例：種別 `ollama`、`http://localhost:11434`）。追加すると疎通確認が行われ、上流のモデル一覧が取得されます。
3. **エイリアス**を追加します（公開モデル名 → プロバイダ＋上流モデル名）。
4. **キー**を発行します。平文のキーは発行したときに一度だけ表示されます。
5. **Playground** で、ここまでの設定で実際に応答が返るか確認します。

```sh
curl http://localhost:4000/v1/chat/completions -H "Authorization: Bearer sk-gw-..." \
  -H 'Content-Type: application/json' \
  -d '{"model":"qwen3","messages":[{"role":"user","content":"こんにちは"}]}'
```

---

## 基本の概念

| 概念 | 内容 |
|---|---|
| **プロバイダ** | 上流のLLMサーバーです。種別は `ollama`（ネイティブAPI `/api/chat` などを使う）と `openai_compatible`（LM Studio・llama.cpp・vLLM など。ベースURLは `http://host:1234/v1` の形で、パスを省くと `/v1` を補う）の2つです。APIキーは暗号化して保存します。上流が Anthropic の `/v1/messages` を持っている場合は「Anthropic互換」を有効にでき、追加時に自動で判定します。 |
| **エイリアス** | クライアントが指定するモデル名です。`name:tag` の形でも構いません。Ollama クライアントからは `:latest` を省略できます。ターゲット（プロバイダ＋上流モデル名）を優先順に複数登録でき、タイムアウトとパラメータ上書きもここで設定します。 |
| **Virtual Key** | `sk-gw-...` の形のキーです。DB には SHA-256 だけを保存します。許可するエイリアス（空なら全部）、期限、ログモード、RPM 上限、同時実行数の上限を持ちます。 |
| **変換とパススルー** | 受信した形式を上流がそのまま扱える場合は、モデル名の書き換えとパラメータ上書きだけを行って転送します（パススルー）。扱えない場合は内部の共通形式を経由して変換します。上流へは常にストリーミングで要求します。 |

---

## クライアントの接続設定

認証は `Authorization: Bearer <key>` または `x-api-key: <key>` で行います。

### Open WebUI

- **Ollama として接続**する場合：管理者設定の「接続」で、Ollama API の URL を `http://llmgw:4000` にし、API キー欄に Virtual Key を入れます。モデル一覧には、そのキーで使えるエイリアスだけが出ます。モデルの pull や削除はゲートウェイが拒否します（403）。モデルの管理は llmgw の管理画面から行ってください（[Ollama のモデル管理](#ollama-のモデル管理)）。
- **OpenAI として接続**する場合：URL を `http://llmgw:4000/v1`、キーを Virtual Key にします。環境変数で設定するなら `OPENAI_API_BASE_URL=http://llmgw:4000/v1`、`OPENAI_API_KEY=sk-gw-...` です。
- 長い生成で途中で切れる場合は、`AIOHTTP_CLIENT_TIMEOUT` を延ばしてください（下の[タイムアウト整合表](#経路上のタイムアウト整合表)を参照）。

### Claude Code

```sh
export ANTHROPIC_BASE_URL=http://llmgw:4000
export ANTHROPIC_AUTH_TOKEN=sk-gw-...             # Virtual Key（Authorization: Bearer として送られる）
export ANTHROPIC_MODEL=qwen3-coder                 # メインモデル（エイリアス名）
export ANTHROPIC_DEFAULT_HAIKU_MODEL=qwen3-coder   # 軽量タスク用（未設定だと claude-haiku-... が送られる）
export API_TIMEOUT_MS=1800000                      # モデルのロードと長い prefill を待てるように
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
claude
```

- Claude Code は `claude-sonnet-4-5` のような Anthropic のモデル名を送ってきます。**その名前でエイリアスを作れば、任意のローカルモデルに向けられます**（`ANTHROPIC_MODEL` を設定しない場合）。
- Claude Code のシステムプロンプトとツール定義は1万トークンを超えます。エイリアスの overrides で `num_ctx` を十分に大きくしてください（例 `{"num_ctx": 65536}`）。初回のロードと prefill に数分かかることがあります。待っている間、ゲートウェイは `ping` を15秒ごとに送ります。
- `thinking` を指定しない要求では、Anthropic API と同じく思考をオフにします。Ollama には `think:false` を、パススルーでは `thinking: {"type":"disabled"}` を送ります。

### OpenAI SDK

```python
from openai import OpenAI
client = OpenAI(base_url="http://llmgw:4000/v1", api_key="sk-gw-...")
client.chat.completions.create(model="qwen3", messages=[{"role": "user", "content": "hi"}])
```

```js
import OpenAI from "openai";
const client = new OpenAI({ baseURL: "http://llmgw:4000/v1", apiKey: "sk-gw-..." });
```

LiteLLM と同じく `/v1` を付けないパス（`/chat/completions`、`/models` など）でも受け付けます。

### Anthropic SDK

```python
import anthropic
client = anthropic.Anthropic(base_url="http://llmgw:4000", api_key="sk-gw-...")
client.messages.create(model="qwen3", max_tokens=512, messages=[{"role": "user", "content": "hi"}])
```

### Ollama クライアント

```python
import ollama
client = ollama.Client(host="http://llmgw:4000", headers={"Authorization": "Bearer sk-gw-..."})
client.chat(model="qwen3", messages=[{"role": "user", "content": "hi"}])
```

`ollama` CLI は認証ヘッダを送れないため、使えません。

### OpenCode（モデル一覧の自動取得）

OpenCode は、プロバイダーキーが `litellm` か `lmstudio` のとき、モデル一覧と対応機能を自動で取得します。llmgw はどちらの形式にも対応しています。**PDF 入力を使うなら `litellm` にしてください。** `lmstudio` 形式には PDF を伝える項目がないため、OpenCode 上で PDF を添付できません。

#### `litellm`（推奨）

プロバイダーキーを `litellm` にすると、OpenCode は LiteLLM 形式の `GET /v1/model/info` から、コンテキスト長・ツール呼び出し・画像入力・PDF 入力・思考の強さを取得します。

```json
"providers": {
  "litellm": {
    "settings": { "baseURL": "https://llm.example.com/v1", "apiKey": "sk-gw-..." }
  }
}
```

v2.6.0 以降は、`discovery` を書けば好きなプロバイダーキーを使えます。llmgw と本物の LiteLLM を併用するときに便利です。

```json
"providers": {
  "llmgw": {
    "package": "@opencode/ai/providers/openai-compatible",
    "settings": { "baseURL": "https://llm.example.com/v1", "apiKey": "sk-gw-..." },
    "discovery": { "format": "litellm" }
  }
}
```

`discovery` は、旧形式の設定（`provider` と `options`）に書いても無視されます。

OpenCode のバージョンによる違い（ソースで確認した範囲）:

| バージョン | 違い |
|---|---|
| 2.5 系 | `litellm` キーの一覧取得は実験的な機能です。設定に `"experimental": { "litellm": true }` を足すか、環境変数 `OPENCODE_FLAGS=litellm` を設定しないと、モデルが1つも表示されません。フラグは OpenCode のバックグラウンドサービスの起動時にだけ読まれるので、変えたら `opencode service restart` で再起動してください（デスクトップ版はアプリを完全に終了してから起動し直す） |
| v2.6.0 以降 | 上のフラグは不要です（v2.6.0、v2.6.4、v2.6.7 で確認）。`discovery` が使えます |
| v2.6.7 | 思考の強さの選択肢（`reasoning_effort_levels`）、既定の強さ（`default_reasoning_effort`）、カタログ上のモデル名（`base_model`）を読みます。v2.6.4 は読みません |

モデル情報について:

- OpenCode は `baseURL` の末尾の `/v1` を除き、`/v1/model/info` を付けて取得します。
- コンテキスト長などの判定は、下の `lmstudio` と同じです。
- 上流から判定できない項目は「不明」として返します。画像入力は OpenCode が models.dev のカタログで補い、カタログにもなければ非対応とみなします。PDF 入力はカタログでは補われず、llmgw が「あり」と返したときだけ使えます。クラウドの OpenAI 互換 API（SubQ など）で PDF を使うなら、エイリアス編集の「モデル情報」で「画像入力（vision）」と「PDF入力」を両方設定してください。片方だけだと、OpenCode はもう片方を非対応とみなします。
- 思考の強さは、Ollama なら自動で選択肢に出ます。それ以外の上流では「モデル情報」で設定します。
- llmgw は先頭ターゲットの上流モデル名も返し、OpenCode はこれをカタログとの照合に使います。一致すると、OpenCode の表示名はエイリアス名ではなくカタログのモデル名になります。上流名がカタログと違うときは「カタログ上のモデル名」を設定してください。
- プロバイダーキーが `litellm` のとき、OpenCode 上のプロバイダ表示名は「LiteLLM」になります。

エイリアスの設定について:

- **Ollama のモデルでは `num_ctx` を設定し、「コンテキスト長を超えたとき」を「エラーにする」にすることを勧めます。** 既定では Ollama が古い履歴を黙って切り捨てるため、OpenCode は会話の圧縮が必要なことに気づけません。
- OpenCode はエイリアス名で動作を変えることがあります。該当する名前には、エイリアス編集画面で注意を表示します（保存はできます）。

  | エイリアス名 | OpenCode の動作 |
  |---|---|
  | `gpt-` を含み、`oss` も `gpt-4` も含まない | ファイル編集に `edit` / `write` ではなく `patch` ツールを使う |
  | `mistral`、`devstral`、`codestral`、`pixtral`、`mixtral` を含む | ツール呼び出しIDを9文字に切り詰め、ツール結果の後に `Done.` という応答を挟む |
  | 上流が DeepSeek なのに `deepseek` を含まない | 欠けた `reasoning_content` を補わない。必要ならプロバイダの「欠けた reasoning_content を空文字で補う」を有効にする |

#### `lmstudio`

プロバイダーキーを `lmstudio` にすると、OpenCode は LM Studio 形式の `GET /api/v1/models` からモデル一覧を取得します。llmgw はこのエンドポイントを実装しているので、`models` を書かなくてもエイリアスが一覧に出ます。推論は通常の OpenAI互換API（`/v1/chat/completions`）で行います。

```json
"provider": {
  "lmstudio": {
    "npm": "@ai-sdk/openai-compatible",
    "options": { "baseURL": "https://llm.example.com/v1", "apiKey": "sk-gw-..." }
  }
}
```

- OpenCode は `baseURL` の末尾の `/v1` を `/api/v1/models` に置き換えて取得します。リバースプロキシでパスを絞っている場合は `/api/v1/` も llmgw に通してください。
- 返すのはキーで使える有効なエイリアスです。コンテキスト長・ツール呼び出し・vision は、ターゲットの先頭が Ollama なら `/api/show`（と `/api/ps`）から、LM Studio なら上流の `/api/v1/models` から判定します。
  - Ollama のコンテキスト長は、エイリアスのパラメータの `num_ctx` → Modelfile の `num_ctx` → 実行中のモデルの値（`OLLAMA_CONTEXT_LENGTH` が反映される。一度見た値は記憶する）→ 学習時の最大長、の順に決めます。学習時の最大長は推定値にすぎず、Ollama が実際に使う長さはもっと短いことがあります。その場合、クライアントによる会話の圧縮が間に合いません。該当するエイリアスには管理画面の一覧に「num_ctx の設定を推奨」と表示します。
  - それ以外の OpenAI互換の上流では、コンテキスト長は未設定、ツール呼び出しはありとして返します。
- 判定が合わないときは、管理画面のエイリアス編集の「モデル情報」で、コンテキスト長・ツール呼び出し・vision・PDF入力を上書きできます。
  - 上流が画像や PDF を読めるか分からないときは、同じ画面の「画像でテスト」「PDFでテスト」を使ってください。答えがランダムな小さな画像（単色）や PDF（確認コード入り）を、保存済みのエイリアスに管理者として送り、応答と期待した答えを並べて表示します。結果は自動では反映しないので、見てから上書きを設定します。上流によっては利用料がかかります。
- OpenCode 上のプロバイダ表示名は「LM Studio」になります。

---

## タイムアウトの考え方と経路上の整合

ローカルLLMへの1リクエストは、待ち方の違う段階を順に通ります。ゲートウェイは、段階ごとに別のタイマーで監視します。

| 段階 | 設定名 | 既定 | 超過時 |
|---|---|---|---|
| ゲートウェイ内の同時実行枠の空き待ち | `queue_timeout` | 120秒 | 503 + `Retry-After` |
| 上流へのTCP接続〜リクエスト送信 | `connect_timeout` | 10秒 | 次のターゲットへフォールバック |
| 送信〜最初のトークン（モデルのロードと prefill を含む） | `ttft_timeout` | 300秒 | 504（フォールバックは任意） |
| 生成中の無通信（生成の進捗も届かない時間） | `idle_timeout` | 120秒 | ストリーム内エラー |
| 全体（キュー待ちを除く） | `max_duration` | 1800秒 | ストリーム内エラー |

- Ollama は、ツール呼び出し（長いファイルの書き込みなど）が完成するまで中身を送りません。生成中と停止を区別するため、形式を変換して Ollama に送る要求（OpenAI・Anthropic 形式から）にツールがあると `logprobs: true` を付け、届いたトークンを生存信号として `idle_timeout` を測り直します。信号が途絶えれば、従来どおり `idle_timeout` で切ります。生成中は30秒ごとに、未配信のトークン数と tok/s を Info ログに出します。
  - 対象は、`ollama show --modelfile <モデル>` に `PARSER` があるモデルだけです。`PARSER` のないモデルでは、Ollama がツールと logprobs の併用を 400 で拒否するので付けません。その場合、ツール呼び出しの生成中は無通信に見えるため、`idle_timeout` を延ばしてください。Ollama 形式のままのパススルーと `openai_compatible` のプロバイダも対象外です。
  - モデルの読み込み中とプロンプト処理（prefill）中は生存信号がなく、`ttft_timeout` で判定します。生存信号が届けば、本文より先でも `ttft_timeout` は解除されます。
  - 生成が止まらずに続く場合の歯止めは `max_duration` です。
- llama.cpp（`llama-server`）は、ツール呼び出しを少しずつ送るので、生成中の対応は不要です。無通信になるのはプロンプト処理中です。プロバイダの「llama.cpp の進捗通知を使う（return_progress）」を有効にすると、チャット要求に `return_progress: true` を付けます。処理済みトークン数が増えたら `ttft_timeout` を解除し、以後は `idle_timeout` で判定します。30秒ごとに処理済みと全体のトークン数を Info ログに出します。
  - llama.cpp の独自拡張なので、既定は無効です。他の OpenAI 互換サーバーでは有効にしないでください。
  - 進捗は1バッチ（`--batch-size`、既定2048トークン）ごとに届きます。1バッチに `idle_timeout` より長くかかるマシンでは、`idle_timeout` を延ばしてください。
  - Anthropic 形式のパススルーと `/v1/completions` は対象外です。
  - llama-server 内の順番待ちは `ttft_timeout` に数えられます。プロバイダの同時実行上限を `-np` の値に合わせると、待ち時間はゲートウェイの `queue_timeout` で管理されます。
- 値は「全体設定 → プロバイダ → エイリアス」の順に上書きされます。各値の実効値と、どの階層から来たかは、エイリアスの編集画面で確認できます。`0` は無制限です。
- 応答開始後のタイムアウト（keepalive の開始後を含む）はストリーム内エラーになり、再試行しないようクライアントに伝える手段がありません。OpenCode などは同じリクエストを再試行するので、読み込みや prefill に時間がかかるモデルでは `ttft_timeout` を延ばしてください。
- ストリーミングでは、応答ヘッダを「最初のトークン」か「最初の keepalive（15秒）」の早い方で返します。それより前に失敗すれば通常の HTTP エラーになり、それより後の失敗はストリーム内のエラーになります。keepalive は OpenAI 形式では `: keepalive`、Anthropic 形式では `event: ping` です。Ollama（NDJSON）では送りません。
- 非ストリーミングの要求も、上流へはストリーミングで要求します。そのため TTFT と無通信の監視は同じように効きます。途中で失敗した場合、途中までの結果は返さずに 504 にします。途中までの結果はログに残します。
- タイムアウトやクライアントの切断では上流との接続を閉じ（Ollama は接続が切れると生成を止める）、閉じた時点で同時実行枠を解放します。

### 経路上のタイムアウト整合表

クライアント → プロキシ（Traefik／Cloudflare／nginx）→ llmgw → 上流 のどこか1か所でも短すぎると、そこで切れます。目安は次のとおりです。

| レイヤ | 設定 | 既定値 | 推奨 | 理由 |
|---|---|---|---|---|
| OpenAI SDK（Python/JS） | `timeout` | 600秒（接続5秒） | 非ストリーミングで長い生成をするなら `max_duration` 以上 | ストリーミングは keepalive が流れるので既定のままで足りる |
| Anthropic SDK | `timeout` | 600秒 | 同上 | 長い生成は `messages.stream()` を使う |
| Claude Code | `API_TIMEOUT_MS` | 600000（10分） | `ttft_timeout` 以上。長い作業では 1800000 程度 | 初回のロード＋1万トークン超の prefill に数分かかる |
| Open WebUI | `AIOHTTP_CLIENT_TIMEOUT` | 300秒 | `max_duration` 以上（例 1800） | リクエスト全体の上限なので、長い生成が5分で切れる |
| Traefik v3 | `entryPoints.*.transport.respondingTimeouts.readTimeout` | 60秒 | 大きな画像や長いプロンプトを送るなら 120秒以上 | リクエスト本文の受信時間の上限。応答のストリーミングには影響しない |
| Traefik v3 | `respondingTimeouts.writeTimeout` / `idleTimeout` | 0 / 180秒 | 既定のまま | 応答時間に上限はない |
| Cloudflare（プロキシ経由） | 最初の応答バイトまでの待ち | 100秒（Enterprise は変更可） | `queue_timeout` を 90秒以下にする。非ストリーミングはキーの `nonstream_keepalive` を有効にする | ストリーミングは15秒で応答ヘッダが出るので問題ない。キュー待ちと非ストリーミングでは応答が始まらず 524 になる |
| nginx | `proxy_read_timeout` / `proxy_buffering` | 60秒 / on | 非ストリーミングで長く待つなら延ばす / SSE 用に off | ゲートウェイは `X-Accel-Buffering: no` を返す。keepalive 15秒で無通信判定は回避できる |
| llmgw | `LLMGW_READ_TIMEOUT` | 120秒 | 大きな本文を送るなら延ばす | リクエスト本文の受信時間の上限 |
| llmgw | `queue_timeout` | 120秒 | 前段で最初のバイトまでの時間を制限するプロキシより短く | キュー待ちの間は何も送らない |
| llmgw | `ttft_timeout` | 300秒 | ロード時間＋最長 prefill 以上 | 大きなモデルの初回ロードと長いプロンプトに数分かかる |
| llmgw | `keepalive_interval` | 15秒 | 経路上で最も短い無通信タイムアウトより短く | |
| Ollama | `OLLAMA_KEEP_ALIVE`（またはエイリアスの `keep_alive`） | 5分 | よく使うモデルは長め（例 `30m`、`-1`=常駐） | アンロードされると次の要求でロード時間が TTFT に乗る |
| Ollama | `OLLAMA_LOAD_TIMEOUT` | 5分 | `ttft_timeout` 以下 | ロードが止まったときは Ollama 側で諦めさせる |
| Ollama | `OLLAMA_NUM_PARALLEL` | モデル依存 | プロバイダの `max_concurrency` と同じ値にする | 待ちを Ollama 内部ではなくゲートウェイで行わせ、時間とログに表れるようにする |
| llama.cpp server | `--timeout` | 600秒 | `max_duration` 以上 | サーバー側の読み書きタイムアウト |

---

## Traefik の設定例

[docker-compose.yml](docker-compose.yml) のラベルが基本形です。

```yaml
labels:
  - traefik.enable=true
  - traefik.http.routers.llmgw.rule=Host(`llm.example.com`)
  - traefik.http.routers.llmgw.entrypoints=websecure
  - traefik.http.routers.llmgw.tls.certresolver=letsencrypt
  - traefik.http.services.llmgw.loadbalancer.server.port=4000
```

- llmgw 側では `LLMGW_TRUSTED_PROXIES` に Traefik のネットワーク（例 `172.16.0.0/12`）を指定してください。ログに実際のクライアント IP が記録されるようになります。
- **管理画面を forward auth で守る**場合は、`/admin` 用のルーターにミドルウェアを付け、`LLMGW_ADMIN_TRUST_HEADER=X-Forwarded-User` を設定します。このヘッダは `LLMGW_TRUSTED_PROXIES` からの接続でだけ信頼します。

  ```yaml
  - traefik.http.routers.llmgw-admin.rule=Host(`llm.example.com`) && PathPrefix(`/admin`)
  - traefik.http.routers.llmgw-admin.middlewares=auth@file
  - traefik.http.routers.llmgw-admin.service=llmgw
  ```
- 大きなリクエスト本文を受けるなら、静的設定でエントリポイントの `readTimeout` を延ばします。

  ```yaml
  entryPoints:
    websecure:
      address: ":443"
      transport:
        respondingTimeouts:
          readTimeout: 300s
  ```
- Traefik は SSE をバッファしないので、ストリーミングのための追加設定は要りません。
- `Host()` だけで振り分けていれば、`/v1/*` も `/api/*`（Ollama API と LM Studio 互換のモデル一覧 `/api/v1/models`）も llmgw に届きます。``PathPrefix(`/v1`)`` などでパスを絞っている場合は、`/api` も同じサービスに向けてください。

---

## 運用

### 同時実行制御とキュー

- キーとプロバイダの `max_concurrency` で同時実行数を制限できます（空欄は無制限）。超えた分は FIFO で待ち、`queue_timeout` を過ぎると 503 と `Retry-After` を返します。Anthropic 形式では `overloaded_error` です。
- 枠は、クライアントへの応答が終わった時点ではなく、**上流との接続を閉じた時点**で解放します。待ち時間はログの `queue_ms` に記録します。
- GPU 1台を共有するなら、プロバイダの `max_concurrency` を Ollama の `OLLAMA_NUM_PARALLEL` に合わせてください。
- エイリアスの「キュー待ちになるならフォールバック」を有効にすると、プロバイダが上限に達しているターゲットは待たずに飛ばし、次のターゲットへ進みます。最後のターゲットでは通常どおり待ちます。飛ばしたターゲットは、ログの試行履歴に `busy` として残ります。キーの `max_concurrency` には効きません。

### モニター（処理中とキュー待ちの確認）

管理画面の「モニター」で、いま処理しているリクエストとキュー待ちのリクエストを確認できます。1秒ごとに更新します（タブが裏にある間は止まります）。

- **プロバイダ**：実行中の数と同時実行数の上限、キュー待ちの数。
- **処理中**：プロバイダとモデル、キー、プロンプト（最後のユーザー発言の冒頭）、段階（接続中／応答待ち／プロンプト処理中／生成中）、出力の末尾。5秒以上待っているときは、その段階で効いているタイムアウトの経過と上限を設定名つきで表示します（応答待ちは `ttft_timeout`、プロンプト処理中と生成中は `idle_timeout`）。リクエスト全体の `max_duration` も並べて表示します。
- **キュー待ち**：順番、待ち時間と上限、待っている枠（キーかプロバイダ）。
- 行を押すと、リクエスト全文とそれまでの出力（種類ごとに末尾 32KB まで）を表示します。

プロンプトと出力は、`log_mode` が `full` のキーだけ表示します。`metadata_only` と `none` のキーは、モデルや段階だけを表示します。情報はメモリ上だけに持ち、終わったリクエストは一覧から消えます。トークン数は受信した断片を数えた概算です。プロンプト処理の進捗が出るのは、llama.cpp の進捗通知を有効にしたプロバイダだけです。

### パラメータ上書き（エイリアス）

```json
{
  "defaults":  {"temperature": 0.7},
  "overrides": {"num_ctx": 32768, "keep_alive": "30m", "max_tokens": 4096, "think": false},
  "system_prompt": {"mode": "prepend", "text": "日本語で答えてください。"}
}
```

- `defaults` はクライアントが指定しなかった場合だけ、`overrides` は常に適用します。ただし `overrides.max_tokens` は**上限**として扱います。
- 共通の名前は `temperature`、`top_p`、`top_k`、`seed`、`max_tokens`、`stop`、`presence_penalty`、`frequency_penalty`、`keep_alive`、`think`、`truncate`、`shift` です。それ以外（`num_ctx`、`repeat_penalty`、`min_p` など）は Ollama の `options` として扱います。
- `truncate` と `shift` は Ollama のチャットと生成にだけ送ります。Ollama は既定では、会話がコンテキスト長を超えると古い履歴を黙って切り捨てます。`"defaults": {"truncate": false, "shift": false}` にすると、切り捨てずに 400（`context_length_exceeded`）を返します。管理画面では「コンテキスト長を超えたとき」で設定できます。OpenCode のように会話を圧縮するクライアント用のエイリアスでは、有効にすることを勧めます。片方だけ `false` にしても、もう片方の働きで切り捨てられることがあります。
- どの形式で受けても適用されます。Anthropic 形式のリクエストに `num_ctx` のような Anthropic で表せない項目を適用する場合は、パススルーではなく変換で送ります。

### エイリアスを指すエイリアス

ターゲットには、プロバイダ＋上流モデル名の代わりに別のエイリアスを指定できます。例えば `claude-sonnet-4-5` のターゲットを `qwen3-coder` にしておけば、向き先を `qwen3-coder` 側で変えるだけで両方に反映されます。

- 参照先エイリアスのターゲットが、その位置に優先順のまま展開されます（入れ子も可）。フォールバックも続けて行います。
- 参照先のタイムアウト・パラメータ上書き・モデル情報も適用されます。参照元で設定した項目が優先します（`defaults`／`overrides` はキーごと、システムプロンプトは参照元に設定があれば置き換え）。
- 参照先が無効になっていると、そのターゲットは使いません。キーの許可エイリアスは、クライアントが呼び出したエイリアスだけで判定します。
- 自分自身や循環する参照は保存できません。他のエイリアスから参照されているエイリアスは削除できません。
- ログの試行履歴には、どのエイリアスを経由したかが表示されます。

### Ollama のモデル管理

種別が `ollama` のプロバイダは、管理画面の「プロバイダ」→「モデル管理」で上流 Ollama のモデルを操作できます（Open WebUI の Ollama 管理画面に相当）。

- **一覧**：サイズ、パラメータ数、量子化、更新日時、ロード中かどうか（VRAM 使用量と期限）、そのモデルを使っているエイリアスを表示します。
- **取得（pull）**：`qwen3:8b` のようなライブラリ名や `hf.co/…` を指定します。進捗と転送速度を表示し、途中で中止できます。管理画面内で別のページに移っても続きますが、ブラウザのタブを閉じると中断します（もう一度 pull すると続きから再開します）。
- **作成**：ベースモデル・システムプロンプト・パラメータ（JSON）・テンプレートを入力するか、Modelfile を貼り付けます。「派生」を押すと、既存モデルの設定を読み込んだ状態で作成画面を開きます。GGUF ファイルや ADAPTER からの作成には対応していません。
- **コピー**、**削除**、**アンロード**（メモリから降ろす）。エイリアスが使っているモデルを削除するときは警告します。

操作は監査ログ（`ollama.pull` など）に記録し、終わったらプロバイダのモデル一覧（エイリアス作成時の候補）を更新します。公開 API の `/api/pull` などは引き続き 403 のままで、キーを持つクライアントからは操作できません。

### フォールバック

ターゲットを上から順に試します。次へ進むのは、接続に失敗したとき（`connect_timeout` を含む）と、応答が始まる前に 5xx が返ったときだけです。`ttft_timeout` で失敗したときは、エイリアスの「TTFT タイムアウト時にフォールバック」を有効にしている場合だけ次へ進みます。トークンを返し始めた後はフォールバックしません。プロバイダが同時実行上限に達しているときは、エイリアスの「キュー待ちになるならフォールバック」を有効にしている場合だけ、待たずに次へ進みます（上記「同時実行制御とキュー」）。コンテキスト長の超過では、上流が 5xx を返しても次へ進まず、400（`context_length_exceeded`）を返します。

### ヘルスチェック

有効なプロバイダを `health_check_interval`（既定60秒）ごとに確認し、ダッシュボードに表示します。状態が変わったときは構造化ログにも出します。

### プロンプトログ

- キーの `log_mode` で保存内容を決めます。`full` は本文も保存、`metadata_only` は本文なし、`none` は記録しません。
- 保存する本文は「クライアントから受けたリクエスト」と「クライアントに返したレスポンス」で、どちらも受けた形式のままです。ストリーミングは、組み立てた完全な応答として保存します。中断した場合は、途中までの結果に `interrupted` を付けて保存します。
- base64 の画像・ファイル・音声は `[image: 123KB]`・`[file: 123KB]`・`[audio: 123KB]` に、長い数値配列（埋め込みベクトルなど）は `[N numbers]` に置き換えます。本文は1件あたり1MB（`log_body_max_bytes`）までで、超えた分は切り詰めます。
- リクエストに `x-opencode-session` ヘッダがあれば（OpenCode が送ります）、セッションIDとして記録します。管理画面でこの値を指定すると、その会話のリクエストに絞り込めます。OpenCode では、サブエージェントやフォークした会話も元の会話と同じIDになり、タイトル生成などの補助的なリクエストは別のIDになることがあります。上流には転送しません。
- `log_retention_days`（既定30日）を過ぎたログは自動で削除します。管理画面で検索・閲覧でき、JSONL でエクスポートできます。

### バックアップと復元

```sh
llmgw backup /data/backup-$(date +%F).db          # 稼働中でも可（VACUUM INTO による一貫したコピー）
docker compose exec llmgw llmgw backup /data/backup.db
```

管理画面の「設定」からもダウンロードできます。復元するときは、停止した状態で DB ファイルを置き換えます。このとき `LLMGW_SECRET_KEY` は同じ値でなければなりません（違うとプロバイダのAPIキーを復号できません）。

### パスキー

管理画面には、パスワードのほかにパスキー（WebAuthn）でもログインできます。

- 登録は「設定」→「パスキー」から行います。ログイン画面で「パスキーでログイン」を押すと、ブラウザが登録済みのパスキーを表示します。ユーザー名は入力しません。
- パスキーは管理画面を開いたホスト名（例 `llm.example.com`）に結び付きます。**HTTPS とドメイン名**が必要です（`http://localhost` は例外）。IP アドレスで開いた管理画面では使えません。
- 別のホスト名で開くと、登録済みのパスキーは使えません。リバースプロキシが `Host` を書き換える場合や、サブドメイン間でパスキーを共有したい場合は `LLMGW_WEBAUTHN_RP_ID` を設定します（例 `example.com`）。後から変えると、登録済みのパスキーは使えなくなります。
- 端末を紛失したときは、別の管理者が「管理者」画面の「パスキー削除」で、その管理者のパスキーをすべて削除できます（ログイン中のセッションも無効になります）。パスワードでのログインは引き続き使えます。
- `LLMGW_ADMIN_TRUST_HEADER` でログインしている場合は、パスキーの登録はできません。

### 管理者パスワードを忘れたとき

```sh
llmgw reset-admin-password                        # 生成したパスワードを表示する
llmgw reset-admin-password -password '12文字以上'
docker compose exec llmgw llmgw reset-admin-password
llmgw reset-admin-password -username alice        # admin 以外の管理者
```

指定したユーザー名の管理者がいなければ新しく作成します（`admin` を削除したあとでも復旧できます）。

稼働中でも実行できます。そのアカウントの既存セッションは無効になります。

---

## LiteLLM からの移行

1. **llmgw を起動します**。LiteLLM と同じポート（4000）を使えば、クライアント側の設定変更は base URL のホスト名だけで済みます。
2. **`config.yaml` の `model_list` を取り込みます**。先に dry-run で内容を確認してから実行します。

   ```sh
   docker compose run --rm -v "$PWD/litellm/config.yaml:/config.yaml:ro" llmgw import-litellm -dry-run /config.yaml
   docker compose run --rm -v "$PWD/litellm/config.yaml:/config.yaml:ro" llmgw import-litellm /config.yaml
   ```

   - `model_name` がそのままエイリアス名になります。同じ `model_name` の複数デプロイと `fallbacks` は、ターゲットの優先順に変換します。
   - `ollama/`・`ollama_chat/` は Ollama プロバイダに、`openai/`・`hosted_vllm/`・`lm_studio/` などは OpenAI互換プロバイダになります。クラウドのプロバイダ（`anthropic/` など）は取り込まず、警告を出します。
   - `api_key: os.environ/NAME` は実行時の環境変数から読みます。`temperature` や `num_ctx` などはエイリアスの `defaults` に入れます。
   - **`api_base` に `localhost` と書いてある場合は注意してください**。これは LiteLLM コンテナ自身を指していた値なので、llmgw から届くアドレス（`host.docker.internal` など）に管理画面で直してください。
   - 既にあるエイリアスは飛ばします。`-replace` を付けると置き換えます。
3. **Virtual Key を引き継ぎます**。LiteLLM はキーを `sha256(key)` の16進で保存しており、llmgw と同じ形式です。そのため**再発行なしで、同じキーがそのまま使えます**。

   ```sh
   docker compose exec -T db psql -U <user> -d <db> -At -c \
     "SELECT row_to_json(t) FROM (SELECT token, key_name, key_alias, models, expires, blocked, rpm_limit, max_parallel_requests FROM \"LiteLLM_VerificationToken\") t" > keys.jsonl
   docker compose run --rm -v "$PWD/keys.jsonl:/keys.jsonl:ro" llmgw import-litellm-keys /keys.jsonl
   ```

   引き継ぐ項目は、名前（`key_alias`）、許可モデル（`models`。空または `all-proxy-models` なら全許可）、期限、ブロック状態、RPM 上限、並列数の上限です。**マスターキー（`LITELLM_MASTER_KEY`）は DB に入っていないので引き継げません**。必要なら管理画面で新しいキーを発行してください。予算、チーム、利用額は対象外です。
4. **管理画面と Playground で動作を確認します**。プロバイダの `max_concurrency` やエイリアスの `num_ctx` なども、この時点で調整します。
5. **Traefik のルーターを llmgw に切り替えます**。OpenAI互換のパスは `/v1` 付きでも無しでも受け付けるので、クライアントの base URL はそのまま使えます。
6. 問題がなければ、LiteLLM と Postgres を止めます。LiteLLM 固有の管理API（`/key/generate`、`/spend` など）は提供していません。

---

## 環境変数

| 変数 | 既定 | 説明 |
|---|---|---|
| `LLMGW_SECRET_KEY` | **必須** | プロバイダAPIキーの暗号化（AES-GCM）に使う鍵。未設定なら起動しない。後から変えない |
| `LLMGW_LISTEN` | `:4000` | 待ち受けアドレス |
| `LLMGW_DB_PATH` | `data/llmgw.db`（Docker では `/data/llmgw.db`） | SQLite ファイル |
| `LLMGW_ADMIN_PASSWORD` | ランダム生成 | 初回起動時の管理者パスワード。未設定なら生成して起動ログに一度だけ出す |
| `LLMGW_ADMIN_TRUST_HEADER` | 無効 | このヘッダがあれば管理画面を認証済みとみなす（forward auth 用。信頼するプロキシからの接続に限る） |
| `LLMGW_TRUSTED_PROXIES` | なし | `X-Forwarded-For` を信頼するプロキシ（IP/CIDR、カンマ区切り） |
| `LLMGW_COOKIE_SECURE` | `true` | 管理画面の Cookie の Secure 属性。平文HTTPで使う場合は `false` |
| `LLMGW_WEBAUTHN_RP_ID` | 管理画面のホスト名 | パスキーの RP ID。`Host` を書き換えるプロキシの後ろや、サブドメイン間で共有するときに指定 |
| `LLMGW_MAX_BODY_BYTES` | 64MB | APIリクエスト本文の上限 |
| `LLMGW_READ_TIMEOUT` / `LLMGW_READ_HEADER_TIMEOUT` | `120s` / `10s` | リクエスト本文／ヘッダの受信タイムアウト |
| `LLMGW_SHUTDOWN_TIMEOUT` | `30s` | グレースフルシャットダウンの待ち時間 |
| `LLMGW_OLLAMA_VERSION` | `0.13.0` | `GET /api/version` が返すバージョン |
| `LLMGW_LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error`（ログは JSON で標準出力） |

タイムアウトの全体既定値、keepalive の間隔、ログの保持期間、ヘルスチェックの間隔などは DB に保存し、管理画面の「設定」で変えます。

---

## API の対応状況

| 系統 | エンドポイント |
|---|---|
| OpenAI互換 | `POST /v1/chat/completions`、`POST /v1/completions`、`POST /v1/embeddings`、`GET /v1/models`（`/v1` 無しでも可） |
| Ollama | `POST /api/chat`、`/api/generate`、`/api/embed`、`/api/embeddings`、`GET /api/tags`、`POST /api/show`、`GET /api/ps`、`GET /api/version`。モデル管理系（pull/push/create/copy/delete/blobs）は常に 403 |
| Anthropic互換 | `POST /v1/messages`、`POST /v1/messages/count_tokens` |
| LM Studio互換 | `GET /api/v1/models`（モデル一覧のみ。OpenCode の `lmstudio` プロバイダ向け） |
| LiteLLM互換 | `GET /v1/model/info`（モデル情報のみ。OpenCode の `litellm` プロバイダ向け） |
| 管理 | `/admin/`（画面）、`/admin/api/...`（REST） |
| その他 | `GET /healthz`、`GET /`（`Ollama is running`） |

変換の細かい規則と管理APIの一覧は [docs/api.md](docs/api.md) にあります。

### CLI

```
llmgw serve                                   ゲートウェイを起動（既定）
llmgw backup <path>                           オンラインバックアップ
llmgw reset-admin-password [-username U] [-password P]
llmgw import-litellm [-dry-run] [-replace] <config.yaml>
llmgw import-litellm-keys [-dry-run] <keys.jsonl>
llmgw sql "<SQL>"                             DB に直接 SQL を実行（調査用）
llmgw healthcheck                             /healthz を確認（Docker HEALTHCHECK 用）
llmgw version
```

---

## 開発

```sh
go test ./...                       # ユニットテストと e2e（上流はモック、タイマーは差し替え可能な時計）
go test -race ./...                 # Windows では CGO が要るため、Linux コンテナでの実行を推奨
```

- 変換のテストは、受信3形式 × 送信3形式 × ストリームの有無を、テキスト・画像・ツール呼び出し・thinking を含めて網羅しています（`internal/server/matrix_e2e_test.go`）。
- タイムアウトのテストは、遅延や停止を再現できるモック上流と、差し替え可能な時計を使います。実際の時間は待ちません。
- 実際のモデルと公式 SDK を使う結合テストは [scripts/integration](scripts/integration/README.md) にあります（任意実行）。
- 仕様は [SPEC.md](SPEC.md) にあります。

## ライセンス

[NYSL Version 0.9982](LICENSE)（煮るなり焼くなり好きにしろライセンス）です。
