package firebase

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"firebase.google.com/go/v4/messaging"

	"go.laravel.com"
	"go.laravel.com/notification"
)

// Notifiable receives push notifications on the devices whose FCM
// registration tokens it returns. No tokens skip the fcm channel for it.
type Notifiable interface {
	FCMTokens() []string
}

// Channel sends Cloud Messaging notifications to a notifiable's devices or to
// a topic. Its name, "fcm", is stored in queued jobs, so it never changes.
var Channel = notification.NewChannel("fcm", route, send)

// MaxTokens is the most devices one FCM request reaches. Sends to more go in
// several requests.
const MaxTokens = 500

// route is the notifiable's tokens joined by newlines, because a route must
// be comparable, so it can't be a slice. A token stored twice gets one push.
func route(n Notifiable) string {
	tokens := make([]string, 0, len(n.FCMTokens()))
	for _, token := range n.FCMTokens() {
		if token = strings.TrimSpace(token); token != "" && !slices.Contains(tokens, token) {
			tokens = append(tokens, token)
		}
	}

	return strings.Join(tokens, "\n")
}

const topicPrefix = "/topics/"

// Topic is the route of a topic's subscribers, for on-demand notifications:
//
//	notification.Send(ctx, notifications.Released{}, notification.Routes{"fcm": firebase.Topic("news")})
func Topic(name string) string {
	return topicPrefix + name
}

// Message is a push notification. Title, Body and Image show on every
// platform; Data reaches the app; Android, APNS and Webpush hold the options
// of one platform, as the Admin SDK defines them.
type Message struct {
	Title string `json:"title,omitzero"`
	Body  string `json:"body,omitzero"`
	// Image is the URL of an image to show in the notification.
	Image string `json:"image,omitzero"`
	// Data is the key-value pairs the app receives, with or without a
	// notification to show.
	Data map[string]string `json:"data,omitzero"`

	Android *messaging.AndroidConfig `json:"android,omitzero"`
	APNS    *messaging.APNSConfig    `json:"apns,omitzero"`
	Webpush *messaging.WebpushConfig `json:"webpush,omitzero"`
	// AnalyticsLabel labels the message in Firebase's delivery reports.
	AnalyticsLabel string `json:"analytics_label,omitzero"`

	// Project is the configured project to send from, the default one when
	// it is empty.
	Project string `json:"project,omitzero"`
}

// reservedKeys are the data keys FCM refuses.
var reservedKeys = []string{"from", "notification", "message_type"}

// Validate checks the message when the notification is built, so a message
// without content or with a reserved data key fails in the code that sends
// it, not on the queue worker. The Admin SDK checks the platform options,
// such as colors and TTLs, before it sends; what it refuses fails the send
// with an error that queued notifications don't retry.
func (m Message) Validate() error {
	if m.Title == "" && m.Body == "" && len(m.Data) == 0 && m.Android == nil && m.APNS == nil && m.Webpush == nil {
		return errors.New("firebase: an FCM message needs a title, a body or data")
	}

	for key := range m.Data {
		lower := strings.ToLower(key)
		if strings.HasPrefix(lower, "google.") || strings.HasPrefix(lower, "gcm.") || slices.Contains(reservedKeys, lower) {
			return fmt.Errorf("firebase: FCM reserves the data key %q", key)
		}
	}

	return nil
}

func (m Message) message() *messaging.Message {
	message := &messaging.Message{
		Data:    m.Data,
		Android: m.Android,
		APNS:    m.APNS,
		Webpush: m.Webpush,
	}
	if m.Title != "" || m.Body != "" || m.Image != "" {
		message.Notification = &messaging.Notification{Title: m.Title, Body: m.Body, ImageURL: m.Image}
	}
	if m.AnalyticsLabel != "" {
		message.FCMOptions = &messaging.FCMOptions{AnalyticsLabel: m.AnalyticsLabel}
	}

	return message
}

