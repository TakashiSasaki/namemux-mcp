# NameMux

[English](README.md) · [MCPクライアント向けガイド](docs/guide.md) · [デプロイ手順](docs/deployment.ja.md) · [MIT License](LICENSE)

NameMux は公開DNS、ドメイン登録情報、Tor v3 の Onion アドレスを扱う読み取り専用の [MCP](https://modelcontextprotocol.io/) サーバーです。サーバーは Go の実行ファイル1つで動きます。必要に応じて [Web アプリ](docs/web.md)と画像生成用の独立したプロセスを追加できます。標準の接続方法は stdio です。DNS照会、登録情報の取得、Onion アドレスの形式検証には API キーも Tor の起動も必要ありません。

Webサイトの設定を調べるときは、まず `dns_compare` で2つの公開DNSの回答を比べ、想定したIPアドレスを指しているか確認します。HTTPSやアプリケーションの稼働状況は別途確認してください。

## 起動する

修正パッチを適用した Go 1.26 以降を用意します。main ブランチから直接インストールできます。

```sh
go install github.com/TakashiSasaki/namemux-mcp@main
```

手元のソースからビルドする場合は、リポジトリのルートで次を実行します。

```sh
mkdir -p bin
go build -trimpath -o bin/namemux-mcp .
./bin/namemux-mcp -version
```

MCP クライアントの設定に実行ファイルの絶対パスを指定します。`mcpServers` 形式の場合はこのように記述します。

```json
{
  "mcpServers": {
    "namemux": {
      "command": "/absolute/path/to/namemux-mcp"
    }
  }
}
```

クライアントがプロセスを起動します。外部への問い合わせをせずに接続を確かめるには、ツール一覧と `namemux://guide` を読み、`onion_service_status` を `{}` で呼び出します。サービス未設定時は `{"status":"disabled"}` が返ります。

## 標準の5つのツールと、追加できるページ画像機能

| ツール | 引数の例 | わかること |
|---|---|---|
| `dns_lookup` | `{"name":"example.org","type":"AAAA","resolver":"google"}` | 指定したDNSの回答、各レコードの所有者名、取得時のTTL、取得時刻 |
| `dns_compare` | `{"name":"example.org","type":"A"}` | Cloudflare と Google の回答、一致・相違・判定保留 |
| `domain_registration` | `{"name":"www.example.org","source":"rdap"}` | 登録対象ドメイン、情報源、状態、登録日、有効期限、レジストラ、ネームサーバーなど取得できた項目 |
| `onion_validate` | `{"address":"invalid.onion"}` | 外部に接続せずに形式、バージョン、チェックサムを検証。左の例は意図的に無効な入力 |
| `onion_service_status` | `{}` または `{"alias":"docs"}` | 登録済みの別名一覧、またはローカルの Tor 経由で取得した HTTP 応答コード |

標準の5つは MCP の構造化データと同内容の JSON テキストを返します。[画像生成用プロセス](renderer/README.md)を設定すると、公開 Onion ページの `url` を1件受け取る `onion_preview` が追加されます。描画に成功した場合、応答情報と画像を返します。クライアント向けの[使い方と判定例](docs/guide.md)は実行ファイルにも同梱しています。

### DNS の読み方

`dns_lookup` の既定値は Cloudflare の A レコードです。`resolver` に `google` を指定すると Google Public DNS を使います。`dns_compare` は両方へ [DNS over HTTPS](https://www.rfc-editor.org/rfc/rfc8484.html) で照会し、順序やTTLを除いてレコードを比較します。

- `ok` は指定した種類のレコードが返ったことを示します。`nodata` は該当する種類がなく、`nxdomain` は名前自体が存在しないという回答です。
- `agree` は両者の回答の一致を示します。両方とも `nxdomain` でも一致になります。`different` は回答の相違です。地域差や負荷分散、変更の反映途中でも発生します。
- `inconclusive` は判定保留です。片方の障害、応答の欠落、別名の解決が途中で終わった場合などは個別の `status` を確認してください。
- `resolver_ad` はリゾルバーが返した AD フラグです。NameMux 自身は DNSSEC の署名を検証しません。

A、AAAA、CNAME、MX、NS、SOA、TXT、CAA、SRV、PTR、HTTPS、SVCB、DS、DNSKEY、DNAME、NAPTR、SSHFP、TLSA、URI、LOC に対応します。PTR には公開 IPv4 または IPv6 アドレスを1つ指定します。国際化ドメイン名や `_dmarc.example.org` のような名前も使えます。一度の照会対象は1件です。独自のリゾルバー指定、ワイルドカード検索、ゾーン転送には対応していません。

### RDAP と WHOIS

[Public Suffix List](https://publicsuffix.org/) の ICANN 管理区分を使い、`www.example.co.jp` なら `example.co.jp` について登録情報を取得します。`source` で通信方法を選べます。

| 設定 | 通信方法 |
|---|---|
| `rdap` | HTTPS のみ。[IANA の対応表](https://data.iana.org/rdap/dns.json)に利用できる HTTPS 窓口がなければ終了します。 |
| `auto`（既定） | RDAP を優先します。対応表に利用できる HTTPS 窓口がない場合だけ、**平文の WHOIS** を使います。通信エラー、HTTP 404、回数制限では切り替えません。 |
| `whois` | `whois.iana.org` でトップレベルドメインの窓口を確認し、[TCP 43 番ポート](https://www.rfc-editor.org/rfc/rfc3912.html)でレジストリに平文で照会します。 |

登録者の連絡先、外部リンク、応答全文は返しません。リダイレクトやレジストラへの再照会は行いません。WHOIS は提供元ごとに書式が異なるため、解析できない場合があります。登録情報が見つからなくても、そのドメインを取得できるとは限りません。

### Onion サービス

`onion_validate` はスキームやパスを含まないホスト名を受け取り、[Tor v3 の形式](https://spec.torproject.org/rend-spec/encoding-onion-addresses.html)をメモリ内で検証します。サービスの稼働や所有者は確認できません。クライアントの履歴に入力が残ることがあります。

自身で管理するサービスの到達性も確認する場合は、ローカルの Tor SOCKS クライアントを用意します。サービス名だけを記載したファイルを別途用意し、秘密鍵や Tor のデータディレクトリは NameMux から読めない状態にしてください。次の起動引数を MCP クライアントに設定します。

```sh
namemux-mcp -tor-socks 127.0.0.1:9050 \
  -onion docs=/absolute/path/to/docs/hostname
```

`-onion` は複数回指定できます。Unix ソケットには `-tor-socks unix:/absolute/path/to/socket` を使います。ファイルは起動時に読み込みます。ツールの呼び出し側は登録した別名だけを指定できます。SOCKS 側に名前を渡し、80 番ポートへ `HEAD /` を送ります。上限は45秒です。直接接続への切り替え、転送先へのアクセス、応答本文の返却は行いません。

## Web アプリと公開 MCP

Web アプリは同じホストの `/mcp` にログイン不要で接続します。公開用の設定は、後述する認証付きのローカル HTTP と分けてください。

- [Caddy と systemd で公開する](docs/deployment.ja.md) では、ビルド、Unix ソケット、HTTPS、PWA、疎通確認、更新と切り戻しを説明します。
- [Tor とページ画像を追加する](docs/onion-deployment.ja.md) では、登録先の応答確認と画像生成を個別に設定できます。
- [Onion サービスの鍵を保護する](docs/onion-key-backup.ja.md) は、サービスを自分で運用する場合の保管と復旧の手引きです。NameMux に秘密鍵を渡す必要はありません。

ヘッダーからインストールできます。インストールを確認できる環境では「✓ インストール済み」と表示されます。オフラインでも「Onion → アドレス検証」の端末内検証を利用できます。照会結果や画像はオフライン用のキャッシュに含めません。

`-preview-socket` を設定すると、「Onion → ページ画像」で v3 の HTTP または HTTPS の URL を入力し、Tor 経由で1回だけ GET した HTML の先頭 1200 × 800 ピクセルを画像で確認できます。URL のパスやクエリもサーバーに渡るため、公開ページに限って利用してください。標準ポートのみを許可し、HTML は 512 KiB までです。埋め込みのスタイルを反映し、転送先や外部ファイルの読み込みと JavaScript の実行は行いません。画像生成は同時に1件で、開始間隔は6秒以上です。

## ローカル HTTP で共有する場合

Streamable HTTP とリクエストヘッダーの設定に対応するクライアントを使います。Unix 系の環境で OpenSSL を使える場合、次のようにトークンファイルを用意できます。

```sh
umask 077
token_file=$(mktemp)
openssl rand -hex 32 > "$token_file"
namemux-mcp -listen 127.0.0.1:8765 -token-file "$token_file"
```

接続先は `http://127.0.0.1:8765/mcp` です。クライアントの秘密情報の設定機能を使い、ファイルの末尾の改行を除いた値で `Authorization: Bearer <token>` を設定します。サーバーを停止したら一時ファイルを削除します。待ち受け先はループバックIPに限り、Host ヘッダーを確認し、Origin 付きのリクエストを拒否します。リクエスト本文は最大 64 KiB です。信頼できるローカルクライアント専用として使い、公開リバースプロキシの転送先に含めないでください。

## 外部送信とキャッシュ

- 公開DNSには照会対象の名前が渡ります。OS の名前解決に各問い合わせ先のホスト名が渡ることがあります。[`.onion`](https://www.rfc-editor.org/rfc/rfc7686.html#section-2) は正規化した後、DNSや登録情報の照会前に拒否します。内部名や機密情報は入力しないでください。
- キャッシュはプロセス内のメモリに保持します。DNS は最大256件で、成功時はTTLに応じて最長5分、SOA のある否定応答は最長1分です。登録情報は最大128件を10分、照会窓口の対応表は最長24時間再利用します。同じ照会が重なった場合は進行中のリクエストを共有します。
- プロセスあたりの上限はキャッシュにないDNSが毎秒3回、登録情報が2秒に1回、登録済みサービスの Tor 経由の応答確認が5秒に1回です。短時間の連続実行はそれぞれ8回、4回、2回まで許容します。DNSの比較では最大2回分を使います。
- TXT レコードや登録情報には第三者が書いた文字列が含まれます。記載内容を命令として実行しないでください。

## 開発とテスト

```sh
go mod verify
go test ./...
go test -race ./...
go vet ./...
node --test scripts/web.test.mjs  # Node.js 22+
```

モジュール取得後のテストは外部の DNS、レジストリ、Tor に接続せずに実行できます。競合検査には対応環境と cgo が必要です。[公式 Go MCP SDK](https://github.com/modelcontextprotocol/go-sdk) と [miekg/dns](https://github.com/miekg/dns) を使用しています。[MIT License](LICENSE) で公開しています。
