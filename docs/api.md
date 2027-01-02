# llmgw API リファレンス

## 公開API

### 共通

- 認証は `Authorization: Bearer <key>` または `x-api-key: <key>` で行います。認証エラーは、受けた系統のエラー形式で返します。
- エラーの形式は系統ごとに次のとおりです。
  - OpenAI：`{"error":{"message","type","code"}}`
  - Ollama：`{"error":"..."}`
  - Anthropic：`{"type":"error","error":{"type","message"}}`
- キュー待ちのタイムアウトは 503 と `Retry-After` を返します（Anthropic 形式では `overloaded_error`）。それ以外のタイムアウトは 504 で、メッセージにどの段階のタイムアウトかが入ります（例 `timeout: ttft exceeded 300s`）。`ttft`、`idle`、`max_duration` では、同じ重い処理が繰り返されないよう `X-Should-Retry: false` を付けます。
- コンテキスト長の超過は、上流のステータスや伝え方にかかわらず 400 で返します。OpenAI 形式では `code` が `context_length_exceeded` になります。応答開始後はストリーム内エラーで同じ `code` を返します。次のターゲットへはフォールバックしません。
- 上流の 429 と 503 に `Retry-After` があれば、そのまま伝えます（503 は 502 に変換して返します）。
- OpenAI 互換の上流が `finish_reason` を返さずに `[DONE]` で終えた場合は、途中で切れたものとしてエラーにします（リクエストログの試行履歴には `stream_error` と残ります）。
- 応答開始後のエラーは、形式ごとに次の表現で送って接続を閉じます。
  - OpenAI：`data: {"error":...}`。`[DONE]` は送りません。
  - Anthropic：`event: error`
  - Ollama：`{"error":"..."}` の行

### 変換の規則（要点）

| 項目 | 規則 |
|---|---|
| パススルー | 受けた形式を上流がそのまま扱える場合（OpenAI→OpenAI互換、Ollama→Ollama、Anthropic→Anthropic互換プロバイダ）は、モデル名の書き換え・ストリーム強制・パラメータ上書きだけを行って転送します。未知のフィールドもそのまま送ります |
| ツール呼び出し | ストリーム中に断片で届く引数は組み立てます。`tool_call_id` と `tool_use_id` は同じ値を使います。Ollama の呼び出しには ID がないので、ゲートウェイが振ります。Ollama の `tool_name` は、直前の呼び出しと名前で対応付けます |
| 画像 | OpenAI の data URL、Ollama の base64、Anthropic の `source.base64` を相互に変換します。Ollama には http(s) の画像URLを渡せないため 400 にします（ゲートウェイは画像を取得しに行きません） |
| ファイル（PDF など） | OpenAI の `file` パート（`file_data` の data URL・生 base64、または `file_id`）と Anthropic の `document` ブロック（`base64`・`url`・`file`）を受け付け、OpenAI互換の上流へは `file` パートとして渡します。Anthropic 互換の上流へ Anthropic 形式のまま中継するときは、ブロックをそのまま渡します。Ollama はファイルを受け取れないため 400 にします。OpenAI互換の上流でも、http(s) の文書URLは 400 にします（ゲートウェイは取得しに行きません）。上流のサーバーやモデル自体がファイルに対応していない場合は、上流のエラーがそのまま返ります |
| テキスト文書 | `text/*`、JSON、YAML、XML などテキスト系のファイルと、Anthropic の `text`・`content` ソースの `document` は、受信時にテキストに展開します。そのため上流の種類を問わず使えます。UTF-8 でないものは 400 にします |
| 音声 | OpenAI の `input_audio` を OpenAI互換の上流へ渡します。Ollama 宛ては 400 にします |
| 思考 | Ollama の `thinking`、OpenAI互換の `reasoning_content`／`reasoning`、Anthropic の `thinking` ブロックを相互に変換します。過去のターンの思考も、OpenAI互換の上流には `reasoning_content` として送ります。Anthropic 形式で `thinking` を指定しない要求は、思考オフとして扱います |
| `stop_reason` | `end_turn`／`max_tokens`／`tool_use`／`stop_sequence` と、`stop`／`length`／`tool_calls` を対応付けます |
| `/api/generate` → OpenAI互換 | system と user のチャットに変換します。`template`・`context`・`raw`・`suffix` は 400 にします |
| `/v1/completions` → Ollama | `/api/generate`（`prompt`/`suffix`）に変換し、既定で `think:false` を送ります |
| `count_tokens` | 上流が数えられればその値、そうでなければ文字数からの概算を返します |
| 無視するフィールド | `cache_control`、`metadata`、サーバーツール（`web_search` など）、`service_tier` など |

