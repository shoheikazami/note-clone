# Note Clone

Go/Gin と PostgreSQL で構築した、記事の投稿・検索・いいねができるWebアプリとREST APIです。ブラウザー向けUIとJSON APIを同じサーバーから提供します。

## 技術スタック

- Go 1.26.1
- Gin
- GORM
- PostgreSQL（アプリケーション）
- SQLite（ローカルテストの既定。純Goドライバー）
- JWT v5、bcrypt

## 起動

アプリケーションは `DATABASE_URL` と `JWT_SECRET` が必要です。`JWT_SECRET` は HS256 用に32バイト以上の十分にランダムな値を設定してください。`PORT` は省略時に `8080` を使用します。

```powershell
$env:DATABASE_URL = "postgres://user:password@localhost:5432/note_clone?sslmode=disable"
$env:JWT_SECRET = "<32バイト以上のランダムな秘密鍵>"
go run .
```

Renderでは [render.yaml](./render.yaml) をBlueprintとして適用すると、`JWT_SECRET`が自動生成されます。`DATABASE_URL`にはPostgreSQL接続URLを設定してください。既存サービスではBlueprintを同期し、両方の環境変数が設定されたことを確認してからデプロイしてください。

## API

認証が必要なエンドポイントには `Authorization: Bearer <JWT>` を指定します。

| Method | Path | 認証 | 説明 |
| --- | --- | --- | --- |
| GET | `/` | 不要 | 記事閲覧・投稿用のWeb UI |
| GET | `/health` | 不要 | ヘルスチェック |
| POST | `/signup` | 不要 | ユーザー登録。`username`は3〜32文字、`password`は8〜72バイト |
| POST | `/login` | 不要 | ログインしてJWTを取得 |
| GET | `/articles` | 不要 | 記事一覧。`q`検索、`page`、`limit`（1〜100、既定10）に対応 |
| POST | `/articles` | 必要 | 記事作成 |
| PUT | `/articles/:id` | 必要・所有者 | 記事更新 |
| DELETE | `/articles/:id` | 必要・所有者 | 記事削除 |
| POST | `/articles/:id/like` | 必要 | 記事にいいね |

記事一覧の検索では `%` と `_` をワイルドカードではなく文字として扱います。記事レスポンスには `like_count` が含まれます。

Web UIではユーザー登録・ログイン、記事の検索とページ送り、投稿・編集・削除、いいねを利用できます。JWTはブラウザーの`localStorage`に保存されます。編集・削除ボタンは自分の記事にだけ表示され、API側でも所有者を検証します。

## 認証・レート制限の設計

JWT は HS256 で署名し、起動時に `JWT_SECRET` の設定と長さを検証します。記事の更新・削除は、認証ユーザーが記事の所有者であることを確認します。

ログイン失敗はユーザー名ごとに、初回バースト5回、その後12秒ごとに1回補充する制限を適用します。Renderでは利用者の接続元IPが共有される可能性があるため、IP単位の制限は使いません。正しいパスワードでのログインは、失敗枠が尽きた後も許可します。この方式では、他人のユーザー名を狙った失敗試行が本人の失敗枠を消費する可能性があります。また、制限到達後の失敗応答を429にしても、パスワード照合処理自体は実施します。大規模運用ではCAPTCHAなどを含めて追加対策を検討してください。

メモリ使用量を抑えるため、レート制限状態は最大10,000ユーザー分に制限しています。上限到達時は最も長く使われていない状態を置き換えるため、攻撃時に制限状態が失われる可能性があります。これは友達規模向けの簡易的な制限です。

## テストとCI

既定ではインメモリSQLiteでテストし、SQLiteの接続プールは1接続に制限します。SQLiteは外部キー制約による記事削除の検証に使えないため、`TestOwnerCanDeleteArticleWithLikes`はスキップされます。

```powershell
go test ./...
go vet ./...
```

PostgreSQLでテストする場合は `TEST_DATABASE_URL` を設定します。PostgreSQLでは上記の削除テストも実行されます。テストごとにテーブルを初期化するため、専用の使い捨てテストDBを指定してください。

```powershell
$env:TEST_DATABASE_URL = "postgres://postgres:postgres@localhost:5432/note_clone_test?sslmode=disable"
go test ./...
go test -race ./...
```

GitHub Actions（[ci.yml](./.github/workflows/ci.yml)）はPostgreSQLサービスを起動し、`go.mod`と同じGoバージョンで `go vet ./...` と `go test -race ./...` を実行します。
