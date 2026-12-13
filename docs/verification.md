# 検証記録

## 0.5 開発版

[3371e06 の CI](https://github.com/ictusidera/mediatrix/actions/runs/49108758286) は Windows と Ubuntu で成功しました。Go テストと静的探索専用版の Python 一括転送試験が含まれます。進行中の変更は [ブランチの CI](https://github.com/ictusidera/mediatrix/actions/workflows/ci.yml?query=branch%3Arebuild%2Fdaemon-v2) を参照してください。

Linux amd64、Go 1.26.12、nodht 版、同一ホスト上の TCP、64 ファイル × 2 MiB の合計 128 MiB を各 3 回計測しました。[比較スクリプト](../examples/transfer.py) の random と repeated を使った中央値です。

| 内容 | 個別の全工程 | 個別 fetch のみ | tar | tar.zst |
| --- | ---: | ---: | ---: | ---: |
| ランダム | 1.655 秒 | 0.727 秒 | 1.326 秒 | 0.763 秒 |
| 各ファイル内で 4 KiB のランダム列を繰り返す | 1.531 秒 | 0.850 秒 | 1.221 秒 | 0.611 秒 |

tar は両方 134,251,520 バイト。tar.zst はランダムの場合 134,257,677 バイト、繰り返しの場合は中央値 293,957 バイトでした。個別の全工程はローカル HTTP アップロードとファイルごとの認可変更も含み、一括は送信側ディレクトリから直接読みます。圧縮効果だけを測った値ではありません。計測順は固定でキャッシュの影響があります。実回線や実際の業務データに対する性能は未検証です。

## 0.4 開発版

[2026-12-13 の CI（d59e25c）](https://github.com/ictusidera/mediatrix/actions/runs/49096976017) は Ubuntu と Windows の両方で成功しました。以降の変更については [最新の実行](https://github.com/ictusidera/mediatrix/actions/workflows/ci.yml?query=branch%3Arebuild%2Fdaemon-v2) を参照してください。

| 項目 | Ubuntu | Windows |
| --- | --- | --- |
| vet、通常版と nodht 版のビルド・Go テスト | 合格 | 合格 |
| 両版の Python 2 ノード試験 | 合格 | 合格 |
| race と CLI 2 ノード試験 | 合格 | 未実施 |
| OS への実登録 | systemd 未検証 | SCM と NTFS DACL 未検証 |

- 静的探索で同名の未指定サービスを避けること、破損した 1 台目から正常な 2 台目への切り替え、非共有キャッシュの修復、送信開始後の RPC 再実行防止を検査しました。相互 TLS では実際の証明書検証、平文への変更拒否、信頼外のサーバー拒否を確認しています。
- Python からの実通信で、提供元停止時の既知 ID、SQLite の更新結果照会、オフライン検査、キャッシュだけの削除、履歴 DB 欠落後の起動拒否も確認しました。
- 追加の Linux 試験で旧デーモン faf9f74 が作成したデータに --migrate と --check を実行し、Peer ID・サービス・内容の一致、既知の依頼の 409、新規依頼の成功を確認しました。同じハンドラーが HTTP 503 を返すと、ローカル・遠隔ともに 502 と結果不明通知になりました。旧バイナリを使ったこの移行試験は Windows では未実施です。
- Linux で `go version -m` を使い、nodht 成果物に Kad-DHT モジュールが含まれないことを確認しました。通常版の GO-2024-3218 は保留中です。新しい依存スキャンは行っていません。
- 実 NAT 越え、リレーの長時間更新、異なる OS 間の直接接続、電源断、長期負荷、macOS、iOS は未検証です。

## 0.3 開発版の push 前の記録（faf9f74）

2026-12-13 UTC、`rebuild/daemon-v2`、Go 1.26.12。基点は `rebuild/mediatrix` の `6771440` です。以下は今回の変更後の結果です。

| 項目 | Linux amd64 | Windows amd64 |
| --- | --- | --- |
| CLI と daemon のビルド | 合格 | Linux からのクロスビルド合格 |
| `go vet ./...` | 合格 | Windows を対象に合格 |
| `go test -race -count=1 ./...` | 合格 | 実行なし |
| テストのコンパイル | 合格 | `go test -c -o <出力先ディレクトリ>/ ./...` で 7 パッケージ合格。実行なし |
| Python から API を直接使う 2 ノード試験 | 合格 | CI に追加。実行なし |
| CLI 経由の 2 ノード試験 | 合格 | Bash 版は Linux 用 |
| OS のサービス管理機能 | systemd 登録は未実施 | SCM 登録・停止・NTFS 権限は未実施 |

- Linux の `examples/verify.py` は独立した 2 プロセスと Python ハンドラーを起動。誤トークン 401、アプリの管理操作 403、非公開ファイル 404、RPC の加算結果 42 を確認しました。両プロセスを強制終了し、再起動後に Peer ID の一致、再送の 409 と結果不明通知、新しい ID の成功、公開 ACL と 128 KiB のランダムな内容の一致を確認しました。
- `examples/smoke-two-nodes.sh` で CLI からの登録、RPC、アップロード、許可、ダウンロード、削除後の呼び出し拒否を確認しました。
- Go テストでは TCP、QUIC、管理 DHT とリレー、同時再送 8 件で実行 1 回、応答喪失後の再起動、期限切れと履歴容量、権限、監査ログ、切断、タイムアウト、キャンセル伝播、長さ不一致・破損、転送途中のリセットと一時ファイルの掃除、容量・接続数・同時実行上限を検査しました。
- `go mod tidy` 成功、`gofmt -l .` の出力なし。Windows のビルドは `GOOS=windows GOARCH=amd64 CGO_ENABLED=0` を指定しました。実行環境は Linux で、実機やリモート CI の合格は確認していません。
- 実ネットワークの NAT・ファイアウォール越え、電源断、長期間の負荷、macOS と iOS は未検証です。今回のテストは同一ホスト内のループバックで行いました。前版で報告された Kad-DHT の GO-2024-3218 は未解決として扱います。今回、脆弱性スキャンは再実行していません。

## Windows での再現

[導入手順](install.md) のビルド後、PowerShell で `go vet ./...`、`go test -count=1 ./...`、`python examples/verify.py .\mediatrixd.exe` を実行してください。Windows 固有のテストはサービスの制御通知を模擬します。実際のサービス起動、停止、ディレクトリの権限確認は導入手順の別工程です。

---

# 前版の検証記録（6771440）

実施日: 2026-10-03 UTC。Linux amd64、Go 1.26.7。ソースは main `d1ecaf2ec792e1f0e8a54ac0807aae6000b5b5ec` を起点とする独立した `rebuild/mediatrix` branch。

## 最終依存構成で合格

- `gofmt -l .` が空
- `go vet ./...`
- `go test -race -count=3 ./...`（全 package）
- `go test -cover ./...`
- `go test -run '^$' -fuzz=FuzzReadFrame -fuzztime=5s -parallel=2 ./internal/node`（31,530 executions、panicなし）
- `bash examples/smoke-two-nodes.sh`
- `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...`
- Windows amd64 用全 test package の `go test -c`（実行していない）

依存更新前の合格だけで止めず、libp2p v0.50.0 / Kad-DHT v0.39.2 / dtls v3.1.10 / webtransport v0.13.0 / quic-go v0.62.0 の最終構成で上記を再実行しています。Kad-DHT v0.42 系は custom ProviderStore の injection API がなくなったため、この版の明示的な bounded ProviderStore と互換な v0.39.2 に固定しています。

## 実際に確認した経路

- TCP の別 node RPC、認証済み caller peer が Python/Go HTTP handler に伝わること
- QUIC のみ listener を使う2ノード RPC
- 第三の管理 DHT router 経由で直接未登録 provider を発見しRPC
- direct listener を持たない node への管理 circuit relay v2 経由 RPC と128KB超ファイル転送（240KB）。relay経路をassert
- 独立した2つの daemon process＋Python標準library handler＋CLIでRPC結果42、ACL付きfile upload/fetch、削除後のservice拒否
- identity / service登録 / file metadata / ACL の再起動復元
- 未許可peer、空service/fileACL、認証失敗、browser Origin、非numeric-loopback Host/URL、redirect、unknown JSON fields、過大JSON/bodyの拒否
- RPC cancel が遠端 handler の request context まで到達すること
- timeout / concurrency飽和 / offline・不明providerの失敗
- 応答喪失時に2番目のproviderへ再送しないこと、CLIの壊れた成功応答も outcome unknown として扱うこと
- local/remote破損fileを公開・commitしないこと、失敗transferのstaging cleanup
- store quota、duplicate upload、atomic registry、malformed registry fail closed、symlink、排他lock、crash orphan cleanup
- slow upload がservice registry照会を塞がないこと、待機uploadをcancelできること
- 未認証/idle API TCP接続の上限、実socketのstalled upload timeout / close / shutdown grace終了による解放

## 脆弱性検査: 未解決項目あり

`go run golang.org/x/vuln/cmd/govulncheck@v1.8.0 ./...` を実行しました。初期検査で発見した修正版のある DTLS / WebTransport / QUIC 依存の3件は更新後に消えました。

最終検査は成功ではありません。次の1件が引き続き報告され、govulncheck は exit status 3 です。

- [GO-2024-3218](https://pkg.go.dev/vuln/GO-2024-3218): Kad-DHT による content censorship / 探索妨害。Go vulnerability database は全 version affected、既知の修正版なしと記載。`github.com/libp2p/go-libp2p-kad-dht@v0.39.2` も報告対象
- この構成は static authenticated peer allowlist、DHT query/routing filter、公開bootstrap禁止で、攻撃者が任意の新しいidentityを大量参加させる経路を制限する。configured/connected peerへの直接probeも探索候補を増やす
- これらは根本修正ではない。侵害された許可peer/routerの情報隠蔽、provider偽装、探索妨害は残る。信頼する自分の管理ノードに限定し、公開参加型networkとして配備しない
- 最終scanには「呼出しは確認されない required module 内の4件」もあり、0件の保証はしない

一次情報: [Go vulnerability report](https://pkg.go.dev/vuln/GO-2024-3218)、[GitHub advisory](https://github.com/advisories/GHSA-mqr9-hjr8-2m9w)、[研究論文](https://arxiv.org/abs/2307.12212)。依存更新時に再検査してください。

## 未検証・保証しないこと

- Windows runtime 実行、NTFS ACL・電源断復旧・service起動。cross compile はこれらの代用ではない
- 実際のLAN/WAN、NAT・firewall、multi-region latency、hole punching成功率、長時間relay予約更新
- 長期負荷、最大容量/最大peer数でのsoak test、突然の電源断を伴う耐久性
- macOS/iOS実行、iOS常時background server
- GitHub Actionsは設定ファイルを追加しただけで、remote CIはまだ実行していない

検証環境ではlibp2pがlocal interface列挙時に `netlinkrib: operation not permitted` を出しました。明示的なloopback TCP/QUIC/relay試験は通りましたが、wildcard address自動検出・外部到達性を確認したことにはなりません。