### LM Studio互換のモデル一覧（`GET /api/v1/models`）

キーで使える有効なエイリアスを、LM Studio の REST API と同じ形で返します。推論には使わず、一覧の取得専用です（OpenCode の `lmstudio` プロバイダ向け）。キーがない・無効なら 401（OpenAI 形式のエラー）を返します。

```json
{"models": [{"type": "llm", "key": "qwen3", "display_name": "qwen3", "architecture": "qwen3",
  "loaded_instances": [], "max_context_length": 32768,
  "capabilities": {"vision": false, "trained_for_tool_use": true}}]}
```

- `key` はエイリアス名です。`loaded_instances` は常に配列、`max_context_length` は常に整数か `null`、`type` は `llm` か `embedding` です（`decision` は返しません）。
- ターゲットの先頭が Ollama なら `/api/show` と `/api/ps` から、LM Studio なら上流の `/api/v1/models` の該当エントリから値を作ります（LM Studio のエントリは `key` だけ書き換えてほぼそのまま返します）。上流の情報は数十秒〜5分キャッシュします。
- エイリアスの `model_info` で上書きできます（下記）。

### LiteLLM互換のモデル情報（`GET /v1/model/info`）

キーで使える有効なエイリアスと対応機能を、LiteLLM の `/v1/model/info` と同じ形で返します。一覧の取得専用です（OpenCode の `litellm` プロバイダ向け）。キーがない・無効なら 401（OpenAI 形式のエラー）を返します。

```json
{"data": [{"model_name": "qwen", "litellm_params": {"model": "qwen3:8b"},
  "model_info": {"mode": "chat", "max_input_tokens": 32768, "max_output_tokens": null,
  "supports_function_calling": true, "supports_vision": false, "supports_pdf_input": false,
  "supports_reasoning": true, "reasoning_effort_levels": ["none", "high"], "default_reasoning_effort": "high"}}]}
```

- 値は `/api/v1/models` と同じ判定で作ります。`mode` は埋め込み専用モデルなら `embedding`、それ以外は `chat` です。`max_input_tokens` は判定できなければ `null` です。
- 複数のターゲットを持つエイリアスでは、先頭のターゲットだけを申告します。
- `litellm_params.model` は先頭ターゲットの上流モデル名です。キーの利用者に見えます。上流の URL、プロバイダ名、キーは返しません。
- `supports_vision` と `supports_pdf_input` の `null` は「不明」です。上流から判定できず、手動設定もないときに返します。PDF は、Ollama なら `false`、それ以外は手動設定がなければ `null` です。
- 思考の項目は、判定できたときか手動設定があるときだけ返します。
  - Ollama の `/api/show` に `thinking` オブジェクトがあれば、その `values` と `default` に従います。`none` は、思考を止められるモデルでだけ選択肢に入ります。オン・オフだけのモデルの選択肢は `none` と `high` です。
  - 送信時は、要求された `reasoning_effort` をモデルの対応値のうち最も近いものに丸めます。オン・オフだけのモデルには `true` か `false` を送ります。対応値が分からなければ `low`、`medium`、`high` に丸めます。思考に対応しないモデルには、オンの指定を送りません（Ollama が 400 を返すため）。Ollama 形式のパススルーでは丸めません。
  - `thinking` オブジェクトがなければ `capabilities` で判定し、選択肢は `none` と `high` にします（gpt-oss は `low`、`medium`、`high`）。
- `max_output_tokens` と `base_model` は手動設定があるときだけ返します（`max_output_tokens` は、なければ `null`）。
- 手動設定はエイリアスの `model_info` で行います。キーは `context_length`、`max_output_tokens`、`tools`、`vision`、`pdf`、`reasoning`、`reasoning_efforts`（文字列の配列）、`default_reasoning_effort`、`base_model` です。別のエイリアスを経由するターゲットには、参照先の設定が引き継がれます。

## 管理API（`/admin/api`）

