# 複数ファイルを一括して送る

0.5 開発版では送信側のローカル API に複数のファイルを指定します。両端のデーモンがアーカイブ作成と展開を担当します。受信アプリは検証済みの各ファイルを API から取得し、業務 DB に反映してから受領を通知します。既存の単一ファイル API もそのまま使えます。

## 最初に比較する

Python 3.10 以降で、下記をリポジトリまたは配布 ZIP を展開したディレクトリで実行します。Windows は python3 を python に、実行ファイルを .\mediatrixd.exe に置き換えます。事前のデーモン起動や設定変更は不要です。

```sh
python3 examples/transfer.py ./mediatrixd --count 64 --mib 2 --data random
python3 examples/transfer.py ./mediatrixd --count 64 --mib 2 --data repeated
python3 examples/transfer.py ./mediatrixd --count 64 --samples ./samples
```

- 試験専用のデーモン 2 個と一時ディレクトリを使います。接続は同一ホストの TCP ループバックに限定されます。ネットワークに送信可能な実データを使用してください。
- samples は指定ディレクトリ直下の通常ファイルを名前順に最大 count 件、一時領域に連番でコピーします。サブディレクトリとリンクは対象外です。元のファイルには書き込みません。試験が終わるとコピーと試験用データは削除されます。強制終了時は一時領域に残ることがあります。
- 比較試験は個別転送側の既定値に合わせて 1 ファイル 64 MiB、合計 1 GiB までです。空き容量は合計の 7 倍程度を確保してください。同じ内容のファイルは個別転送のキャッシュに当たります。表示される unique 件数も確認してください。
- individual の total はアップロード、公開先設定、逐次 fetch を含み、fetch_only は登録済みファイルの取得だけです。一括転送の total は API 受付から完了検出までの時間で、圧縮・転送・展開・保存を含みます。完了後の受信アプリによる読み出し、DB 更新は計測外です。archive はアーカイブ本体のバイト数で、ネットワーク全体の通信量とは異なります。
- 試験は個別、tar、tar.zst の順です。OS のキャッシュや接続再利用、CPU、ディスク性能の影響を受けます。実際の配備先でも同じファイル群で複数回計測し、業務 DB への取り込み完了時間も確認してください。

## 2 台の設定

[導入手順](install.md) に沿って作成した設定に以下の項目を統合します。A と B は送信側と受信側の実際の Peer ID に、IP とポートは B の到達可能なリスナーに置換します。アプリのトークンは [API 認証の手順](api.md) に従い別々に生成します。

送信側 A の例です。

```json
{
  "network": "private",
  "data_dir": "./mediatrix-data",
  "discovery": "static",
  "allowed_peers": ["B"],
  "bootstrap": ["/ip4/192.0.2.2/tcp/4001/p2p/B"],
  "transfer_routes": {
    "service:documents": {"peer": "B", "root": "./outbox"}
  },
  "applications": [
    {"name":"sender","token_file":"send.token","send_to":["service:documents"]}
  ]
}
```

受信側 B の例です。

```json
{
  "network": "private",
  "data_dir": "./mediatrix-data",
  "listen": ["/ip4/0.0.0.0/tcp/4001"],
  "discovery": "static",
  "allowed_peers": ["A"],
  "inboxes": {"service:documents": ["A"]},
  "applications": [
    {"name":"importer","token_file":"receive.token","receive_from":["service:documents"],"acknowledge":true}
  ]
}
```

- 宛先は論理名と固定の Peer ID で決定します。RPC のサービス登録、DHT、単一ファイルの公開設定は不要です。通常版、nodht 版とも対応します。各ノードの allowed_peers に加えて受信側の inboxes とアプリの権限が必要です。既存の upload、read_files、services では利用できません。
- outbox は設定ファイル基準で事前に作成します。送信権限を持つアプリはその配下の全通常ファイルを指定できます。専用ディレクトリを使用し、鍵・設定・DB、他アプリのデータ、ハードリンクや別のマウントを入れないでください。data_dir と重なるディレクトリは指定できません。ディレクトリと親パスは信頼できる管理者だけが変更できるようにします。
- 送信対象を確定し、再試行が終わるまで所定の位置に保持します。読み出し中のサイズ・更新日時の変化は拒否します。ファイル群の同一時点のスナップショットが必要な場合、呼び出しアプリが準備します。

## API の流れ

通常の Bearer 認証を使用します。A の POST /v1/transfers に application/json として次のように送ります。

```json
{
  "destination": "service:documents",
  "request_id": "upload-20261213-01",
  "format": "tar.zst",
  "files": [
    {"id":"doc-1","path":"2026/資料.pdf"},
    {"id":"doc-2","path":"2026/表.csv"}
  ]
}
```

