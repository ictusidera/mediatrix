# Mediatrix

利用者が管理する Windows / Linux ノード間で、論理サービス名による RPC と SHA256 ファイル転送を提供する常駐 daemon です。各言語のアプリは認証付き loopback HTTP/JSON API を使います。ネットワークは Go/libp2p の TCP、QUIC、明示的な circuit relay v2 に対応し、新規構成は提供元を固定した静的探索が標準 です。

旧 `master` の目的を引き継ぎ、`main` から分岐した `rebuild/mediatrix` を土台として、`rebuild/daemon-v2` で常駐運用、アプリ別認可と再試行を再設計しました。旧プロトコル・YAML・コマンド実行方式とは互換性がありません。

初回は `--init` が必要です。旧版 faf9f74 は停止・バックアップ後に `--migrate` を実行します。詳細は [Windows と Linux の導入手順](docs/install.md) と [設計判断・実装計画・合格条件](docs/design.md) を参照してください。

## 複数ファイルをまとめて送る

0.5 開発版は [一括転送 API と比較試験](docs/transfers.md) に対応しました。送信側の専用ディレクトリから無圧縮 tar または高速 tar.zst で送信し、受信側が全件を検証・展開してからアプリに公開します。旧 0.4 版のデータ形式はそのまま利用できます。転送を行う両端を更新してください。

## ビルドと試験

Go 1.26 系の最新セキュリティ修正版を使用してください。検証に使用した版は 1.26.12 です。

```sh
go build -o mediatrixd ./cmd/mediatrixd
# 静的探索専用版（Kad-DHT を含めない場合）
go build -tags nodht -o mediatrixd-static ./cmd/mediatrixd
go build -o mediatrix ./cmd/mediatrix
go test -race ./...
go vet ./...
python3 examples/verify.py ./mediatrixd
python3 examples/transfer.py ./mediatrixd
bash examples/smoke-two-nodes.sh
```

Windows では `.exe` を付けてビルドできます。CI は Linux / Windows の test・vet・build と Python 2 ノード試験、Linux race / CLI smoke を定義しています。CI 設定を置いただけでは実行済みになりません。手元の実行結果は [検証記録](docs/verification.md) を参照してください。

## ローカルで試す

`examples/local.json` をコピーし、専用の `data_dir` を指定してください。相対パスは設定ファイルのディレクトリ基準です。初期状態の `allowed_peers: []` では remote 通信を拒否します。

API token は 32 文字以上のランダム値を自分で生成し、環境変数または private な token file で渡します。コード例に固定 token は埋め込みません。

```sh
export MEDIATRIX_API_TOKEN="$(python3 -c 'import secrets; print(secrets.token_urlsafe(32))')"
./mediatrixd --config examples/local.json --init  # 新規作成時のみ
./mediatrixd --config examples/local.json
# 別 terminal には同じ環境変数を安全に設定してから実行
./mediatrix node
```

Windows PowerShell では .NET の cryptographic RNG などで生成した token を `$env:MEDIATRIX_API_TOKEN` に設定し、`mediatrixd.exe --config ...` を実行します。token や identity key をソース管理・チャット・ログに貼らないでください。

別 terminal で Python handler を起動します。表示された numeric loopback URL を登録します。

```sh
python3 examples/python-handler.py
./mediatrix register-service --name service:demo --url http://127.0.0.1:表示されたポート/rpc
./mediatrix call --service service:demo --method add --params '[20,22]'
```

登録は再起動後も残りますが、handler アプリ自身の起動はアプリ側の責任です。固定ポートで登録する場合は Python example の `--port` を使えます。

## 2 台以上で使う

1. 各 daemon を empty allowlist で一度起動し、`mediatrix node` の `peer_id` と到達可能な `addrs` を交換する
2. 各設定の `allowed_peers` に信頼する相手の canonical peer ID を入れ、`bootstrap` に管理ノードの到達可能な `/.../p2p/<peer-id>` address を指定する。静的探索では [提供元の設定](docs/operations.md#静的探索) も行い再起動する
3. service 登録時の `--allow-peer`、ファイルアップロード後の `grant-file --allow-peer` で相手の権限を明示する
4. 呼び出し側アプリは相手の IP を扱わず、daemon に `service:<name>` または `file:sha256:<digest>` を渡す

構成作成から実通信まで自動で試す `examples/smoke-two-nodes.sh` は、temporary directory と loopback ノードだけを使い、終了時に片付けます。

## 公開契約の要点

- RPC handler は登録済み numeric loopback HTTP または相互 TLS の HTTPS endpoint。shell / executable を remote から起動しない
- Peer ID allowlist + 各 service / file の ACL。空 ACL は remote deny。管理用トークンとアプリ用トークンを分離。アプリごとにサービス名、読取、アップロードを許可
- API は browser Origin、DNS hostname、redirect、proxy を受け付けない
- RPC 送信開始後の自動再試行はしない。応答喪失は `outcome_unknown: true`。呼び出し元が指定した同じサービス名と request ID の組を同じデーモンで 24 時間拒否
- ファイルは upload により専用 content store に取り込み、SHA256 検証後にのみ提供。任意 remote path / TCP / UDP tunnel API はない
- サービス登録、file ACL、identity は再起動で復元。DHT provider 情報は volatile な探索候補

## 文書

- [API と CLI、異言語 handler 契約](docs/api.md)
- [設計・受入条件](docs/architecture.md)
- [設定・relay・復旧・セキュリティ・既知制限](docs/operations.md)
- [実行済み検証と未検証範囲](docs/verification.md)

実インターネットの NAT / firewall / 複数地域配置、Windows runtime、長期負荷運用はこの環境では未検証です。macOS/iOS は今後の候補であり、iOS の常時バックグラウンド server を保証しません。
