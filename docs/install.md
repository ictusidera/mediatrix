# 導入と確認

Go 1.26 系と Python 3.10 以降を使います。以下はリポジトリ直下から実行します。Python は試験とサンプル用です。旧 master の YAML、SQLite、秘密鍵は直接読み込めません。新しいデータ領域を用意し、公開先とサービスを再登録してください。

## データ領域の準備と移行

- 新規作成は空の専用ディレクトリで一度だけ `mediatrixd --config node.json --init` を実行します。通常起動では鍵や DB を再作成しません。
- faf9f74 の既存環境は全ノードを停止し、各 data_dir 全体と設定、秘密情報を同一世代でバックアップしてください。必ずそのノード自身の鍵・履歴 DB・台帳・blobs が揃っていることを確認してから `mediatrixd --config node.json --migrate` を実行します。識別情報のない旧形式では元の組み合わせを証明できません。旧バイナリに戻す場合は停止後に移行前の一式を復元し、その後の更新結果を業務側と突合します。
- 停止中の `mediatrixd --config node.json --check` は読み取り専用で、鍵から得た Peer ID と台帳・DB の紐付け、全登録ファイルの長さと SHA-256、未参照の本体の有無を検査します。同一 Peer ID の古い世代への巻き戻しは検出できません。バックアップの世代とチェックサムも別途管理してください。検査時にログファイル出力は指定しないでください。

## Linux

```sh
go build -o mediatrixd ./cmd/mediatrixd
go build -o mediatrix ./cmd/mediatrix
python3 examples/verify.py ./mediatrixd
```

systemd がある環境で初めて導入する例です。既存環境を更新するときは設定やトークンを上書きしないでください。

```sh
sudo useradd --system --home-dir /var/lib/mediatrix --shell /usr/sbin/nologin mediatrix
sudo install -m 755 mediatrix mediatrixd /usr/local/bin/
sudo install -d -m 750 -o root -g mediatrix /etc/mediatrix
sudo install -o root -g mediatrix -m 640 examples/local.json /etc/mediatrix/node.json
sudo python3 -c 'import pathlib,secrets; p=pathlib.Path("/etc/mediatrix/operator.token"); p.touch(mode=0o600,exist_ok=False); p.write_text(secrets.token_urlsafe(32))'
sudo chown mediatrix /etc/mediatrix/operator.token
```

管理者が `/etc/mediatrix/node.json` の `data_dir` を `/var/lib/mediatrix` に変更します。次を `/etc/systemd/system/mediatrix.service` に保存します。

```ini
[Unit]
Description=Mediatrix
After=network.target

[Service]
User=mediatrix
Group=mediatrix
StateDirectory=mediatrix
StateDirectoryMode=0700
ExecStart=/usr/local/bin/mediatrixd --config /etc/mediatrix/node.json --token-file /etc/mediatrix/operator.token
Restart=on-failure
TimeoutStopSec=25
NoNewPrivileges=true
UMask=0077

[Install]
WantedBy=multi-user.target
```

```sh
sudo -u mediatrix /usr/local/bin/mediatrixd --config /etc/mediatrix/node.json --init
sudo systemctl daemon-reload
sudo systemctl enable --now mediatrix
sudo -u mediatrix /usr/local/bin/mediatrix --token-file /etc/mediatrix/operator.token node
sudo journalctl -u mediatrix -n 20
```

## Windows

PowerShell からビルドとローカル試験を行います。

```powershell
go build -o mediatrixd.exe ./cmd/mediatrixd
go build -o mediatrix.exe ./cmd/mediatrix
python examples/verify.py .\mediatrixd.exe
```

次は管理者 PowerShell での新規登録例です。サービス名は `Mediatrix`、実行アカウントは仮想サービスアカウントです。管理者と SYSTEM だけが書き込める新規ディレクトリに設定とバイナリを置きます。サービスには実行・読み取りと、状態保存先への変更権限を付与します。

