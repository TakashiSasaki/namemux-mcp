# NameMux を Caddy と systemd で公開する

[日本語 README](../README.ja.md) · [Web app reference](web.md) · [Tor とページ画像の追加](onion-deployment.ja.md) · [Onion の鍵を保護する](onion-key-backup.ja.md)

1台の Linux サーバーで、同じ HTTPS ホストに Web アプリと MCP を公開する例です。公開モードは**認証不要**です。ホストの既存設定や秘密情報はリポジトリの外で管理します。

```text
ブラウザ ─────────────── HTTPS ──┐
MCP クライアント ─────── HTTPS ──┴─ Caddy
                                   ├─ /       → current/web/ の静的ファイル
                                   └─ /mcp    → Unix ソケット → NameMux
```

| 使いたい機能 | 必要なもの |
|---|---|
| DNS、RDAP・WHOIS、Onion の形式検証、PWA | このページの基本構成。MCP は5ツールで、登録先の応答確認は `disabled` |
| 既知の Onion サービスへの `HEAD /` | [専用 Tor クライアントと別名の設定](onion-deployment.ja.md) |
| 公開 Onion ページを画像で確認 | [専用 Tor クライアントと隔離した Chromium](onion-deployment.ja.md)。MCP に `onion_preview` が追加される |

## 1. 環境を確認する