format は tar（無圧縮）または tar.zst（Zstandard SpeedFastest、1 ワーカー）の指定が必須です。path は / 区切りの相対パスです。絶対パス、親参照、バックスラッシュ、リンクは使用できません。id はジョブ内で一意の任意の文字列です。パスと ID は相手に伝わるので秘密情報を含めないでください。

| 操作 | 動作 |
| --- | --- |
| POST /v1/transfers | 202 とジョブ。transfer_id は 64 桁の小文字 16 進数。ローカル HTTP の切断後も処理を継続 |
| GET /v1/transfers | 閲覧可能な送受信ジョブ ID の配列 |
| GET /v1/transfers/{id} | direction、status、peer、files、bytes、archive_bytes、archive_sha256、duration_ms、失敗時の error |
| GET /v1/transfers/{id}/files/{index} | 受信側の completed のみ。0 始まりの配列番号を指定。再検証したファイル本体を返す |
| POST /v1/transfers/{id}/cancel | 送信側で中断を要求し 202。処理済みの受信結果は取り消さない |
| POST /v1/transfers/{id}/retry | failed、canceled、interrupted から同じ宛先へ全体を再送。202 |
| POST /v1/transfers/{id}/ack | 受信側で業務取り込み完了を記録し、本体を削除。200。同じ呼び出しを繰り返せる |

cancel、retry、ack のリクエスト本文は空にします。受信側アプリは receive_from が許す宛先の全受信ジョブを閲覧できます。ack は管理者または追加の acknowledge 権限が必要です。

1. 送信側で request_id を永続化してから依頼します。同じ送信ノード・アプリ名・request_id で同じ依頼を出すと既存ジョブを返し、異なる依頼は 409 です。再試行は明示的に retry を使います。
2. 送信側は packing、sending を経て completed になります。受信側はアーカイブと各ファイルの長さ・ハッシュが一致し全件が確定した時点で、同じ transfer_id の completed が見えるようになります。受信側での業務登録はまだ完了していません。
3. 受信アプリは一覧から direction が received の completed を探し、files 配列の各 id と index を対応付けます。ダウンロード後に size と sha256 を検証します。path はメタデータです。保存先に直接連結しないでください。
4. 受信側でファイルと業務 DB を永続化し、transfer_id とファイル id を使って二重登録を防ぎます。全件の取り込みが終わった後だけ ack を実行します。**ack は受信した本体を削除します。** 受領記録は acknowledged として残ります。削除途中の停止は再起動時に処理を続けます。
5. 送信失敗や応答喪失でも受信済みの場合があります。同じ依頼の retry は、既に受信済みならマニフェストを照合し本体の再送を省きます。最初の送信開始時に記録したアーカイブと異なる場合は source_changed で停止します。新しい内容は別の request_id で送ってください。

## 運用上の制約

| 設定・制約 | 既定値 |
| --- | --- |
| limits.max_transfer_bytes | 展開後の合計 4 GiB |
| limits.max_inbox_bytes | 未受領の確定済みファイルの合計 16 GiB。通常ストアとは別枠 |
| limits.transfer_seconds | 一括転送の処理期限 900 秒 |
| limits.max_file_bytes | 1 ファイル 64 MiB |
| limits.max_json_bytes | 依頼とノード間マニフェストは各 1 MiB |
| 同時処理 | 送信 1 件、受信 1 件。混雑時は busy |
| ファイル件数 | 1 ジョブ 4,096 件まで。マニフェストの容量制限も適用 |
| 履歴 | 送受信合計 1,024 ジョブ・65,536 ファイル項目まで |

- 1 ジョブ 1 アーカイブをディスクに作成し、受信側でも保存を終えてから展開します。展開中にはアーカイブと展開後データの両方の空き容量が必要です。アーカイブ自体は max_transfer_bytes + 16 MiB までです。送受信を同時に行うノードでは一時領域を両方向分用意します。
- ノード間プロトコルは /mediatrix/transfer/1.0.0 です。管理リレーの既存の時間・通信量制限が別途適用されます。大容量の試験は直結で行ってください。
- data_dir/transfers に記録します。停止中の --check は未受領の受信ファイルの内容も検証します。バックアップは data_dir 全体を対象にします。強制終了による未完了送信は interrupted になり、一時領域は再起動時に整理されます。
- 管理 API の GET /v1/node で inbox_bytes、inbox_limit、transfer_jobs、transfer_entries を確認できます。ack 後も履歴件数に含みます。自動削除や履歴整理の API は未実装です。上限に達したら新規受付を止めます。試験では使い捨て環境を利用してください。
- 現段階は試験用です。分割再開、転送と並行する圧縮展開、帯域制御、自動方式選択、業務 DB とのトランザクションは実装していません。
