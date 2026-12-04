package firebase_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"firebase.google.com/go/v4/messaging"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/notification"

	firebase "github.com/orhan17/laravel-firebase-go"
)

func TestAHookErrorIsReportedAndTheOtherPushesGoOut(t *testing.T) {
	f := newFakeFirebase(t)
	f.answers["gone-"] = fcmError(http.StatusNotFound, "NOT_FOUND", "UNREGISTERED")
	f.answers["broken-"] = fcmError(http.StatusInternalServerError, "INTERNAL", "INTERNAL")
	hookErr := errors.New("database is down")
	client := newApp(t, f, func(cfg *firebase.Config) {
		cfg.InvalidToken = func(context.Context, string) error { return hookErr }
	})

	tokens := []string{"gone-token-000111", "broken-token-0123456789"}
	for i := range firebase.MaxTokens + 10 {
		tokens = append(tokens, fmt.Sprintf("phone-%03d", i))
	}
	tokens = append(tokens, "gone-token-000222")
	err := notification.Send(client.Context(), Push{firebase.Message{Title: "Hi"}}, &Phone{Tokens: tokens})

	// The pushes went out, so the hook's error doesn't fail the send: a
	// retry would push them again. The broken token still fails it.
	var sendErr *firebase.SendError
	if !errors.As(err, &sendErr) || len(sendErr.Failures) != 1 || sendErr.Failures[0].Recipient != "…456789" {
		t.Fatalf("want only the broken token's failure, got %v", err)
	}
	if errors.Is(err, hookErr) {
		t.Errorf("the hook's error fails the send: %v", err)
	}
	if got := len(f.sent()); got != len(tokens) {
		t.Errorf("want %d pushes, got %d", len(tokens), got)
	}
	client.AssertReported(hookErr)
	client.AssertReported(&firebase.HookError{Token: "…000111"})
	client.AssertReported(&firebase.HookError{Token: "…000222"})
}

func TestTheSameDeviceGetsOnePush(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)

	phone := &Phone{Tokens: []string{"dup", "other", "dup", " dup ", ""}}
	if err := notification.Send(client.Context(), Push{firebase.Message{Title: "Hi"}}, phone); err != nil {
		t.Fatal(err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.messages) != 2 || f.messages[0]["token"] == f.messages[1]["token"] {
		t.Errorf("want one push to dup and one to other, got %v", f.messages)
	}
}

// permanent reports whether a queued notification would stop retrying err,
// as go.laravel.com/notification decides it.
func permanent(err error) bool {
	switch err := err.(type) {
	case interface{ Permanent() bool }:
		return err.Permanent()
	case interface{ Unwrap() error }:
		return permanent(err.Unwrap())
	}

	return false
}

func TestAMessageTheSDKRefusesFailsForGood(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)
	red := firebase.Message{Title: "Hi", Android: &messaging.AndroidConfig{Notification: &messaging.AndroidNotification{Color: "red"}}}

	err := notification.Send(client.Context(), Push{red}, &Phone{Tokens: []string{"phone-token"}})
	if err == nil || !strings.Contains(err.Error(), "#RRGGBB") || !permanent(err) {
		t.Errorf("want a permanent error about the color, got %v", err)
	}

	err = notification.Send(client.Context(), Broadcast{red}, notification.Routes{"fcm": firebase.Topic("news")})
	if err == nil || !strings.Contains(err.Error(), "#RRGGBB") || !permanent(err) {
		t.Errorf("want a permanent error about the color for the topic, got %v", err)
	}

	err = notification.Send(client.Context(), Broadcast{firebase.Message{Title: "Hi"}}, notification.Routes{"fcm": firebase.Topic("breaking news")})
	if err == nil || !strings.Contains(err.Error(), "topic") || !permanent(err) {
		t.Errorf("want a permanent error about the topic name, got %v", err)
	}
	if len(f.sent()) != 0 {
		t.Errorf("FCM got %v", f.sent())
	}

	var invalid *firebase.InvalidMessageError
	if !errors.As(err, &invalid) || errors.Unwrap(invalid) != invalid.Err || invalid.Err == nil {
		t.Errorf("want an *InvalidMessageError that unwraps to the SDK's error, got %v", err)
	}
}

func TestATopicPushFirebaseCantBeReachedForIsRetried(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)
	f.Close()

	err := notification.Send(client.Context(), Broadcast{firebase.Message{Title: "Hi"}}, notification.Routes{"fcm": firebase.Topic("news")})
	var sendErr *firebase.SendError
	if !errors.As(err, &sendErr) || permanent(err) {
		t.Errorf("want a *firebase.SendError worth a retry, got %v", err)
	}
}

func TestTheAuthEmulatorIsRefusedInProduction(t *testing.T) {
	t.Setenv("FIREBASE_AUTH_EMULATOR_HOST", "127.0.0.1:9099")

	_, err := laravel.New(laravel.Options{
		Packages: []laravel.Package{firebase.New()},
		Env:      config.NewEnv(map[string]string{"APP_ENV": "production"}),
	})
	if err == nil || !strings.Contains(err.Error(), "FIREBASE_AUTH_EMULATOR_HOST") {
		t.Errorf("want the emulator refused in production, got %v", err)
	}

	if _, err := laravel.New(laravel.Options{
		Packages: []laravel.Package{firebase.New()},
		Env:      config.NewEnv(map[string]string{"APP_ENV": "local"}),
	}); err != nil {
		t.Errorf("want the emulator allowed locally, got %v", err)
	}
}