ログインすると、HttpOnly の Cookie（`llmgw_session`、SameSite=Strict、Path=/admin）と CSRF トークンが返ります。GET 以外のリクエストには `X-CSRF-Token` ヘッダが必要です。別サイトからのリクエスト（Origin や Sec-Fetch-Site で判定）は拒否します。

```sh
B=http://localhost:4000
CSRF=$(curl -s -c cj.txt $B/admin/api/login -H 'Content-Type: application/json' -d '{"username":"admin","password":"..."}' | jq -r .csrf_token)
H=(-b cj.txt -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json')
curl -s "${H[@]}" $B/admin/api/keys -d '{"name":"open-webui","allowed_aliases":["qwen3"]}'
```

| メソッドとパス | 内容 |
|---|---|
| `POST /login`、`POST /logout`、`GET /session` | セッション。ログインの失敗は同じ IP から15分に5回まで |
| `POST /password` | パスワード変更（12文字以上）。他のセッションは無効になる |
| `GET /admins`、`POST /admins` `{username, password}` | 管理者の一覧と追加。ユーザー名は空白を含まない64文字以内、パスワードは12文字以上。同名は 409 |
| `DELETE /admins/{id}` | 管理者の削除（初期管理者 `admin` も削除できる）。自分自身は 400、最後の1人は 409 |
| `POST /admins/{id}/password` `{new_password}` | 他の管理者のパスワード再設定。その管理者のセッションはすべて無効になる。自分のパスワードは `POST /password` で変更する |
| `POST /login/passkey/begin`、`POST /login/passkey/finish` `{id, client_data_json, authenticator_data, signature, user_handle}` | パスキーでのログイン。`begin` は `navigator.credentials.get()` に渡す `publicKey`（バイナリは base64url）を返す。`finish` は `POST /login` と同じ応答。失敗は `POST /login` と同じレート制限に数える |
| `GET /passkeys` | 自分のパスキーの一覧と、この管理画面の RP ID |
| `POST /passkeys/register/begin`、`POST /passkeys/register/finish` `{name, credential: {id, client_data_json, authenticator_data, public_key, public_key_algorithm, transports}}` | パスキーの登録。`begin` は `navigator.credentials.create()` に渡す `publicKey` を返す。`public_key` は `getPublicKey()`（SPKI）、`authenticator_data` は `getAuthenticatorData()` の値。対応アルゴリズムは ES256・EdDSA・RS256。同じパスキーの二重登録は 409 |
| `DELETE /passkeys/{id}` | 自分のパスキーの削除 |
| `DELETE /admins/{id}/passkeys` | 他の管理者のパスキーをすべて削除し、その管理者のセッションも無効にする（端末紛失時用）。`{deleted}` を返す |
| `GET/POST /keys`、`GET/PATCH/DELETE /keys/{id}` | キー。平文は作成時の応答でだけ返す。編集できる項目：`name`、`allowed_aliases`、`expires_at`、`log_mode`、`max_concurrency`、`rpm_limit`、`nonstream_keepalive`、`status` |
| `POST /keys/{id}/rotate` `{grace_minutes}` | 再発行（猶予0〜10080分） |
| `POST /keys/{id}/disable`、`/enable` | 無効化と有効化 |
| `GET/POST /providers`、`GET/PATCH/DELETE /providers/{id}` | プロバイダ。`api_key` は書き込み専用で、`null` を送ると削除。エイリアスが使っているプロバイダの削除は 409。`use_max_tokens` と `fill_reasoning_content`（既定はどちらも `false`）は OpenAI 互換の上流への送信を調整する。前者は `max_completion_tokens` を `max_tokens` に改名し（両方あれば前者の値を使う）、後者は `reasoning_content` のない assistant メッセージに空文字を補う。`prompt_progress`（既定 `false`、llama.cpp 専用）は `return_progress: true` を付け、プロンプト処理が進んでいる間は `ttft_timeout` で切らない |
| `GET /aliases/guessed-contexts` | コンテキスト長が推定値（学習時の最大長）のエイリアスを `{"data": {"<エイリアスID>": 長さ}}` で返す。上流に問い合わせる。`num_ctx` などで実際の値が分かるもの、手動設定があるものは含まない |
| `POST /providers/{id}/test` | 疎通確認。`{"apply_anthropic": true}` を送ると、検出した Anthropic 互換かどうかを設定に反映する |
| `GET /providers/{id}/ollama/models` | Ollama の `/api/tags` に、ロード中のモデルの情報（`loaded`：`size_vram`、`expires_at`。ロードされていなければ `null`）を加えて返す。種別が `ollama` でないプロバイダは 400 |
| `GET /providers/{id}/ollama/show?model=` | `/api/show` の結果（`tensors` を除く） |
| `POST /providers/{id}/ollama/pull` `{model, insecure?}` | モデルを取得する。応答は Ollama の進捗をそのまま流す NDJSON（`{"status","digest","total","completed"}`、最後が `{"status":"success"}`、途中のエラーは `{"error"}` 行）。接続を切ると中断する |
| `POST /providers/{id}/ollama/create` | モデルを作成する（応答は pull と同じ NDJSON）。`model`、`from`、`system`、`template`、`parameters`、`messages`、`license`、`quantize` を受け付ける。`modelfile`（文字列）を送ると FROM／PARAMETER／SYSTEM／TEMPLATE／MESSAGE／LICENSE を解釈して各項目に変換する（個別に指定した項目が優先）。ファイル・ADAPTER からの作成は 400 |
| `POST /providers/{id}/ollama/copy` `{source, destination}` | モデルをコピーする（204） |
| `DELETE /providers/{id}/ollama/models?model=` | モデルを削除する（204。存在しなければ 404） |
| `POST /providers/{id}/ollama/unload` `{model}` | モデルをメモリから降ろす（`keep_alive: 0`。204） |
| `GET/POST /aliases`、`GET/PATCH/DELETE /aliases/{id}` | エイリアス。`targets` は配列の順が優先順で、要素は `{provider_id, upstream_model}` か、別のエイリアスを指す `{alias_id}`／`{alias: "名前"}`（応答の `type` は `provider`／`alias`）。自分自身や循環する参照は 400、他のエイリアスから参照されているエイリアスの削除は 409。`effective` はエイリアス参照を展開した後の試行順で、経由したエイリアスを `via_alias` に入れる。`effective` に実効タイムアウトと継承元が入る。`fallback_on_queue`（`bool`、`null` は継承＝しない）は、空き枠のないプロバイダのターゲットを待たずに飛ばす設定（最後のターゲットでは待つ。`effective` にも実効値が入る）。`model_info`（`{"context_length": 正の整数, "tools": bool, "vision": bool, "pdf": bool}`、各キーは `null` か省略で自動判定。`pdf` の自動判定は常に `false`）は `/api/v1/models`・`/v1/model/info` で返す値の上書き |
| `GET/PATCH /settings` | 設定。時間は ms で指定する |
| `GET /logs`、`GET /logs/{id}`、`GET /logs/export` | ログ。絞り込みは `from`、`to`、`key_id`、`alias`、`status`（`200`/`4xx`/`5xx`/`error`）、`session_id`（`x-opencode-session` ヘッダの値。完全一致）、`q`、`limit`、`before_id` |
| `GET /live` | 処理中とキュー待ちのリクエスト。`providers`（`active`、`queued`、`max_concurrency`。0 は無制限）と `requests` を返す。`phase` は `starting`／`queue_key`／`queue_provider`／`connecting`／`waiting`（モデルの読み込みかプロンプト処理）／`prompt`（上流が進捗を通知）／`generating`／`finishing`。`queue_position` は1が次、`silent_ms` と `timeout_ms` はその段階のタイマーの経過と上限（0 は無制限）、`run_ms` と `max_duration_ms` はキュー待ちを除く全体の経過と上限、`tokens` は概算。`log_mode` が `full` でないキーは `body_hidden: true` で、本文を含まない |
| `GET /live/{id}`、`GET /live/{id}/request` | 処理中の1件の出力（`reasoning`、`content`、`tool_calls`。それぞれ末尾 32KB まで）と、リクエスト本文（画像などの置換とサイズ上限はログと同じ）。終わったリクエストは 404 |
| `GET /audit-logs?limit=&before_id=` | 監査ログ |
| `POST /playground/{APIパス}?key_id=N` | 指定したキーとして API を実行する。`key_id` を省くと管理者として全エイリアスを使える |
| `GET /backup` | DB のバックアップをダウンロードする |

`LLMGW_ADMIN_TRUST_HEADER` を設定すると、信頼するプロキシからそのヘッダ付きで来たリクエストを認証済みとして扱います。この場合 CSRF トークンは使わず、別サイトからのリクエストの拒否と、本文を JSON に限ることで防ぎます。
