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

Renderの公開ロードバランサー経由でのアクセスを前提に、Ginは転送元IPヘッダーを全CIDRから信頼します。アプリケーションをRenderのロードバランサーを経由せず直接公開しないでください。

## テスト
```bash
go test -v
```

## 今後の展望

・フロントエンド連携
・docker化
