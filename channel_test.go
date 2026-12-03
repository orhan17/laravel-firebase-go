package firebase_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"firebase.google.com/go/v4/messaging"

	"go.laravel.com/notification"

	firebase "github.com/orhan17/laravel-firebase-go"
)

func TestAPushGoesToEveryDeviceOfTheNotifiable(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)

	message := firebase.Message{
		Title: "Invoice paid",
		Body:  "Thanks, Taylor!",
		Image: "https://example.com/paid.png",
		Data:  map[string]string{"invoice": "7"},
	}
	if err := notification.Send(client.Context(), Push{message}, &Phone{Tokens: []string{"phone-token", " tablet-token ", ""}}); err != nil {
		t.Fatal(err)
	}

	sent := f.sent()
	if len(sent) != 2 || sent["phone-token"] == nil || sent["tablet-token"] == nil {
		t.Fatalf("want pushes to the phone and the tablet, got %v", sent)
	}
	got := sent["phone-token"]
	want := map[string]any{"title": "Invoice paid", "body": "Thanks, Taylor!", "image": "https://example.com/paid.png"}
	if fmt.Sprint(got["notification"]) != fmt.Sprint(want) || fmt.Sprint(got["data"]) != "map[invoice:7]" {
		t.Errorf("got %v", got)
	}
}

func TestANotifiableWithoutTokensGetsNoPush(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)

	if err := notification.Send(client.Context(), Push{firebase.Message{Title: "Hi"}}, &Phone{Tokens: []string{" "}}); err != nil {
		t.Fatal(err)
	}
	if sent := f.sent(); len(sent) != 0 {
		t.Errorf("want no pushes, got %v", sent)
	}
}

func TestADataOnlyMessageShowsNoNotification(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)

	if err := notification.Send(client.Context(), Push{firebase.Message{Data: map[string]string{"sync": "inbox"}}}, &Phone{Tokens: []string{"phone-token"}}); err != nil {
		t.Fatal(err)
	}

	got := f.sent()["phone-token"]
	if _, ok := got["notification"]; ok || fmt.Sprint(got["data"]) != "map[sync:inbox]" {
		t.Errorf("got %v", got)
	}
}

func TestAnOnDemandPushGoesToATopic(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)

	if err := notification.Send(client.Context(), Broadcast{firebase.Message{Title: "v2 is out"}}, notification.Routes{"fcm": firebase.Topic("news")}); err != nil {
		t.Fatal(err)
	}

	if got := f.sent()["/topics/news"]; got == nil {
		t.Errorf("want a push to the news topic, got %v", f.sent())
	}
}

func TestMoreThanFiveHundredDevicesTakeSeveralRequests(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)

	tokens := make([]string, firebase.MaxTokens+3)
	for i := range tokens {
		tokens[i] = fmt.Sprintf("token-%d", i)
	}
	if err := notification.Send(client.Context(), Push{firebase.Message{Title: "Hi"}}, &Phone{Tokens: tokens}); err != nil {
		t.Fatal(err)
	}

	if sent := f.sent(); len(sent) != len(tokens) {
		t.Errorf("want %d pushes, got %d", len(tokens), len(sent))
	}
}

func TestInvalidTokensGoToTheHook(t *testing.T) {
	f := newFakeFirebase(t)
	f.answers["gone-"] = fcmError(http.StatusNotFound, "NOT_FOUND", "UNREGISTERED")
	f.answers["other-project-"] = fcmError(http.StatusForbidden, "PERMISSION_DENIED", "SENDER_ID_MISMATCH")

	var mu sync.Mutex
	var invalid []string
	client := newApp(t, f, func(cfg *firebase.Config) {
		cfg.InvalidToken = func(ctx context.Context, token string) error {
			mu.Lock()
			defer mu.Unlock()
			invalid = append(invalid, token)

			return nil
		}
	})

	phone := &Phone{Tokens: []string{"phone-token", "gone-token", "other-project-token"}}
	if err := notification.Send(client.Context(), Push{firebase.Message{Title: "Hi"}}, phone); err != nil {
		t.Fatalf("invalid tokens aren't a failure, got %v", err)
	}

	slices.Sort(invalid)
	if want := []string{"gone-token", "other-project-token"}; !slices.Equal(invalid, want) {
		t.Errorf("want the hook to get %v, got %v", want, invalid)
	}
}

func TestTheHooksErrorFailsTheSend(t *testing.T) {
	f := newFakeFirebase(t)
	f.answers["gone-"] = fcmError(http.StatusNotFound, "NOT_FOUND", "UNREGISTERED")
	client := newApp(t, f, func(cfg *firebase.Config) {
		cfg.InvalidToken = func(context.Context, string) error { return errors.New("database is down") }
	})

	err := notification.Send(client.Context(), Push{firebase.Message{Title: "Hi"}}, &Phone{Tokens: []string{"gone-token"}})
	if err == nil || !strings.Contains(err.Error(), "database is down") {
		t.Errorf("want the hook's error, got %v", err)
	}
}

