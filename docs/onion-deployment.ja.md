# NameMux に Tor とページ画像を追加する

[基本構成](deployment.ja.md)の公開 MCP が動作してから進めます。Onion アドレスの形式検証は基本構成に含まれます。以下の追加機能に、Onion サービスの**秘密鍵は不要**です。

| 用途 | 実施する手順 | 通信 |
|---|---|---|
| 登録したサービスの応答だけを調べる | 1 → 2 → 4 | 固定の別名に `HEAD /` |
| 入力された公開 URL を画像で確認する | 1 → 3 → 4 | v3 URL へ1回の GET と、ネットワークを隔離した画像生成 |
| 両方を使う | 1 → 2 → 3 → 4 | 上記の両方 |

以下は Ubuntu 24.04、systemd 255 の例です。基本構成と同じ `/opt/namemux/current`、`namemux-mcp.service` を使います。各設定ファイルはホスト側に作成します。既存の同名ファイルやグループがある場合は、所有者、用途、権限を先に確認してください。

## 1. 専用の Tor クライアントを用意する

Tor の実行ファイルを `/usr/bin/tor` に用意します。パッケージによっては別の既定インスタンスが起動します。既存の Tor サービスやブリッジと設定、鍵、データディレクトリを共有しない構成です。

```bash
set -euo pipefail
umask 077
stage=$(mktemp -d)
dropins=/etc/systemd/system/namemux-mcp.service.d
/usr/bin/tor --version
getent group namemux-socks >/dev/null || sudo groupadd --system namemux-socks
sudo install -d -m 0755 /etc/namemux "$dropins"

cat > "$stage/torrc" <<'TOR'
ClientOnly 1
ExitRelay 0
ORPort 0
DirPort 0
ControlPort 0
DataDirectory /var/lib/private/namemux-tor
SocksPort unix:/run/namemux-tor/socks OnionTrafficOnly
UnixSocksGroupWritable 1
SafeLogging 1
AvoidDiskWrites 1
Log notice stdout
TOR
sudo install -m 0644 "$stage/torrc" /etc/namemux/torrc
```

