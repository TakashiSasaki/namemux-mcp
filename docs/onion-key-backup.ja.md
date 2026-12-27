# Onion サービスの鍵を保護し、同じアドレスで復旧する

このページは、**自分で Onion サービスを運用する管理者向け**の補足です。NameMux による形式検証、応答確認、画像生成にはサービスの秘密鍵を使いません。応答確認に渡すのは [ホスト名だけ](onion-deployment.ja.md) です。

Tor v3 のアドレスを復旧するには、元の `HiddenServiceDir` にある秘密鍵 `hs_ed25519_secret_key` が重要です。`hostname` だけを保存しても同じアドレスには戻せません。鍵が漏れると第三者がサービスになりすませます。[Tor Project の導入手順](https://community.torproject.org/onion-services/setup/)も確認してください。

## Linux での保管方法を選ぶ

| 守りたいもの | 方法 | 注意点 |
|---|---|---|
| 稼働中の鍵 | Tor 専用の OS ユーザー、ディレクトリ `0700`、秘密鍵 `0600` | 実行ユーザーや root が侵害される場合への対策は別途必要 |
| 停止中のディスク | [LUKS](https://documentation.ubuntu.com/security/security-features/storage/encryption-full-disk/) によるブロックデバイス暗号化 | マウント後はファイルのアクセス権も必要。自動起動時にどう解錠するか決める |
| サービス起動時の受け渡し | [systemd-creds](https://www.freedesktop.org/software/systemd/man/latest/systemd-creds.html) と `LoadCredentialEncrypted=`、または外部のシークレット管理 | ホスト固有鍵や TPM だけに依存すると VM 喪失時に復旧できない場合がある |
| ホストを失った後の復旧 | [age](https://manpages.debian.org/trixie/age/age.1.en.html) で暗号化した退避用コピーと、別管理の復号鍵 | 復号鍵は元の VM とは別に保管し、利用できることを検証する |

Tor が起動時に鍵を読める必要があります。暗号化した鍵を起動時に復号して専用のメモリ上の領域へ用意する構成もあります。systemd の資格情報は読み取り専用なので、Tor が管理する書き込み可能な `HiddenServiceDir` への受け渡し、所有者、起動順、失敗時の停止を別途設計します。空のディレクトリで起動すると、新しいアドレスが生成されるおそれがあります。[tmpfs](https://docs.kernel.org/filesystems/tmpfs.html) は通常スワップの対象です。必要なら対応カーネルの `noswap` やスワップの暗号化も検討します。

## バックアップ例

サーバー上にバックアップ用の**公開鍵だけ**を置く方法です。以下は3つの異なる作業場所に分けています。Tor の秘密鍵とバックアップの復号鍵は別のものです。実データで試す前に、ダミーのディレクトリで手順を確認してください。

### 1. 手元の信頼できる端末で一度だけ行う

[age-keygen](https://manpages.debian.org/trixie/age/age-keygen.1.en.html) で復旧用の鍵を新規ファイルに作ります。保存先に暗号化済みのオフライン媒体などを使い、復号鍵の予備を安全な別の場所にも置きます。

```bash
set -euo pipefail
umask 077
cd /path/to/protected-recovery-storage
test ! -e recovery.key
age-keygen -o recovery.key
age-keygen -y recovery.key > recipients.txt
sha256sum recipients.txt
```

サーバーへ渡すのは `recipients.txt` だけです。管理者以外が書き換えられない場所に設置し、転送前後のハッシュを別の信頼できる経路で照合します。意図しない受取人を追加されると、その受取人も復号できます。

### 2. Tor のサーバーで暗号化する

対象のサービスに限って、設定の `HiddenServiceDir` と一致するパスを指定します。以下はそのディレクトリを読み取れる管理者用の Bash 例です。鍵やクライアント認証設定の変更中は避けてください。平文の tar ファイルをディスクへ作らずに処理します。

```bash
set -euo pipefail
umask 077
hs=/path/to/one/hidden-service
recipients=/etc/backup/recipients.txt
out=$(mktemp -d /path/to/private-staging/backup.XXXXXXXX)
test -s "$hs/hs_ed25519_secret_key"
test -s "$hs/hostname"
sha256sum "$recipients"
```

ハッシュの一致を確認してから、同じシェルで実行します。

```bash
tar -C "$hs" -cf - . | age -R "$recipients" -o "$out/service.tar.age.part"
mv -T "$out/service.tar.age.part" "$out/service.tar.age"
sha256sum "$out/service.tar.age"
```

成功した `service.tar.age` だけを別の障害範囲にある非公開ストレージへ転送します。保存先で削除や上書きを制限し、過去の正常な版を保持します。暗号化済みファイルのハッシュと期待する Onion アドレスは、コピーと別の信頼できる記録にも残します。公開鍵を持つ第三者も暗号文を作れるため、復号の成功だけでは作成者を確認できません。

OCI の場合は [Object Storage のバージョニング](https://docs.oracle.com/en-us/iaas/Content/Object/Tasks/usingversioning.htm) が候補です。元の VM から過去の版を削除できないように権限を分けます。起動時に機密情報を取得する [Secret Management Service](https://docs.oracle.com/en-us/iaas/Content/secret-management/overview.htm) を使う場合も、バックアップの復号鍵を同じ VM の権限で取得できる設定は避けます。

### 3. 復旧用の端末で定期的に確認する

保存先から取得したコピーのハッシュを照合したうえで、読み取りを検証します。次の例は復号結果をファイルに書き出しません。

```bash
set -euo pipefail
age -d -i /path/to/protected-recovery-storage/recovery.key /path/to/service.tar.age |
  tar -tf - > /dev/null
```

実際の復元試験には、ネットワークから隔離した信頼できる環境と空の専用ディレクトリを使います。アーカイブの内容、所有者、権限と元のアドレスを確認し、本番と同じ鍵を持つ2つの Tor インスタンスを同時に公開しないようにします。Tor の設定、転送先、Web コンテンツは別途復旧できるようにします。

バックアップや復号鍵を Git、Web 公開ディレクトリ、チャット、共有メモ、コマンドの引数に直接含めないでください。鍵の漏えいが疑われる場合は、元の鍵を復元してもなりすましのリスクは残ります。