```powershell
$dir = 'C:\ProgramData\Mediatrix'
New-Item -ItemType Directory -Path $dir -ErrorAction Stop
icacls $dir /inheritance:r /grant:r '*S-1-5-32-544:(OI)(CI)F' '*S-1-5-18:(OI)(CI)F'
if ($LASTEXITCODE -ne 0) { throw 'ACL setup failed' }
Copy-Item .\mediatrixd.exe,.\mediatrix.exe $dir
Copy-Item .\examples\local.json "$dir\node.json"
New-Item -ItemType Directory -Path "$dir\mediatrix-data"
$bytes = New-Object byte[] 32
$rng = [Security.Cryptography.RandomNumberGenerator]::Create()
$rng.GetBytes($bytes)
$rng.Dispose()
[IO.File]::WriteAllText("$dir\operator.token", [Convert]::ToBase64String($bytes))
& "$dir\mediatrixd.exe" --config "$dir\node.json" --init
if ($LASTEXITCODE -ne 0) { throw 'Initialization failed' }
$command = "$dir\mediatrixd.exe --config $dir\node.json --token-file $dir\operator.token --log-file $dir\mediatrix-data\daemon.log"
sc.exe create Mediatrix binPath= $command start= auto obj= 'NT SERVICE\Mediatrix'
if ($LASTEXITCODE -ne 0) { throw 'Service creation failed' }
icacls $dir /grant 'NT SERVICE\Mediatrix:(OI)(CI)RX'
icacls "$dir\mediatrix-data" /grant 'NT SERVICE\Mediatrix:(OI)(CI)M'
Start-Service Mediatrix
& "$dir\mediatrix.exe" --token-file "$dir\operator.token" node
Get-Content "$dir\mediatrix-data\daemon.log" -Tail 20
```

`Stop-Service Mediatrix` と `Start-Service Mediatrix` の前後で Peer ID、登録情報と権限を比較してください。サービス起動に失敗したら、実行パス、サービスアカウントの NTFS 権限とログを確認します。Windows ではトークンファイルの DACL を自動検査しません。このサービス登録手順は Windows 実機では未検証です。

## アプリからの利用

1. 管理者は両ノードの `node` 出力で Peer ID を確認し、相互に `allowed_peers` に登録します。同じ `network` を設定し、提供側の `listen` を固定ポートにします。例は `["/ip4/0.0.0.0/tcp/4001"]` です。利用側の `bootstrap` に `/ip4/提供側の到達可能なIP/tcp/4001/p2p/提供側のPeerID` を設定します。静的探索では利用側の `service_providers` に `{"service:demo":["提供側のPeerID"]}`、`file_providers` に `["提供側のPeerID"]` を設定してください。ファイアウォールは管理ノードからの通信だけを許可します。ローカル API はループバックに保ちます。
2. 利用側の設定に下記の例を使って既存の `applications` 配列を置き換えます。設定ファイルと同じディレクトリに、管理用とは別の乱数で `report.token` を作成します。Linux ではデーモン所有の 0600 にします。対象アプリにはその値だけを別途安全に配布します。管理用トークンは渡しません。
3. 両デーモンを再起動します。提供側で `python examples/python-handler.py --port 9000` を起動し、管理 CLI で `register-service --name service:demo --url http://127.0.0.1:9000/rpc --allow-peer 利用側のPeerID` を実行します。ハンドラーの起動と監視はアプリ側で行います。
4. 利用側でアプリのトークンを使い、[HTTP API](api.md) へアクセスします。2 台の設定生成から RPC、ファイル取得、再起動までの実行例は [verify.py](../examples/verify.py) です。

```json
{
  "applications": [
    {
      "name": "report",
      "token_file": "report.token",
      "services": ["service:demo"],
      "upload": false,
      "read_files": true
    }
  ]
}
```

既定の `read_files` と `upload` は両方 false です。サービス許可は名前の完全一致です。トークンを失効させるには該当設定を削除またはトークンを交換して再起動します。