[Tor の `OnionTrafficOnly`](https://manpages.debian.org/trixie/tor/tor.1.en.html) で、この SOCKS ソケットの宛先を Onion に限定します。ここでは TCP の SOCKS リスナー、リレー、Exit を有効にしません。通常の DNS と登録情報の照会は別の経路です。

```bash
cat > "$stage/namemux-tor.service" <<'UNIT'
[Unit]
Description=Dedicated Tor client for NameMux
Wants=network-online.target
After=network-online.target

[Service]
Type=exec
DynamicUser=yes
User=namemux-tor
Group=namemux-socks
StateDirectory=namemux-tor
StateDirectoryMode=0700
RuntimeDirectory=namemux-tor
RuntimeDirectoryMode=0750
UMask=0077
ExecStartPre=/usr/bin/tor -f /etc/namemux/torrc --verify-config
ExecStart=/usr/bin/tor -f /etc/namemux/torrc
Restart=on-failure
RestartSec=15s
NoNewPrivileges=yes
PrivateDevices=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
CapabilityBoundingSet=
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
SocketBindDeny=any
LimitCORE=0
UNIT

cat > "$stage/10-tor.conf" <<'UNIT'
[Unit]
Wants=namemux-tor.service
After=namemux-tor.service

[Service]
SupplementaryGroups=namemux-socks
Environment=NAMEMUX_PREVIEW=
ExecStart=
ExecStart=/opt/namemux/current/namemux-mcp -public-origin ${NAMEMUX_ORIGIN} -tor-socks unix:/run/namemux-tor/socks $NAMEMUX_PREVIEW
UNIT
sudo install -m 0644 "$stage/namemux-tor.service" /etc/systemd/system/
sudo install -m 0644 "$stage/10-tor.conf" "$dropins/"
sudo systemctl daemon-reload
sudo systemctl start namemux-tor.service
sudo journalctl -u namemux-tor.service -b -n 30 --no-pager
sudo stat /run/namemux-tor/socks
```

初回はログの `Bootstrapped 100%` まで待ちます。`After=` は起動順だけを決めます。`DataDirectory` は `DynamicUser=yes` と [StateDirectory](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html) が作成する実体のパスを使っています。ディストリビューションや Tor のアクセス制御ポリシーに合わせて、専用ディレクトリとソケットへのアクセスだけを許可してください。

## 2. 登録先への応答確認を追加する場合

管理下の公開サービスの v3 ホスト名だけを1行で記載したファイルを用意します。スキーム、パス、秘密鍵は含めません。下の `/path/to/public-hostname` を用意したファイルに置き換えます。実際の [HiddenServiceDir](https://community.torproject.org/onion-services/setup/) を MCP に公開しないでください。

```bash
sudo install -o root -g root -m 0600 /path/to/public-hostname /etc/namemux/web-hostname
cat > "$stage/20-status.conf" <<'UNIT'
[Service]
LoadCredential=web-hostname:/etc/namemux/web-hostname
ExecStart=
ExecStart=/opt/namemux/current/namemux-mcp -public-origin ${NAMEMUX_ORIGIN} -tor-socks unix:/run/namemux-tor/socks -onion web=%d/web-hostname $NAMEMUX_PREVIEW
UNIT
sudo install -m 0644 "$stage/20-status.conf" "$dropins/"
```

[systemd の資格情報機能](https://systemd.io/CREDENTIALS/) がサービスの起動時にファイルを渡します。`%d` はそのサービスの資格情報ディレクトリです。MCP の利用者には `web` という別名を表示します。アドレスを変更したらファイルを入れ替えて MCP を再起動します。

## 3. ページ画像を追加する場合

`onion_preview` を有効にすると匿名の利用者も公開 Onion v3 URL を指定できます。NameMux が受け取る URL にはパスとクエリが含まれます。画像生成プロセスに渡るのは取得した HTML です。応答の HTML 自体にアドレスなどが含まれる場合があります。

### 3.1. 実行環境

[画像生成の制約](../renderer/README.md)を先に確認します。独立した非特権プロセス、IP 通信の禁止、Chromium のサンドボックスが必要です。これらを利用できない場合は、画像機能を有効にしないでください。

Python の venv、Chromium の依存ライブラリ、日本語フォントを入れます。以下の初回構築例は管理者が管理する専用ディレクトリを使います。[Playwright の install-deps](https://playwright.dev/python/docs/browsers) は OS のパッケージを変更するので、サーバーのパッケージ管理手順に合わせてください。

```bash
getent group namemux-render >/dev/null || sudo groupadd --system namemux-render
getent group namemux-browser >/dev/null || sudo groupadd --system namemux-browser
runtime=/opt/namemux-render
sudo test ! -e "$runtime"
sudo install -d -m 0750 -o root -g namemux-browser "$runtime"
sudo python3 -I -m venv "$runtime/venv"
py="$runtime/venv/bin/python3"
sudo "$py" -I -m pip install --only-binary=:all: 'playwright==1.64.1'
sudo "$py" -I -m playwright install-deps chromium
sudo env PLAYWRIGHT_BROWSERS_PATH="$runtime/download" \
  "$py" -I -m playwright install --only-shell chromium
shell=$(sudo find "$runtime/download" -type f -name chrome-headless-shell -print -quit)
test -n "$shell"
sudo mv -T "$(dirname "$shell")" "$runtime/chromium"
sudo chown -R root:namemux-browser "$runtime"
sudo chmod -R u=rwX,g=rX,o= "$runtime"
sudo test -x "$runtime/chromium/chrome-headless-shell"
```

`1.64.1` は構成例のバージョンです。Playwright と対応ブラウザを一緒に更新し、配備時点で保守されている版を使います。アプリ側はリリースの `renderer/render.py` を使います。専用環境は root だけが書き換えられるようにします。

### 3.2. リクエストごとに隔離して描画する

画像生成用のソケットは `Accept=yes` です。1接続ごとに `namemux-render@.service` が起動します。NameMux はソケット用の `namemux-render` グループ、画像生成側はブラウザ実行用の `namemux-browser` グループを使います。

```bash
cat > "$stage/namemux-render.socket" <<'UNIT'
[Unit]
Description=Private socket for NameMux previews

[Socket]
ListenStream=/run/namemux-render.sock
SocketUser=root
SocketGroup=namemux-render
SocketMode=0660
Accept=yes
MaxConnections=1
Backlog=2
RemoveOnStop=yes
UNIT

cat > "$stage/namemux-render@.service" <<'UNIT'
[Unit]
Description=One offline NameMux page image
After=apparmor.service

[Service]
Type=exec
DynamicUser=yes
User=namemux-view
Group=namemux-browser
StandardInput=socket
StandardOutput=socket
StandardError=journal
ExecStart=/opt/namemux-render/venv/bin/python3 -IB /opt/namemux/current/renderer/render.py
Environment=NAMEMUX_CHROMIUM=/opt/namemux-render/chromium/chrome-headless-shell
Environment=HOME=/tmp TMPDIR=/tmp XDG_CONFIG_HOME=/tmp/config XDG_CACHE_HOME=/tmp/cache LANG=C.UTF-8
WorkingDirectory=/tmp
UMask=0077
PrivateNetwork=yes
IPAddressDeny=any
RestrictAddressFamilies=AF_UNIX
SocketBindDeny=any
TemporaryFileSystem=/tmp:rw,nosuid,nodev,noexec,size=128M,mode=1777 /run:ro /var/tmp:ro
InaccessiblePaths=-/srv -/mnt -/media -/var/lib -/var/log -/var/cache -/etc/tor -/etc/namemux -/etc/ssl/private
ProtectHome=yes
ProtectSystem=strict
PrivateDevices=yes
NoNewPrivileges=yes
CapabilityBoundingSet=
ProtectKernelModules=yes
ProtectKernelTunables=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectProc=invisible
RestrictRealtime=yes
RestrictSUIDSGID=yes
LimitCORE=0
KillMode=control-group
RuntimeMaxSec=14
TimeoutStopSec=2
TasksMax=128
MemoryMax=780M
CPUQuota=140%
UNIT

cat > "$stage/30-preview.conf" <<'UNIT'
[Unit]
Wants=namemux-render.socket
After=namemux-render.socket

[Service]
SupplementaryGroups=namemux-render
Environment=NAMEMUX_PREVIEW=-preview-socket=/run/namemux-render.sock
UNIT
sudo install -m 0644 "$stage/namemux-render.socket" "$stage/namemux-render@.service" /etc/systemd/system/
sudo install -m 0644 "$stage/30-preview.conf" "$dropins/"
```

`PrivateNetwork` と `RestrictAddressFamilies` に加えて、ホスト側の Unix ソケットを `/run` ごと隠します。他に秘密情報を置いているディレクトリがあれば `InaccessiblePaths` に追加します。Chromium のサンドボックスが使うユーザー名前空間は残します。[Ubuntu の AppArmor 制限](https://discourse.ubuntu.com/t/ubuntu-24-04-lts-noble-numbat-release-notes/39890)に該当する場合、拒否ログと実体のパスを確認し、管理者のポリシーに沿ってその実行ファイルだけに必要な権限を付与します。`--no-sandbox` やシステム全体の制限解除は使用しません。

### 3.3. Ubuntu でユーザー名前空間の作成を拒否された場合だけ

起動失敗時は `sudo journalctl -k -b --grep='userns_create'` で拒否の対象を確認します。既存プロファイルがある場合は管理元のポリシーを使います。以下は AppArmor 4 が有効で既存プロファイルのない専用バイナリに対する例です。

```bash
cat > "$stage/namemux-preview-browser" <<'PROFILE'
abi <abi/4.0>,
profile namemux-preview-browser /opt/namemux-render/chromium/chrome-headless-shell flags=(unconfined) {
  userns,
}
PROFILE
sudo apparmor_parser -Q -K "$stage/namemux-preview-browser"
sudo install -m 0644 "$stage/namemux-preview-browser" /etc/apparmor.d/
sudo apparmor_parser -r /etc/apparmor.d/namemux-preview-browser
```

この例は該当する実行ファイルのユーザー名前空間作成を許可します。`flags=(unconfined)` は AppArmor による追加のファイルアクセス制限を提供しないため、親ディレクトリと実行ファイルの所有者、systemd による隔離と Chromium のサンドボックスを維持してください。一般ユーザーが置き換え可能なパスには使えません。

## 4. 反映と確認

```bash
sudo systemctl daemon-reload
sudo systemd-analyze verify namemux-mcp.service namemux-mcp.socket namemux-tor.service
if sudo test -f "$dropins/30-preview.conf"; then
  sudo systemd-analyze verify namemux-render.socket namemux-render@.service
fi
sudo systemctl restart namemux-mcp.service
systemctl is-active namemux-mcp.socket namemux-mcp.service namemux-tor.service
systemctl show namemux-mcp.service -p Wants -p SupplementaryGroups
```

- MCP のソケットが有効なら、再起動後も最初の要求で MCP とその依存サービスが起動します。`namemux-render@.service` は個別に有効化しません。
- 別名を設定した場合は「Onion → 登録先の応答」で `web` を選びます。`onion_service_status` に `{}` を渡すと別名一覧、`{"alias":"web"}` を渡すと応答結果を取得できます。
- 画像機能を有効にした場合は `systemctl is-active namemux-render.socket` と「MCP 接続 → 接続テスト」で6ツールを確認します。最初は管理下の公開ページを「Onion → ページ画像」で試してください。標準ポートのみ、HTML は 512 KiB 以下、転送先・JavaScript・外部ファイルは取得しません。画像は先頭 1200 × 800 ピクセルです。
- 画像に失敗したら `sudo journalctl -b -u 'namemux-render@*.service' -n 50 --no-pager` で起動エラーを確認します。ブラウザと仮想環境の実行権限、AppArmor、必要なライブラリも確認します。画像生成の完了後にワーカーが終了するのは正常です。

### 画像機能だけを外す

`30-preview.conf` を `.conf` で終わらない名前に退避し、MCP から画像ツールが消えたことを確認します。既存のファイルを上書きしないよう、退避先が空いていることを先に確認してください。

```bash
sudo test ! -e "$dropins/30-preview.conf.disabled"
sudo mv "$dropins/30-preview.conf" "$dropins/30-preview.conf.disabled"
sudo systemctl daemon-reload
sudo systemctl restart namemux-mcp.service
sudo systemctl stop namemux-render.socket
```

Tor も外す場合は、`20-status.conf` があればそれも退避し、`10-tor.conf` を退避してから再読み込みと MCP 再起動を行います。最後に専用の `namemux-tor.service` を停止します。Tor の既存インスタンスや鍵には触れません。