func TestFailedPushesReturnASendErrorWithoutTheTokens(t *testing.T) {
	f := newFakeFirebase(t)
	f.answers["broken-"] = fcmError(http.StatusInternalServerError, "INTERNAL", "INTERNAL")
	client := newApp(t, f)

	secret := "broken-token-with-a-long-secret-part-ABC123"
	err := notification.Send(client.Context(), Push{firebase.Message{Title: "Hi"}}, &Phone{Tokens: []string{"phone-token", secret}})

	var sendErr *firebase.SendError
	if !errors.As(err, &sendErr) {
		t.Fatalf("want a *firebase.SendError, got %v", err)
	}
	if len(sendErr.Failures) != 1 || sendErr.Failures[0].Recipient != "…ABC123" {
		t.Errorf("want one failure for …ABC123, got %+v", sendErr.Failures)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("the error shows the whole token: %v", err)
	}
	if sendErr.Permanent() {
		t.Error("an internal error is worth a retry")
	}
	if f.sent()["phone-token"] == nil {
		t.Error("the other device didn't get the push")
	}
}

func TestARefusedMessageIsPermanent(t *testing.T) {
	f := newFakeFirebase(t)
	f.answers["phone-"] = fcmError(http.StatusBadRequest, "INVALID_ARGUMENT", "INVALID_ARGUMENT")
	client := newApp(t, f)

	err := notification.Send(client.Context(), Push{firebase.Message{Title: "Hi"}}, &Phone{Tokens: []string{"phone-token"}})

	var sendErr *firebase.SendError
	if !errors.As(err, &sendErr) || !sendErr.Permanent() {
		t.Errorf("want a permanent *firebase.SendError, got %v", err)
	}
}

func TestATopicPushFailureIsASendError(t *testing.T) {
	f := newFakeFirebase(t)
	f.answers["news"] = fcmError(http.StatusBadRequest, "INVALID_ARGUMENT", "INVALID_ARGUMENT")
	client := newApp(t, f)

	err := notification.Send(client.Context(), Broadcast{firebase.Message{Title: "Hi"}}, notification.Routes{"fcm": firebase.Topic("news")})

	var sendErr *firebase.SendError
	if !errors.As(err, &sendErr) || sendErr.Failures[0].Recipient != "/topics/news" || !sendErr.Permanent() {
		t.Errorf("want a permanent *firebase.SendError for the topic, got %v", err)
	}
}

// A queued notification stores the message as JSON, platform options
// included, though encoding/json/v2 can't encode the TTL's time.Duration.
func TestAQueuedPushKeepsItsPlatformOptions(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)

	ttl := 90 * time.Minute
	badge := 3
	message := firebase.Message{
		Title: "Hi",
		Android: &messaging.AndroidConfig{
			TTL:          &ttl,
			Priority:     "high",
			Notification: &messaging.AndroidNotification{ChannelID: "invoices"},
		},
		APNS:           &messaging.APNSConfig{Payload: &messaging.APNSPayload{Aps: &messaging.Aps{Badge: &badge, Sound: "default"}}},
		Webpush:        &messaging.WebpushConfig{FCMOptions: &messaging.WebpushFCMOptions{Link: "https://example.com/invoices/7"}},
		AnalyticsLabel: "invoice_paid",
	}
	if err := notification.Queue(client.Context(), Push{message}, &Phone{Tokens: []string{"phone-token"}}); err != nil {
		t.Fatal(err)
	}

	got := fmt.Sprint(f.sent()["phone-token"])
	for _, want := range []string{"ttl:5400s", "priority:high", "channel_id:invoices", "badge:3", "sound:default", "link:https://example.com/invoices/7", "analytics_label:invoice_paid"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %s in %s", want, got)
		}
	}
}

func TestAMessageCanSendFromAnotherProject(t *testing.T) {
	f := newFakeFirebase(t)
	other := newFakeFirebase(t)
	client := newApp(t, f, func(cfg *firebase.Config) { cfg.Projects["marketing"] = other.project() })

	if err := notification.Send(client.Context(), Push{firebase.Message{Title: "Sale", Project: "marketing"}}, &Phone{Tokens: []string{"phone-token"}}); err != nil {
		t.Fatal(err)
	}

	if len(f.sent()) != 0 || other.sent()["phone-token"] == nil {
		t.Errorf("want the push from the marketing project only, got app %v, marketing %v", f.sent(), other.sent())
	}
}

func TestValidateRefusesMessagesFCMWouldRefuse(t *testing.T) {
	for name, message := range map[string]firebase.Message{
		"empty":          {},
		"reserved key":   {Title: "Hi", Data: map[string]string{"from": "me"}},
		"google. prefix": {Data: map[string]string{"google.sent_time": "1"}},
		"gcm. prefix":    {Data: map[string]string{"GCM.notification": "1"}},
		"message_type":   {Data: map[string]string{"message_type": "x"}},
		"notification":   {Data: map[string]string{"Notification": "x"}},
	} {
		if err := message.Validate(); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}

	for name, message := range map[string]firebase.Message{
		"title":   {Title: "Hi"},
		"body":    {Body: "Hi"},
		"data":    {Data: map[string]string{"invoice": "7", "fromage": "brie"}},
		"android": {Android: &messaging.AndroidConfig{Priority: "high"}},
		"apns":    {APNS: &messaging.APNSConfig{}},
		"webpush": {Webpush: &messaging.WebpushConfig{}},
	} {
		if err := message.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAnInvalidMessageFailsWhereItIsSent(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)

	if err := notification.Queue(client.Context(), Push{firebase.Message{}}, &Phone{Tokens: []string{"phone-token"}}); err == nil {
		t.Error("want an error")
	}
	if len(f.sent()) != 0 {
		t.Error("an invalid message was sent")
	}
}