// send pushes message to the route's devices, MaxTokens at a time, or to its
// topic. Tokens FCM reports as no longer valid go to Config.InvalidToken,
// whose errors are reported rather than returned: the pushes went out, and
// the token comes back with the next send. When other pushes fail, send
// returns a *SendError, and a queued notification retries, which pushes
// again to the devices that got it.
func send(ctx context.Context, route string, m Message) error {
	project, err := ProjectNamed(ctx, m.Project)
	if err != nil {
		return err
	}
	client, err := project.Messaging(ctx)
	if err != nil {
		return err
	}

	if topic, ok := strings.CutPrefix(route, topicPrefix); ok {
		message := m.message()
		message.Topic = topic
		// SendEach returns an error only for a message it refuses before
		// sending, and FCM's answer in the response.
		res, err := client.SendEach(ctx, []*messaging.Message{message})
		if err != nil {
			return &InvalidMessageError{Err: err}
		}
		if err := res.Responses[0].Error; err != nil {
			return &SendError{Failures: []Failure{{Recipient: route, Err: err}}}
		}

		return nil
	}

	tokens := strings.Split(route, "\n")
	invalidToken := from(ctx).cfg.InvalidToken

	var failed SendError
	for batch := range chunk(tokens, MaxTokens) {
		message := m.message()
		res, err := client.SendEachForMulticast(ctx, &messaging.MulticastMessage{
			// Apps get registration tokens from the FCM SDKs, which the
			// SDK's FIDs, Firebase Installation IDs, are not.
			//lint:ignore SA1019 the routes are registration tokens, not FIDs
			Tokens:       batch,
			Data:         message.Data,
			Notification: message.Notification,
			Android:      message.Android,
			APNS:         message.APNS,
			Webpush:      message.Webpush,
			FCMOptions:   message.FCMOptions,
		})
		if err != nil {
			// Every batch is the same message, so none would be sent.
			return &InvalidMessageError{Err: err}
		}

		for i, response := range res.Responses {
			switch {
			case response.Success:
			case invalid(response.Error):
				if invalidToken != nil {
					if err := invalidToken(ctx, batch[i]); err != nil {
						laravel.Report(ctx, &HookError{Token: mask(batch[i]), Err: err})
					}
				}
			default:
				failed.Failures = append(failed.Failures, Failure{Recipient: mask(batch[i]), Err: response.Error})
			}
		}
	}

	if len(failed.Failures) > 0 {
		return &failed
	}

	return nil
}

// invalid reports whether err means the token will never work again: the
// app was uninstalled, or the token belongs to another Firebase project.
func invalid(err error) bool {
	return messaging.IsUnregistered(err) || messaging.IsSenderIDMismatch(err)
}

func chunk(tokens []string, size int) func(yield func([]string) bool) {
	return func(yield func([]string) bool) {
		for len(tokens) > 0 {
			n := min(size, len(tokens))
			if !yield(tokens[:n]) {
				return
			}
			tokens = tokens[n:]
		}
	}
}

// mask shortens a registration token for errors and logs. A token lets
// anyone with the project's credentials push to the device, so the whole of
// it stays out of them.
func mask(token string) string {
	if len(token) <= 12 {
		return "…"
	}

	return "…" + token[len(token)-6:]
}

// HookError is the error of Config.InvalidToken for a token, which the send
// reports. Token is the token's last characters.
type HookError struct {
	Token string
	Err   error
}

func (e *HookError) Error() string {
	return fmt.Sprintf("firebase: the InvalidToken hook for %s: %v", e.Token, e.Err)
}

func (e *HookError) Unwrap() error {
	return e.Err
}

// Is reports whether target is a *HookError for the same token, so
// errors.Is finds the report of a token.
func (e *HookError) Is(target error) bool {
	t, ok := target.(*HookError)

	return ok && t.Token == e.Token
}

// InvalidMessageError is the error of a message the Admin SDK refused before
// sending it, such as an Android color that isn't #RRGGBB or a malformed
// topic name. Retrying can't help, so queued notifications don't.
type InvalidMessageError struct {
	Err error
}

func (e *InvalidMessageError) Error() string {
	return "firebase: FCM would refuse the message: " + e.Err.Error()
}

func (e *InvalidMessageError) Unwrap() error {
	return e.Err
}

// Permanent reports true: the message is refused, whenever it is sent.
func (e *InvalidMessageError) Permanent() bool {
	return true
}

// SendError is the error of a send in which some pushes failed. Pushes to
// the other devices were delivered.
type SendError struct {
	Failures []Failure
}

// Failure is a push that failed. Recipient is the topic, or the token's last
// characters.
type Failure struct {
	Recipient string
	Err       error
}

func (e *SendError) Error() string {
	messages := make([]string, len(e.Failures))
	for i, failure := range e.Failures {
		messages[i] = fmt.Sprintf("%s: %v", failure.Recipient, failure.Err)
	}

	return fmt.Sprintf("firebase: %d of the pushes failed: %s", len(e.Failures), strings.Join(messages, "; "))
}

func (e *SendError) Unwrap() []error {
	errs := make([]error, len(e.Failures))
	for i, failure := range e.Failures {
		errs[i] = failure.Err
	}

	return errs
}

// Permanent reports whether retrying can't help because FCM refused every
// failed push for the message itself or for the project's APNs or web push
// credentials. Queued notifications then stop retrying.
func (e *SendError) Permanent() bool {
	for _, failure := range e.Failures {
		if !messaging.IsInvalidArgument(failure.Err) && !messaging.IsThirdPartyAuthError(failure.Err) {
			return false
		}
	}

	return true
}