- Linux、systemd、Bash、Git、Go 1.26 以降の修正版、Python 3.9 以降、curl、Caddy 2 を用意します。設定例は Ubuntu 24.04、systemd 255、Caddy 2.8.4 を基準にしています。Node.js 22 以降は Web のテスト用です。
- [Caddy の公式パッケージ](https://caddyserver.com/docs/install)を使い、システムサービス `caddy.service` がユーザー `caddy` として `/etc/caddy/Caddyfile` を読む例です。別の構成では後述するソケットの所有者、設定ファイル、再読み込み先をそろえます。
- 所有するホスト名の A と、使用する場合は AAAA をサーバーに向けます。[Caddy の自動 HTTPS](https://caddyserver.com/docs/automatic-https)を使う例では外部から TCP 80、443 へ到達できるようにします。MCP 用に TCP ポートを開ける必要はありません。
- サーバーから名前解決、DNS over HTTPS・RDAP 用の HTTPS、WHOIS を使う場合は外向き TCP 43 が必要です。HTTP の公開先は専用のホスト名を使います。PWA と `/mcp` はルートを前提にしています。

ここでは新規の配備先を想定します。既存の環境では対象ファイルを先に退避し、別のサービスが使用するポートとソケットを変更しないようにしてください。

初回はソースを取得します。既存のチェックアウトがある場合はそのルートから始めます。

```bash
git clone https://github.com/TakashiSasaki/namemux-mcp.git
cd namemux-mcp
```

以降の Bash 例は、配備用に開いた同じシェルで上から実行します。失敗時は `set -e` でシェルが終了するため、再実行時は作業位置と変数を確認します。`names.example.org` を実際の小文字のドメイン名に置き換えてください。スキーム、ポート、末尾のスラッシュは付けません。作業ファイルは一時ディレクトリに用意します。

```bash
set -euo pipefail
umask 077
host=names.example.org
origin="https://$host"
base=/opt/namemux
stage=$(mktemp -d)
systemctl show caddy.service -p User -p FragmentPath
caddy version
```

## 2. 検証したコミットからリリースを作る

配備したいコミットを選び、未コミットの変更がない状態でビルドします。Web のビルド時に `related_applications` の ID を絶対 URL に変換するため、インストール済みかを判定できるブラウザでは通常のタブでも状態を表示できます。

```bash
test -z "$(git status --porcelain)"
rev=$(git rev-parse --verify HEAD)
release="$base/releases/$rev"
go mod download
go mod verify
go test ./...
go vet ./...
node --test scripts/web.test.mjs
CGO_ENABLED=0 go build -trimpath -buildvcs=true -o "$stage/namemux-mcp" .
go version -m "$stage/namemux-mcp" | grep -F "vcs.revision=$rev"
go version -m "$stage/namemux-mcp" | grep -F 'vcs.modified=false'
"$stage/namemux-mcp" -version
python3 scripts/build-web.py "$origin" "$stage/web"
test "$(git rev-parse HEAD)" = "$rev"
test -z "$(git status --porcelain)"
```

新規のリリースディレクトリにだけ書き込みます。`renderer/render.py` は任意機能のためのファイルで、Web 公開範囲から外しておきます。初回は `current` を作成します。更新時は下の「更新と切り戻し」までリンクを変更しません。

```bash
sudo install -d -m 0755 "$base" "$base/releases"
sudo mkdir -m 0755 "$release"
sudo install -m 0755 "$stage/namemux-mcp" "$release/namemux-mcp"
sudo install -d -m 0755 "$release/web" "$release/web/icons" "$release/renderer"
sudo install -m 0644 "$stage"/web/*.* "$release/web/"
sudo install -m 0644 "$stage"/web/icons/*.png "$release/web/icons/"
sudo install -m 0644 renderer/render.py "$release/renderer/render.py"
diff -qr "$stage/web" "$release/web"
cmp "$stage/namemux-mcp" "$release/namemux-mcp"
cmp renderer/render.py "$release/renderer/render.py"
```

初回のみ実行します。`-T` はリンク先がディレクトリでもその中にリンクを作らない指定です。

```bash
sudo ln -sT "releases/$rev" "$base/current"
```

## 3. systemd で MCP の Unix ソケットを用意する

[systemd.socket](https://www.freedesktop.org/software/systemd/man/latest/systemd.socket.html) が Unix ソケットを作り、接続が来ると対応するサービスにリスナーを1個渡します。Caddy の実行ユーザーだけがソケットに接続できるようにします。`Accept=no` が必要です。

```bash
cat > "$stage/namemux-mcp.socket" <<'UNIT'
[Unit]
Description=NameMux public MCP listener

[Socket]
ListenStream=/run/namemux-mcp.sock
SocketUser=caddy
SocketMode=0600
Accept=no
RemoveOnStop=yes

[Install]
WantedBy=sockets.target
UNIT
```

MCP プロセスは [DynamicUser](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html) で実行します。`-public-origin` に渡す値は Web ビルドと共通です。`-listen` と `-token-file` は認証付きループバック専用です。

```bash
sed "s/names[.]example[.]org/$host/g" > "$stage/namemux-mcp.service" <<'UNIT'
[Unit]
Description=NameMux public MCP server
Requires=namemux-mcp.socket
After=namemux-mcp.socket network.target

[Service]
Type=exec
DynamicUser=yes
User=namemux-mcp
Environment=NAMEMUX_ORIGIN=https://names.example.org
ExecStart=/opt/namemux/current/namemux-mcp -public-origin ${NAMEMUX_ORIGIN}
Restart=on-failure
RestartSec=5s
UMask=0077
NoNewPrivileges=yes
PrivateDevices=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
CapabilityBoundingSet=
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
SocketBindDeny=any
RestrictSUIDSGID=yes
RestrictNamespaces=yes
MemoryDenyWriteExecute=yes
LimitCORE=0
UNIT
```

設定を検証し、ソケットを有効にします。既存の同名ユニットがある場合は差分とバックアップを確認してから反映します。

```bash
sudo systemd-analyze verify "$stage/namemux-mcp.socket" "$stage/namemux-mcp.service"
sudo install -m 0644 "$stage/namemux-mcp.socket" "$stage/namemux-mcp.service" /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now namemux-mcp.socket
systemctl is-active namemux-mcp.socket
sudo -u caddy curl --silent --show-error --noproxy '*' --unix-socket /run/namemux-mcp.sock \
  -o /dev/null -w 'GET /mcp → HTTP %{http_code}\n' "http://$host/mcp"
systemctl is-active namemux-mcp.service
```

最初の GET は **405** が期待値です。これでソケットの権限、プロセス起動、Host の一致を確認できます。`-public-origin` を付けてバイナリを手動起動すると、引き継ぐリスナーがないため失敗します。

## 4. Caddy で HTTPS と静的配信を設定する

以下は独立したサイトブロックです。既存の Caddyfile 全体を置き換えずに読み込みます。[reverse_proxy](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy) でクエリなしの `/mcp` だけを転送し、Host と Origin を保持します。`web/` 以外のソースや設定は配信しません。

```bash
sed "s/names[.]example[.]org/$host/g" > "$stage/namemux.caddy" <<'CADDY'
names.example.org {
	header {
		-Server
		?X-Content-Type-Options nosniff
		?Referrer-Policy no-referrer
		?Cross-Origin-Resource-Policy same-origin
		?Permissions-Policy "camera=(), microphone=(), geolocation=()"
	}

	@mcp expression "{http.request.uri} == \"/mcp\""
	handle @mcp {
		route {
			header X-Robots-Tag "noindex, noarchive"
			request_body {
				max_size 64KiB
			}
			reverse_proxy unix//run/namemux-mcp.sock {
				header_up -Authorization
				header_up -Proxy-Authorization
				header_up -Cookie
				header_down Cache-Control "no-store, no-transform"
				transport http {
					dial_timeout 2s
					response_header_timeout 62s
				}
			}
		}
	}

	@assets {
		method GET HEAD
		path / /style.css /app.js /client.js /results.js /onion.js /preview.js /sha3.js /globe.svg /favicon.svg /manifest.webmanifest /sw.js /icons/*.png
	}
	handle @assets {
		root * /opt/namemux/current/web
		encode gzip
		header Cache-Control "no-cache"
		header Content-Security-Policy "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' blob:; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'; manifest-src 'self'; worker-src 'self'"
		header /manifest.webmanifest >Content-Type "application/manifest+json"
		header /sw.js Service-Worker-Allowed "/"
		header /favicon.svg Cross-Origin-Resource-Policy cross-origin
		header /icons/icon-512.png Cross-Origin-Resource-Policy cross-origin
		file_server
	}

	handle /favicon.ico {
		redir /favicon.svg 302
	}
	handle {
		respond 404
	}
}
CADDY
caddy validate --adapter caddyfile --config "$stage/namemux.caddy"
sudo install -d -m 0755 /etc/caddy/sites
sudo install -m 0644 "$stage/namemux.caddy" /etc/caddy/sites/namemux.caddy
```

MCP が案内する公開アイコン2点は、別のサイトで動くクライアントでも画像として表示できるようにします。ほかの静的ファイルは `same-origin` のままです。`/mcp` に CORS の許可は加えません。

初回は `sudoedit /etc/caddy/Caddyfile` で、次の1行を**サイトブロックの外に1回だけ**追加します。既存の `import` がこのファイルを読み込む場合は追加不要です。バックアップは `import` の対象外に置きます。

```caddyfile
import /etc/caddy/sites/namemux.caddy
```

Caddy が実際に読み込む設定全体を[検証](https://caddyserver.com/docs/command-line#caddy-validate)してから反映します。

```bash
sudo -u caddy caddy validate --adapter caddyfile --config /etc/caddy/Caddyfile
sudo systemctl reload caddy.service
systemctl is-active caddy.service
```

ユーザーサービスで運用している場合は、`SocketUser` をそのユーザーに変更します。そのアカウントで実際の Caddyfile を検証し、`systemctl --user reload caddy.service` を実行します。静的ファイルを更新するだけなら Caddy の再読み込みは不要です。

## 5. 公開後に確認する

```bash
curl -fsS -o /dev/null -w 'HTTPS / → %{http_code}\n' "$origin/"
curl -fsS "$origin/manifest.webmanifest" | python3 -m json.tool
curl -fsSI "$origin/sw.js"
curl -fsSI "$origin/favicon.svg"
curl -fsSI "$origin/icons/icon-512.png"
curl -sS -o /dev/null -w 'GET /mcp → %{http_code}\n' "$origin/mcp"

namemux_rpc() {
  curl --fail-with-body --silent --show-error --max-time 65 \
    -H 'Content-Type: application/json' \
    -H 'Accept: application/json, text/event-stream' \
    -H "Origin: $origin" "$@" "$origin/mcp"
}

namemux_rpc --data '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","clientInfo":{"name":"deployment-check","version":"1.0"},"capabilities":{}}}' |
  python3 -m json.tool
```

`result.serverInfo.websiteUrl` が自分のサイトを指し、`icons` の各 `src` が HTTP 200 と `Cross-Origin-Resource-Policy: cross-origin` を返すことを確認します。`/sw.js` は `same-origin` です。アイコンを変更するときは、各ファイルの SHA-256 の先頭12桁を `main.go` の対応する `?v=` に設定して再ビルドします。`go test ./...` でファイルと初期化応答の一致を検証できます。

次の `proto` は `result.protocolVersion` の値にそろえます。初期化完了の通知には HTTP 202 が返ります。

```bash
proto=2025-11-25
namemux_rpc -H "MCP-Protocol-Version: $proto" -o /dev/null -w '通知 → %{http_code}\n' \
  --data '{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}'
namemux_rpc -H "MCP-Protocol-Version: $proto" \
  --data '{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}' |
  python3 -c 'import json,sys; print([t["name"] for t in json.load(sys.stdin)["result"]["tools"]])'
```

- トップは 200、`GET /mcp` は 405。ブラウザの「MCP 接続 → 接続テスト」で同じツール数を確認します。公開モードは [Streamable HTTP](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports) の POST に応答します。
- 「Onion → アドレス検証 → 端末内」で `invalid.onion` を試します。初回読み込み後、オフラインでも無効と表示されます。ネットワークが必要な照会は再接続してから試します。
- マニフェストの `id` と `scope` は `/`、`related_applications[0].id` は公開オリジン末尾に `/` を付けた値です。インストール可能なブラウザで起動を確認します。
- ログを追加するときはツール引数、リクエスト本文、クエリ、Cookie や認証ヘッダーを保存しない設定にします。安易に CORS を開放したり、`/mcp` をキャッシュしたりしないでください。

## 6. 更新と切り戻し

新しいシェルで手順1の変数を設定し、手順2で新しいリリースを作ります。旧版は動作確認が済むまで保持します。ここではホスト名と設定が変わらない場合を扱います。

```bash
previous=$(readlink -f "$base/current")
test -x "$previous/namemux-mcp"
printf '旧版 %s\n新版 %s\n' "$previous" "$release"

namemux_switch_release() {
  local target="$1"
  test -x "$target/namemux-mcp" && test -f "$target/web/index.html" || return 1
  sudo ln -sT "$target" "$base/.next-$$"
  sudo mv -Tf "$base/.next-$$" "$base/current"
  sudo systemctl restart namemux-mcp.service
}

printf '%s\n' "$previous" > "$stage/previous-release"
printf '切り戻し先の控え %s\n' "$stage/previous-release"
namemux_switch_release "$release"
readlink -f "$base/current"
"$base/current/namemux-mcp" -version
```

切り替え前に表示した旧版のパスを配備記録に残し、手順5を再実行します。ソケットを維持しても、サービス再起動時に処理中の要求が中断される場合があります。切り戻す場合は同じシェルで以下を実行します。シェルが終了した場合は `base=/opt/namemux`、記録した `previous` と上記の関数だけを再設定してから実行します。

```bash
namemux_switch_release "$previous"
```

ユニット、Caddy、画像生成の実行環境も変更した場合は、それぞれ対応する旧版へ戻します。ユニット変更時は `systemctl daemon-reload` 後に対象サービスを再起動します。ソケットの所有者やパスを変更する場合は、サービスを停止してソケットを再起動し、権限を再確認します。Caddy の変更時は手順4の検証と再読み込みが必要です。

`docs/guide.md` は Go バイナリに埋め込まれます。これ以外の説明書だけを変更した場合、アプリの更新は不要です。

Web 素材を変更したときは `web/sw.js` のキャッシュ名とファイル一覧、Caddy の許可パスを確認します。更新後も `/` から開き直し、旧キャッシュの削除と再接続後の動作を確認します。

## 問題の切り分け

| 症状 | 最初に確認する箇所 |
|---|---|
| 502、ソケットへの接続失敗 | `systemctl status namemux-mcp.socket namemux-mcp.service`、`stat /run/namemux-mcp.sock`、Caddy の実行ユーザー |
| MCP で 403 | `-public-origin` と Host、Origin、HTTPS の一致。Origin を偽装するヘッダーの上書きがないか |
| 404、405、413 | `/mcp` の末尾にスラッシュやクエリがないか、POST か、JSON が 64 KiB 以内か |
| トップは表示されるが操作できない | ブラウザのネットワーク欄で JS の 404、MIME 型、CSP、サービスワーカーと公開版の差を確認 |
| サービスが起動しない | `sudo journalctl -u namemux-mcp.service -u namemux-mcp.socket -b -n 60 --no-pager`。`current` のリンク先と実行権限も確認 |
