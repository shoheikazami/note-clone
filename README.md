Go (Gin) を使用した、バックエンド特化型の note クローンプロジェクトです。

## 技術スタック
- **Language**: Go 1.2x
- **Framework**: Gin
- **ORM**: GORM
- **Database**: SQLite
- **Auth**: JWT (v5), bcrypt

## 特徴
- **認可 (Authorization)**: `UserID` を用いた所有権チェックを行い、不正な操作（他人の記事の削除・編集）を 403 Forbidden で防ぎます。
- **自動テスト**: 全ての主要エンドポイントに対し、正常系・異常系のテストを完備しています。

## 開発の始め方
```bash
git clone https://github.com/shoheikazami/note-clone
go mod download
go run main.go
```

起動前に `JWT_SECRET` 環境変数へ十分にランダムな32バイト以上の秘密鍵を設定してください。未設定または32バイト未満の場合、アプリケーションは起動しません。

Renderではリポジトリの`render.yaml`をBlueprintとして適用すると、`JWT_SECRET`が自動生成されます。既存サービスの場合はBlueprintの変更を同期し、`JWT_SECRET`が環境変数に追加されたことを確認してからデプロイしてください。`DATABASE_URL`には既存のPostgreSQL接続URLを設定します。

ログイン失敗はユーザー名単位でレート制限し、正しいパスワードでのログインは制限到達後も許可します。Render経由では接続元IPが共有される可能性があるため、IP単位の制限は使いません。制限状態は最大10,000ユーザー分を保持し、上限到達時は最も長く使われていない状態を置き換えます。大規模なサービスではCAPTCHAなどの追加対策を検討してください。

## テスト
```bash
go test -v
```

## 今後の展望

・フロントエンド連携
・docker化
