package api

import (
	"context"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/gravypower/dd"
)

// mockMQTTClient implements a dummy mqtt.Client that reports it is not connected
// to prevent panics and allow graceful logging during FSM callback execution.
type mockMQTTClient struct {
	mqtt.Client
}

func (m *mockMQTTClient) IsConnected() bool {
	return false
}

func TestFSMTransitions(t *testing.T) {
	mockClient := &mockMQTTClient{}
	handler := NewMQTTHandler(mockClient, logger)
	conn := &dd.Conn{
		Host:  "localhost",
		Debug: false,
	}

	df := NewDeviceFSM("test-device", "dd-door", conn, handler)

	if df.Current() != "initial" {
		t.Fatalf("expected initial state, got: %s", df.Current())
	}

	// 1. Transition: initial -> online
	err := df.Trigger(context.Background(), "go_online")
	if err != nil {
		t.Fatalf("failed online transition: %v", err)
	}
	if df.Current() != "online" {
		t.Fatalf("expected online state, got: %s", df.Current())
	}

	// 2. Transition: online -> closing
	err = df.Trigger(context.Background(), "go_close")
	if err != nil {
		t.Fatalf("failed close transition: %v", err)
	}
	if df.Current() != "closing" {
		t.Fatalf("expected closing state, got: %s", df.Current())
	}

	// 3. Transition: closing -> closed
	err = df.Trigger(context.Background(), "go_closed")
	if err != nil {
		t.Fatalf("failed closed transition: %v", err)
	}
	if df.Current() != "closed" {
		t.Fatalf("expected closed state, got: %s", df.Current())
	}

	// 4. Transition: closed -> closing (relaxed transition test!)
	err = df.Trigger(context.Background(), "go_close")
	if err != nil {
		t.Fatalf("failed relaxed close transition from closed state: %v", err)
	}
	if df.Current() != "closing" {
		t.Fatalf("expected closing state, got: %s", df.Current())
	}

	// 5. Transition: closing -> closed
	err = df.Trigger(context.Background(), "go_closed")
	if err != nil {
		t.Fatalf("failed closed transition: %v", err)
	}

	// 6. Transition: closed -> opening
	err = df.Trigger(context.Background(), "go_open")
	if err != nil {
		t.Fatalf("failed open transition: %v", err)
	}
	if df.Current() != "opening" {
		t.Fatalf("expected opening state, got: %s", df.Current())
	}

	// 7. Transition: opening -> open
	err = df.Trigger(context.Background(), "go_opened")
	if err != nil {
		t.Fatalf("failed opened transition: %v", err)
	}
	if df.Current() != "open" {
		t.Fatalf("expected open state, got: %s", df.Current())
	}

	// 8. Transition: open -> opening (relaxed transition test!)
	err = df.Trigger(context.Background(), "go_open")
	if err != nil {
		t.Fatalf("failed relaxed open transition from open state: %v", err)
	}
	if df.Current() != "opening" {
		t.Fatalf("expected opening state, got: %s", df.Current())
	}
}

func TestBridgeAvailabilityTopic(t *testing.T) {
	if got, want := BridgeAvailabilityTopic("dd-door"), "dd-door/bridge/availability"; got != want {
		t.Errorf("BridgeAvailabilityTopic() = %q, want %q", got, want)
	}
}

func TestFSMStopTransitions(t *testing.T) {
	handler := NewMQTTHandler(&mockMQTTClient{}, logger)
	df := NewDeviceFSM("test-device-stop", "dd-door", &dd.Conn{Host: "localhost"}, handler)

	for _, step := range []struct{ event, want string }{
		{"go_online", "online"},
		{"go_open", "opening"},
		{"go_stop", "stopping"},
		{"go_stopped", "stopped"},
		{"go_close", "closing"},
	} {
		if err := df.Trigger(context.Background(), step.event); err != nil {
			t.Fatalf("event %s failed: %v", step.event, err)
		}
		if df.Current() != step.want {
			t.Fatalf("after %s: state = %s, want %s", step.event, df.Current(), step.want)
		}
	}

	if df.StateAge() < 0 || df.StateAge() > time.Minute {
		t.Errorf("StateAge() = %v, want a small positive duration", df.StateAge())
	}
}
