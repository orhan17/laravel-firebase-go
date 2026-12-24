# Firebase for Laravel Go

A port of [kreait/laravel-firebase](https://github.com/kreait/laravel-firebase) to [Laravel Go](https://laravel.com/go): use Firebase from your application, configured from the environment, with one project or several.

- The official [Firebase Admin SDK](https://github.com/firebase/firebase-admin-go) clients for Authentication, Cloud Messaging, Firestore, Realtime Database, Cloud Storage, App Check and Remote Config, created once and shared
- Several Firebase projects side by side
- An `fcm` notification channel: pushes to your users' phones, and invalid tokens handed back to you to delete
- A middleware that signs mobile app users in with their Firebase ID token

> **Status:** early release (`v0.x`). The API may change before `v1.0.0`; breaking changes will be listed in the release notes.

## Installation

```shell
go get github.com/orhan17/laravel-firebase-go
```

List the package in `bootstrap/app.go`:

```go
import firebase "github.com/orhan17/laravel-firebase-go"

Packages: []laravel.Package{firebase.New()},
```

Download a service account key from the Firebase console (Project settings, Service accounts) and point to it, relative to your application's root:

```env
FIREBASE_CREDENTIALS=storage/app/firebase-credentials.json
```

`FIREBASE_CREDENTIALS` can also hold the key's JSON itself, which suits platforms that keep secrets in environment variables. Without it, the SDK looks for [Application Default Credentials](https://cloud.google.com/docs/authentication/application-default-credentials): `GOOGLE_APPLICATION_CREDENTIALS`, a `gcloud auth application-default login` on your machine, or the service account on Google Cloud. `FIREBASE_CREDENTIALS` accepts only a service account key, because other kinds of credential files can make the SDK fetch tokens from URLs the file names. `GOOGLE_APPLICATION_CREDENTIALS` is left to the SDK, so it can also point at a workload identity federation file, as on GitHub Actions, AWS or Azure.

Each client is created the first time you ask for it and kept for the application's lifetime. If creating it fails, for example because a mounted credentials file isn't there yet, the next call tries again.

Keep the key out of Git.

## Using the clients

Each function returns the default project's client, created the first time you ask for it:

```go
auth, err := firebase.Auth(ctx)
user, err := auth.GetUserByEmail(ctx, "taylor@example.com")

store, err := firebase.Firestore(ctx)
_, err = store.Collection("orders").Doc("7").Set(ctx, order)
```

`firebase.Messaging`, `firebase.Database`, `firebase.Storage`, `firebase.AppCheck` and `firebase.RemoteConfig` work the same way. They return the SDK's own clients, so its [documentation](https://firebase.google.com/docs/admin/setup) applies.

### Several projects

The environment configures a project named `app`. Add others in `firebase.New`, and pick one with `firebase.ProjectNamed`:

```go
firebase.New(func(cfg *firebase.Config) {
	cfg.Projects["marketing"] = firebase.ProjectConfig{Credentials: "storage/app/marketing.json"}
})

project, err := firebase.ProjectNamed(ctx, "marketing")
messaging, err := project.Messaging(ctx)
```

`FIREBASE_PROJECT` changes which project is the default.

## Push notifications

Give your notifiable an `FCMTokens` method that returns its devices' registration tokens, which your mobile app gets from the Firebase SDK and sends to your API:

```go
// models/user.go
func (u User) FCMTokens() []string {
	return u.DeviceTokens
}
```

Then add a `firebase.Message` to your notification's channels:

```go
func (n InvoicePaid) Messages(ctx context.Context, user *models.User) (notification.Messages, error) {
	return notification.Messages{
		Channels: []any{
			firebase.Message{
				Title: "Invoice paid",
				Body:  fmt.Sprintf("Thanks, %s!", user.Name),
				Data:  map[string]string{"invoice": strconv.FormatInt(n.Invoice.ID, 10)},
			},
		},
	}, nil
}
```

A notifiable without tokens skips the channel. A token listed twice gets one push. One FCM request reaches 500 devices, so the channel splits larger sends.

- `Title`, `Body` and `Image` show on every platform. Without them, `Data` reaches the app silently.
- `Android`, `APNS` and `Webpush` take the SDK's platform options, such as a notification channel, a badge or a click link. A queued notification keeps them, TTL included.
- `AnalyticsLabel` labels the message in Firebase's delivery reports.
- `Project` sends from another configured project.

A message is checked when the notification is built: an empty message, or data keys FCM reserves (`from`, `notification`, `message_type`, `google.*`, `gcm.*`), fail in the code that sends it, not on the queue worker. The Admin SDK checks the rest before it sends, such as an Android color in `#RRGGBB` form or a topic name. What it refuses fails the send with a `*firebase.InvalidMessageError`, which a queued notification doesn't retry.

To push to a topic's subscribers, send on demand:

```go
notification.Send(ctx, notifications.Released{}, notification.Routes{"fcm": firebase.Topic("news")})
```

### Invalid tokens

A token stops working when the user uninstalls the app, and a token from another Firebase project never works. FCM reports both, and the channel passes each such token to your `InvalidToken` function, so you can delete it. Neither fails the send, and neither does an error of your function: the pushes went out, so the channel reports it as a `*firebase.HookError` and goes on with the other devices. The token comes back with the next send:

```go
firebase.New(func(cfg *firebase.Config) {
	cfg.InvalidToken = func(ctx context.Context, token string) error {
		_, err := model.Query[models.DeviceToken]().WhereEq("token", token).Delete(ctx)
		return err
	}
})
```

### Failures

When other pushes fail, the send returns a `*firebase.SendError` that lists them. Pushes to the other devices were delivered. A queued notification retries the failed send, which pushes again to the devices that got it.

When FCM refused every failed push for the message itself, or for the project's APNs or web push credentials, `err.Permanent()` is true, and a queued notification doesn't retry. Errors name a token by its last six characters only.

## Authenticating mobile apps

A mobile app signed in with Firebase sends its ID token in the `Authorization` header. `firebase.Authenticate` verifies it and finds the application's user for it. The user model implements `auth.Authenticatable`, as Laravel Go asks of every user model:

```go
route.Middleware(firebase.Authenticate(firebase.ByUID[models.User]("firebase_uid"))).Group(func(route *routing.Router) {
	route.Get("/me", controllers.Me)
})
```

`firebase.ByUID` finds the user whose column holds the token's Firebase UID. To find users another way, or create them on their first request, pass your own function:

```go
firebase.Authenticate(func(ctx context.Context, token *auth.Token) (*models.User, error) {
	// token.UID, token.Claims["email"], ...
})
```

A request without a valid token, or whose token belongs to no user, gets a 401. A request with a session user passes as it is. In the handler, `r.User[models.User]()` returns the user, and `firebase.IDToken(r)` the verified token with its claims.

The middleware checks the token's signature, project and expiry locally, with Google's public keys, which the SDK caches. Two settings make it stricter:

- `CheckRevoked` also refuses tokens issued before you revoked the user's sessions, and users you disabled. It costs a request to Firebase each time.
- `FIREBASE_AUTH_TENANT_ID` accepts only users of one Identity Platform tenant.

When Firebase can't be reached, the request fails with a 500 rather than passing as a guest.

## Testing

Fake the notifications to check that your code sent one:

```go
sent := notificationtest.New(client)

// ...

sent.AssertSentTo(&user, func(paid notificationtest.Sent[notifications.InvoicePaid]) bool {
	message, ok := paid.Message[firebase.Message]()

	return ok && message.Title == "Invoice paid"
})
```

To test against Firebase itself, run the [Firebase Emulator Suite](https://firebase.google.com/docs/emulator-suite) and set `FIREBASE_AUTH_EMULATOR_HOST`, `FIRESTORE_EMULATOR_HOST` or `FIREBASE_DATABASE_EMULATOR_HOST`; the SDK uses them. The Auth emulator accepts unsigned ID tokens, so your tests can sign users in without Google. To fake FCM, give the project an `option.WithEndpoint` pointing to your own test server, with `option.WithoutAuthentication()`.

Because the Auth emulator accepts unsigned tokens, the package refuses to start when `FIREBASE_AUTH_EMULATOR_HOST` is set and `APP_ENV` is `production`. Keep the variable out of shared `.env` files and CI templates that reach production.

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `FIREBASE_CREDENTIALS` | Application Default Credentials | The service account key: a path relative to the root, or the JSON |
| `FIREBASE_PROJECT` | `app` | The default project |
| `FIREBASE_PROJECT_ID` | the key's | The Firebase project ID |
| `FIREBASE_DATABASE_URL` | | The Realtime Database URL |
| `FIREBASE_STORAGE_DEFAULT_BUCKET` | | The default Cloud Storage bucket |
| `FIREBASE_AUTH_TENANT_ID` | | The Identity Platform tenant whose users the middleware accepts |
| `FIREBASE_FIRESTORE_DATABASE` | `(default)` | The Firestore database ID |

`firebase.New` takes functions that change the `firebase.Config` read from these variables: more `Projects`, each with SDK `Options` such as an HTTP client, `InvalidToken` and `CheckRevoked`.

## Differences from the Laravel package

- **Services:** Dynamic Links is not included: Google shut it down in 2025, and the Go SDK has no client for it.
- **Cache and logging settings:** the SDK caches Google's public keys in memory on its own and logs through its HTTP client, so there are no cache store, HTTP log or debug log settings.
- **`GOOGLE_APPLICATION_CREDENTIALS`:** the Laravel package reads it as the service account key. Here it is left to the SDK's Application Default Credentials, which accept every kind of credentials file it can hold.
- **Added:** the `fcm` notification channel and the ID token middleware, which the Laravel package leaves to other packages.

## Contributing

Contributions are welcome, from bug reports to the features of the Laravel package that aren't ported yet. If you use the package and miss something, open an issue or send a pull request. [CONTRIBUTING.md](CONTRIBUTING.md) explains how to run the checks.

## License

MIT. See [LICENSE.md](LICENSE.md).
